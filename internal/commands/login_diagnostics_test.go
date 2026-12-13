package commands

import (
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestLoginUsesProtocolErrorsInsteadOfProviderDescriptions(t *testing.T) {
	for _, tc := range []struct{ command, code, want string }{
		{"登录", "unauthorized_client", "登录方式未被授权，请联系管理员。"},
		{"登录", "server_error", "服务暂时不可用，请稍后再试"},
		{"待办", "private-code", "服务暂时不可用，请稍后再试"},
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
			if !ok || out.Status != CapabilityOutcomeFailed || out.Response.Text != "登录开始失败："+tc.want {
				t.Errorf("unexpected login failure %s, %q", out.Status, out.Response.Text)
			}
			if strings.Contains(logs.String(), "private") ||
				(tc.command == "待办" && !strings.Contains(logs.String(), "HTTP 400")) {
				t.Errorf("login log = %q", logs.String())
			}
		})
	}
}
