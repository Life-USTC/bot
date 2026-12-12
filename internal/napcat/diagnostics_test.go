package napcat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Life-USTC/Bot/internal/message"
)

func TestDeferredAttachmentIsObservedOnlyAtAdmission(t *testing.T) {
	event := messageEvent{MessageType: "private", Message: []any{
		map[string]any{"type": "private-segment-123", "data": map[string]any{"file_id": "private-file", "mime_type": "image/x-private"}},
		map[string]any{"type": "forward", "data": map[string]any{"content": []any{
			map[string]any{"type": "node", "data": map[string]any{"content": []any{
				map[string]any{"type": "text", "data": map[string]any{"text": "private-text"}},
			}}},
		}}},
	}}
	var logs bytes.Buffer
	app := &processorSpy{}
	bridge := &Bridge{App: app, Logger: log.New(&logs, "", 0)}
	bridge.processInbound(t.Context(), event)
	if len(app.messages) != 1 || len(app.messages[0].DeferredMedia) == 0 {
		t.Fatal("forward did not cross the deferred media boundary")
	}
	before := logs.String()
	got := bridge.ResolveInbound(t.Context(), app.messages[0])
	if len(got.Media) != 1 || got.Media[0].FileID != "private-file" || got.Media[0].Kind != message.InputMediaUnknown || len(got.Forwarded) != 1 {
		t.Fatal("diagnostics changed media or forward handling")
	}
	if strings.Count(logs.String(), "napcat input media observation:") != 1 || logs.String() != before {
		t.Errorf("expected one admission observation, got %d", strings.Count(logs.String(), "napcat input media observation:"))
	}
	if strings.Contains(logs.String(), "private-") || !strings.Contains(before, "segment=other") || !strings.Contains(before, "mime_family=image") || !strings.Contains(before, "reference=file-id") {
		t.Errorf("unexpected diagnostics %q", logs.String())
	}
}

func TestPendingFriendRequestDiagnosticsDoNotExposePayloads(t *testing.T) {
	var actions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actions.Add(1)
		if r.URL.Path == "/get_doubt_friends_add_request" {
			_, _ = io.WriteString(w, `{"status":"ok","retcode":0,"data":[{"uin":123456789,"nick":"private-nick","reason":"private-comment","flag":"private-flag"},{"user_id":123456789}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"failed","retcode":1400,"wording":"private-error"}`)
	}))
	t.Cleanup(server.Close)
	var logs bytes.Buffer
	bridge := &Bridge{APIURL: server.URL, HTTPClient: server.Client(), Logger: log.New(&logs, "", 0)}
	bridge.approveDoubtFriendRequests(t.Context())
	if actions.Load() != 3 {
		t.Fatalf("expected list and existing fallback, got %d requests", actions.Load())
	}
	want := "napcat pending friend requests: listed=2 approved=0 failed=1 missing_flag=1\n"
	if logs.String() != want {
		t.Fatalf("unexpected request summary %q", logs.String())
	}
}

type failingAdmission struct{}

func (failingAdmission) Enqueue(context.Context, message.Inbound) error {
	return errors.New("private-storage-error")
}

func TestAdmissionAndForwardFailureDiagnosticsStayPrivate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"failed","retcode":1400,"message":"private-api-response"}`)
	}))
	t.Cleanup(server.Close)
	var logs bytes.Buffer
	bridge := &Bridge{App: failingAdmission{}, APIURL: server.URL, HTTPClient: server.Client(), Logger: log.New(&logs, "", 0)}
	event := messageEvent{MessageType: "group", MessageID: 123456789, RawMessage: "[CQ:forward,id=private-forward-id]"}
	bridge.processInbound(t.Context(), event)
	bridge.enrichMessageEvent(t.Context(), &event)
	if !strings.Contains(logs.String(), "napcat admission failed:") || !strings.Contains(logs.String(), "get_forward_msg") || strings.Contains(logs.String(), "123456789") || strings.Contains(logs.String(), "private-") {
		t.Fatalf("unexpected operational logs %q", logs.String())
	}
}

type opaqueFailure struct{ cause error }

func (opaqueFailure) Error() string   { panic("read raw diagnostic text") }
func (e opaqueFailure) Unwrap() error { return e.cause }

func TestDiagnosticFailureUsesKnownCategoriesOnly(t *testing.T) {
	for _, tt := range []struct {
		cause error
		want  string
	}{
		{message.ErrIncompleteActor, "incomplete-actor"},
		{message.ErrIncompleteConversation, "incomplete-conversation"},
		{message.ErrPlatformMismatch, "platform-mismatch"},
		{context.Canceled, "canceled"},
		{context.DeadlineExceeded, "deadline"},
		{napcatActionRejectedError{message: "private-upstream"}, "action-rejected"},
		{napcatHTTPStatusError{endpoint: "private-path", message: "private-body"}, "http-response"},
		{errors.New("private attachment"), "other"},
	} {
		if got := diagnosticFailure(opaqueFailure{tt.cause}); got != tt.want {
			t.Errorf("category=%q, want %q", got, tt.want)
		}
	}
}

func TestDiagnosticLabelsNeverEchoArbitraryValues(t *testing.T) {
	for input, want := range map[string]string{"": "missing", "image/png": "image", "private/x-private": "other", "text/plain; charset=utf-8": "text", "private-value": "invalid"} {
		if got := diagnosticMIMEFamily(input); got != want {
			t.Errorf("MIME family=%q, want %q", got, want)
		}
	}
	for input, want := range map[string]string{"": "empty", "json": "json", "private_id": "other", "12345789": "other", "private.value": "other", "forged\nmessage": "invalid"} {
		if got := diagnosticSegmentType(input); got != want {
			t.Errorf("segment type=%q, want %q", got, want)
		}
	}
}
