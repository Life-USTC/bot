package napcat

import (
	"bytes"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/textutil"
)

func fileEvent(fileID string) *messageEvent {
	return &messageEvent{
		MessageType: "private",
		UserID:      1000,
		SelfID:      42,
		Message: []any{map[string]any{
			"type": "file",
			"data": map[string]any{"file_id": fileID, "file": "report.docx", "file_size": "58285"},
		}},
	}
}

func getFileServer(t *testing.T, data map[string]any, calls map[string]int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls[r.URL.Path]++
		if r.URL.Path != "/get_file" {
			w.WriteHeader(404)
			return
		}
		var params map[string]any
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			t.Errorf("get_file params undecodable: %v", err)
		}
		if params["file_id"] != "file-reference" {
			t.Errorf("get_file file_id=%v", params["file_id"])
		}
		payload, err := json.Marshal(map[string]any{"status": "ok", "retcode": 0, "data": data})
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestResolveEventMediaUsesGetFileAndPrefersRemoteURL(t *testing.T) {
	calls := map[string]int{}
	server := getFileServer(t, map[string]any{
		"file": "/Users/napcat/report.docx", "url": "https://cdn.example/report.docx",
		"file_name": "replacement.docx", "file_size": 42,
	}, calls)
	bridge := &Bridge{APIURL: server.URL, HTTPClient: server.Client(), AllowLocalMediaPaths: true}
	event := &messageEvent{Message: []any{map[string]any{
		"type": "file", "data": map[string]any{"file_id": "file-reference", "filename": "report.docx", "file_size": "58285"},
	}}}
	bridge.resolveEventMedia(t.Context(), event)
	if calls["/get_file"] != 1 || calls["/get_private_file_url"] != 0 || calls["/get_group_file_url"] != 0 {
		t.Fatalf("calls=%v", calls)
	}
	if len(event.resolvedMedia) != 1 || event.resolvedMedia[0].URL != "https://cdn.example/report.docx" ||
		event.resolvedMedia[0].Name != "report.docx" || event.resolvedMedia[0].Size != 58285 {
		t.Fatalf("media=%#v", event.resolvedMedia)
	}
}

func TestGetFileSizeDoesNotDiscardUsableReference(t *testing.T) {
	const link = "https://fixture.invalid/report.pdf?signature=a%2Fb"
	for _, tt := range []struct {
		name string
		size any
		want int64
	}{
		{"string", " 58285 ", 58285},
		{"integer", 58285, 58285},
		{"above float precision", int64(1<<53 + 1), 1<<53 + 1},
		{"largest integer", int64(math.MaxInt64), math.MaxInt64},
		{"overflow", json.Number("9223372036854775808"), 0},
		{"zero", 0, 0},
		{"negative", -1, 0},
		{"negative string", "-1", 0},
		{"fraction", 4.5, 0},
		{"invalid string", "private-size", 0},
		{"boolean", false, 0},
		{"object", map[string]any{"private": true}, 0},
		{"array", []any{4}, 0},
		{"null", nil, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := map[string]int{}
			server := getFileServer(t, map[string]any{"url": link, "file_name": "report.pdf", "file_size": tt.size}, calls)
			var logs bytes.Buffer
			bridge := &Bridge{APIURL: server.URL, HTTPClient: server.Client(), Logger: log.New(&logs, "", 0)}
			event := messageEvent{Message: []any{map[string]any{"type": "file", "file_id": "file-reference"}}}
			in := admitAndResolveMedia(t, bridge, event)
			if len(in.Media) != 1 || in.Media[0].URL != link || in.Media[0].Name != "report.pdf" || in.Media[0].Size != tt.want {
				t.Fatal("resolution lost the file reference, filename or expected byte count")
			}
			if calls["/get_file"] != 1 || len(calls) != 1 || logs.Len() != 0 {
				t.Error("expected a single lookup with no diagnostics")
			}
		})
	}
}

func TestResolveEventMediaAcceptsLocalPathOnlyWhenAllowed(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		calls := map[string]int{}
		server := getFileServer(t, map[string]any{
			"file": "/Users/napcat/report.docx", "url": "/Users/napcat/report.docx",
			"file_name": "report.docx", "file_size": "58285",
		}, calls)
		bridge := &Bridge{APIURL: server.URL, HTTPClient: server.Client(), AllowLocalMediaPaths: allowed}
		event := fileEvent("file-reference")
		bridge.resolveEventMedia(t.Context(), event)
		if len(event.resolvedMedia) != 1 {
			t.Fatalf("allowed=%v media=%#v", allowed, event.resolvedMedia)
		}
		got := event.resolvedMedia[0].URL
		if allowed && got != "/Users/napcat/report.docx" {
			t.Fatalf("allowed=%v url=%q", allowed, got)
		}
		if !allowed && got != "" {
			t.Fatalf("local path leaked without opt-in: %q", got)
		}
		if allowed && event.resolvedMedia[0].Name != "report.docx" {
			t.Fatalf("file name not filled from get_file: %#v", event.resolvedMedia[0])
		}
	}
}

func TestResolveEventMediaFailureKeepsURLEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"failed","retcode":1404,"message":"real fileUUID not found!"}`))
	}))
	defer server.Close()
	bridge := &Bridge{APIURL: server.URL, HTTPClient: server.Client(), AllowLocalMediaPaths: true}
	event := fileEvent("file-reference")
	bridge.resolveEventMedia(t.Context(), event)
	if len(event.resolvedMedia) != 1 || event.resolvedMedia[0].URL != "" {
		t.Fatalf("media=%#v", event.resolvedMedia)
	}
}

func TestResolveEventMediaFailureDiagnosticsHideFileReferences(t *testing.T) {
	for _, tc := range []struct {
		name, response, outcome string
	}{
		{"action failure", `{"status":"failed","retcode":1404,"message":"private-file-reference https://private.example/file?token=private-token"}`, "action-failed"},
		{"invalid data", `{"status":"ok","retcode":0,"data":{"url":{"private-field":"private-value"}}}`, "invalid-data"},
		{"unusable location", `{"status":"ok","retcode":0,"data":{"file":"/private/report.docx","url":"/private/report.docx"}}`, "no-usable-location"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/get_file" {
					t.Errorf("unexpected action: %s", r.URL.Path)
				}
				_, _ = w.Write([]byte(tc.response))
			}))
			t.Cleanup(server.Close)
			var logs bytes.Buffer
			bridge := &Bridge{APIURL: server.URL, HTTPClient: server.Client(), Logger: log.New(textutil.RedactingLogWriter(&logs), "", 0)}
			event := fileEvent("private-file-reference")
			bridge.resolveEventMedia(t.Context(), event)
			if len(event.resolvedMedia) != 1 || event.resolvedMedia[0].URL != "" || event.resolvedMedia[0].FileID != "private-file-reference" {
				t.Fatalf("failed resolution changed original reference: %#v", event.resolvedMedia)
			}
			want := "napcat input file resolve: operation=get_file outcome=" + tc.outcome + "\n"
			if logs.String() != want || strings.Contains(logs.String(), "private") {
				t.Fatalf("diagnostics=%q, want %q", logs.String(), want)
			}
		})
	}
}

func TestMediaResolutionFollowsAdmissionAndSupportsFileParameter(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var params map[string]string
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			t.Error(err)
		}
		switch {
		case params["file_id"] == "report.docx":
			requests = append(requests, "file_id")
			_, _ = w.Write([]byte(`{"status":"failed","retcode":1400,"message":"file required"}`))
		case params["file"] == "report.docx":
			requests = append(requests, "file")
			_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"url":"https://cdn.example/report.docx"}}`))
		default:
			t.Errorf("unexpected request parameters: %#v", params)
		}
	}))
	defer server.Close()
	app := &processorSpy{}
	bridge := &Bridge{App: app, APIURL: server.URL, HTTPClient: server.Client()}
	bridge.processInbound(t.Context(), *fileEvent(""))
	if len(app.messages) != 1 || len(app.messages[0].DeferredMedia) == 0 || len(requests) != 0 {
		t.Fatal("expected the unresolved media to be admitted before platform calls")
	}
	inbound := bridge.ResolveInbound(t.Context(), app.messages[0])
	if len(inbound.Media) != 1 || inbound.Media[0].URL != "https://cdn.example/report.docx" ||
		strings.Join(requests, ",") != "file_id,file" || len(inbound.DeferredMedia) != 0 {
		t.Fatalf("resolution failed: requests=%v media=%#v", requests, inbound.Media)
	}
}

func TestRecordResolutionKeepsQQTranscriptAndUsesWAVFallback(t *testing.T) {
	for _, tc := range []struct {
		name, transcript string
		local            bool
		wantURL          string
		calls            int
	}{
		{"text", "已有转写", true, "", 0},
		{"local", "", true, "/var/napcat/converted.wav", 1},
		{"local disabled", "", false, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var params map[string]string
				if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
					t.Error(err)
				}
				if r.URL.Path != "/get_record" || params["file"] != "voice.silk" || params["out_format"] != "wav" {
					t.Errorf("unexpected request %q %#v", r.URL.Path, params)
				}
				_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"file":"/var/napcat/converted.wav"}}`))
			}))
			defer server.Close()
			bridge := &Bridge{APIURL: server.URL, HTTPClient: server.Client(), AllowLocalMediaPaths: tc.local}
			event := &messageEvent{Message: []any{map[string]any{"type": "record", "data": map[string]any{"file": "voice.silk", "file_id": "legacy-id", "asr_refer_text": tc.transcript}}}}
			if wantsMediaResolution(event.inbound()) != (tc.calls > 0) {
				t.Error("unexpected resolution policy")
			}
			bridge.resolveEventMedia(t.Context(), event)
			if len(event.resolvedMedia) != 1 || event.resolvedMedia[0].Transcript != tc.transcript || event.resolvedMedia[0].URL != tc.wantURL || calls != tc.calls {
				t.Errorf("media=%#v calls=%d", event.resolvedMedia, calls)
			}
		})
	}
}

func TestInlineRecordSurvivesQueueWithoutLookup(t *testing.T) {
	const inline = "base64://AiMhU0lMS19WMw=="
	for _, key := range []string{"url", "file"} {
		data := map[string]any{"file": "fixture.silk", "file_id": "other", "file_size": "10", "path": "/private/fixture.silk", key: inline}
		event := messageEvent{Message: []any{map[string]any{"type": "record", "data": data}}}
		in := event.inbound()
		if wantsMediaResolution(in) || len(in.Media) != 1 || in.Media[0].URL != inline || in.Media[0].Size != 10 {
			t.Fatal("lost inline record or attempted a second lookup")
		}
		raw, err := json.Marshal(in)
		if err != nil || bytes.Contains(raw, []byte("/private/")) {
			t.Fatal("unexpected queue envelope")
		}
		in.Media = nil
		if err := json.Unmarshal(raw, &in); err != nil || len(in.Media) != 1 || in.Media[0].URL != inline {
			t.Fatal("queue lost recording")
		}
		for _, kind := range []string{"image", "file", "video"} {
			if inputMediaFromNapCatSegment(kind, data).URL != "" {
				t.Errorf("inline recording enabled for %s", kind)
			}
		}
	}
}
