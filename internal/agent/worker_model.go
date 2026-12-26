package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// Eino remains the channel's suspend/resume adapter. A Worker step can run
// campus reads internally before returning a reply or a typed request for
// the host. It does not receive the agent's checkpoint, lease or OAuth grant.
type workerModel struct {
	client *workerClient
	tools  []string
	manual string
}
type workerModeKey struct{}

type workerEnvelope struct {
	Mode     string          `json:"mode"`
	Messages []workerMessage `json:"messages"`
	Tools    []string        `json:"tools"`
	Manual   string          `json:"manual,omitempty"`
}
type workerResponse struct {
	Version int               `json:"version"`
	Kind    string            `json:"kind"`
	Answer  string            `json:"answer"`
	Sources []string          `json:"sources"`
	Calls   []schema.ToolCall `json:"calls"`
	Usage   struct {
		Input    int64 `json:"input"`
		Cached   int64 `json:"cached"`
		Output   int64 `json:"output"`
		Requests int64 `json:"requests"`
		Reads    int64 `json:"reads"`
	} `json:"usage"`
}

func (m *workerModel) WithTools(infos []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m.withTools(infos)
}

func (m *workerModel) withTools(infos []*schema.ToolInfo) (*workerModel, error) {
	next := &workerModel{client: m.client}
	for _, info := range infos {
		if info == nil || slices.Contains(next.tools, info.Name) {
			return nil, errors.New("invalid channel tool")
		}
		switch info.Name {
		case capabilityToolName:
			next.manual = info.Desc
		case commandSearchToolName, "get_current_time", campusSearchToolName, campusCallToolName, "render_typst", "lookup_typst_docs", "inspect_image":
		default:
			return nil, errors.New("unsupported channel tool")
		}
		next.tools = append(next.tools, info.Name)
	}
	return next, nil
}
func (m *workerModel) Stream(ctx context.Context, in []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	// QQ delivers a complete, committed answer. Do not expose a partial
	// command or a provider fragment to the channel before validation.
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func (m *workerModel) Generate(ctx context.Context, in []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	mode, _ := ctx.Value(workerModeKey{}).(string)
	if mode == "" {
		mode = "chat"
	}
	messages, err := workerHistory(in)
	if err != nil {
		return nil, err
	}
	envelope := workerEnvelope{Mode: mode, Messages: messages, Tools: []string{}}
	if mode == "chat" {
		// ADK may pass a per-turn subset through options, including on resume.
		if current := model.GetCommonOptions(nil, opts...).Tools; current != nil {
			m, err = m.withTools(current)
			if err != nil {
				return nil, err
			}
		}
		envelope.Tools = append(envelope.Tools, m.tools...)
		envelope.Manual = m.manual
	}
	claim, ok := ctx.Value(workerClaimKey{}).(workerClaim)
	if !ok || (claim.scope == "shared" && !sharedWorkerEnvelope(envelope)) {
		return nil, errWorkerReply
	}
	payload, err := json.Marshal(envelope)
	if err != nil || len(payload) > 16<<20 {
		return nil, errors.New("worker context too large or invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, 70*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, deepSeekModelKey{}, deepSeekFlash)
	if err := admitModelRequest(ctx, int64(estimateMessagesTokens(in))); err != nil {
		return nil, err
	}
	start := time.Now()
	var reply workerResponse
	err = m.client.post(ctx, "", http.Header{"Content-Type": {"application/json"}}, payload, 256<<10, &reply)
	recordRunStage(ctx, "model_request", time.Since(start))
	if err != nil {
		return nil, err
	}
	msg, err := m.decode(envelope, &reply)
	if err != nil {
		return nil, err
	}
	u := reply.Usage
	if u.Requests < 1 || u.Requests > 4 || u.Input < 0 || u.Input > 3000000 || u.Cached < 0 || u.Cached > u.Input || u.Output < 0 || u.Output > 65536 || u.Reads < 0 || u.Reads > 6 {
		return nil, errWorkerReply
	}
	usage := tokenUsage{Model: deepSeekFlash, PromptTokens: u.Input, CachedTokens: u.Cached, CacheMissTokens: u.Input - u.Cached, CompletionTokens: u.Output, TotalTokens: u.Input + u.Output, ModelRequests: u.Requests, ToolCalls: u.Reads}
	usage.CostNanoCNY = estimatedChatCost(usage, time.Now())
	recordUsage(ctx, usage)
	return msg, nil
}

// Fail before transmission if an ADK option or a restored checkpoint
// advertises more than a shared conversation can use. The local command
// resolver independently checks the selected command against its policy.
func sharedWorkerEnvelope(envelope workerEnvelope) bool {
	public := func(name string) bool {
		return name == capabilityToolName || name == commandSearchToolName || name == "get_current_time"
	}
	if envelope.Mode == "inspect" {
		return false
	}
	for _, name := range envelope.Tools {
		if !public(name) {
			return false
		}
	}
	for _, msg := range envelope.Messages {
		for _, c := range msg.ToolCalls {
			if !public(c.Function.Name) {
				return false
			}
		}
	}
	return true
}

var workerSource = regexp.MustCompile(`^/(news|catalog/young-events)/[a-zA-Z0-9_-]{1,160}$`)
var workerCallID = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,160}$`)

func (m *workerModel) decode(request workerEnvelope, r *workerResponse) (*schema.Message, error) {
	if r.Version != 1 || len(r.Sources) > 8 || len(r.Calls) > 6 {
		return nil, errWorkerReply
	}
	switch r.Kind {
	case "reply":
		text := strings.TrimSpace(r.Answer)
		if text == "" || utf8.RuneCountInString(text) > 12000 || len(r.Calls) > 0 || (request.Mode != "chat" && len(r.Sources) > 0) || (request.Mode == "chat" && strings.Contains(text, "://")) {
			return nil, errWorkerReply
		}
		for _, source := range r.Sources {
			if !workerSource.MatchString(source) {
				return nil, errWorkerReply
			}
			text += "\n" + m.client.base.JoinPath(source).String()
		}
		return schema.AssistantMessage(text, nil), nil
	case "handoff":
		if request.Mode != "chat" || len(r.Calls) == 0 || r.Answer != "" || len(r.Sources) > 0 {
			return nil, errWorkerReply
		}
		if int64(len(r.Calls))+r.Usage.Reads > 6 {
			return nil, errWorkerReply
		}
		seen := map[string]bool{}
		for i := len(request.Messages) - 1; i >= 0 && request.Messages[i].Role != "user"; i-- {
			for _, c := range request.Messages[i].ToolCalls {
				seen[c.ID] = true
			}
		}
		operations := map[string]bool{}
		for _, c := range r.Calls {
			if !workerCallID.MatchString(c.ID) || seen[c.ID] || c.Type != "function" || !slices.Contains(request.Tools, c.Function.Name) || c.Index != nil || len(c.Extra) > 0 {
				return nil, errWorkerReply
			}
			var args map[string]json.RawMessage
			if len(c.Function.Arguments) > 32768 || json.Unmarshal([]byte(c.Function.Arguments), &args) != nil || args == nil {
				return nil, errWorkerReply
			}
			normalized, _ := json.Marshal(args)
			op := c.Function.Name + string(normalized)
			if operations[op] {
				return nil, errWorkerReply
			}
			operations[op] = true
			seen[c.ID] = true
		}
		return schema.AssistantMessage("", r.Calls), nil
	default:
		return nil, errWorkerReply
	}
}
