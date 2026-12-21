package message

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Admission errors let channel adapters log only a finite failure category.
var (
	ErrIncompleteActor        = errors.New("inbound actor is incomplete")
	ErrIncompleteConversation = errors.New("inbound conversation is incomplete")
	ErrPlatformMismatch       = errors.New("inbound actor and conversation platforms differ")
)

// Actor identifies the user that caused an inbound message. It is deliberately
// separate from Conversation because a group conversation has many actors.
type Actor struct {
	Platform    string
	UserID      string
	DisplayName string
}

// Conversation is a platform delivery address.
type Conversation struct {
	Platform string
	Type     string
	ID       string
}

type ReplyRef struct {
	MessageID   string
	EventID     string
	Sequence    int
	TransportID string
}

// QuotedMessage is the immutable context of a message being replied to. It
// is populated only after the application has verified that the referenced
// message is this bot's accepted outbox message in the same conversation.
type QuotedMessage struct {
	MessageID string
	Actor     Actor
	SentAt    time.Time
	Content   string
}

// InputMediaKind identifies a piece of media attached to an inbound message.
// The value describes the platform-provided media, not whether the model can
// understand it. Unsupported kinds are retained so the model can be told that
// an attachment was present instead of silently dropping user input.
type InputMediaKind string

const (
	InputMediaImage   InputMediaKind = "image"
	InputMediaSticker InputMediaKind = "sticker"
	InputMediaFile    InputMediaKind = "file"
	InputMediaAudio   InputMediaKind = "audio"
	InputMediaVideo   InputMediaKind = "video"
	InputMediaUnknown InputMediaKind = "unknown"
)

// InputMedia is a platform-neutral reference to user-supplied inbound media.
// Bytes are intentionally not carried in the inbound envelope: platform
// adapters retain references and the model layer fetches or parses them under
// its own bounded input policy.
type InputMedia struct {
	Transcript string         `json:"transcript,omitempty"`
	Kind       InputMediaKind `json:"kind"`
	URL        string         `json:"url,omitempty"`
	MIMEType   string         `json:"mime_type,omitempty"`
	Name       string         `json:"name,omitempty"`
	FileID     string         `json:"file_id,omitempty"`
	Size       int64          `json:"size,omitempty"`
}

// UniqueInputMedia keeps attachment order. A recording may appear twice in
// the same envelope, with a transcript on only the later copy. Resolve these
// duplicates before the first copy can trigger an audio download or upload.
func UniqueInputMedia(media []InputMedia) []InputMedia {
	if len(media) == 0 {
		return nil
	}
	type reference struct {
		kind          InputMediaKind
		url, id, name string
	}
	seen := make(map[reference]int, len(media))
	result := make([]InputMedia, 0, len(media))
	for _, item := range media {
		item.Transcript = strings.TrimSpace(item.Transcript)
		if item.Transcript != "" {
			item.Kind = InputMediaAudio
		}
		key := reference{item.Kind, item.URL, item.FileID, item.Name}
		if item.Kind == InputMediaAudio {
			// Aliases can have different labels or freshly signed URLs.
			switch {
			case item.FileID != "":
				key.url, key.name = "", ""
			case item.URL != "":
				key.name = ""
			case item.Transcript != "":
				key.name = item.Transcript
			}
		}
		index, ok := seen[key]
		if item.Kind == InputMediaAudio && item.URL != "" && item.FileID != "" {
			urlKey := reference{kind: InputMediaAudio, url: item.URL}
			if !ok {
				index, ok = seen[urlKey]
			}
			if ok {
				seen[urlKey], seen[key] = index, index
			} else {
				seen[urlKey] = len(result)
			}
		}
		if ok {
			if result[index].Transcript == "" {
				result[index].Transcript = item.Transcript
			}
			continue
		}
		seen[key] = len(result)
		result = append(result, item)
	}
	return result
}

// InputPart preserves the order of text, media and nested forwarded content.
// Forward points to a nested message so a forwarded tree does not have to be
// flattened before the agent decides how to present it to the model.
type InputPart struct {
	Type      string            `json:"type"`
	Text      string            `json:"text,omitempty"`
	Media     *InputMedia       `json:"media,omitempty"`
	Forward   *ForwardedMessage `json:"forward,omitempty"`
	ForwardID string            `json:"forward_id,omitempty"`
}

// ForwardedMessage retains the original speaker and source time for one node
// in a merge-forward message. Parts may contain another ForwardedMessage.
type ForwardedMessage struct {
	Speaker Actor       `json:"speaker"`
	SentAt  time.Time   `json:"sent_at,omitempty"`
	Text    string      `json:"text,omitempty"`
	Parts   []InputPart `json:"parts,omitempty"`
}

type Inbound struct {
	Actor        Actor
	Conversation Conversation
	Source       ReplyRef
	ReplyTo      *ReplyRef
	ReplyContext *QuotedMessage
	SentAt       time.Time
	ReceivedAt   time.Time
	Text         string
	ImageURLs    []string
	// Parts is the ordered top-level input. Media and Forwarded are retained as
	// convenient indexes for callers that do not need to render the whole tree.
	Parts        []InputPart
	Media        []InputMedia
	Forwarded    []ForwardedMessage
	BotMentioned bool
	// DeferredMedia contains adapter-specific input needed to resolve attachment
	// references after admission. It is consumed before model history is built.
	DeferredMedia json.RawMessage `json:"deferred_media,omitempty"`
}

// HasAttachments also covers unresolved media. Admission happens before the
// adapter fetches a file or expands a forwarded message.
func (in Inbound) HasAttachments() bool {
	if len(in.Media)+len(in.Forwarded)+len(in.ImageURLs)+len(in.DeferredMedia) > 0 {
		return true
	}
	for _, part := range in.Parts {
		if part.Media != nil || part.Forward != nil || part.ForwardID != "" {
			return true
		}
	}
	return false
}

// ResponseContext marks a verified Bot message. Public command responses also
// carry the structured invocation so a reply can apply a small deterministic
// follow-up without replaying the surrounding group conversation through an
// LLM.
type ResponseContext struct {
	Capability string        `json:"capability"`
	Arguments  []string      `json:"arguments,omitempty"`
	Private    *PrivateReply `json:"private,omitempty"`
	// Read accepted cards written before private follow-ups were generalized.
	TodoList *PrivateReply `json:"todo_list,omitempty"`
}

// PrivateReply is routing metadata, never part of the quoted text or model
// prompt. Only store IDs actually displayed by the delivered page and the
// arguments needed to preserve its filters. The original titles stay out.
type PrivateReply struct {
	Capability string         `json:"capability,omitempty"`
	Previous   []string       `json:"previous,omitempty"`
	Next       []string       `json:"next,omitempty"`
	UserID     string         `json:"user_id"`
	IDs        map[int]string `json:"ids,omitempty"`
}

// PrivateFor checks the actor in addition to the store's conversation boundary.
func (c *ResponseContext) PrivateFor(userID string) *PrivateReply {
	if c == nil || strings.TrimSpace(userID) == "" {
		return nil
	}
	if c.Private != nil && c.Private.UserID == userID {
		return c.Private
	}
	if c.Private == nil && c.TodoList != nil && c.TodoList.UserID == userID {
		return &PrivateReply{UserID: userID, Capability: "todo", IDs: c.TodoList.IDs}
	}
	return nil
}

// Attachment contains immutable media or a serialized render intent. The
// delivery service resolves render intents before adapters upload or reference
// the resulting image.
type Attachment struct {
	MIMEType string
	Data     []byte
	URL      string
	AltText  string
	// RenderPayload is a serialized renderer input. It keeps structured cards
	// as durable image intent until delivery, where the platform-independent
	// renderer turns it into Data. It is cleared from the copy sent to an
	// adapter and may remain in the outbox for retry.
	RenderPayload []byte
}

// ContentPart is one ordered piece of an outbound message. Text and an
// attachment may be present together when the platform supports a caption;
// adapters otherwise preserve the order by splitting the part as needed.
type ContentPart struct {
	Text       string
	Attachment *Attachment
}

type Content struct {
	Parts []ContentPart
}

// TextPolicy controls whether an outbound may contain user-visible text.
// Host links stay clickable and short statuses can be read inline.
// Model replies can opt into text after generation. The zero value is
// image-only so a caller cannot bypass the policy by omitting the field.
type TextPolicy string

const (
	TextPolicyImageOnly TextPolicy = ""
	TextPolicyLLM       TextPolicy = "llm"
	TextPolicyLink      TextPolicy = "link"
	TextPolicyStatus    TextPolicy = "status"
)

// IsBriefStatus bounds plain host replies to a single short line. Keep
// multi-line instructions, tables and links on their own delivery paths.
func IsBriefStatus(text string) bool {
	text = strings.TrimSpace(text)
	return text != "" && utf8.RuneCountInString(text) <= 32 && !ContainsURL(text) &&
		!strings.ContainsAny(text, "\u2028\u2029") && strings.IndexFunc(text, unicode.IsControl) < 0
}

// ContainsURL shares the presentation rule across command replies and
// private notifications. Rendered alt text never counts as clickable text.
func ContainsURL(text string) bool {
	return strings.Contains(text, "https://") || strings.Contains(text, "http://")
}

// HasContent reports whether at least one non-empty text or attachment part
// can be delivered.
func (c Content) HasContent() bool {
	for _, part := range c.Parts {
		if strings.TrimSpace(part.Text) != "" || part.Attachment != nil {
			return true
		}
	}
	return false
}

// TextContent returns the text carried by the content in display order. When
// a message contains only images, their alt text is retained as quote
// context. It deliberately does not expose attachment bytes or URLs as
// user-authored text.
func (c Content) TextContent() string {
	texts := make([]string, 0, len(c.Parts))
	alts := make([]string, 0, len(c.Parts))
	for _, part := range c.Parts {
		if text := strings.TrimSpace(part.Text); text != "" {
			texts = append(texts, text)
		}
		if part.Attachment != nil {
			if alt := strings.TrimSpace(part.Attachment.AltText); alt != "" {
				alts = append(alts, alt)
			}
		}
	}
	if len(texts) > 0 {
		return strings.Join(texts, "\n\n")
	}
	return strings.Join(alts, "\n\n")
}

// ExplicitTextContent returns only user-visible text parts. Platform adapters
// use it for captions so image alt text remains quote context and cannot turn
// an image-only host response into a plain-text fallback.
func (c Content) ExplicitTextContent() string {
	texts := make([]string, 0, len(c.Parts))
	for _, part := range c.Parts {
		if text := strings.TrimSpace(part.Text); text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n\n")
}

// SingleImageMessages groups text with each image for APIs that accept one
// image per message. Each group must be persisted as a separate Outbox record
// so partial acceptance never causes a previously sent image to be replayed.
func (c Content) SingleImageMessages() []Content {
	var groups []Content
	current := Content{}
	hasImage := false
	for _, part := range c.Parts {
		if part.Attachment != nil && hasImage {
			groups = append(groups, current)
			current = Content{}
			hasImage = false
		}
		current.Parts = append(current.Parts, part)
		hasImage = hasImage || part.Attachment != nil
	}
	if current.HasContent() {
		groups = append(groups, current)
	}
	return groups
}

type Outbound struct {
	Kind       string
	TextPolicy TextPolicy
	Target     Conversation
	ReplyTo    *ReplyRef
	Context    *ResponseContext
	Content    Content
	DedupeKey  string
	ExpiresAt  time.Time
	// Read receipts can withdraw a notice without changing legacy dedupe keys.
	InboxID string `json:",omitempty"`
	// Old exam grants have no inbox ID. Match the school's identifier only
	// within the same private conversation and start time.
	LegacyExamID string `json:",omitempty"`
}

type Receipt struct {
	PlatformMessageID string
	DeliveryMethod    string
	SourceMessageID   string
	AcceptedAt        time.Time
}
