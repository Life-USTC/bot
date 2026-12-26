package agent

import (
	"regexp"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"
)

type workerMessage struct {
	Role       string            `json:"role"`
	Content    any               `json:"content"`
	ToolCalls  []schema.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
}

type workerPart struct {
	Type     string       `json:"type"`
	Text     string       `json:"text,omitempty"`
	Token    string       `json:"token,omitempty"`
	ImageURL *workerImage `json:"image_url,omitempty"`
}
type workerImage struct {
	URL string `json:"url"`
}

func workerImageURL(p schema.MessageInputPart) string {
	if p.Image == nil {
		return ""
	}
	src, b64, mime := messagePartCommonValues(p.Image.MessagePartCommon)
	if b64 != "" {
		if _, ok := supportedImageTypes[mime]; ok {
			return "data:" + mime + ";base64," + b64
		}
	}
	for t := range supportedImageTypes {
		if strings.HasPrefix(src, "data:"+t+";base64,") {
			return src
		}
	}
	return ""
}

// A lane-bound Worker reference cannot be sent to the local provider
// after rollback. The reverse transition also uses the saved placeholder.
var workerFileToken = regexp.MustCompile(`^file-[a-zA-Z0-9_-]{1,180}\.[a-zA-Z0-9_-]{43}$`)

type workerMediaBudget struct{ files, images, imageBytes int }

// A restored file is a host-created part, never a pattern in message text.
// Prefer the newest references across the complete prompt, as in local mode.
func workerParts(parts []schema.MessageInputPart, remaining *workerMediaBudget, now int64) []workerPart {
	out := make([]workerPart, len(parts))
	for i := len(parts) - 1; i >= 0; i-- {
		p := parts[i]
		out[i] = workerPart{Type: "text", Text: p.Text}
		if id := activeFileID(p, now); remaining.files > 0 && workerFileToken.MatchString(id) && p.Text != "" {
			out[i].Type = "file"
			out[i].Token = id
			remaining.files--
		} else if p.Type == schema.ChatMessagePartTypeImageURL {
			if src := workerImageURL(p); src != "" && remaining.images > 0 && len(src) <= remaining.imageBytes {
				remaining.images--
				remaining.imageBytes -= len(src)
				out[i] = workerPart{Type: "image_url", ImageURL: &workerImage{URL: src}}
			} else {
				out[i].Text = "[图片未能载入，请单独重发]"
			}
		}
		if out[i].Type == "text" && out[i].Text == "" {
			out[i].Text = " "
		}
	}
	return out
}

// Project only role-bearing content. Eino state, database cursors, reasoning,
// provider credentials and authorization decisions are not wire fields.
func workerHistory(in []*schema.Message) ([]workerMessage, error) {
	now := time.Now().Unix()
	// Leave room for text and tool schemas in the 16 MiB envelope.
	remaining := workerMediaBudget{files: maxDeepSeekFiles, images: 16, imageBytes: 14 << 20}
	result := make([]workerMessage, len(in))
	n := len(in)
	for i := len(in) - 1; i >= 0; i-- {
		m := in[i]
		if m == nil {
			return nil, errWorkerReply
		}
		msg := workerMessage{Role: string(m.Role), Content: m.Content}
		switch m.Role {
		case schema.System:
			// The Worker owns its instructions. Preserve only time metadata
			// and keep it at assistant authority, after complete tool pairs.
			if !isHistoryMetadata(m) {
				continue
			}
			msg.Role = "assistant"
		case schema.User:
			if len(m.UserInputMultiContent) > 0 {
				msg.Content = workerParts(m.UserInputMultiContent, &remaining, now)
			}
		case schema.Assistant:
			for _, c := range m.ToolCalls {
				msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{ID: c.ID, Type: "function", Function: schema.FunctionCall{Name: c.Function.Name, Arguments: c.Function.Arguments}})
			}
			if len(m.AssistantGenMultiContent) > 0 {
				var b strings.Builder
				for _, p := range m.AssistantGenMultiContent {
					if p.Type == schema.ChatMessagePartTypeText {
						b.WriteString(p.Text)
					}
				}
				if b.Len() > 0 {
					msg.Content = b.String()
				}
			}
		case schema.Tool:
			msg.ToolCallID = m.ToolCallID
		default:
			return nil, errWorkerReply
		}
		n--
		result[n] = msg
	}
	return result[n:], nil
}
