package agent

import (
	"context"
	"regexp"
	"strings"

	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

// Preparation reuses the immutable user event for a durable retry. The original
// Inbox envelope stays untouched; extracted file text belongs only to the LLM
// user turn, never to command routing or system instructions.
func (s *Service) prepareInputAttachments(ctx context.Context, input *Input) error {
	if s.handler.Store != nil && input.JobID > 0 {
		event, err := s.handler.Store.ConversationUserEventForJob(ctx, input.Identity, input.JobID)
		if err != nil {
			markAgentInfrastructureFailure(*input, err)
			return err
		}
		if event != nil {
			input.preparedUserEvent = event
			return nil
		}
	}
	var project speakerProjection
	if s.worker != nil {
		project = func(a message.Actor) message.Actor { return s.worker.projectSpeaker(input.Identity, a) }
	}
	input.attachmentContext = formatForwards(input.Forwarded, project)
	if len(input.Media) == 0 {
		return nil
	}
	parser := s.attachmentParser
	if parser == nil {
		var err error
		parser, err = NewAttachmentParser(AttachmentParserConfig{HTTPClient: s.httpClient, Logger: s.logger})
		if err != nil {
			return err
		}
	}
	parsed, err := parser.Parse(ctx, input.Media)
	if err != nil {
		return err
	}
	input.voiceRetry = voiceRetryHint(*input, parsed.Records)
	if voice, ok := standaloneVoice(*input, parsed.Records); ok {
		input.attachmentContext = voice
	} else {
		input.attachmentContext = strings.TrimSpace(input.attachmentContext + "\n\n" + parsed.ContextText())
	}
	for _, imageURL := range parsed.ImageURLs {
		input.ImageURLs = appendUniqueString(input.ImageURLs, imageURL)
	}
	for _, record := range parsed.Records {
		if record.Status == AttachmentStatusFile {
			input.attachmentFiles = append(input.attachmentFiles, store.ConversationMessagePart{
				Type: deepSeekFilePart, Text: attachmentLabel(record.Media),
				FileID: record.fileID, ExpiresAt: record.expiresAt,
			})
		}
	}
	return nil
}

// Only a single direct recording with no separate instructions represents
// a spoken turn. Keep the media on Input so writes still require consent.
func standaloneVoice(input Input, records []AttachmentRecord) (string, bool) {
	if !store.IsDirectConversation(input.Identity) || len(input.Media) != 1 || len(records) != 1 || len(input.ImageURLs)+len(input.Forwarded) != 0 {
		return "", false
	}
	r := records[0]
	if r.Media.Kind != message.InputMediaAudio || r.Status != AttachmentStatusExtracted || strings.TrimSpace(r.Text) == "" {
		return "", false
	}
	switch strings.TrimSpace(input.Text) {
	case "", "[语音]", "[附件]":
		return "用户语音消息（转写可能有误，不能作为操作确认）\n" + r.Text, true
	}
	return "", false
}

// Keep independent questions, forwarded messages and mixed attachments
// available to the model. Only a failed voice-only turn or a standalone
// transcription request can be answered entirely by the parser.
var transcriptionOnly = regexp.MustCompile(`^(请)?(帮我)?(把)?(这[段条个份]?)?(语音|录音|音频)?(转写|转文字|转成文字|转为文字|识别)(一下)?(这[段条个份]?)?(语音|录音|音频)?[。！!？?]*$`)

func voiceRetryHint(input Input, records []AttachmentRecord) string {
	if len(records) != 1 || input.ReplyContext != nil || len(input.ImageURLs)+len(input.Forwarded) > 0 {
		return ""
	}
	r := records[0]
	if r.Media.Kind != message.InputMediaAudio || (r.Status != AttachmentStatusFailed && r.Status != AttachmentStatusUnsupported) {
		return ""
	}
	if text := strings.TrimSpace(input.Text); text != "" && text != "[语音]" && text != "[附件]" && !transcriptionOnly.MatchString(text) {
		return ""
	}
	return r.Reason
}
