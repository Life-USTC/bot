package napcat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Life-USTC/Bot/internal/message"
)

// deferredMedia retains the input needed for off-websocket enrichment.
type deferredMedia struct {
	Raw     string `json:"raw"`
	Message any    `json:"message"`
}

func wantsMediaResolution(input message.Inbound) bool {
	if len(input.Forwarded) > 0 {
		return true
	}
	for _, item := range input.Media {
		if (item.Kind == message.InputMediaFile && item.URL == "" && item.FileID != "") || needsRecordLookup(item) {
			return true
		}
	}
	return false
}

func inlineRecording(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), "base64://")
}

func needsRecordLookup(item message.InputMedia) bool {
	if item.Kind != message.InputMediaAudio || item.FileID == "" || inlineRecording(item.URL) || strings.TrimSpace(item.Transcript) != "" {
		return false
	}
	// Already usable WAV / Ogg URLs do not need a second download.
	return item.URL == "" || (item.MIMEType != "audio/wav" && item.MIMEType != "audio/ogg")
}

// ResolveInbound runs after the job is durably queued. It enriches only
// content; actor, reply, and routing information stay as stored at admission.
func (b *Bridge) ResolveInbound(ctx context.Context, input message.Inbound) message.Inbound {
	if len(input.DeferredMedia) == 0 {
		return input
	}
	var media deferredMedia
	if err := json.Unmarshal(input.DeferredMedia, &media); err != nil {
		b.logf("napcat deferred media decode failed: reason=%s", diagnosticFailure(err))
		return input
	}
	event := messageEvent{RawMessage: media.Raw, Message: media.Message}
	b.enrichMessageEvent(ctx, &event)
	enriched := event.inbound()
	input.Text = enriched.Text
	input.ImageURLs = enriched.ImageURLs
	input.Parts = enriched.Parts
	input.Media = enriched.Media
	input.Forwarded = enriched.Forwarded
	input.DeferredMedia = nil
	return input
}

// resolveEventMedia resolves file IDs via the QQ client's get_file action.
// The get_*_file_url actions depend on NapCat's packet backend, which is
// unavailable on macOS. Both the bridge and the attachment parser require
// explicit opt-in before using a local path from a co-located NapCat.
func (b *Bridge) resolveEventMedia(ctx context.Context, event *messageEvent) {
	media := event.inbound().Media
	for index, item := range media {
		if needsRecordLookup(item) {
			// Request WAV for QQ recordings (commonly Silk). Preserve any
			// original URL when this client cannot convert or expose the file.
			response, err := b.callNapCatAction(ctx, "get_record", map[string]any{"file": item.FileID, "out_format": "wav"})
			var result struct {
				File string `json:"file"`
				URL  string `json:"url"`
			}
			if err != nil || json.Unmarshal(response.Data, &result) != nil {
				continue
			}
			switch file := strings.TrimSpace(result.File); {
			case isInputMediaURL(result.URL) || inlineRecording(result.URL):
				media[index].URL = strings.TrimSpace(result.URL)
			case isInputMediaURL(file) || inlineRecording(file):
				media[index].URL = file
			case b.AllowLocalMediaPaths && strings.HasPrefix(file, "/"):
				media[index].URL = file
			default:
				continue
			}
			media[index].MIMEType = "audio/wav"
			media[index].Size = 0
			continue
		}
		if item.Kind != message.InputMediaFile || item.URL != "" || item.FileID == "" {
			continue
		}
		response, err := b.callNapCatAction(ctx, "get_file", map[string]any{"file_id": item.FileID})
		var rejected napcatActionRejectedError
		if errors.As(err, &rejected) && ctx.Err() == nil {
			// Some OneBot implementations only accept the file parameter.
			response, err = b.callNapCatAction(ctx, "get_file", map[string]any{"file": item.FileID})
		}
		if err != nil {
			b.logf("napcat input file resolve: operation=get_file outcome=action-failed")
			continue
		}
		var result struct {
			File string `json:"file"`
			URL  string `json:"url"`
			Name string `json:"file_name"`
			Size any    `json:"file_size"`
		}
		// Optional sizes can be strings or numbers. Keep large integers exact
		// and let an unusable size leave the reference intact.
		decoder := json.NewDecoder(bytes.NewReader(response.Data))
		decoder.UseNumber()
		if err := decoder.Decode(&result); err != nil {
			b.logf("napcat input file resolve: operation=get_file outcome=invalid-data")
			continue
		}
		switch url, file := strings.TrimSpace(result.URL), strings.TrimSpace(result.File); {
		case isInputMediaURL(url):
			media[index].URL = url
		case b.AllowLocalMediaPaths && strings.HasPrefix(file, "/"):
			media[index].URL = file
		default:
			b.logf("napcat input file resolve: operation=get_file outcome=no-usable-location")
			continue
		}
		if media[index].Name == "" {
			media[index].Name = result.Name
		}
		if media[index].Size == 0 {
			media[index].Size = inputMediaSize(result.Size)
		}
	}
	event.resolvedMedia = media
}
