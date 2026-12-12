package napcat

import (
	"testing"

	"github.com/Life-USTC/Bot/internal/agent"
	"github.com/Life-USTC/Bot/internal/message"
)

func TestUnknownImageAttachmentReachesParserAcrossEnvelopeShapes(t *testing.T) {
	const url = "https://fixture.invalid/chart.png"
	parser, err := agent.NewAttachmentParser(agent.AttachmentParserConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name    string
		segment map[string]any
	}{
		{"nested filename", map[string]any{"type": "future_attachment", "data": map[string]any{"url": url, "name": "chart.png"}}},
		{"flat filename", map[string]any{"type": "future_attachment", "url": url, "name": "chart.png"}},
		{"malformed content type", map[string]any{"type": "future_attachment", "data": map[string]any{"url": url, "content_type": map[string]any{}, "mime_type": "image/png"}}},
		{"non-MIME token", map[string]any{"type": "future_attachment", "data": map[string]any{"url": url, "content_type": "photo", "filename": "chart.PNG"}}},
		{"secondary declaration", map[string]any{"type": "future_attachment", "data": map[string]any{"url": url, "mime_type": false, "type": "Image/PNG; version=1"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := (messageEvent{Message: []any{tt.segment}}).inbound()
			if len(in.Media) != 1 || in.Media[0].Kind != message.InputMediaUnknown || len(in.Parts) != 1 || in.Parts[0].Media == nil {
				t.Fatal("attachment classification or references changed")
			}
			parsed, err := parser.Parse(t.Context(), in.Media)
			if err != nil || len(parsed.Records) != 1 {
				t.Fatalf("records=%d err=%v", len(parsed.Records), err)
			}
			if in.Media[0].MIMEType != "image/png" || in.Parts[0].Media.MIMEType != "image/png" ||
				parsed.Records[0].Status != agent.AttachmentStatusImage || len(parsed.ImageURLs) != 1 || parsed.ImageURLs[0] != url {
				t.Fatalf("MIME=%q status=%s images=%d", in.Media[0].MIMEType, parsed.Records[0].Status, len(parsed.ImageURLs))
			}
		})
	}
}

func TestAttachmentMetadataPreservesValidPrecedenceAndPathPolicy(t *testing.T) {
	for _, tt := range []struct {
		name string
		data map[string]any
		want string
	}{
		{"explicit document", map[string]any{"content_type": "Application/PDF; version=1", "mime_type": "image/png", "name": "chart.png"}, "application/pdf"},
		{"generic valid declaration", map[string]any{"mime_type": "application/octet-stream", "filename": "chart.png"}, "application/octet-stream"},
		{"known document extension", map[string]any{"content_type": "not a MIME type", "file": "report.pdf"}, "application/pdf"},
		{"no usable type", map[string]any{"type": "file", "mime_type": []any{"image/png"}, "name": "file.xyz"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.data["path"] = "/private/path"
			tt.data["file_id"] = "fixture"
			got := inputMediaFromNapCatSegment("file", tt.data)
			if got.MIMEType != tt.want || got.Kind != message.InputMediaFile || got.URL != "" || got.FileID != "fixture" {
				t.Fatalf("unexpected file metadata: %+v", got)
			}
		})
	}
}
