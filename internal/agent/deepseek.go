package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	einoopenai "github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

const (
	deepSeekFlash      = "deepseek-flash"
	deepSeekPro        = "deepseek-v4-pro"
	deepSeekFilePart   = "deepseek_file"
	deepSeekFileID     = "deepseek_file_id"
	deepSeekFileExpiry = "deepseek_file_expiry"
	maxDeepSeekFiles   = 20
)

// Only the configured DeepSeek origin may receive the chat credential for
// document processing. Loopback is also supported by the protocol tests.
func deepSeekOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid DeepSeek endpoint")
	}
	switch strings.ToLower(u.Hostname()) {
	case "api.deepseek.com":
		if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") {
			return nil, errors.New("invalid DeepSeek origin")
		}
	case "localhost", "127.0.0.1", "::1":
	default:
		return nil, errors.New("unsupported DeepSeek origin")
	}
	if p := strings.TrimRight(u.Path, "/"); p != "" && p != "/v1" {
		return nil, errors.New("unsupported DeepSeek API path")
	}
	u.Path = ""
	return u, nil
}

func isDeepSeekEndpoint(base, name string) bool {
	u, err := deepSeekOrigin(base)
	return err == nil && (strings.EqualFold(u.Hostname(), "api.deepseek.com") || strings.HasPrefix(name, "deepseek-"))
}

func rejectProviderRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

// Apply model capabilities to the final message list, including restored
// history, summaries and tool continuations. Never discard an earlier image
// just because the latest question is plain text.
type deepSeekModel struct {
	model.ToolCallingChatModel
	name string
}

func (m *deepSeekModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := m.ToolCallingChatModel.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &deepSeekModel{ToolCallingChatModel: bound, name: m.name}, nil
}

type deepSeekModelKey struct{}

func (m *deepSeekModel) Generate(ctx context.Context, in []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return callDeepSeek(ctx, m, m.ToolCallingChatModel.Generate, in, opts)
}

func (m *deepSeekModel) Stream(ctx context.Context, in []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return callDeepSeek(ctx, m, m.ToolCallingChatModel.Stream, in, opts)
}

// A file can disappear before its expiry (e.g. after manual deletion).
// Only retry a rejected request before any stream or tool call is returned.
// Keep the persisted history intact and retain all unaffected inputs.
func callDeepSeek[T any](ctx context.Context, m *deepSeekModel, call func(context.Context, []*schema.Message, ...model.Option) (T, error), in []*schema.Message, opts []model.Option) (T, error) {
	attempt := func(input []*schema.Message) (T, error) {
		c, options := m.options(ctx, input, opts)
		return call(c, input, options...)
	}
	out, err := attempt(in)
	var apiErr *einoopenai.APIError
	if errors.As(err, &apiErr) && apiErr.HTTPStatusCode == http.StatusBadRequest && strings.Contains(apiErr.Message, "file_ids do not exist") {
		if retry := withoutMissingFiles(in, apiErr.Message); retry != nil {
			out, err = attempt(retry)
		}
	}
	if errors.As(err, &apiErr) {
		// Provider diagnostics may echo private file IDs or input text.
		err = &einoopenai.APIError{HTTPStatusCode: apiErr.HTTPStatusCode, HTTPStatus: http.StatusText(apiErr.HTTPStatusCode), Message: "DeepSeek rejected the request"}
	}
	return out, err
}

func withoutMissingFiles(in []*schema.Message, diagnostic string) []*schema.Message {
	ids := strings.FieldsFunc(diagnostic, func(r rune) bool {
		return strings.ContainsRune(" \t\n\r,.:;()[]\"'", r)
	})
	var copyOfInput []*schema.Message
	for i, msg := range in {
		if msg == nil || msg.Role != schema.User {
			continue
		}
		for j, part := range msg.UserInputMultiContent {
			id, _ := part.Extra[deepSeekFileID].(string)
			if id == "" || !slices.Contains(ids, id) {
				continue
			}
			if copyOfInput == nil {
				copyOfInput = slices.Clone(in)
			}
			if copyOfInput[i] == msg {
				cloned := *msg
				cloned.UserInputMultiContent = slices.Clone(msg.UserInputMultiContent)
				copyOfInput[i] = &cloned
			}
			copyOfInput[i].UserInputMultiContent[j].Extra = nil
		}
	}
	return copyOfInput
}

func (m *deepSeekModel) options(ctx context.Context, in []*schema.Message, opts []model.Option) (context.Context, []model.Option) {
	name := m.name
	files := false
	now := time.Now().Unix()
	for _, msg := range in {
		if msg == nil || msg.Role != schema.User {
			continue
		}
		for _, part := range msg.UserInputMultiContent {
			if part.Type == schema.ChatMessagePartTypeImageURL {
				name = deepSeekFlash
			}
			if activeLocalFileID(part, now) != "" {
				files = true
				name = deepSeekFlash
			}
		}
	}
	if name != m.name {
		opts = append(opts, model.WithModel(name))
	}
	if name == deepSeekFlash {
		// A tool continuation can be resumed from durable history without any
		// private reasoning blocks. Keep the interactive path non-thinking.
		opts = append(opts, einoopenai.WithExtraFields(map[string]any{"thinking": map[string]string{"type": "disabled"}}))
	}
	if files {
		opts = append(opts, einoopenai.WithRequestPayloadModifier(deepSeekFilePayload))
	}
	return context.WithValue(ctx, deepSeekModelKey{}, name), opts
}

func activeLocalFileID(part schema.MessageInputPart, now int64) string {
	id := activeFileID(part, now)
	if workerFileToken.MatchString(id) {
		return ""
	}
	return id
}

func activeFileID(part schema.MessageInputPart, now int64) string {
	id, _ := part.Extra[deepSeekFileID].(string)
	if id == "" || part.Type != schema.ChatMessagePartTypeText {
		return ""
	}
	raw, _ := part.Extra[deepSeekFileExpiry].(string)
	expiry, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || (expiry != 0 && expiry <= now+30) {
		return ""
	}
	return id
}

// Eino's OpenAI adapter has no native DeepSeek file block. Replace only
// host-created placeholder parts on user messages. Neither text nor tool
// output can synthesize a reference. Keep the fallback text after expiry.
func deepSeekFilePayload(_ context.Context, in []*schema.Message, body []byte) ([]byte, error) {
	var root map[string]json.RawMessage
	var messages []map[string]json.RawMessage
	invalid := errors.New("invalid DeepSeek file request")
	if json.Unmarshal(body, &root) != nil || json.Unmarshal(root["messages"], &messages) != nil || len(messages) != len(in) {
		return nil, invalid
	}
	now := time.Now().Unix()
	// DeepSeek counts historical references against the same limit. Keep
	// the latest files and leave explicit fallback text for older ones.
	remaining := maxDeepSeekFiles
	for i := len(in) - 1; i >= 0 && remaining > 0; i-- {
		msg := in[i]
		if msg == nil || msg.Role != schema.User {
			continue
		}
		var parts []json.RawMessage
		for j := len(msg.UserInputMultiContent) - 1; j >= 0 && remaining > 0; j-- {
			part := msg.UserInputMultiContent[j]
			id := activeLocalFileID(part, now)
			if id == "" {
				continue
			}
			if parts == nil {
				if string(messages[i]["role"]) != "\"user\"" || json.Unmarshal(messages[i]["content"], &parts) != nil || len(parts) != len(msg.UserInputMultiContent) {
					return nil, invalid
				}
			}
			block, err := json.Marshal(map[string]string{"type": "file", "file_id": id})
			if err != nil {
				return nil, invalid
			}
			parts[j] = block
			remaining--
		}
		if parts != nil {
			encoded, err := json.Marshal(parts)
			if err != nil {
				return nil, invalid
			}
			messages[i]["content"] = encoded
		}
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return nil, invalid
	}
	root["messages"] = encoded
	return json.Marshal(root)
}
