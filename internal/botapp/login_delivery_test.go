package botapp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestExplicitLoginDoesNotReplayAfterAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name, request, reply string
		retry                bool
	}{
		{"login", "登录", "", false},
		{"outbox retry", "登录", "", true},
		{"pending status", "登录状态", "请在授权页确认登录", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := newCoordinatorStore(t)
			in := jobInbound("login-prompt", tc.request)
			ident := identityForInbound(in)
			session := store.LoginSession{DeviceCode: "device", UserCode: "DEMO-1234", ClientID: "client",
				VerificationURI: "https://example.test/verify", ExpiresAt: time.Now().Add(time.Minute), Status: "pending"}
			if err := db.SaveLoginSession(ctx, ident, session); err != nil {
				t.Fatal(err)
			}
			var approved atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server/api/auth":
					_ = json.NewEncoder(w).Encode(map[string]string{"token_endpoint": "http://" + r.Host + "/token"})
				case "/token":
					if approved.Load() {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"access_token": "access", "token_type": "Bearer", "expires_in": 3600, "scope": auth.RequestedScope(),
						})
						return
					}
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})
				default:
					t.Errorf("unexpected OAuth request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			manager := &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db}
			jobs := &outputCommitFaultStore{Store: db}
			if tc.retry {
				jobs.failures = 1
			}
			c, err := NewCoordinator(CoordinatorConfig{Jobs: jobs, Outputs: db, Commands: commands.Handler{Auth: manager, Store: db}})
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Enqueue(ctx, in); err != nil {
				t.Fatal(err)
			}
			job := claimOnlyConversationJob(t, db)
			c.execute(ctx, job)
			if tc.retry {
				rows, err := db.ClaimDue(ctx, time.Now(), 10)
				if err != nil || len(rows) != 0 {
					t.Fatalf("rolled back prompt count=%d error=%v", len(rows), err)
				}
				c.execute(ctx, claimOnlyConversationJob(t, db))
			}
			assertCompletedDirectJob(t, db, job.ID)
			executions, err := db.CapabilityExecutionsForJob(ctx, job.ID)
			if err != nil || len(executions) != 1 || executions[0].State != store.CapabilityExecutionSucceeded || strings.Contains(executions[0].Result, session.UserCode) {
				t.Fatalf("prompt did not finish safely: %#v err=%v", executions, err)
			}
			events, err := db.RecentConversationEvents(ctx, ident, 10)
			if err != nil {
				t.Fatal(err)
			}
			for _, event := range events {
				if strings.Contains(event.Content, session.UserCode) || strings.Contains(event.Content, session.VerificationURI) {
					t.Fatal("login prompt leaked into model history")
				}
			}
			records, err := db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
			if err != nil || len(records) != 1 {
				t.Fatalf("login prompt count=%d error=%v", len(records), err)
			}
			m := records[0].Message
			if tc.reply == "" {
				if m.TextPolicy != message.TextPolicyLink || !strings.Contains(m.Content.ExplicitTextContent(), session.UserCode) {
					t.Fatal("login link missing")
				}
			} else if !strings.Contains(m.Content.ExplicitTextContent(), tc.reply) {
				t.Fatalf("status response=%+v", m)
			}
			acceptCoordinatorOutputs(t, db, records)
			// The poller releases every waiting job in the lane after consent.
			approved.Store(true)
			result, err := manager.PollDeviceLoginAndNotify(ctx, ident)
			if err != nil || !result.Authorized {
				t.Fatalf("approve login: result=%+v error=%v", result, err)
			}
			if err := db.UnblockConversationJobsAfterAuth(ctx, ident); err != nil {
				t.Fatal(err)
			}
			if resumed, err := db.ClaimNextConversationJob(ctx); err != nil || resumed != nil {
				t.Fatalf("replayed login job=%+v err=%v", resumed, err)
			}
			records, err = db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
			if err != nil || len(records) != 1 || records[0].Message.TextPolicy != message.TextPolicyStatus ||
				records[0].Message.Content.ExplicitTextContent() != "登录完成。" {
				t.Fatalf("completion=%+v error=%v", records, err)
			}
			acceptCoordinatorOutputs(t, db, records)
			if more, err := db.ClaimDue(ctx, time.Now().Add(time.Second), 10); err != nil || len(more) > 0 {
				t.Fatalf("additional login replies=%d error=%v", len(more), err)
			}
		})
	}
}
