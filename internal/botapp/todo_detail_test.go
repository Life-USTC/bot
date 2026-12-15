package botapp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestCoordinatorQueuesExactTodoDetailAsRead(t *testing.T) {
	for _, command := range []string{"td get id:one", "待办 查看 id:one"} {
		t.Run(command, func(t *testing.T) {
			ctx := t.Context()
			db := newCoordinatorStore(t)
			inbound := jobInbound("exact-todo-detail", command)
			identity := identityForInbound(inbound)

			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/todos/one" || r.Header.Get("Authorization") != "Bearer access" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"id":"one","title":"借阅图书","content":"带学生证","completed":true,"priority":"medium","dueAt":null,"createdAt":"2027-01-01T03:00:00Z","updatedAt":"2027-01-01T04:00:00Z"}`)
			}))
			defer server.Close()
			if err := db.SaveCredential(ctx, identity, store.Credential{
				ClientID: "client", AccessToken: "access", TokenType: "Bearer",
				ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL,
			}); err != nil {
				t.Fatal(err)
			}
			handler := commands.Handler{
				Life:  life.NewClient(server.URL, server.Client()),
				Auth:  &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
				Store: db,
			}
			coordinator, err := NewCoordinator(CoordinatorConfig{Jobs: db, Commands: handler, Outputs: db})
			if err != nil {
				t.Fatal(err)
			}
			if err := coordinator.Enqueue(ctx, inbound); err != nil {
				t.Fatal(err)
			}
			job := claimOnlyConversationJob(t, db)
			coordinator.execute(ctx, job)

			executions, err := db.CapabilityExecutionsForJob(ctx, job.ID)
			if err != nil || len(executions) != 1 || !executions[0].IsRead() ||
				executions[0].State != store.CapabilityExecutionSucceeded || reads.Load() != 1 {
				t.Fatalf("executions=%+v err=%v reads=%d", executions, err, reads.Load())
			}
			outbox, err := db.ClaimDue(ctx, time.Now().UTC(), 10)
			if err != nil || len(outbox) != 1 {
				t.Fatalf("outbox records=%d err=%v", len(outbox), err)
			}
			reply := outbox[0].Message.Content.TextContent()
			for _, want := range []string{"借阅图书", "已完成", "带学生证"} {
				if !strings.Contains(reply, want) {
					t.Errorf("reply missing %q: %q", want, reply)
				}
			}
		})
	}
}
