package botapp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestCoordinatorSubscriptionRemovalUsesSavedSection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		input  string
		id     int64
		writes int
		state  store.CapabilityExecutionState
	}{
		{"prepared section", "班级收藏 取消 CS1001.01 semester_id 17", 12, 1, store.CapabilityExecutionSucceeded},
		{"legacy code only", "订阅 取消 CS1001.01 semester_id 17", 0, 0, store.CapabilityExecutionFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := newCoordinatorStore(t)
			writes := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writes++
				if r.Method != "POST" || r.URL.Path != "/api/workspace/subscriptions/batch" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				var body struct {
					Action, SemesterID string
					Codes              json.RawMessage
					SectionIDs         []int
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Action != "remove" || body.SemesterID != "17" ||
					body.Codes != nil || len(body.SectionIDs) != 1 || body.SectionIDs[0] != 12 {
					t.Errorf("unexpected selectors %+v err=%v", body, err)
				}
				_, _ = w.Write([]byte(`{"action":"remove","addedCount":0,"removedCount":1,"unchangedCount":0,"total":1,
					"semester":{"id":17},"sections":[{"id":12,"code":"CS1001.01"}],
					"matchedSectionIds":[12],"unmatchedSectionIds":[],"matchedCodes":[],"unmatchedCodes":[]}`))
			}))
			defer server.Close()
			handler := commands.Handler{
				Store: db, Life: life.NewClient(server.URL, server.Client()),
				Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
			}
			c, err := NewCoordinator(CoordinatorConfig{Jobs: db, Commands: handler, Outputs: db})
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Enqueue(ctx, jobInbound("select", tc.input)); err != nil {
				t.Fatal(err)
			}
			job := claimOnlyConversationJob(t, db)
			if err := db.SaveCredential(ctx, job.Identity, store.Credential{
				ClientID: "client", AccessToken: "access", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL,
			}); err != nil {
				t.Fatal(err)
			}
			_, created, err := db.PrepareCapabilityExecution(ctx, store.CapabilityExecutionPrepare{
				Identity: job.Identity, JobID: job.ID, LeaseToken: job.LeaseToken,
				DedupeKey:  fmt.Sprintf("conversation-job:%d:command:operation:0", job.ID),
				Capability: string(commands.CapabilitySubscription), Arguments: []string{"remove", "CS1001.01", "semester_id", "17"},
				Effect: string(commands.EffectDestructive), RequiresConfirmation: true,
				Receipt: store.CapabilityReceipt{
					Action: commands.ReceiptActionUnsubscribe, Resource: commands.ReceiptResourceSection,
					Subject: "编译原理（李老师，春季学期）", SectionID: tc.id,
				},
			})
			if err != nil || !created {
				t.Fatalf("prepare confirmation: created=%v err=%v", created, err)
			}
			c.execute(ctx, job)
			prompts, err := db.ClaimDue(ctx, time.Now().Add(time.Minute), 10)
			if err != nil || len(prompts) != 1 || writes != 0 {
				t.Fatalf("before confirmation: prompts=%d writes=%d err=%v", len(prompts), writes, err)
			}
			acceptCoordinatorOutputs(t, db, prompts)
			if err := c.Enqueue(ctx, jobInbound("confirm", "确认")); err != nil {
				t.Fatal(err)
			}
			c.execute(ctx, claimOnlyConversationJob(t, db))
			rows, err := db.CapabilityExecutionsForJob(ctx, job.ID)
			if err != nil || len(rows) != 1 || rows[0].State != tc.state || writes != tc.writes {
				t.Fatalf("executions=%+v writes=%d err=%v", rows, writes, err)
			}
			if tc.id == 0 && !strings.Contains(capabilityExecutionResultText(rows[0]), "请重新发送收藏或取消收藏的命令") {
				t.Fatal("missing guidance for an old confirmation")
			}
		})
	}
}
