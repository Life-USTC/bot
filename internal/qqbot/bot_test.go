package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tencent-connect/botgo/interaction/signature"

	"github.com/Life-USTC/Bot/internal/agent"
	"github.com/Life-USTC/Bot/internal/botapp"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/retry"
	"github.com/Life-USTC/Bot/internal/store"
)

const asyncIntegrationTestTimeout = 5 * time.Second

type processorSpy struct{ messages []message.Inbound }

func (s *processorSpy) Enqueue(_ context.Context, inbound message.Inbound) error {
	s.messages = append(s.messages, inbound)
	return nil
}

type integrationPNGRenderer struct{ data []byte }

func (r integrationPNGRenderer) RenderPNGContext(_ context.Context, _ *responses.Image) ([]byte, int, int, error) {
	return append([]byte(nil), r.data...), 2, 1, nil
}

func TestQQBotDelegatesInboundWithSeparateGroupActor(t *testing.T) {
	processor := &processorSpy{}
	bot := &Bot{App: processor}
	if err := bot.processInbound(context.Background(), &incomingMessage{
		ID: "message-1", Type: "GROUP_AT_MESSAGE_CREATE", Text: "hello",
		Identity: store.Identity{Platform: "qqbot", UserID: "member-7", ConversationType: "group", ConversationID: "group-99"},
	}); err != nil {
		t.Fatal(err)
	}
	if len(processor.messages) != 1 {
		t.Fatalf("processed messages = %d", len(processor.messages))
	}
	got := processor.messages[0]
	if got.Actor.UserID != "member-7" || got.Conversation.ID != "group-99" || !got.BotMentioned {
		t.Fatalf("inbound = %#v", got)
	}
}

func configureTestApp(t *testing.T, bot *Bot, handler commands.Handler, agentService *agent.Service, recorder botapp.Recorder) {
	t.Helper()
	db := handler.Store
	if db == nil {
		db, _ = recorder.(*store.Store)
	}
	if db == nil {
		var err error
		db, err = store.Open(t.TempDir() + "/bot.db")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
	}
	deliverer, err := delivery.New(db, NewDeliveryAdapter(bot))
	if err != nil {
		t.Fatal(err)
	}
	if err := deliverer.SetRenderer(integrationPNGRenderer{data: testPNG(t)}); err != nil {
		t.Fatal(err)
	}
	var agentHandler botapp.AgentHandler
	if agentService != nil {
		agentHandler = agentService
	}
	app, err := botapp.NewCoordinator(botapp.CoordinatorConfig{
		Jobs: db, Commands: handler, Agent: agentHandler, Outputs: deliverer,
		Recorder: recorder, Logger: bot.Logger, PollInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	bot.App = app
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go app.Run(ctx)
	go (&delivery.Worker{Service: deliverer, Interval: time.Millisecond}).Run(ctx)
}

func handleIntegrationQQMediaUpload(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/v2/users/user-openid/upload_prepare":
		var request richMediaPrepareRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid upload", http.StatusBadRequest)
			return true
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"upload_id":  "integration-upload",
			"block_size": request.FileSize,
			"parts": []map[string]any{{
				"index":         0,
				"presigned_url": "http://" + r.Host + "/integration-upload-part",
			}},
		})
		return true
	case "/integration-upload-part":
		w.WriteHeader(http.StatusOK)
		return true
	case "/v2/users/user-openid/upload_part_finish":
		w.WriteHeader(http.StatusOK)
		return true
	case "/v2/users/user-openid/files":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"file_info": map[string]any{"id": "integration-file"},
			"ttl":       300,
		})
		return true
	default:
		return false
	}
}

func assertPrivateGuide(t *testing.T, got sendMessageRequest) {
	t.Helper()
	if got.MsgType != 0 || got.Media != nil || got.Content != commands.HelpOverview(false) {
		t.Fatalf("expected a native private guide, got %#v", got)
	}
}

func TestSendToReturnsPlatformAcceptance(t *testing.T) {
	acceptedAt := "2026-07-18T01:02:03.456+08:00"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":        "message-123",
			"timestamp": acceptedAt,
		})
	}))
	defer server.Close()

	bot := &Bot{BotToken: "token", APIBaseURL: server.URL, HTTPClient: server.Client()}
	receipt, err := bot.sendTo(context.Background(), store.Identity{
		Platform:         "qqbot",
		ConversationType: "private",
		ConversationID:   "user-openid",
	}, "hello", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	wantTime, err := time.Parse(time.RFC3339Nano, acceptedAt)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.PlatformMessageID != "message-123" || !receipt.AcceptedAt.Equal(wantTime) {
		t.Fatalf("receipt = %#v", receipt)
	}
}

func TestSendToTreatsIncompleteSuccessAsUncertain(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	bot := &Bot{BotToken: "token", APIBaseURL: server.URL, HTTPClient: server.Client()}
	_, err := bot.sendTo(context.Background(), store.Identity{
		Platform:         "qqbot",
		ConversationType: "private",
		ConversationID:   "user-openid",
	}, "hello", "", "", 0)
	if err == nil || !isUncertainSendError(err) {
		t.Fatalf("error = %v", err)
	}
}

func TestSendToTreatsPlatformRejectionAsFailed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rejected", http.StatusBadRequest)
	}))
	defer server.Close()

	bot := &Bot{BotToken: "token", APIBaseURL: server.URL, HTTPClient: server.Client()}
	_, err := bot.sendTo(context.Background(), store.Identity{
		Platform:         "qqbot",
		ConversationType: "private",
		ConversationID:   "user-openid",
	}, "hello", "", "", 0)
	if err == nil || isUncertainSendError(err) {
		t.Fatalf("error = %v", err)
	}
}

func TestOpenAPILogsMetadataWithoutPayloads(t *testing.T) {
	var logs bytes.Buffer
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["content"] != "private-request" {
			t.Fatalf("body = %#v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "private-response"})
	}))
	defer server.Close()

	var out map[string]string
	bot := &Bot{
		APIBaseURL: server.URL,
		HTTPClient: server.Client(),
		Logger:     log.New(&logs, "", 0),
	}
	if err := bot.openAPI(
		context.Background(),
		http.MethodPost,
		"/messages",
		"token",
		map[string]string{"content": "private-request"},
		&out,
	); err != nil {
		t.Fatal(err)
	}
	if out["id"] != "private-response" {
		t.Fatalf("response = %#v", out)
	}
	if strings.Contains(logs.String(), "private-request") || strings.Contains(logs.String(), "private-response") {
		t.Fatalf("logs contain request or response payload: %q", logs.String())
	}
	if !strings.Contains(logs.String(), "QQ bot openapi request: method=POST path=/messages") ||
		!strings.Contains(logs.String(), "QQ bot openapi response: method=POST path=/messages status=200") {
		t.Fatalf("logs missing request metadata: %q", logs.String())
	}
}

func TestDispatchLogsMetadataWithoutMessageText(t *testing.T) {
	var logs bytes.Buffer
	bot := &Bot{
		App:    &processorSpy{},
		Logger: log.New(&logs, "", 0),
	}
	if err := bot.handleDispatch(context.Background(), gatewayPayload{
		Op: opDispatch,
		T:  "C2C_MESSAGE_CREATE",
		D: json.RawMessage(`{
			"id":"message-id",
			"content":"private-query",
			"author":{"user_openid":"user-openid"}
		}`),
	}); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(logs.String(), "private-query") {
		t.Fatalf("logs contain private message text: %q", logs.String())
	}
	if !strings.Contains(logs.String(), `QQ bot message: event=C2C_MESSAGE_CREATE conversation_type=private user_id="user-openid" conversation_id="user-openid"`) {
		t.Fatalf("logs missing message metadata: %q", logs.String())
	}
}

func TestQQMediaCacheCoalescesConcurrentUploads(t *testing.T) {
	pngData := testPNG(t)
	var uploads atomic.Int32
	uploadStarted := make(chan struct{})
	releaseUpload := make(chan struct{})
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/users/user-openid/upload_prepare":
			if uploads.Add(1) == 1 {
				close(uploadStarted)
			}
			<-releaseUpload
			_ = json.NewEncoder(w).Encode(map[string]any{
				"upload_id":  "cache-upload",
				"block_size": len(pngData),
				"parts":      []map[string]any{{"index": 0, "presigned_url": server.URL + "/cache-part", "block_size": len(pngData)}},
			})
		case "/cache-part":
			_, _ = io.ReadAll(r.Body)
		case "/v2/users/user-openid/upload_part_finish":
		case "/v2/users/user-openid/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"file_info": "file-token", "ttl": 300})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	bot := &Bot{BotToken: "token", APIBaseURL: server.URL, HTTPClient: server.Client()}
	ident := store.Identity{
		Platform:         "qqbot",
		UserID:           "user-openid",
		ConversationType: "private",
		ConversationID:   "user-openid",
	}
	key, err := qqMediaCacheKey(ident, pngData)
	if err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := bot.cachedOrUploadRichMedia(context.Background(), ident, key, pngData)
		errs <- err
	}()
	<-uploadStarted
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := bot.cachedOrUploadRichMedia(context.Background(), ident, key, pngData)
		errs <- err
	}()
	time.Sleep(10 * time.Millisecond)
	close(releaseUpload)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if uploads.Load() != 1 {
		t.Fatalf("uploads = %d, want 1", uploads.Load())
	}
}

func TestQQBotOutgoingMessageAddsLeadingBlankLineForGroups(t *testing.T) {
	got := qqBotOutgoingMessage(store.Identity{ConversationType: " group "}, "\nhello")
	if got != "\n\nhello" {
		t.Fatalf("group message = %q", got)
	}

	got = qqBotOutgoingMessage(store.Identity{ConversationType: "private"}, "hello")
	if got != "hello" {
		t.Fatalf("private message = %q", got)
	}
}

func TestHandleDispatchSendsPassiveC2CReplyAndRecordsInteractions(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	var gotBody sendMessageRequest
	gotBodyCh := make(chan sendMessageRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleIntegrationQQMediaUpload(w, r) {
			return
		}
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-token",
				"expires_in":   7200,
			})
		case "/v2/users/user-openid/messages":
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Fatal(err)
			}
			gotBodyCh <- gotBody
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent"})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	var logs bytes.Buffer
	bot := &Bot{
		AppID:      "appid",
		AppSecret:  "secret",
		APIBaseURL: server.URL,
		TokenURL:   server.URL + "/app/getAppAccessToken",
		HTTPClient: server.Client(),
		Logger:     log.New(&logs, "", 0),
	}
	configureTestApp(t, bot, commands.Handler{Store: db}, nil, db)
	data := json.RawMessage(`{
		"id":"message-id",
		"content":"/help 校车",
		"author":{"user_openid":"user-openid"},
		"timestamp":"2026-06-21T12:00:00+08:00"
	}`)
	if err := bot.handleDispatch(context.Background(), gatewayPayload{
		ID: "event-id",
		Op: opDispatch,
		T:  "C2C_MESSAGE_CREATE",
		D:  data,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case gotBody = <-gotBodyCh:
	case <-time.After(asyncIntegrationTestTimeout):
		t.Fatalf("timed out waiting for durable C2C reply\nlog:\n%s", logs.String())
	}

	if gotBody.MsgID != "message-id" || gotBody.MsgSeq != 1 {
		t.Fatalf("passive reply fields = msg_id %q msg_seq %d", gotBody.MsgID, gotBody.MsgSeq)
	}
	if gotBody.MsgType != 7 || gotBody.Media == nil || strings.TrimSpace(gotBody.Content) != "" {
		t.Fatalf("expected image-only topic help, got %#v", gotBody)
	}
	waitInteractionCount(t, db, 2)
}

func TestServeWebhookValidationUsesSignedCallback(t *testing.T) {
	bot := &Bot{AppSecret: "123456abcdef"}
	body := `{"op":13,"d":{"plain_token":"plain-token","event_ts":"1728981195"}}`
	req := signedWebhookRequest(t, bot.AppSecret, body)
	rec := httptest.NewRecorder()

	bot.ServeWebhookHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"plain_token":"plain-token"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"signature"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

type enqueueFunc func(context.Context, message.Inbound) error

func (f enqueueFunc) Enqueue(ctx context.Context, inbound message.Inbound) error {
	return f(ctx, inbound)
}

func TestWebhookDispatchAcknowledgesAdmissionOutcome(t *testing.T) {
	body := `{"op":0,"t":"C2C_MESSAGE_CREATE","id":"event","d":{"id":"message","content":"帮助","author":{"user_openid":"user"}}}`
	for _, tc := range []struct {
		name           string
		admissionError error
		ack            int
	}{
		{name: "accepted", ack: 0},
		{name: "unavailable", admissionError: fmt.Errorf("SQLite busy"), ack: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
			bot := &Bot{AppSecret: "123456abcdef", App: enqueueFunc(func(_ context.Context, inbound message.Inbound) error {
				close(entered)
				<-release
				return tc.admissionError
			})}
			request := signedWebhookRequest(t, bot.AppSecret, body)
			rec := httptest.NewRecorder()
			go func() {
				defer close(finished)
				bot.ServeWebhookHTTP(rec, request)
			}()
			select {
			case <-entered:
			case <-time.After(time.Second):
				close(release)
				t.Fatal("callback did not reach admission")
			}
			select {
			case <-finished:
				close(release)
				t.Fatal("callback returned before admission finished")
			default:
			}
			close(release)
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("callback did not return after admission")
			}
			var result struct {
				Data int `json:"d"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK || result.Data != tc.ack {
				t.Fatalf("callback status=%d body=%s error=%v", rec.Code, rec.Body.String(), err)
			}
		})
	}
}

func TestServeWebhookRoutesSignedC2CMessageAndAcksDispatch(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	gotBodyCh := make(chan sendMessageRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleIntegrationQQMediaUpload(w, r) {
			return
		}
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-token",
				"expires_in":   7200,
			})
		case "/v2/users/user-openid/messages":
			var gotBody sendMessageRequest
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Fatal(err)
			}
			gotBodyCh <- gotBody
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent"})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	var logs bytes.Buffer
	bot := &Bot{
		AppID:      "appid",
		AppSecret:  "123456abcdef",
		APIBaseURL: server.URL,
		TokenURL:   server.URL + "/app/getAppAccessToken",
		HTTPClient: server.Client(),
		Logger:     log.New(&logs, "", 0),
	}
	configureTestApp(t, bot, commands.Handler{Store: db}, nil, db)
	body := `{
		"op":0,
		"id":"event-id",
		"t":"C2C_MESSAGE_CREATE",
		"d":{
			"id":"message-id",
			"content":"/help",
			"author":{"id":"author-id","user_openid":"user-openid"}
		}
	}`
	req := signedWebhookRequest(t, bot.AppSecret, body)
	rec := httptest.NewRecorder()

	bot.ServeWebhookHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if strings.TrimSpace(rec.Body.String()) != `{"op":12,"d":0}` {
		t.Fatalf("ack body = %s", rec.Body.String())
	}
	var gotBody sendMessageRequest
	select {
	case gotBody = <-gotBodyCh:
	case <-time.After(asyncIntegrationTestTimeout):
		t.Fatalf("timed out waiting for webhook reply\nlog:\n%s", logs.String())
	}
	if gotBody.MsgID != "message-id" || gotBody.MsgSeq != 1 {
		t.Fatalf("passive reply fields = msg_id %q msg_seq %d", gotBody.MsgID, gotBody.MsgSeq)
	}
	assertPrivateGuide(t, gotBody)
	waitInteractionCount(t, db, 2)
}

func TestHandleDispatchAcksInteractionAndRepliesWithEventID(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	acked := false
	var gotBody sendMessageRequest
	gotBodyCh := make(chan sendMessageRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleIntegrationQQMediaUpload(w, r) {
			return
		}
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-token",
				"expires_in":   7200,
			})
		case "/interactions/interaction-id":
			if r.Method != http.MethodPut {
				t.Fatalf("ack method = %s", r.Method)
			}
			var body map[string]int
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["code"] != 0 {
				t.Fatalf("ack body = %#v", body)
			}
			acked = true
		case "/v2/users/user-openid/messages":
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Fatal(err)
			}
			gotBodyCh <- gotBody
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent"})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	bot := &Bot{
		AppID:      "appid",
		AppSecret:  "secret",
		APIBaseURL: server.URL,
		TokenURL:   server.URL + "/app/getAppAccessToken",
		HTTPClient: server.Client(),
	}
	configureTestApp(t, bot, commands.Handler{Store: db}, nil, db)
	if err := bot.handleDispatch(context.Background(), gatewayPayload{
		ID: "payload-id",
		Op: opDispatch,
		T:  "INTERACTION_CREATE",
		D: json.RawMessage(`{
			"id":"interaction-id",
			"type":12,
			"scene":"c2c",
			"chat_type":2,
			"user_openid":"user-openid",
			"data":{"resolved":{"button_data":"/help"}}
		}`),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case gotBody = <-gotBodyCh:
	case <-time.After(asyncIntegrationTestTimeout):
		t.Fatal("timed out waiting for durable interaction reply")
	}

	if !acked {
		t.Fatal("interaction was not acknowledged")
	}
	if gotBody.EventID != "interaction-id" || gotBody.MsgID != "" || gotBody.MsgSeq != 0 {
		t.Fatalf("reply fields = %#v", gotBody)
	}
	assertPrivateGuide(t, gotBody)
}

func TestInteractionFromPayloadDefaultsQuickMenuToHelp(t *testing.T) {
	bot := &Bot{}
	message, err := bot.interactionFromPayload(gatewayPayload{
		ID: "payload-id",
		T:  "INTERACTION_CREATE",
		D: json.RawMessage(`{
			"id":"interaction-id",
			"type":12,
			"scene":"c2c",
			"chat_type":2,
			"user_openid":"user-openid",
			"data":{"resolved":{"feature_id":" "}}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if message.Text != "help" {
		t.Fatalf("text = %q", message.Text)
	}
	if message.EventID != "interaction-id" {
		t.Fatalf("event id = %q", message.EventID)
	}
}

func TestMessageFromPayloadNormalizesGroupIdentityAndMention(t *testing.T) {
	bot := &Bot{BotID: "bot-id"}
	message, err := bot.messageFromPayload(gatewayPayload{
		ID: "event-id",
		T:  "GROUP_AT_MESSAGE_CREATE",
		D: json.RawMessage(`{
			"id":"message-id",
			"content":" <@!bot-id> 校车 ",
			"group_openid":"group-openid",
			"author":{"member_openid":"member-openid"},
			"message_reference":{"message_id":"bot-message-id"}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if message.Text != "校车" {
		t.Fatalf("text = %q", message.Text)
	}
	want := store.Identity{
		Platform:         "qqbot",
		UserID:           "member-openid",
		ConversationType: "group",
		ConversationID:   "group-openid",
	}
	if message.Identity != want {
		t.Fatalf("identity = %#v", message.Identity)
	}
	if inbound := message.inbound(); inbound.ReplyTo == nil || inbound.ReplyTo.MessageID != "bot-message-id" {
		t.Fatalf("reply reference = %#v", inbound.ReplyTo)
	}
}

func TestMessageFromPayloadPreservesPlatformAndReceiveTimes(t *testing.T) {
	receivedAt := time.Date(2026, 9, 14, 16, 45, 0, 123000000, time.FixedZone("CST", 8*60*60))
	bot := &Bot{now: func() time.Time { return receivedAt }}
	message, err := bot.messageFromPayload(gatewayPayload{
		ID: "event-id",
		T:  "C2C_MESSAGE_CREATE",
		D: json.RawMessage(`{
			"id":"message-id",
			"timestamp":"2026-09-14T12:34:56.789+08:00",
			"author":{"user_openid":"user-openid"},
			"content":"hello"
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	wantSentAt, err := time.Parse(time.RFC3339Nano, "2026-09-14T12:34:56.789+08:00")
	if err != nil {
		t.Fatal(err)
	}
	if !message.SentAt.Equal(wantSentAt.UTC()) {
		t.Fatalf("platform sent time = %s, want %s", message.SentAt, wantSentAt.UTC())
	}
	if !message.ReceivedAt.Equal(receivedAt.UTC()) {
		t.Fatalf("receive time = %s, want %s", message.ReceivedAt, receivedAt.UTC())
	}
	inbound := message.inbound()
	if !inbound.SentAt.Equal(wantSentAt.UTC()) || !inbound.ReceivedAt.Equal(receivedAt.UTC()) {
		t.Fatalf("inbound times = sent %s received %s", inbound.SentAt, inbound.ReceivedAt)
	}
}

func TestMessageFromPayloadExtractsImageAttachments(t *testing.T) {
	bot := &Bot{}
	message, err := bot.messageFromPayload(gatewayPayload{
		ID: "event-id",
		T:  "C2C_MESSAGE_CREATE",
		D: json.RawMessage(`{
			"id":"message-id",
			"content":"看看这张图",
			"author":{"user_openid":"user-openid"},
			"attachments":[
				{"content_type":"image/png","url":"https://cdn.example/image.png"},
				{"content_type":"application/pdf","url":"https://cdn.example/file.pdf"}
			]
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(message.ImageURLs) != 1 || message.ImageURLs[0] != "https://cdn.example/image.png" {
		t.Fatalf("image URLs = %#v", message.ImageURLs)
	}
}

func TestMessageFromPayloadPreservesAttachmentKindsAndReferences(t *testing.T) {
	bot := &Bot{}
	incoming, err := bot.messageFromPayload(gatewayPayload{
		ID: "event-id",
		T:  "C2C_MESSAGE_CREATE",
		D: json.RawMessage(`{
			"id":"message-id",
			"author":{"user_openid":"user-openid"},
			"content":"",
			"attachments":[
				{"type":"sticker","content_type":"image/gif","filename":"meme.gif","url":"https://cdn.example/meme.gif","id":"sticker-1"},
				{"content_type":"application/pdf","filename":"report.pdf","url":"https://cdn.example/report.pdf","size":1234,"id":"file-1"},
				{"content_type":"audio/ogg","filename":"voice.ogg","url":"https://cdn.example/voice.ogg"}
			]
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if incoming.Text != "" || len(incoming.Parts) != 3 || len(incoming.Media) != 3 {
		t.Fatalf("attachment-only input = text=%q parts=%#v media=%#v", incoming.Text, incoming.Parts, incoming.Media)
	}
	if incoming.Media[0].Kind != message.InputMediaSticker || incoming.Media[0].URL != "https://cdn.example/meme.gif" {
		t.Fatalf("sticker = %#v", incoming.Media[0])
	}
	if incoming.Media[1].Kind != message.InputMediaFile || incoming.Media[1].Name != "report.pdf" || incoming.Media[1].Size != 1234 {
		t.Fatalf("file = %#v", incoming.Media[1])
	}
	if incoming.Media[2].Kind != message.InputMediaAudio {
		t.Fatalf("audio = %#v", incoming.Media[2])
	}
	if len(incoming.ImageURLs) != 1 || incoming.ImageURLs[0] != "https://cdn.example/meme.gif" {
		t.Fatalf("image URLs = %#v", incoming.ImageURLs)
	}
	inbound := incoming.inbound()
	if len(inbound.Media) != 3 || len(inbound.Parts) != 3 {
		t.Fatalf("inbound attachments = media=%#v parts=%#v", inbound.Media, inbound.Parts)
	}
}

func TestMessageFromPayloadRetainsUnknownAttachmentForAnnotation(t *testing.T) {
	bot := &Bot{}
	incoming, err := bot.messageFromPayload(gatewayPayload{
		T: "C2C_MESSAGE_CREATE",
		D: json.RawMessage(`{
			"id":"message-id",
			"author":{"user_openid":"user-openid"},
			"attachments":[{"type":"custom_attachment","id":"opaque-1"}]
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(incoming.Media) != 1 || incoming.Media[0].Kind != message.InputMediaUnknown || incoming.Media[0].FileID != "opaque-1" {
		t.Fatalf("unknown attachment = %#v", incoming.Media)
	}
}

func TestMessageFromPayloadNormalizesChannelIdentityAndMention(t *testing.T) {
	bot := &Bot{BotID: "bot-id"}
	message, err := bot.messageFromPayload(gatewayPayload{
		ID: "event-id",
		T:  "AT_MESSAGE_CREATE",
		D: json.RawMessage(`{
			"id":"message-id",
			"content":" <@bot-id> /help ",
			"channel_id":"channel-id",
			"guild_id":"guild-id",
			"author":{"id":"author-id"}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if message.Text != "/help" {
		t.Fatalf("text = %q", message.Text)
	}
	want := store.Identity{
		Platform:         "qqbot",
		UserID:           "author-id",
		ConversationType: "channel",
		ConversationID:   "channel-id",
	}
	if message.Identity != want {
		t.Fatalf("identity = %#v", message.Identity)
	}
}

func TestSendPathSupportsOfficialBotTargets(t *testing.T) {
	tests := []struct {
		name  string
		ident store.Identity
		want  string
	}{
		{
			name:  "c2c",
			ident: store.Identity{ConversationType: "private", ConversationID: "user-openid"},
			want:  "/v2/users/user-openid/messages",
		},
		{
			name:  "group",
			ident: store.Identity{ConversationType: "group", ConversationID: "group-openid"},
			want:  "/v2/groups/group-openid/messages",
		},
		{
			name:  "channel",
			ident: store.Identity{ConversationType: "channel", ConversationID: "channel-id"},
			want:  "/channels/channel-id/messages",
		},
		{
			name:  "guild private",
			ident: store.Identity{ConversationType: "guild_private", ConversationID: "guild-id"},
			want:  "/dms/guild-id/messages",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := sendPath(tt.ident)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("path = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAccessTokenUsesStaticTokenWithoutSecret(t *testing.T) {
	bot := &Bot{BotToken: " static-token "}
	token, err := bot.accessTokenForRequest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if token != "static-token" {
		t.Fatalf("token = %q", token)
	}
}

func TestRunStopsAfterPermanentTokenFailure(t *testing.T) {
	requests := 0
	const privateValue = "revoked secret credential"
	const privateBody = `{"message":"` + privateValue + `"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, privateBody, http.StatusUnauthorized)
	}))
	defer server.Close()

	var logs bytes.Buffer
	bot := &Bot{
		AppID:      "appid",
		AppSecret:  "secret",
		TokenURL:   server.URL,
		HTTPClient: server.Client(),
		Logger:     log.New(&logs, "", 0),
	}
	err := bot.run(context.Background(), retry.Backoff{Initial: time.Millisecond, Max: time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("Run error = %v", err)
	}
	if requests != 1 {
		t.Fatalf("token requests = %d, want 1", requests)
	}
	if strings.Contains(logs.String(), privateValue) || strings.Contains(err.Error(), privateValue) {
		t.Fatalf("private token response leaked: error=%v logs=%s", err, logs.String())
	}
}

func TestFetchAccessTokenDoesNotLogMalformedResponse(t *testing.T) {
	const privateValue = "private-access-token"
	const privateBody = `{"access_token":"` + privateValue + `"`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(privateBody))
	}))
	defer server.Close()

	var logs bytes.Buffer
	bot := &Bot{
		AppID:      "appid",
		AppSecret:  "secret",
		TokenURL:   server.URL,
		HTTPClient: server.Client(),
		Logger:     log.New(&logs, "", 0),
	}
	_, _, err := bot.fetchAccessToken(context.Background())
	if err == nil || !strings.Contains(err.Error(), "decode qq bot token response") {
		t.Fatalf("fetchAccessToken error = %v", err)
	}
	if strings.Contains(logs.String(), privateValue) || strings.Contains(err.Error(), privateValue) {
		t.Fatalf("private malformed token response leaked: error=%v logs=%s", err, logs.String())
	}
	if !strings.Contains(logs.String(), "QQ bot token response: status=200") {
		t.Fatalf("logs missing response status: %s", logs.String())
	}
}

func TestRunRetriesTransientTokenFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests >= 3 {
			cancel()
		}
		http.Error(w, "temporary", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	bot := &Bot{AppID: "appid", AppSecret: "secret", TokenURL: server.URL, HTTPClient: server.Client()}
	if err := bot.run(ctx, retry.Backoff{Initial: time.Millisecond, Max: 2 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if requests < 3 {
		t.Fatalf("token requests = %d, want at least 3", requests)
	}
}

func TestRunResetsBackoffAfterReady(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var connections atomic.Int32
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()

		attempt := connections.Add(1)
		if err := conn.WriteJSON(gatewayPayload{
			Op: opHello,
			D:  json.RawMessage(`{"heartbeat_interval":3600000}`),
		}); err != nil {
			t.Error(err)
			return
		}
		var identify gatewaySendPayload
		if err := conn.ReadJSON(&identify); err != nil {
			t.Error(err)
			return
		}
		if attempt <= 3 && identify.Op != opIdentify {
			t.Errorf("attempt %d opcode = %d, want identify", attempt, identify.Op)
			return
		}
		if attempt == 4 && identify.Op != opResume {
			t.Errorf("attempt %d opcode = %d, want resume", attempt, identify.Op)
			cancel()
			return
		}
		if attempt == 3 {
			if err := conn.WriteJSON(gatewayPayload{
				Op: opDispatch,
				S:  int64Pointer(1),
				T:  "READY",
				D:  json.RawMessage(`{"session_id":"session-a"}`),
			}); err != nil {
				t.Error(err)
				return
			}
		}
		if attempt == 4 {
			cancel()
		}
	}))
	defer server.Close()

	var logs bytes.Buffer
	bot := &Bot{
		BotToken:   "static-token",
		GatewayURL: "ws" + server.URL[len("http"):],
		Logger:     log.New(&logs, "", 0),
	}
	if err := bot.run(ctx, retry.Backoff{Initial: 5 * time.Millisecond, Max: 20 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if got := connections.Load(); got != 4 {
		t.Fatalf("connections = %d, want 4", got)
	}
	if got := strings.Count(logs.String(), "reconnecting in 5ms"); got != 2 {
		t.Fatalf("initial-delay logs = %d, want 2:\n%s", got, logs.String())
	}
	if got := strings.Count(logs.String(), "reconnecting in 10ms"); got != 1 {
		t.Fatalf("grown-delay logs = %d, want 1:\n%s", got, logs.String())
	}
}

func TestGatewayResumesBeforeFailedAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), asyncIntegrationTestTimeout)
	defer cancel()
	var connections atomic.Int32
	var admissions int
	dispatch := gatewayPayload{Op: opDispatch, S: int64Pointer(6), T: "C2C_MESSAGE_CREATE",
		D: json.RawMessage(`{"id":"message","author":{"user_openid":"user"},"content":"帮助"}`)}
	upgrader := websocket.Upgrader{}
	handshakeErrors := make(chan error, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			handshakeErrors <- err
			return
		}
		defer func() { _ = conn.Close() }()
		attempt := connections.Add(1)
		if err := conn.WriteJSON(gatewayPayload{Op: opHello, D: json.RawMessage(`{"heartbeat_interval":3600000}`)}); err != nil {
			handshakeErrors <- err
			return
		}
		var start gatewaySendPayload
		if err := conn.ReadJSON(&start); err != nil {
			handshakeErrors <- err
			return
		}
		var startData map[string]any
		encoded, _ := json.Marshal(start.D)
		_ = json.Unmarshal(encoded, &startData)
		switch attempt {
		case 1:
			if start.Op != opIdentify {
				handshakeErrors <- fmt.Errorf("first gateway start opcode=%d, want identify", start.Op)
				return
			}
			if err := conn.WriteJSON(gatewayPayload{Op: opDispatch, S: int64Pointer(5), T: "READY", D: json.RawMessage(`{"session_id":"session-a"}`)}); err != nil {
				handshakeErrors <- err
				return
			}
			if err := conn.WriteJSON(dispatch); err != nil {
				handshakeErrors <- err
				return
			}
		case 2:
			if start.Op != opResume {
				handshakeErrors <- fmt.Errorf("second gateway start opcode=%d, want resume", start.Op)
				return
			}
			if got, _ := startData["session_id"].(string); got != "session-a" {
				handshakeErrors <- fmt.Errorf("resume session_id=%q, want session-a", got)
				return
			}
			if got, ok := startData["seq"].(float64); !ok || int64(got) != 5 {
				handshakeErrors <- fmt.Errorf("resume seq=%v, want 5", startData["seq"])
				return
			}
			if err := conn.WriteJSON(dispatch); err != nil {
				handshakeErrors <- err
				return
			}
			if err := conn.WriteJSON(gatewayPayload{Op: opDispatch, S: int64Pointer(7), T: "RESUMED", D: json.RawMessage(`""`)}); err != nil {
				handshakeErrors <- err
			}
		}
	}))
	defer server.Close()

	bot := &Bot{
		BotToken:   "static-token",
		GatewayURL: "ws" + server.URL[len("http"):],
		App: enqueueFunc(func(context.Context, message.Inbound) error {
			admissions++
			if admissions == 1 {
				return fmt.Errorf("SQLite busy")
			}
			return nil
		}),
	}
	if ready, err := bot.runOnce(ctx); !ready || err == nil || !strings.Contains(err.Error(), "SQLite busy") {
		t.Fatalf("first gateway connection: ready=%v error=%v", ready, err)
	}
	if ready, err := bot.runOnce(ctx); !ready {
		t.Fatalf("gateway did not resume: %v", err)
	}
	if admissions != 2 {
		t.Fatalf("admission attempts = %d, want 2", admissions)
	}
	if got := connections.Load(); got != 2 {
		t.Fatalf("gateway connections=%d, want 2", got)
	}
	select {
	case err := <-handshakeErrors:
		t.Fatal(err)
	default:
	}
	if id, seq := bot.resumePoint(); id != "session-a" || seq != 7 {
		t.Fatalf("resume point after resumed dispatch=%q/%d, want session-a/7", id, seq)
	}
}

func TestGatewayInvalidSessionClearsResumePointDuringHandshake(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var connections atomic.Int32
	upgrader := websocket.Upgrader{}
	handshakeErrors := make(chan error, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			handshakeErrors <- err
			return
		}
		defer func() { _ = conn.Close() }()
		attempt := connections.Add(1)
		if err := conn.WriteJSON(gatewayPayload{Op: opHello, D: json.RawMessage(`{"heartbeat_interval":3600000}`)}); err != nil {
			handshakeErrors <- err
			return
		}
		var start gatewaySendPayload
		if err := conn.ReadJSON(&start); err != nil {
			handshakeErrors <- err
			return
		}
		switch attempt {
		case 1:
			if start.Op != opIdentify {
				handshakeErrors <- fmt.Errorf("first gateway start opcode=%d, want identify", start.Op)
				return
			}
			if err := conn.WriteJSON(gatewayPayload{Op: opDispatch, S: int64Pointer(3), T: "READY", D: json.RawMessage(`{"session_id":"session-invalid"}`)}); err != nil {
				handshakeErrors <- err
				return
			}
			if err := conn.WriteJSON(gatewayPayload{Op: opInvalid, D: json.RawMessage(`false`)}); err != nil {
				handshakeErrors <- err
				return
			}
		case 2:
			if start.Op != opIdentify {
				handshakeErrors <- fmt.Errorf("gateway after invalid session opcode=%d, want identify", start.Op)
				return
			}
			cancel()
		}
	}))
	defer server.Close()

	bot := &Bot{
		BotToken:   "static-token",
		GatewayURL: "ws" + server.URL[len("http"):],
	}
	if err := bot.run(ctx, retry.Backoff{Initial: time.Millisecond, Max: time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if got := connections.Load(); got != 2 {
		t.Fatalf("gateway connections=%d, want 2", got)
	}
	select {
	case err := <-handshakeErrors:
		t.Fatal(err)
	default:
	}
	if id, seq := bot.resumePoint(); id != "" || seq != 0 {
		t.Fatalf("invalid session resume point=%q/%d, want empty", id, seq)
	}
}

func int64Pointer(value int64) *int64 { return &value }

func TestRateLimitedTokenFailureRemainsRetryable(t *testing.T) {
	if isPermanentHTTPStatus(http.StatusTooManyRequests) {
		t.Fatal("429 classified as permanent")
	}
	if !isPermanentHTTPStatus(http.StatusUnauthorized) {
		t.Fatal("401 classified as retryable")
	}
}

func TestParseExpiresIn(t *testing.T) {
	tests := map[string]time.Duration{
		`7200`:   7200 * time.Second,
		`"7200"`: 7200 * time.Second,
		`1.5`:    1500 * time.Millisecond,
		`"bad"`:  0,
	}
	for raw, want := range tests {
		t.Run(raw, func(t *testing.T) {
			if got := parseExpiresIn(json.RawMessage(raw)); got != want {
				t.Fatalf("parseExpiresIn(%s) = %s, want %s", raw, got, want)
			}
		})
	}
}

func signedWebhookRequest(t *testing.T, secret, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/qqbot", strings.NewReader(body))
	req.Header.Set(signature.HeaderTimestamp, "1728981195")
	sig, err := signature.Generate(secret, req.Header, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(signature.HeaderSig, sig)
	return req
}

func waitInteractionCount(t *testing.T, db *store.Store, want int64) {
	t.Helper()
	deadline := time.Now().Add(asyncIntegrationTestTimeout)
	var last int64
	for time.Now().Before(deadline) {
		count, err := db.InteractionCount(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if count == want {
			return
		}
		last = count
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("interaction count = %d, want %d", last, want)
}
