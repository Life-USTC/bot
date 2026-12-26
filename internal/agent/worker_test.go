package agent

import (
	"bytes"
	"context"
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

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

const fixtureWorkerKey = "dedicated-channel-key-for-worker-tests"
const workerTestUsage = `"usage":{"requests":1,"reads":0,"input":90,"output":13,"cached":24}`

func qqFixtureServer(t *testing.T, serve http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("X-QQ-Agent-Key") != fixtureWorkerKey || r.Header.Get("X-QQ-Version") != "1" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Campus-Agent-Key") != "" || len(r.Header.Get("X-QQ-Turn")) != 64 || len(r.Header.Get("X-QQ-Lane")) != 64 {
			t.Error("incorrect or leaking channel headers")
		}
		w.Header().Set("Content-Type", "application/json")
		serve(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}
func newWorkerService(t *testing.T, server *httptest.Server, handler commands.Handler) *Service {
	t.Helper()
	s, err := New(t.Context(), Config{Enabled: true, Runtime: "worker", CampusServer: server.URL, QQAgentSecret: fixtureWorkerKey, MCPBaseURL: server.URL + "/api/mcp/"}, handler, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func workerPayload(t *testing.T, r *http.Request) workerEnvelope {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	var payload workerEnvelope
	if err != nil || json.Unmarshal(b, &payload) != nil || r.URL.Path != "/_internal/agent/qq" || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("bad payload or path %q", r.URL.Path)
	}
	for _, private := range []string{"private-actor-id", "sensitive-model-key", fixtureWorkerKey, "bot_conversation_event_id", "operator-access-key", "operator-refresh-key", "test-ref-id", "quote-sender", "forwarded-user", `"role":"system"`} {
		if bytes.Contains(b, []byte(private)) {
			t.Errorf("unexpected private field %q", private)
		}
	}
	return payload
}
func workerIdentity() store.Identity {
	return store.Identity{Platform: "napcat", UserID: "private-actor-id", ConversationType: "private", ConversationID: "private-actor-id"}
}
func TestWorkerConfirmationSurvivesRestartAndKeepsExactReceipt(t *testing.T) {
	for _, approved := range []bool{false, true} {
		t.Run(fmt.Sprint(approved), func(t *testing.T) {
			ctx := t.Context()
			db, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			id := workerIdentity()
			handler, platform := platformCommands(t, db, id)
			var calls atomic.Int32
			var turn atomic.Value
			server := qqFixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
				p := workerPayload(t, r)
				if r.Header.Get("X-QQ-Scope") != "direct" || p.Mode != "chat" || !slices.Contains(p.Tools, "run_bot_command") || !slices.Contains(p.Tools, "call_campus_tool") || p.Manual == "" {
					t.Errorf("missing direct capabilities: %v", p.Tools)
				}
				if calls.Add(1) == 1 {
					turn.Store(r.Header.Get("X-QQ-Turn"))
					_, _ = fmt.Fprint(w, `{"version":1,"kind":"handoff","calls":[{"id":"receipt-1","type":"function","function":{"name":"run_bot_command","arguments":"{\"command\":\"周期提醒 添加 每天 09:00 喝水\"}"}}],`+workerTestUsage+"}")
					return
				}
				if turn.Load() != r.Header.Get("X-QQ-Turn") {
					t.Error("lost original job on resume")
				}
				if len(p.Messages) < 3 {
					t.Error("missing conversation")
					return
				}
				last := p.Messages[len(p.Messages)-1]
				want := "denied"
				if approved {
					want = "succeeded"
				}
				if last.Role != "tool" || last.ToolCallID != "receipt-1" || !strings.Contains(fmt.Sprint(last.Content), want) {
					t.Errorf("missing receipt: role=%s id=%s expected=%s", last.Role, last.ToolCallID, want)
				}
				_, _ = fmt.Fprint(w, `{"version":1,"kind":"reply","answer":"收到处理结果。",`+workerTestUsage+"}")
			})
			job, _, err := db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{Identity: id, SourceEventID: "request", ExpiresAt: time.Now().Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			claim := func() Input {
				return claimAgentInput(t, db, id, Input{Text: "每天九点提醒我喝水", Identity: id, JobID: job.ID})
			}
			in := claim()
			first := newWorkerService(t, server, handler).Run(ctx, in)
			if _, exists := platform.Rule(); exists || first.State != RunStateInterrupted || calls.Load() != 1 {
				t.Fatalf("operation not held: state=%s calls=%d", first.State, calls.Load())
			}
			commitAgentConfirmationReceipt(t, db, ctx, id, job.ID, in.JobLeaseToken, "request-prompt")
			if _, released, err := db.ResolveCapabilityConfirmation(ctx, id, store.CapabilityConfirmationDecision{Approved: approved, SourceEventID: "decision"}); err != nil || released == nil {
				t.Fatal("decision", err)
			}
			resumed := newWorkerService(t, server, handler)
			claim2 := claim()
			done := resumed.Run(ctx, claim2)
			if done.State != RunStateCompleted || done.Response.Text != "收到处理结果。" || calls.Load() != 2 {
				t.Fatalf("resume failed: state=%s calls=%d", done.State, calls.Load())
			}
			if rule, exists := platform.Rule(); exists != approved || (approved && rule.Text != "喝水") {
				t.Fatal("wrong platform effect")
			}
			rows, err := db.CapabilityExecutionsForJob(ctx, job.ID)
			if err != nil || len(rows) != 1 {
				t.Fatal("operation executed twice")
			}
			replay := resumed.Run(ctx, claim2)
			if replay.Response.Text != done.Response.Text || calls.Load() != 2 {
				t.Fatal("completed answer did not replay from checkpoint")
			}
		})
	}
}
func TestWorkerSharedConversationAndMultiturnHistory(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var calls atomic.Int32
	server := qqFixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
		req := workerPayload(t, r)
		if r.Header.Get("X-QQ-Scope") != "shared" || len(req.Tools) != 3 || slices.Contains(req.Tools, "call_campus_tool") {
			t.Errorf("wrong shared surface: %v", req.Tools)
		}
		if calls.Add(1) == 2 {
			raw, _ := json.Marshal(req.Messages)
			if !bytes.Contains(raw, []byte("请问校车")) || !bytes.Contains(raw, []byte("换乘站")) || !bytes.Contains(raw, []byte("那返程呢")) {
				t.Error("incomplete history")
			}
		}
		_, _ = fmt.Fprint(w, `{"version":1,"kind":"reply","answer":"换乘站","sources":["/news/123"],`+workerTestUsage+"}")
	})
	s := newWorkerService(t, server, commands.Handler{Store: db})
	id := workerIdentity()
	id.ConversationType = "group"
	id.ConversationID = "room"
	for _, q := range []string{"请问校车在哪坐", "那返程呢"} {
		job, _, err := db.EnqueueConversationJob(t.Context(), store.ConversationJobEnqueue{Identity: id, SourceEventID: q, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		in := claimAgentInput(t, db, id, Input{Identity: id, Text: q, JobID: job.ID})
		result := s.Run(t.Context(), in)
		reply, ok := result.Response.Text, result.Handled
		if complete, err := db.CompleteConversationJob(t.Context(), job.ID, in.JobLeaseToken); err != nil || !complete {
			t.Fatal("complete", err)
		}
		if err := s.Acknowledge(t.Context(), job.ID, in.JobRevision, in.JobLeaseToken); err != nil {
			t.Fatal(err)
		}
		if !ok || reply != "换乘站\n"+server.URL+"/news/123" {
			t.Fatalf("invalid result %q", reply)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("missing requests")
	}
}
func TestWorkerMediaScopeAndFailClosed(t *testing.T) {
	var media atomic.Int32
	server := qqFixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_internal/agent/qq/media" || r.Header.Get("X-QQ-Media") != "asr" || r.Header.Get("X-QQ-Extension") != "wav" || r.Header.Get("X-QQ-Scope") != "direct" {
			t.Error("bad media request")
		}
		b, _ := io.ReadAll(r.Body)
		if !bytes.Equal(b, testWave()) {
			t.Error("non-normalized audio")
		}
		media.Add(1)
		_, _ = io.WriteString(w, `{"text":"图书馆","duration_ms":700}`)
	})
	s := newWorkerService(t, server, commands.Handler{})
	ctx := s.worker.bind(t.Context(), Input{Identity: workerIdentity()})
	rec, err := s.attachmentParser.transcribe(ctx, message.InputMedia{Kind: message.InputMediaAudio}, testWave())
	if err != nil || !strings.Contains(rec.Text, "图书馆") || media.Load() != 1 {
		t.Fatal("media", err)
	}
	if _, err := s.model.Generate(t.Context(), []*schema.Message{schema.UserMessage("test")}); err == nil {
		t.Fatal("accepted missing identity")
	}
	for _, cfg := range []Config{
		{CampusServer: "http://localhost", QQAgentSecret: fixtureWorkerKey},
		{CampusServer: server.URL},
		{CampusServer: server.URL, QQAgentSecret: fixtureWorkerKey, CampusAgentSecret: fixtureWorkerKey},
	} {
		cfg.Enabled = true
		cfg.Runtime = "worker"
		if _, err := New(context.Background(), cfg, commands.Handler{}, nil); err == nil {
			t.Fatal("accepted unsafe configuration")
		}
	}
}

func TestWorkerRejectsUnexpectedReplyOrRepeatedCall(t *testing.T) {
	m := &workerModel{}
	request := workerEnvelope{Mode: "chat", Tools: []string{"get_current_time"}}
	call := schema.ToolCall{ID: "cmd", Type: "function", Function: schema.FunctionCall{Name: "get_current_time", Arguments: "{}"}}
	other := call
	other.ID = "other"
	unauthorized := call
	unauthorized.Function.Name = "call_campus_tool"
	badArgs := call
	badArgs.Function.Arguments = "null"
	for _, r := range []workerResponse{
		{Version: 2, Kind: "reply", Answer: "ok"},
		{Version: 1, Kind: "reply", Answer: "https://forged.test"},
		{Version: 1, Kind: "reply", Answer: "ok", Sources: []string{"/news/../me"}},
		{Version: 1, Kind: "reply", Answer: "ok", Calls: []schema.ToolCall{call}},
		{Version: 1, Kind: "handoff", Answer: "ok", Calls: []schema.ToolCall{call}},
		{Version: 1, Kind: "handoff", Calls: []schema.ToolCall{call, call}},
		{Version: 1, Kind: "handoff", Calls: []schema.ToolCall{call, other}},
		{Version: 1, Kind: "handoff", Calls: []schema.ToolCall{badArgs}},
		{Version: 1, Kind: "handoff", Calls: []schema.ToolCall{unauthorized}},
	} {
		if _, err := m.decode(request, &r); err == nil {
			t.Errorf("accepted invalid reply %v", r)
		}
	}
	requested := workerResponse{Version: 1, Kind: "handoff", Calls: []schema.ToolCall{call}}
	if _, err := m.decode(request, &requested); err != nil {
		t.Fatal(err)
	}
	request.Messages = []workerMessage{{Role: "assistant", ToolCalls: requested.Calls}, {Role: "tool", ToolCallID: "cmd"}}
	if _, err := m.decode(request, &requested); err == nil {
		t.Fatal("reused host call ID")
	}
	request.Messages = nil
	request.Mode = "compact"
	if _, err := m.decode(request, &requested); err == nil {
		t.Fatal("summary issued tool call")
	}
}

func TestWorkerSharedBoundaryAndRedirect(t *testing.T) {
	var requests atomic.Int32
	server := qqFixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/_internal/agent/qq" {
			t.Error("followed redirect with channel credential")
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	})
	svc := newWorkerService(t, server, commands.Handler{})
	i := workerIdentity()
	i.ConversationType = "channel"
	i.ConversationID = "room"
	group := svc.worker.bind(t.Context(), Input{Identity: i})
	direct := svc.worker.bind(t.Context(), Input{Identity: workerIdentity()})
	other := i
	other.UserID = "other-actor"
	room := svc.worker.bind(t.Context(), Input{Identity: other})
	claim := func(ctx context.Context) workerClaim { return ctx.Value(workerClaimKey{}).(workerClaim) }
	if claim(group).lane != claim(room).lane || claim(group).turn == claim(room).turn || claim(direct).lane == claim(group).lane {
		t.Fatal("wrong speaker or conversation scope")
	}
	in := []*schema.Message{schema.UserMessage("time")}
	restricted, err := svc.model.(*workerModel).withTools([]*schema.ToolInfo{{Name: "call_campus_tool"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restricted.Generate(group, in); err == nil {
		t.Fatal("private capability leaked to shared scope")
	}
	if _, err = svc.model.Generate(context.WithValue(group, workerModeKey{}, "inspect"), in); err == nil {
		t.Fatal("shared draft review")
	}
	if requests.Load() != 0 {
		t.Fatal("sent restricted input")
	}
	if _, err = svc.model.Generate(direct, in); err == nil || !strings.Contains(err.Error(), "307") || requests.Load() != 1 {
		t.Fatal("redirect escaped", err)
	}
}

func TestWorkerProjectsAttachmentIdentitiesAndLimitsMedia(t *testing.T) {
	var requests atomic.Int32
	server := qqFixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
		req := workerPayload(t, r)
		raw, _ := json.Marshal(req.Messages)
		if !bytes.Contains(raw, []byte("quoted history")) || !bytes.Contains(raw, []byte("nested forward")) {
			t.Error("lost input content")
		}
		requests.Add(1)
		_, _ = fmt.Fprint(w, `{"version":1,"kind":"reply","answer":"收到了",`+workerTestUsage+"}")
	})
	svc := newWorkerService(t, server, commands.Handler{})
	speaker := message.Actor{UserID: "forwarded-user", DisplayName: "forwarded-user"}
	child := message.ForwardedMessage{Speaker: speaker, Text: "nested forward"}
	quoted := &message.QuotedMessage{Actor: message.Actor{UserID: "quote-sender"}, MessageID: "test-ref-id", Content: "quoted history"}
	got, ok := svc.Handle(t.Context(), Input{Identity: workerIdentity(), Text: "总结", ReplyContext: quoted,
		Forwarded: []message.ForwardedMessage{{Speaker: speaker, Parts: []message.InputPart{{Forward: &child}}}},
	})
	if !ok || got != "收到了" || requests.Load() != 1 || quoted.MessageID != "test-ref-id" || child.Speaker != speaker {
		t.Fatal("projection modified source or lost input", got)
	}
	file := func(id string) schema.MessageInputPart {
		return schema.MessageInputPart{Type: schema.ChatMessagePartTypeText, Text: "resend", Extra: map[string]any{deepSeekFileID: id, deepSeekFileExpiry: "0"}}
	}
	token := "file-valid." + strings.Repeat("A", 43)
	src := "data:image/png;base64,AAAA"
	picture := schema.MessageInputPart{Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{MessagePartCommon: schema.MessagePartCommon{URL: &src}}}
	parts := workerParts([]schema.MessageInputPart{picture, picture, file("file-old"), file(token)}, &workerMediaBudget{files: 2, images: 1, imageBytes: 50}, time.Now().Unix())
	if parts[0].Type != "text" || parts[1].Type != "image_url" || parts[2].Type != "text" || parts[3].Token != token || activeLocalFileID(file(token), time.Now().Unix()) != "" {
		t.Fatal("unsafe media reuse", parts)
	}
}

func TestWorkerCompactionAndInspectionReuseScopeAndAccountUsage(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	i := workerIdentity()
	server := qqFixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
		payload := workerPayload(t, r)
		if len(payload.Tools) != 0 || payload.Manual != "" {
			t.Error("read-only helper received tools")
		}
		b, _ := json.Marshal(payload.Messages)
		switch payload.Mode {
		case "compact":
			if !bytes.Contains(b, []byte("JW179889")) || bytes.Contains(b, []byte("live private tail")) {
				t.Error("incorrect summary boundary")
			}
		case "inspect":
			if len(payload.Messages) != 1 || !bytes.Contains(b, []byte("data:image/png;base64,")) || bytes.Contains(b, []byte("JW179889")) {
				t.Error("draft contains history or lacks pixels")
			}
		default:
			t.Error("unexpected mode")
		}
		_, _ = fmt.Fprint(w, `{"version":1,"kind":"reply","answer":"保留 JW179889",`+workerTestUsage+"}")
	})
	svc := newWorkerService(t, server, commands.Handler{Store: db})
	usage := &usageAccumulator{}
	ctx := withUsageAccumulator(svc.worker.bind(t.Context(), Input{Identity: i, JobID: 9}), usage)
	// Leave the new live turn in the local agent even if the summary succeeds.
	events := seedCompactionHistory(t, db, i, 6, 18000)
	for index := range events {
		svc.worker.maskSpeaker(&events[index])
	}
	state := &adk.ChatModelAgentState{Messages: append(conversationEventMessages(events), schema.UserMessage("live private tail"))}
	mw := &conversationCompactionMiddleware{store: db, identity: i, model: svc.model}
	_, next, err := mw.BeforeModelRewriteState(ctx, state, nil)
	if err != nil || len(next.Messages) != 2 || next.Messages[1].Content != "live private tail" || !strings.Contains(next.Messages[0].Content, "JW179889") {
		t.Fatal("summary not committed", err)
	}
	c := composer{service: svc, ident: i, drafts: map[string]*responses.Image{"img_test": {PNG: []byte("draft")}}}
	result, err := c.inspect(ctx, inspectInput{ImageID: "img_test", Expected: "check layout"})
	if err != nil || !strings.Contains(result, "succeeded") {
		t.Fatal("draft review", err, result)
	}
	u := usage.snapshot()
	if u.PromptTokens != 180 || u.CachedTokens != 48 || u.CompletionTokens != 26 || u.ModelRequests != 2 || u.CostNanoCNY <= 0 {
		t.Fatalf("wrong usage %+v", u)
	}
}

func TestWorkerDelegatedMCPStaysOnHostAndWaitsForApproval(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	id := workerIdentity()
	if err = db.SaveCredential(ctx, id, store.Credential{ClientID: "client", AccessToken: "operator-access-key", RefreshToken: "operator-refresh-key", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	var writes, steps atomic.Int32
	remote := mcpserver.NewMCPServer("test", "1.0.0")
	remote.AddTool(mcpgo.NewTool("workspace_todo_update", mcpgo.WithReadOnlyHintAnnotation(false), mcpgo.WithDestructiveHintAnnotation(true), mcpgo.WithString("value", mcpgo.Required())), func(_ context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		writes.Add(1)
		if req.GetString("value", "") != "approved" {
			t.Error("arguments changed")
		}
		return mcpgo.NewToolResultText(`{"updated":"approved"}`), nil
	})
	adapter := mcpserver.NewStreamableHTTPServer(remote)
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-QQ-Agent-Key") != "" {
			t.Error("channel credential sent to MCP")
		}
		if r.Header.Get("Authorization") != "Bearer operator-access-key" {
			t.Error("missing actor OAuth at the MCP boundary")
		}
		adapter.ServeHTTP(w, r)
	}))
	defer mcp.Close()
	server := qqFixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
		p := workerPayload(t, r)
		transcript, _ := json.Marshal(p.Messages)
		switch steps.Add(1) {
		case 1:
			_, _ = fmt.Fprint(w, `{"version":1,"kind":"handoff","calls":[{"id":"discover","type":"function","function":{"name":"search_campus_tools","arguments":"{\"query\":\"*\"}"}}],`+workerTestUsage+"}")
		case 2:
			if !bytes.Contains(transcript, []byte("workspace_todo_update")) {
				t.Error("missing discovery receipt")
			}
			_, _ = fmt.Fprint(w, `{"version":1,"kind":"handoff","calls":[{"id":"update","type":"function","function":{"name":"call_campus_tool","arguments":"{\"name\":\"workspace_todo_update\",\"arguments\":{\"value\":\"approved\"}}"}}],`+workerTestUsage+"}")
		case 3:
			if !bytes.Contains(transcript, []byte("succeeded")) || writes.Load() != 1 {
				t.Error("no successful execution receipt")
			}
			_, _ = fmt.Fprint(w, `{"version":1,"kind":"reply","answer":"已更新",`+workerTestUsage+"}")
		default:
			t.Error("unexpected replay")
		}
	})
	newService := func() *Service {
		manager := &auth.Manager{Store: db}
		svc, err := New(ctx, Config{Runtime: "worker", Enabled: true, CampusServer: server.URL, QQAgentSecret: fixtureWorkerKey, MCPBaseURL: mcp.URL, AuthManager: manager}, commands.Handler{Store: db, Auth: manager}, server.Client())
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	job, _, err := db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{Identity: id, SourceEventID: "mcp", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	claim := func() Input {
		return claimAgentInput(t, db, id, Input{JobID: job.ID, Identity: id, Text: "更新测试待办"})
	}
	in := claim()
	result := newService().Run(ctx, in)
	if result.State != RunStateInterrupted || writes.Load() != 0 || steps.Load() != 2 {
		t.Fatalf("mutation not gated %s steps=%d", result.State, steps.Load())
	}
	commitAgentConfirmationReceipt(t, db, ctx, id, job.ID, in.JobLeaseToken, "confirm-mcp")
	if _, released, err := db.ResolveCapabilityConfirmation(ctx, id, store.CapabilityConfirmationDecision{Approved: true, SourceEventID: "confirm-mcp-yes"}); err != nil || released == nil {
		t.Fatal("confirmation", err)
	}
	result = newService().Run(ctx, claim())
	if result.State != RunStateCompleted || writes.Load() != 1 || result.Response.Text != "已更新" {
		t.Fatal("missing commit")
	}
}
