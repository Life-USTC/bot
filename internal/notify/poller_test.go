package notify

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

type fakePublisher struct {
	messages  []message.Outbound
	dedupe    map[string]struct{}
	failCount int
	failKind  string
}

func (p *fakePublisher) Enqueue(_ context.Context, outbound message.Outbound) (delivery.Record, bool, error) {
	if p.failCount > 0 && (p.failKind == "" || p.failKind == outbound.Kind) {
		p.failCount--
		return delivery.Record{}, false, fmt.Errorf("enqueue failed")
	}
	if p.dedupe == nil {
		p.dedupe = make(map[string]struct{})
	}
	if _, exists := p.dedupe[outbound.DedupeKey]; exists {
		return delivery.Record{}, false, nil
	}
	p.dedupe[outbound.DedupeKey] = struct{}{}
	p.messages = append(p.messages, outbound)
	return delivery.Record{Message: outbound}, true, nil
}

func TestPollerBacksOffAfterNotificationAuthFailure(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 10, 9, 0, 0, 0, lifedata.ChinaLocation())
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "expired", RefreshToken: "refresh", ExpiresAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: ident, HomeworkEnabled: true}); err != nil {
		t.Fatal(err)
	}
	poller := &Poller{
		Life: life.NewClient(server.URL, server.Client()), Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
		Store: db, Publisher: &fakePublisher{}, Now: func() time.Time { return now },
	}

	poller.tick(ctx)
	requestsAfterFailure := requests
	if requestsAfterFailure == 0 {
		t.Fatal("notification failure made no requests")
	}
	poller.tick(ctx)
	if requests != requestsAfterFailure {
		t.Fatalf("requests during backoff = %d, want %d", requests, requestsAfterFailure)
	}
	now = now.Add(pollFailureBaseDelay)
	poller.tick(ctx)
	if requests <= requestsAfterFailure {
		t.Fatalf("requests after backoff = %d, want more than %d", requests, requestsAfterFailure)
	}
}

func TestPollerPausesWithoutCredentialAndResumesAfterLogin(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 10, 9, 0, 0, 0, lifedata.ChinaLocation())
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/api/workspace/notifications/qq" {
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":1},"data":[],"preference":null,"nextReminderAt":null}`))
	}))
	defer server.Close()

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "sensitive-user", ConversationType: "private", ConversationID: "private-target"}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: ident, HomeworkEnabled: true}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	poller := &Poller{
		Life: life.NewClient(server.URL, server.Client()), Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
		Store: db, Publisher: &fakePublisher{}, Now: func() time.Time { return now }, Logger: log.New(&logs, "", 0),
	}

	poller.tick(ctx)
	poller.tick(ctx)
	if requests != 0 {
		t.Fatalf("requests while reauthentication required = %d", requests)
	}
	if strings.Contains(logs.String(), ident.UserID) || strings.Contains(logs.String(), "token unavailable") {
		t.Fatalf("logs exposed identity or repeated credential warning: %q", logs.String())
	}

	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	poller.tick(ctx)
	if requests != 1 {
		t.Fatalf("requests after credential restoration = %d", requests)
	}
}

func TestPollerUsesRefreshedTokenForServerDeliveries(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}

	var serverURL string
	inboxRequests := 0

	refreshRequests := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"token_endpoint":"` + serverURL + `/token"}`))
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshRequests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-access","refresh_token":"refresh","expires_in":3600}`))
	})
	mux.HandleFunc("/api/workspace/notifications/qq", func(w http.ResponseWriter, r *http.Request) {
		inboxRequests++
		switch r.Header.Get("Authorization") {
		case "Bearer old-access":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "Bearer new-access":
			_, _ = w.Write([]byte(`{"data":[{"kind":"class_start","id":"campus:1","title":"数据库系统","sourceId":"101","createdAt":"2026-06-07T13:55:00+08:00","startsAt":"2026-06-07T14:20:00+08:00","expiresAt":"2026-06-07T14:20:00+08:00"}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1},"preference":null,"nextReminderAt":null}`))
		default:
			t.Error("unexpected bearer")
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    now.Add(time.Hour),
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{
		Identity:        ident,
		ClassesEnabled:  true,
		HomeworkEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	publisher := &fakePublisher{}
	poller := &Poller{
		Life:      life.NewClient(server.URL, server.Client()),
		Auth:      &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db, Now: func() time.Time { return now }},
		Store:     db,
		Publisher: publisher,
		Now:       func() time.Time { return now },
	}
	poller.tick(ctx)

	if refreshRequests != 1 || inboxRequests != 2 {
		t.Fatalf("refreshRequests = %d, inboxRequests = %d", refreshRequests, inboxRequests)
	}
	if len(publisher.messages) != 1 || !strings.Contains(publisher.messages[0].Content.TextContent(), "课前提醒") {
		t.Fatalf("messages = %#v", publisher.messages)
	}
}

func TestPollerSkipsAuthWithoutStore(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	publisher := &fakePublisher{}
	poller := &Poller{
		Life:      life.NewClient("https://life.example", nil),
		Auth:      &auth.Manager{},
		Store:     db,
		Publisher: publisher,
	}
	poller.tick(context.Background())
	if len(publisher.messages) != 0 {
		t.Fatalf("messages = %#v", publisher.messages)
	}
}
