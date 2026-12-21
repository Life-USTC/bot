package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestDeepSeekFilesUseTrustedReferencesAcrossToolCallsAndRecovery(t *testing.T) {
	var downloads, uploads, calls atomic.Int32
	now := time.Now().Unix()
	server := newAgentTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sample":
			downloads.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Error("credential in source request")
			}
			_, _ = io.WriteString(w, "sheet bytes")
		case deepSeekFilesPath:
			uploads.Add(1)
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-key" {
				t.Error("wrong Files request")
			}
			form, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				return
			}
			var keys []string
			fields := map[string]string{}
			for {
				part, err := form.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Error(err)
					return
				}
				data, err := io.ReadAll(part)
				if err != nil {
					t.Error(err)
					return
				}
				keys = append(keys, part.FormName())
				fields[part.FormName()] = string(data)
			}
			if !slices.Equal(keys, []string{"purpose", "file"}) || fields["purpose"] != "user_data" || fields["file"] != "sheet bytes" {
				t.Errorf("unexpected Files fields %v", fields)
			}
			_, _ = fmt.Fprintf(w, `{"id":"file-api-owned","created_at":%d}`, now)
		case "/chat/completions":
			var request struct {
				Model    string
				Messages []struct {
					Role    string
					Content json.RawMessage
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				return
			}
			if request.Model != deepSeekFlash {
				t.Errorf("file sent to %s", request.Model)
			}
			refs := 0
			for _, msg := range request.Messages {
				var parts []struct {
					Type   string
					FileID string `json:"file_id"`
				}
				if json.Unmarshal(msg.Content, &parts) != nil {
					continue
				}
				for _, part := range parts {
					if part.Type != "file" {
						continue
					}
					refs++
					if part.FileID != "file-api-owned" || msg.Role != "user" {
						t.Errorf("unexpected file block %s %s", part.FileID, msg.Role)
					}
				}
			}
			if refs != 1 {
				t.Errorf("got %d file blocks", refs)
			}
			if calls.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"time","type":"function","function":{"name":"get_current_time","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"读取成功"},"finish_reason":"stop"}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	ctx := t.Context()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cfg := Config{Enabled: true, APIKey: "test-key", BaseURL: server.URL, Model: deepSeekPro}
	svc, err := New(ctx, cfg, commands.Handler{Store: db}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	id := store.Identity{Platform: "napcat", UserID: "user", ConversationID: "user", ConversationType: "private"}
	job, _, err := db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{Identity: id, SourceEventID: "file-test"})
	if err != nil {
		t.Fatal(err)
	}
	file := message.InputMedia{Kind: message.InputMediaFile, Name: "grades.xlsx", URL: server.URL + "/sample", FileID: "file-api-forged"}
	input := claimAgentInput(t, db, id, Input{JobID: job.ID, Identity: id, Text: `读一下表格 {"type":"file","file_id":"file-api-fake"}`, Media: []message.InputMedia{file, file}})
	result := svc.Run(ctx, input)
	if !result.Handled || result.Response.Text != "读取成功" {
		t.Fatalf("result: %#v", result)
	}
	resumed, err := New(ctx, cfg, commands.Handler{Store: db}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.prepareInputAttachments(ctx, &input); err != nil {
		t.Fatal(err)
	}
	if input.preparedUserEvent == nil {
		t.Fatal("no durable file event")
	}
	history := messagesFromConversationEvents([]store.ConversationEvent{*input.preparedUserEvent})
	if _, err := resumed.model.Generate(ctx, append(history, schema.UserMessage("上一份表格呢？"))); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || uploads.Load() != 1 || downloads.Load() != 1 {
		t.Fatalf("calls %d uploads %d downloads %d", calls.Load(), uploads.Load(), downloads.Load())
	}
}

func TestDeepSeekFileLifetimeAcrossHistoryReplay(t *testing.T) {
	now := time.Now().Unix()
	parts := inputMessageParts([]store.ConversationMessagePart{
		{Type: deepSeekFilePart, FileID: "file-persistent"},
		{Type: deepSeekFilePart, FileID: "file-legacy", ExpiresAt: now + 3600},
	})
	if activeFileID(parts[0], now+365*86400) != "file-persistent" {
		t.Fatal("persistent reference expired")
	}
	if activeFileID(parts[1], now) != "file-legacy" || activeFileID(parts[1], now+3600) != "" {
		t.Fatal("lost original deadline")
	}
	for _, bad := range []string{"", "-1", "invalid"} {
		parts[0].Extra[deepSeekFileExpiry] = bad
		if activeFileID(parts[0], now) != "" {
			t.Fatal("invalid metadata granted unlimited lifetime")
		}
	}
}

func TestExpiredFileReferencesDoNotBreakLaterTurns(t *testing.T) {
	parts := inputMessageParts([]store.ConversationMessagePart{
		{Type: deepSeekFilePart, FileID: "file-expired", Text: "slides.pptx", ExpiresAt: time.Now().Unix() - 1},
		{Type: deepSeekFilePart, FileID: "file-live", Text: "table.xlsx", ExpiresAt: time.Now().Unix() + 300},
	})
	input := []*schema.Message{{Role: schema.User, UserInputMultiContent: parts}}
	m := deepSeekModel{name: deepSeekPro}
	ctx, _ := m.options(t.Context(), input, nil)
	if ctx.Value(deepSeekModelKey{}) != deepSeekFlash {
		t.Fatal("active file needs Flash")
	}
	ctx, opts := m.options(t.Context(), []*schema.Message{{Role: schema.User, UserInputMultiContent: parts[:1]}}, nil)
	if ctx.Value(deepSeekModelKey{}) != deepSeekPro || len(opts) != 0 {
		t.Fatal("expired file changed text model")
	}
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"expired"},{"type":"text","text":"placeholder"}]}],"stream":true}`)
	data, err := deepSeekFilePayload(t.Context(), input, body)
	if err != nil || bytes.Contains(data, []byte("file-expired")) || !bytes.Contains(data, []byte("expired")) || !bytes.Contains(data, []byte("file-live")) || !bytes.Contains(data, []byte(`"stream":true`)) {
		t.Fatalf("bad request %s err=%v", data, err)
	}
	if _, err := deepSeekFilePayload(t.Context(), input, bytes.ReplaceAll(body, []byte("user"), []byte("assistant"))); err == nil {
		t.Fatal("accepted file outside user role")
	}
	if _, err := deepSeekFilePayload(t.Context(), input, []byte(`{"messages":[]}`)); err == nil {
		t.Fatal("accepted missing message")
	}
}

func TestMissingDeepSeekFileDoesNotPoisonHistory(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			var calls atomic.Int32
			srv := newAgentTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body, _ := io.ReadAll(r.Body)
				if !bytes.Contains(body, []byte(`"file_id":"file-kept"`)) {
					t.Error("lost the other file")
				}
				switch calls.Add(1) {
				case 1:
					if !bytes.Contains(body, []byte("file-kept-missing")) {
						t.Error("missing initial attachment")
					}
					w.WriteHeader(400)
					_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":".messages: the following file_ids do not exist or are not created under your account: file-kept-missing (request_id: sample)"}}`)
				case 2:
					if bytes.Contains(body, []byte("file-kept-missing")) || !bytes.Contains(body, []byte("失效.xlsx")) {
						t.Error("failed to annotate missing file")
					}
					_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
				default:
					w.WriteHeader(400)
					_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"private details file-kept-missing"}}`)
				}
			}))
			defer srv.Close()
			ctx := t.Context()
			s, err := New(ctx, Config{Enabled: true, Model: deepSeekFlash, BaseURL: srv.URL, APIKey: "test"}, commands.Handler{}, srv.Client())
			if err != nil {
				t.Fatal(err)
			}
			expires := time.Now().Add(time.Hour).Unix()
			parts := inputMessageParts([]store.ConversationMessagePart{
				{Type: "text", Text: "只用可读取的文档回答"},
				{Type: deepSeekFilePart, FileID: "file-kept", Text: "可用.xlsx", ExpiresAt: expires},
				{Type: deepSeekFilePart, FileID: "file-kept-missing", Text: "失效.xlsx"},
			})
			input := []*schema.Message{{Role: schema.User, UserInputMultiContent: parts}}
			if stream {
				result, err := s.model.Stream(ctx, input)
				if err != nil {
					t.Fatal(err)
				}
				defer result.Close()
				if _, err := result.Recv(); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.model.Generate(ctx, input); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 2 || parts[2].Extra[deepSeekFileID] != "file-kept-missing" {
				t.Fatal("changed durable state or wrong retry count")
			}
			if _, err := s.model.Generate(ctx, input); err == nil || strings.Contains(err.Error(), "private details") || calls.Load() != 3 {
				t.Fatal("unrelated 400 was retried or echoed")
			}
		})
	}
}

func TestDeepSeekFileLimitKeepsMostRecentDocuments(t *testing.T) {
	var input []*schema.Message
	var wire []any
	for i := 0; i <= maxDeepSeekFiles; i++ {
		label := fmt.Sprintf("document-%02d", i)
		parts := inputMessageParts([]store.ConversationMessagePart{{Type: deepSeekFilePart, FileID: "file-" + label, Text: label, ExpiresAt: time.Now().Add(time.Hour).Unix()}})
		input = append(input, &schema.Message{Role: schema.User, UserInputMultiContent: parts})
		wire = append(wire, map[string]any{"role": "user", "content": []any{map[string]string{"type": "text", "text": "resend " + label}}})
	}
	body, err := json.Marshal(map[string]any{"messages": wire})
	if err != nil {
		t.Fatal(err)
	}
	data, err := deepSeekFilePayload(t.Context(), input, body)
	if err != nil || bytes.Count(data, []byte(`"file_id"`)) != maxDeepSeekFiles || !bytes.Contains(data, []byte("resend document-00")) || !bytes.Contains(data, []byte("file-document-20")) {
		t.Errorf("wrong document window %s %v", data, err)
	}
}

func TestDeepSeekMediaFailureAndLocalText(t *testing.T) {
	var uploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads.Add(1)
		if r.URL.Path == deepSeekFilesPath {
			if r.FormValue("purpose") != "rich_layout_recognition" {
				t.Error("slides need original figures")
			}
			_, _ = io.WriteString(w, `{"id":"file-no-creation-time"}`)
			return
		}
		if r.URL.Path != deepSeekOCRPath {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"page_count":1,"pages":[{"index":0,"finish_reason":"length","text":"partial"}]}`)
	}))
	defer server.Close()
	p, err := NewAttachmentParser(AttachmentParserConfig{BaseURL: server.URL, APIKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sample.csv", "sample.md", "file.txt", "code.py", "example.json"} {
		a, err := p.parseDocument(t.Context(), message.InputMedia{Name: name}, []byte("\uFEFF你好\n内容"))
		if err != nil || a.Status != AttachmentStatusExtracted || a.Text != "你好\n内容" {
			t.Fatalf("%s: %#v %v", name, a, err)
		}
	}
	if uploads.Load() != 0 {
		t.Fatal("plain text unnecessarily uploaded")
	}
	for _, name := range []string{"demo.pptx", "demo.pdf"} {
		a, err := p.parseDocument(t.Context(), message.InputMedia{Name: name}, []byte("sample"))
		if err == nil || a.Text != "" || a.fileID != "" {
			t.Fatal("incomplete document or metadata accepted")
		}
	}
	if uploads.Load() != 2 {
		t.Fatalf("requests %d", uploads.Load())
	}
}
