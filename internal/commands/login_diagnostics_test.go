package commands

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestUnavailableRefreshKeepsLoginWithoutStartingDeviceFlow(t *testing.T) {
	for _, tc := range []struct {
		command, code string
		status        int
		exchanges     int32
		reads         int32
	}{
		{"登录", "invalid_scope", 503, 2, 0},
		{"待办", "server_error", 503, 2, 0},
		{"待办", "unauthorized_client", 429, 1, 0},
		{"待办", "invalid_grant", 503, 2, 1},
		{"待办 完成 id:example", "invalid_target", 503, 2, 0},
		{"课表", "invalid_scope", 503, 2, 1},
	} {
		t.Run(tc.command+"/"+tc.code, func(t *testing.T) {
			var grants, reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				origin := "http://" + r.Host
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server/api/auth":
					_ = json.NewEncoder(w).Encode(map[string]string{
						"issuer": origin, "token_endpoint": origin + "/token",
						"registration_endpoint": origin + "/register", "device_authorization_endpoint": origin + "/device",
					})
				case "/token":
					grants.Add(1)
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(map[string]string{
						"error": tc.code, "error_description": "private timeout unauthorized_client",
					})
				default:
					if r.Method != http.MethodGet {
						t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					}
					reads.Add(1)
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			defer server.Close()
			expires := time.Now().Add(-time.Minute)
			if tc.reads != 0 {
				expires = time.Now().Add(time.Hour)
			}
			ident := testIdentity()
			h := testAuthedHandlerWithCredential(t, server, ident, store.Credential{
				ClientID: "client", AccessToken: "old", RefreshToken: "saved", ExpiresAt: expires,
				Resource: server.URL + " " + server.URL + "/api/mcp",
			})
			ctx := t.Context()
			before, err := h.Store.Credential(ctx, ident)
			if err != nil || before == nil {
				t.Fatalf("load original login: %v", err)
			}
			if tc.command == "登录" {
				// An independent pending device grant must not relabel this
				// failure as a request waiting for user confirmation.
				if err := h.Store.SaveLoginSession(ctx, ident, store.LoginSession{
					DeviceCode: "device", ClientID: "client", UserCode: "ABCD", VerificationURI: server.URL + "/verify",
					ExpiresAt: time.Now().Add(time.Minute), IntervalSeconds: 5, Status: "pending",
				}); err != nil {
					t.Fatal(err)
				}
			}
			var logs strings.Builder
			h.Logger = log.New(&logs, "", 0)
			out, ok := h.HandleOutcome(ctx, Input{Text: tc.command, Identity: ident, Origin: InvocationOriginDirectCommand})
			if !ok || out.Status != CapabilityOutcomeFailed || out.Response.Image != nil ||
				!strings.HasSuffix(out.Response.Text, "登录服务暂时不可用，请稍后再试。") {
				t.Errorf("outcome = %s, %q", out.Status, out.Response.Text)
			}
			if strings.Contains(logs.String()+out.Response.Text, "private") {
				t.Error("provider details exposed")
			}
			if grants.Load() != tc.exchanges || reads.Load() != tc.reads {
				t.Errorf("exchanges = %d, reads = %d", grants.Load(), reads.Load())
			}
			if saved, err := h.Store.Credential(ctx, ident); err != nil || saved == nil || *saved != *before {
				t.Errorf("saved login changed: %v", err)
			}
		})
	}
}

func TestUnavailableLoginStopsMutationPreflight(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	h := Handler{Auth: &auth.Manager{Store: db}}
	description, err := h.DescribeInvocation(t.Context(), Input{Identity: testIdentity()}, CapabilityTodo, []string{"done", "id:example"})
	if !errors.Is(err, auth.ErrRefreshUnavailable) || description.Receipt != nil {
		t.Fatalf("unexpected preflight result: %v", err)
	}
	message, ok := CapabilityPreflightFailure(CapabilityTodo, err)
	if !ok || message != "登录服务暂时不可用，请稍后再试。" {
		t.Errorf("preflight failure = %q", message)
	}
}

func TestLoginUsesProtocolErrorsInsteadOfProviderDescriptions(t *testing.T) {
	for _, tc := range []struct{ command, code, want string }{
		{"登录", "unauthorized_client", "登录方式未被授权，请联系管理员。"},
		{"登录", "server_error", "服务暂时不可用，请稍后再试。"},
		{"待办", "private-code", "服务暂时不可用，请稍后再试。"},
	} {
		t.Run(tc.command+"/"+tc.code, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/.well-known/oauth-authorization-server/api/auth", func(w http.ResponseWriter, r *http.Request) {
				origin := "http://" + r.Host
				_ = json.NewEncoder(w).Encode(map[string]string{
					"registration_endpoint":         origin + "/register",
					"device_authorization_endpoint": origin + "/device",
					"token_endpoint":                origin + "/token",
				})
			})
			mux.HandleFunc("/register", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "client"})
			})
			mux.HandleFunc("/device", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": tc.code, "error_description": "private timeout unauthorized_client",
				})
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			db, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var logs strings.Builder
			h := Handler{
				Life: life.NewClient(server.URL, server.Client()), Store: db,
				Auth:   &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
				Logger: log.New(&logs, "", 0),
			}
			out, ok := h.HandleOutcome(t.Context(), Input{
				Text: tc.command, Identity: testIdentity(), Origin: InvocationOriginDirectCommand,
			})
			if !ok || out.Status != CapabilityOutcomeFailed || out.Response.Text != "登录开始失败。\n"+tc.want {
				t.Errorf("unexpected login failure %s, %q", out.Status, out.Response.Text)
			}
			if strings.Contains(logs.String(), "private") ||
				(tc.command == "待办" && !strings.Contains(logs.String(), "HTTP 400")) {
				t.Errorf("login log = %q", logs.String())
			}
		})
	}
}
