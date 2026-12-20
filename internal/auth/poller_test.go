package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

func approvedLoginServer(t *testing.T) *httptest.Server {
	t.Helper()
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"token_endpoint": serverURL + "/token"})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access", "refresh_token": "refresh",
			"token_type": "Bearer", "expires_in": 3600, "scope": oauthScope,
		})
	})
	server := httptest.NewServer(mux)
	serverURL = server.URL
	return server
}

func TestRejectedPollAndRefreshKeepProviderDetailsOutOfDiagnostics(t *testing.T) {
	var requests atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server/api/auth", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"token_endpoint": "http://" + r.Host + "/token"})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": "private-code", "error_description": "private read failed",
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := t.Context()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	manager := &Manager{Server: server.URL, HTTPClient: server.Client(), Store: db}
	if err := db.SaveLoginSession(ctx, ident, store.LoginSession{
		DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute),
		IntervalSeconds: 10, Status: string(store.LoginStatusPending),
	}); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	poller := LoginPoller{Manager: manager, Logger: log.New(&logs, "", 0)}
	poller.tick(ctx)
	if requests.Load() != 1 || !strings.Contains(logs.String(), "HTTP 503") || strings.Contains(logs.String(), "private") {
		t.Errorf("poll diagnostic = %q", logs.String())
	}

	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "old", RefreshToken: "saved", Resource: server.URL,
		ExpiresAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	_, err = manager.Refresh(ctx, ident)
	if err == nil || !strings.Contains(err.Error(), "HTTP 503") || strings.Contains(err.Error(), "private") {
		t.Errorf("refresh diagnostic = %v", err)
	}
	saved, err := db.Credential(ctx, ident)
	if requests.Load() != 3 || err != nil || saved == nil || saved.RefreshToken != "saved" {
		t.Fatalf("expected a single refresh retry and the saved credential to survive, requests = %d, error = %v", requests.Load(), err)
	}
}

func TestLoginPollerPublishesCompletionToDurableOutbox(t *testing.T) {
	server := approvedLoginServer(t)
	defer server.Close()
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveLoginSession(context.Background(), ident, store.LoginSession{
		DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute),
		IntervalSeconds: 10, Status: string(store.LoginStatusPending),
	}); err != nil {
		t.Fatal(err)
	}
	poller := LoginPoller{Manager: &Manager{Server: server.URL, HTTPClient: server.Client(), Store: s}}
	poller.tick(context.Background())

	records, err := s.ClaimDue(context.Background(), time.Now().Add(time.Second), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("outbox records = %#v", records)
	}
	if got := records[0].Message.Target; got.Platform != "napcat" || got.Type != "private" || got.ID != "42" {
		t.Fatalf("target = %#v", got)
	}
	if records[0].Message.TextPolicy != message.TextPolicyStatus || records[0].Message.Content.TextContent() != "登录完成。" || records[0].Message.Content.Parts[0].Attachment != nil || records[0].Status != delivery.StatusDelivering {
		t.Fatalf("record = %#v", records[0])
	}
	if active, err := s.ActiveLoginSession(context.Background(), ident); err != nil || active != nil {
		t.Fatalf("active session = %#v, err = %v", active, err)
	}
	if cred, err := s.Credential(context.Background(), ident); err != nil || cred == nil || cred.AccessToken != "access" {
		t.Fatalf("credential = %#v, err = %v", cred, err)
	}
}

func TestManualLoginStatusDoesNotPublishDuplicate(t *testing.T) {
	server := approvedLoginServer(t)
	defer server.Close()
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveLoginSession(context.Background(), ident, store.LoginSession{
		DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute),
		Status: string(store.LoginStatusPending),
	}); err != nil {
		t.Fatal(err)
	}
	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s}
	result, err := manager.PollDeviceLogin(context.Background(), ident)
	if err != nil || result.Message != "登录完成。" {
		t.Fatalf("result = %#v, err = %v", result, err)
	}
	records, err := s.ClaimDue(context.Background(), time.Now().Add(time.Second), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 {
		t.Fatalf("manual status queued notifications: %#v", records)
	}
	poller := LoginPoller{Manager: &manager}
	poller.tick(context.Background())
	records, err = s.ClaimDue(context.Background(), time.Now().Add(time.Second), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 {
		t.Fatalf("poller duplicated manual result: %#v", records)
	}
}

func TestConcurrentTerminalResultDoesNotRepeatCompletionMessage(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	session := store.LoginSession{DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute), Status: "pending"}
	if err := s.SaveLoginSession(context.Background(), ident, session); err != nil {
		t.Fatal(err)
	}
	manager := Manager{Store: s}
	first, err := manager.finishLogin(context.Background(), ident, session, store.LoginStatusExpired, nil, "验证码已过期。发「登录」重新获取。", true)
	if err != nil || first.Message != "验证码已过期。发「登录」重新获取。" {
		t.Fatalf("first = %#v, err = %v", first, err)
	}
	second, err := manager.finishLogin(context.Background(), ident, session, store.LoginStatusExpired, nil, "验证码已过期。发「登录」重新获取。", false)
	if err != nil {
		t.Fatal(err)
	}
	if second.Message == first.Message {
		t.Fatalf("terminal message repeated: %#v", second)
	}
}

func TestLoginPollerRunsImmediateTick(t *testing.T) {
	server := approvedLoginServer(t)
	defer server.Close()
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveLoginSession(context.Background(), ident, store.LoginSession{
		DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute),
		Status: string(store.LoginStatusPending),
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	poller := LoginPoller{
		Manager:  &Manager{Server: server.URL, HTTPClient: server.Client(), Store: s},
		Interval: time.Hour,
	}
	poller.Run(ctx)
	records, err := s.ClaimDue(context.Background(), time.Now().Add(time.Second), 10)
	if err != nil || len(records) != 1 {
		t.Fatalf("immediate records = %#v, err = %v", records, err)
	}
}

func TestLoginPollerUnblocksConversationJobWithLoginIdentity(t *testing.T) {
	server := approvedLoginServer(t)
	defer server.Close()
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	job, _, err := s.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{
		Identity: ident, SourceEventID: "event-auth", State: store.ConversationJobStateWaitingAuth,
		Input: store.ConversationJobInput{Text: "查询明天课表"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLoginSession(ctx, ident, store.LoginSession{
		DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute),
		IntervalSeconds: 1, Status: string(store.LoginStatusPending),
	}); err != nil {
		t.Fatal(err)
	}
	poller := LoginPoller{
		Manager: &Manager{Server: server.URL, HTTPClient: server.Client(), Store: s},
	}
	poller.tick(ctx)
	saved, err := s.GetConversationJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved == nil || saved.State != store.ConversationJobStateQueued || saved.Identity != ident {
		t.Fatalf("unblocked job = %#v", saved)
	}
}

func TestLoginPollerRepairsAuthorizedJobAfterRestart(t *testing.T) {
	path := t.TempDir() + "/bot.db"
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ident := store.Identity{Platform: "qqbot", UserID: "resume", ConversationType: "private", ConversationID: "resume"}
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Scope: oauthScope,
	}); err != nil {
		t.Fatal(err)
	}
	job, _, err := s.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{
		Identity: ident, SourceEventID: "event-restart", State: store.ConversationJobStateWaitingAuth,
		Input: store.ConversationJobInput{Text: "查询作业"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	poller := LoginPoller{Manager: &Manager{Store: s}}
	poller.tick(ctx)
	saved, err := s.GetConversationJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved == nil || saved.State != store.ConversationJobStateQueued {
		t.Fatalf("job after restart repair = %#v", saved)
	}
	_ = s.Close()
}

func TestLoginPollerDoesNotReleaseJobForIncompleteGrant(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	ident := store.Identity{Platform: "qqbot", UserID: "stale-scope", ConversationType: "private", ConversationID: "stale-scope"}
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour),
		Scope: strings.ReplaceAll(oauthScope, "workspace.calendar-feed:read", ""),
	}); err != nil {
		t.Fatal(err)
	}
	job, _, err := s.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{
		Identity: ident, SourceEventID: "event-stale-scope", State: store.ConversationJobStateWaitingAuth,
		Input: store.ConversationJobInput{Text: "查询作业"},
	})
	if err != nil {
		t.Fatal(err)
	}

	(&LoginPoller{Manager: &Manager{Store: s}}).tick(ctx)
	saved, err := s.GetConversationJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved == nil || saved.State != store.ConversationJobStateWaitingAuth {
		t.Fatalf("incomplete grant released job = %#v", saved)
	}
}

func TestLoginPollerCannotResumeWithGrantFromBeforeConsent(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "qqbot", UserID: "resume", ConversationType: "private", ConversationID: "resume"}
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "old", ExpiresAt: time.Now().Add(time.Hour), Scope: oauthScope,
	}); err != nil {
		t.Fatal(err)
	}
	job, _, err := db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{
		Identity: ident, SourceEventID: "event-consent", State: store.ConversationJobStateWaitingAuth,
		Input: store.ConversationJobInput{Text: "查询作业"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLoginSession(ctx, ident, store.LoginSession{
		DeviceCode: "upgrade", ClientID: "new", ExpiresAt: time.Now().Add(time.Minute), Status: "pending",
	}); err != nil {
		t.Fatal(err)
	}
	poller := LoginPoller{Manager: &Manager{Store: db}}
	checkWait := func() {
		t.Helper()
		poller.repairAuthorizedJobs(ctx)
		saved, err := db.GetConversationJob(ctx, job.ID)
		if err != nil || saved == nil || saved.State != store.ConversationJobStateWaitingAuth {
			t.Fatalf("resumed with pre-consent grant: %v", err)
		}
	}
	checkWait()
	if ok, err := db.TransitionLoginSession(ctx, ident, "upgrade", store.LoginTransition{Status: store.LoginStatusDenied}); err != nil || !ok {
		t.Fatalf("denying consent: %v", err)
	}
	checkWait()
}

func TestLoginShowsRetiredReminderHintInOneTextOnlyForItsOwner(t *testing.T) {
	path := t.TempDir() + "/bot.db"
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := t.Context()
	id := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	uid, err := db.EnsureUser(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err = raw.ExecContext(ctx, `INSERT INTO recurring_reminders
 (user_id,platform,external_user_id,conversation_type,conversation_id,text,frequency,weekday,time_of_day,timezone,end_date,paused,revision)
 VALUES(?,'napcat','42','private','42','私人内容','daily',0,'09:00','Asia/Shanghai','',0,1)`, uid); err != nil {
		t.Fatal(err)
	}
	session := store.LoginSession{DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute), IntervalSeconds: 10, Status: string(store.LoginStatusPending)}
	if err = db.SaveLoginSession(ctx, id, session); err != nil {
		t.Fatal(err)
	}
	server := approvedLoginServer(t)
	defer server.Close()
	p := LoginPoller{Manager: &Manager{Server: server.URL, HTTPClient: server.Client(), Store: db}}
	p.tick(ctx)
	rows, err := db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one login reply: %d %v", len(rows), err)
	}
	out := rows[0].Message
	text := out.Content.TextContent()
	if out.TextPolicy != message.TextPolicyStatus || !message.IsBriefStatus(text) || text != "登录完成。旧提醒已停发，发「旧提醒」查看。" {
		t.Fatal("expected a short hint without private content")
	}
	if n, err := db.LegacyReminderCount(ctx, id); err != nil || n != 1 {
		t.Fatal("login changed a legacy rule")
	}
	id.UserID, id.ConversationID = "another", "another"
	if n, err := db.LegacyReminderCount(ctx, id); err != nil || n != 0 {
		t.Fatal("another user can see legacy rules")
	}
}
