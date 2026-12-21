package botapp

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestTodoReplyUsesNumbersFromTheDeliveredCard(t *testing.T) {
	for _, tc := range []struct {
		name, command, wantID string
		quoted, otherChat     bool
		answer                string
		reads                 int32
	}{
		{"quoted short completion", "完成2", "original", true, false, "", 1},
		{"quoted short cancellation", "删除2", "original", true, false, "取消", 1},
		{"unquoted short completion", "完成2", "", false, false, "", 1},
		{"quoted short outside page", "完成3", "", true, false, "", 1},
		{"quoted short other owner", "完成2", "", true, true, "", 1},
		{"quoted number", "td done ２", "original", true, false, "", 1},
		{"unquoted number", "td done 2", "new", false, false, "", 2},
		{"undisplayed number", "td done 3", "", true, false, "", 1},
		{"partly undisplayed batch", "td done 2,3", "", true, false, "", 1},
		{"quote from another chat", "td done 2", "", true, true, "", 1},
		{"explicit ID with quote", "td done id:new", "new", true, false, "", 1},
		{"compact completion", "待办 完成2", "original", true, false, "", 1},
		{"compact default delete", "待办删除2", "original", true, false, "", 1},
		{"compact confirmed delete", "待办删除2", "original", true, false, "确认", 1},
		{"compact canceled delete", "待办 删除2", "original", true, false, "取消", 1},
		{"quoted delete after confirmation", "td delete 2", "original", true, false, "确认", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("Todo request omitted fixture authorization")
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/todos":
					if reads.Add(1) == 1 {
						_, _ = io.WriteString(w, `{"todos":[{"id":"first","title":"实验报告","content":"电路实验","dueAt":"2027-01-01T17:00:00+08:00","completed":false},{"id":"original","title":"实验报告","content":"力学实验","dueAt":"2027-01-01T17:00:00+08:00","completed":false}]}`)
					} else {
						_, _ = io.WriteString(w, `{"todos":[{"id":"first","title":"第一项","completed":false},{"id":"new","title":"新插入的第二项","completed":false},{"id":"original","title":"原来的第二项","completed":false}]}`)
					}
				case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/workspace/todos/"):
					writes.Add(1)
					id := strings.TrimPrefix(r.URL.Path, "/api/workspace/todos/")
					if id != tc.wantID {
						t.Errorf("wrote Todo %q, want %q", id, tc.wantID)
					}
					_, _ = fmt.Fprintf(w, `{"success":true,"todo":{"id":%q,"completed":true}}`, id)
				case r.Method == http.MethodDelete && r.URL.Path == "/api/workspace/todos/"+tc.wantID && tc.answer != "取消":
					writes.Add(1)
					_, _ = io.WriteString(w, `{"success":true}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			ctx := t.Context()
			db := newCoordinatorStore(t)
			if tc.answer != "" {
				enableOperationConfirmation(t, db)
			}
			listRequest := jobInbound("display-list", "td")
			mutation := jobInbound("update-todo", tc.command)
			if tc.otherChat {
				mutation.Actor.UserID = "77"
				mutation.Conversation.ID = "77"
			}
			if tc.quoted {
				mutation.ReplyTo = &message.ReplyRef{MessageID: "todo-card"}
			}
			for _, request := range []message.Inbound{listRequest, mutation} {
				if err := db.SaveCredential(ctx, identityForInbound(request), store.Credential{
					ClientID: "fixture", AccessToken: "fixture", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL,
				}); err != nil {
					t.Fatal(err)
				}
			}
			handler := commands.Handler{Store: db, Life: life.NewClient(server.URL, server.Client()),
				Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db}}
			coordinator, err := NewCoordinator(CoordinatorConfig{Jobs: db, Commands: handler, Outputs: db, Replies: db})
			if err != nil {
				t.Fatal(err)
			}
			if err := coordinator.Enqueue(ctx, listRequest); err != nil {
				t.Fatal(err)
			}
			coordinator.execute(ctx, claimOnlyConversationJob(t, db))
			cards, err := db.ClaimDue(ctx, time.Now().UTC(), 10)
			if err != nil || len(cards) != 1 {
				t.Fatalf("initial card = %#v, error = %v", cards, err)
			}
			parts := cards[0].Message.Content.Parts
			if len(parts) != 1 || parts[0].Text != "" || parts[0].Attachment == nil {
				t.Fatalf("expected a single private Todo card: %#v", parts)
			}
			alt := parts[0].Attachment.AltText
			if !strings.Contains(alt, "1.   截止 01-01 17:00  实验报告 · 电路实验") || !strings.Contains(alt, "2.   截止 01-01 17:00  实验报告 · 力学实验") {
				t.Fatalf("card alternative omitted the duplicate-task distinction: %q", alt)
			}
			if err := db.Complete(ctx, cards[0].ID, delivery.Outcome{State: delivery.OutcomeAccepted, Receipt: message.Receipt{
				PlatformMessageID: "todo-card", AcceptedAt: time.Now().UTC(),
			}}, time.Time{}); err != nil {
				t.Fatal(err)
			}
			if err := coordinator.Enqueue(ctx, mutation); err != nil {
				t.Fatal(err)
			}
			coordinator.execute(ctx, claimOnlyConversationJob(t, db))
			if tc.answer != "" {
				confirmation, err := db.ClaimDue(ctx, time.Now().UTC(), 10)
				if err != nil || len(confirmation) != 1 || !strings.Contains(confirmation[0].Message.Content.TextContent(), "引用列表第 2 条") || strings.Contains(confirmation[0].Message.Content.TextContent(), tc.wantID) || writes.Load() != 0 {
					t.Fatalf("confirmation=%#v, writes=%d, error=%v", confirmation, writes.Load(), err)
				}
				acceptCoordinatorOutputs(t, db, confirmation)
				if err := coordinator.Enqueue(ctx, jobInbound("confirm-delete", tc.answer)); err != nil {
					t.Fatal(err)
				}
				coordinator.execute(ctx, claimOnlyConversationJob(t, db))
			}
			var wantWrites int32
			if tc.wantID != "" && tc.answer != "取消" {
				wantWrites = 1
			}
			if reads.Load() != tc.reads || writes.Load() != wantWrites {
				t.Errorf("reads=%d writes=%d, want reads=%d writes=%d", reads.Load(), writes.Load(), tc.reads, wantWrites)
			}
		})
	}
}
