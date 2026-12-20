package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/store"
)

func TestLoginStatusUsesSavedGrantOnlyWithoutPendingSession(t *testing.T) {
	ctx := t.Context()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	for _, tc := range []struct {
		name, scope string
		expires     time.Duration
		want        string
		approved    bool
	}{
		{"current", oauthScope, time.Hour, "已登录 Life @ USTC。", true},
		{"limited", "workspace.todo:read", time.Hour, "补充授权", true},
		{"expired", oauthScope, -time.Minute, "已失效", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			m := Manager{Store: db, Now: fixedClock(authTestNow)}
			if err := db.SaveCredential(ctx, ident, store.Credential{ClientID: "demo", AccessToken: "secret", Scope: tc.scope, ExpiresAt: authTestNow.Add(tc.expires)}); err != nil {
				t.Fatal(err)
			}
			got, err := m.PollDeviceLogin(ctx, ident)
			if err != nil || got.Authorized != tc.approved || !strings.Contains(got.Message, tc.want) || strings.Contains(got.Message, "secret") {
				t.Fatalf("status = %+v, err = %v", got, err)
			}
			if got.Authorized != (got.Status == store.LoginStatusApproved) {
				t.Fatalf("inconsistent status = %+v", got)
			}
			if active, err := db.ActiveLoginSession(ctx, ident); err != nil || active != nil {
				t.Fatal("status started device login", err)
			}
			if stale, err := m.PollDeviceLoginAndNotify(ctx, ident); err != nil || stale.Authorized {
				t.Fatal("background poll replayed a completed login", err)
			}
			if err := db.SaveLoginSession(ctx, ident, store.LoginSession{ClientID: "demo", DeviceCode: "code", UserCode: "demo", Status: "pending", ExpiresAt: authTestNow.Add(-time.Minute)}); err != nil {
				t.Fatal(err)
			}
			if pending, err := m.PollDeviceLogin(ctx, ident); err != nil || pending.Status != store.LoginStatusExpired || pending.Authorized {
				t.Fatalf("pending session was skipped: %+v, err=%v", pending, err)
			}
		})
	}
}

func TestLoginStatusChecksRefreshWithoutLosingCredentialsOnOutage(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status             int
		authorized, stored bool
	}{
		{"approved", http.StatusOK, true, true},
		{"invalid", http.StatusBadRequest, false, false},
		{"unavailable", http.StatusServiceUnavailable, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var tokenCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server/api/auth":
					base := "http://" + r.Host
					_ = json.NewEncoder(w).Encode(map[string]string{"device_authorization_endpoint": base + "/device", "token_endpoint": base + "/token", "registration_endpoint": base + "/register"})
				case "/token":
					tokenCalls.Add(1)
					w.WriteHeader(tc.status)
					switch tc.status {
					case http.StatusOK:
						_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "replacement", "token_type": "Bearer", "expires_in": 3600, "scope": oauthScope})
					case http.StatusBadRequest:
						_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
					default:
						_, _ = w.Write([]byte(`{"error":"temporarily_unavailable"}`))
					}
				default:
					t.Errorf("unexpected login request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			db, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			m := Manager{Store: db, Server: server.URL, HTTPClient: server.Client(), Now: fixedClock(authTestNow)}
			ident := store.Identity{Platform: "napcat", UserID: "7"}
			if err := db.SaveCredential(ctx, ident, store.Credential{ClientID: "demo", AccessToken: "previous", RefreshToken: "refresh", Scope: oauthScope, Resource: server.URL, ExpiresAt: authTestNow.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			got, err := m.PollDeviceLogin(ctx, ident)
			if tokenCalls.Load() == 0 || got.Authorized != tc.authorized || (err != nil) != (tc.status == http.StatusServiceUnavailable) {
				t.Fatalf("status = %+v, err = %v", got, err)
			}
			if tc.status == http.StatusBadRequest && !strings.Contains(got.Message, "已失效") {
				t.Fatalf("status = %+v", got)
			}
			saved, err := db.Credential(ctx, ident)
			if err != nil || (saved != nil) != tc.stored {
				t.Fatal("unexpected grant retention", err)
			}
			if tc.status == http.StatusServiceUnavailable && saved.AccessToken != "previous" {
				t.Fatal("outage replaced stored grant")
			}
		})
	}
}
