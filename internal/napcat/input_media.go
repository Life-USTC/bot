package napcat

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/Life-USTC/Bot/internal/message"
)

// Called during off-websocket enrichment. File IDs are resolved through
type deferredMedia struct {
	Raw     string `json:"raw"`
	Message any    `json:"message"`
}

func wantsMediaResolution(input message.Inbound) bool {
	if len(input.Forwarded) > 0 {
		return true
	}
	for _, item := range input.Media {
		if item.Kind == message.InputMediaFile && item.URL == "" && item.FileID != "" {
			return true
		}
	}
	return false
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

// get_file, which downloads via the QQ client itself; the get_*_file_url
// actions depend on NapCat's packet backend, which does not exist on every
// platform (macOS has none). A co-located NapCat answers get_file with a
// local path; the bridge forwards it only when the operator opted in, and
// the attachment parser applies the same opt-in before reading it.
func (b *Bridge) resolveEventMedia(ctx context.Context, event *messageEvent) {
	media := event.inbound().Media
	for index, item := range media {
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
			Size string `json:"file_size"`
		}
		if err := json.Unmarshal(response.Data, &result); err != nil {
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
			if size, err := strconv.ParseInt(strings.TrimSpace(result.Size), 10, 64); err == nil {
				media[index].Size = size
			}
		}
	}
	event.resolvedMedia = media
}
