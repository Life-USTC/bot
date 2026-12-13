package napcat

import (
	"math"
	"testing"

	"github.com/Life-USTC/Bot/internal/agent"
	"github.com/Life-USTC/Bot/internal/message"
)

func TestUnknownImageAttachmentReachesParserAcrossEnvelopeShapes(t *testing.T) {
	// An opaque reference cannot mask a broken MIME or filename fallback.
	const url = "https://fixture.invalid/download"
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

func TestUnknownSignedImageReferencesReachParserUnchanged(t *testing.T) {
	const link = "https://fixture.invalid/chart%2EPNG?signature=a%2Fb&name=other.pdf#page"
	parser, err := agent.NewAttachmentParser(agent.AttachmentParserConfig{})
	if err != nil {
		t.Fatal(err)
	}
	nested := map[string]any{"type": "future_attachment", "data": map[string]any{"file": link}}
	mixed := map[string]any{"type": "future_attachment", "data": map[string]any{"url": "opaque", "path": "/local/chart.png", "file": link}}
	for _, tt := range []struct {
		name    string
		segment map[string]any
	}{
		{"flat URL", map[string]any{"type": "future_attachment", "url": link}},
		{"nested file", nested},
		{"path", map[string]any{"type": "future_attachment", "data": map[string]any{"path": link}}},
		{"non-string URL", map[string]any{"type": "future_attachment", "url": false, "path": link}},
		{"opaque URL and local path", mixed},
		{"forwarded file", map[string]any{"type": "forward", "data": map[string]any{
			"content": []any{map[string]any{"type": "node", "data": map[string]any{"content": []any{mixed}}}},
		}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			media := (messageEvent{Message: []any{tt.segment}}).inbound().Media
			if len(media) != 1 || media[0].Kind != message.InputMediaUnknown || media[0].URL != link {
				t.Fatal("attachment reference or kind changed")
			}
			parsed, err := parser.Parse(t.Context(), media)
			if err != nil || len(parsed.Records) != 1 || parsed.Records[0].Status != agent.AttachmentStatusImage ||
				len(parsed.ImageURLs) != 1 || parsed.ImageURLs[0] != link || media[0].MIMEType != "image/png" {
				t.Errorf("MIME=%q, records=%d, images=%d", media[0].MIMEType, len(parsed.Records), len(parsed.ImageURLs))
			}
		})
	}
}

func TestMediaReferencePrecedenceAndSchemes(t *testing.T) {
	const link = "https://fixture.invalid/chart.png?signature=a%2Fb"
	for _, tt := range []struct {
		name string
		data map[string]any
		want string
	}{
		{"URL first", map[string]any{"url": link, "path": "http://fixture.invalid/second", "file": "https://fixture.invalid/third"}, link},
		{"path before file", map[string]any{"url": "/local", "path": " " + link + " ", "file": "https://fixture.invalid/third"}, link},
		{"HTTP", map[string]any{"url": "file:///local", "file": "http://fixture.invalid/file"}, "http://fixture.invalid/file"},
		{"inline image", map[string]any{"url": "unavailable", "file": "data:image/png;base64,QQ=="}, "data:image/png;base64,QQ=="},
		{"local only", map[string]any{"url": "file:///local", "path": "/local", "file": "/local/file.png"}, ""},
		{"unsupported", map[string]any{"url": "ftp://fixture.invalid", "path": "data:text/plain,hello", "file": []any{link}}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.data["file_id"] = "fixture"
			tt.data["filename"] = "notes.pdf"
			got := inputMediaFromNapCatSegment("file", tt.data)
			if got.URL != tt.want || got.FileID != "fixture" || got.Name != "notes.pdf" || got.MIMEType != "application/pdf" {
				t.Error("reference selection changed the URL, identifier or filename metadata")
			}
		})
	}
}

func TestSegmentFileSizeRequiresPositiveWholeBytes(t *testing.T) {
	for _, size := range []float64{0, -1, 4.5, 1 << 63, math.Inf(1), math.NaN()} {
		got := inputMediaFromNapCatSegment("file", map[string]any{"size": size})
		if got.Size != 0 {
			t.Errorf("size %g produced %d bytes", size, got.Size)
		}
	}
	got := inputMediaFromNapCatSegment("file", map[string]any{"size": false, "file_size": float64(42), "bytes": "31"})
	if got.Size != 42 {
		t.Errorf("expected the first usable byte count, got %d", got.Size)
	}
}

func TestURLTypeHintUsesOnlyThePathAndComesAfterMetadata(t *testing.T) {
	for _, tt := range []struct {
		name string
		data map[string]any
		want string
	}{
		{"MIME first", map[string]any{"url": "https://fixture.invalid/chart.png", "content_type": "text/plain"}, "text/plain"},
		{"filename first", map[string]any{"url": "https://fixture.invalid/chart.png", "filename": "notes.pdf"}, "application/pdf"},
		{"selected URL", map[string]any{"url": "https://fixture.invalid/notes.pdf", "file": "https://fixture.invalid/chart.png"}, "application/pdf"},
		{"filename in file field", map[string]any{"url": "https://fixture.invalid/chart.png", "file": "notes.pdf"}, "application/pdf"},
		{"misleading query", map[string]any{"file": "https://fixture.invalid/notes.pdf?name=image.png"}, "application/pdf"},
		{"misleading fragment", map[string]any{"file": "https://fixture.invalid/download#chart.jpg"}, ""},
		{"hostname", map[string]any{"file": "https://fixture.png"}, ""},
		{"malformed escape", map[string]any{"file": "https://fixture.invalid/%ZZ.png"}, ""},
		{"local path", map[string]any{"path": "/private/notes.png", "file_id": "fixture"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := inputMediaFromNapCatSegment("future_attachment", tt.data)
			if got.MIMEType != tt.want {
				t.Errorf("MIME=%q, want %q", got.MIMEType, tt.want)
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
