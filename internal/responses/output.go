package responses

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/textutil"
)

// PNGRenderer is the small renderer contract shared by the durable output
// paths. Keeping it here avoids making auth, notifications, or feedback know
// whether production rendering is local or provided by renderd.
type PNGRenderer interface {
	RenderPNGContext(context.Context, *Image) ([]byte, int, int, error)
}

// NewTextCardImage keeps the complete host-authored reply as alternative text
// even when the card uses a more compact layout.
func NewTextCardImage(kind, text string) *Image {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = "message"
	}
	title, body := textCardContent(kind, text)
	// Only an actual shuttle timetable carries the renderer's "bus" kind.
	// Settings, receipts and errors have no table.
	if kind == "bus" {
		kind = "message"
	}
	return NewRichTextImage(kind, "# "+title+"\n\n"+textutil.PlainMonospace(body), text)
}

func textCardContent(kind, text string) (string, string) {
	var title string
	var sections bool
	switch kind {
	case "bus":
		heading, body, ok := strings.Cut(text, "：\n")
		if ok && (heading == "校车偏好" || heading == "已更新校车偏好") {
			return heading, body
		}
		return "校车", text
	case "reminder", "notification.personal", "notification.recurring":
		for _, header := range []string{"周期提醒", "周期提醒："} {
			if body, ok := strings.CutPrefix(text, header+"\n"); ok {
				return "周期提醒", body
			}
		}
		return "周期提醒", text
	case "notify":
		if body, ok := strings.CutPrefix(text, "QQ 通知设置\n"); ok {
			return "QQ 通知设置", body
		}
		if body, ok := strings.CutPrefix(text, "通知设置：\n"); ok {
			return "通知设置", body
		}
		return textCardTitle(kind), text
	case "course", "course_search", "course_by_jw_id":
		title = "课程"
	case "teacher", "teacher_search", "teacher_by_id":
		title = "老师"
	case "section", "section_search", "section_by_jw_id":
		title, sections = "教学班", true
	case "subscription":
		title = "我的班级"
	default:
		return textCardTitle(kind), text
	}

	// The catalog's tab-separated code column is padded for text clients.
	// Give the name that space on a phone. Section rows also carry the term.
	body, hasHeading := strings.CutPrefix(text, title+"：\n")
	if kind == "subscription" && !hasHeading {
		// Older saved replies can still be turned into cards.
		body, hasHeading = strings.CutPrefix(text, "班级收藏：\n")
		if !hasHeading {
			body, hasHeading = strings.CutPrefix(text, "日程订阅：\n")
		}
	}
	lines := strings.Split(body, "\n")
	// Reserve a heading per section for the default five results. An extended
	// search can otherwise exceed renderd's 64-block limit.
	sectionHeadings := sections && len(lines) <= 5
	privateList := kind == "subscription" && hasHeading
	// At 3×, forcing a break on every row takes a 100-class list past
	// renderd's height limit. Longer lists can wrap at the natural width.
	compact := privateList && strings.Count(text, "\n- ") > 32
	// Removing the known heading also formats an empty favorites list.
	changed := privateList
	for i, line := range lines {
		row, bullet := strings.CutPrefix(line, "- ")
		column, label, tab := strings.Cut(row, "\t")
		code := strings.TrimRight(column, " ")
		label = strings.TrimSpace(label)
		if !bullet || !tab || code == "" || strings.ContainsAny(code, " #|") || label == "" {
			continue
		}
		lines[i] = code + " " + label
		if privateList {
			lines[i] = subscriptionCardRow(code, label, compact)
		}
		// Don't promote a literal title to rich-text markup.
		if sectionHeadings && !strings.HasPrefix(label, "#") && !strings.HasPrefix(label, "|") {
			lines[i] = "## " + code + "\n" + label
		}
		changed = true
	}
	if !changed {
		return textCardTitle(kind), text
	}
	return title, strings.Join(lines, "\n")
}

// Start the identifier on a line so the number stays next to its label.
func subscriptionCardRow(code, label string, compact bool) string {
	const separator = " · JW ID "
	i := strings.LastIndex(label, separator)
	if i <= 0 {
		return code + " " + label
	}
	id := label[i+len(separator):]
	if id == "" || strings.Trim(id, "0123456789") != "" {
		return code + " " + label
	}
	details := "JW ID " + id + " · " + code
	if compact {
		return details + " · " + label[:i]
	}
	return "• " + label[:i] + "\n" + details
}

func textCardTitle(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "help":
		return "帮助"
	case "schedule", "nextclass":
		return "课表"
	case "calendar":
		return "日程"
	case "todo":
		return "待办"
	case "homework":
		return "作业"
	case "exam":
		return "考试"
	case "account", "login", "login_result", "auth_wait":
		return "登录"
	case "feedback", "feedback_admin":
		return "用户反馈"
	case "notify", "notification", "reminder.class", "reminder.homework", "reminder.young":
		return "通知"
	case "agent_confirmation", "command_confirmation", "confirmation":
		return "操作确认"
	case "agent_receipt", "receipt":
		return "操作状态"
	case "agent":
		return "助手"
	case "command", "message":
		return "消息"
	case "error", "failure", "agent_error", "agent_failure", "command_error":
		return "错误"
	default:
		return "Life @ USTC"
	}
}

// RenderTextAttachment renders one host-authored text card into an immutable
// PNG attachment. Callers must inject the renderer used by their deployment.
func RenderTextAttachment(ctx context.Context, renderer PNGRenderer, kind, text, ref string) (*message.Attachment, error) {
	image := NewTextCardImage(kind, text)
	if image == nil {
		return nil, errors.New("host text is empty")
	}
	image.Ref = ref
	return RenderImageAttachment(ctx, renderer, image)
}

// EncodeImageIntent serializes a structured card for durable delivery. The
// payload contains the renderer input rather than rendered bytes, so a
// render failure can retry without rerunning the command or its side effects.
func EncodeImageIntent(image *Image) ([]byte, error) {
	if image == nil {
		return nil, errors.New("response image is empty")
	}
	return json.Marshal(image)
}

// DecodeImageIntent restores a structured card persisted in an outbound
// attachment before the delivery service renders it.
func DecodeImageIntent(payload []byte) (*Image, error) {
	if len(payload) == 0 {
		return nil, errors.New("response image render payload is empty")
	}
	var image Image
	if err := json.Unmarshal(payload, &image); err != nil {
		return nil, err
	}
	return &image, nil
}

// RenderImageAttachment renders an already structured host card. It is kept
// separate from RenderTextAttachment so specialized cards retain their layout
// while sharing the same required renderer and empty-PNG checks.
func RenderImageAttachment(ctx context.Context, renderer PNGRenderer, image *Image) (*message.Attachment, error) {
	if image == nil {
		return nil, errors.New("response image is empty")
	}
	if renderer == nil {
		return nil, errors.New("response renderer is unavailable")
	}
	data, _, _, err := renderer.RenderPNGContext(ctx, image)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("response renderer returned an empty PNG")
	}
	return &message.Attachment{MIMEType: "image/png", Data: data, AltText: image.AltText}, nil
}
