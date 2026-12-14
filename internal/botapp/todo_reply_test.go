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
		name, command, wantID     string
		quoted, otherChat, delete bool
		reads                     int32
	}{
		{"quoted number", "td done ２", "original", true, false, false, 1},
		{"unquoted number", "td done 2", "new", false, false, false, 2},
		{"undisplayed number", "td done 3", "", true, false, false, 1},
		{"partly undisplayed batch", "td done 2,3", "", true, false, false, 1},
		{"quote from another chat", "td done 2", "", true, true, false, 1},
		{"explicit ID with quote", "td done id:new", "new", true, false, false, 1},
		{"quoted delete after confirmation", "td delete 2", "original", true, false, true, 1},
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
						_, _ = io.WriteString(w, `{"todos":[{"id":"first","title":"第一项","completed":false},{"id":"original","title":"原来的第二项","completed":false}]}`)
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
				case r.Method == http.MethodDelete && r.URL.Path == "/api/workspace/todos/"+tc.wantID && tc.delete:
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
			if err != nil || len(cards) != 1 || !strings.Contains(cards[0].Message.Content.TextContent(), "原来的第二项") {
				t.Fatalf("initial card = %#v, error = %v", cards, err)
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
			if tc.delete {
				confirmation, err := db.ClaimDue(ctx, time.Now().UTC(), 10)
				if err != nil || len(confirmation) != 1 || !strings.Contains(confirmation[0].Message.Content.TextContent(), tc.wantID) || writes.Load() != 0 {
					t.Fatalf("confirmation=%#v, writes=%d, error=%v", confirmation, writes.Load(), err)
				}
				acceptCoordinatorOutputs(t, db, confirmation)
				if err := coordinator.Enqueue(ctx, jobInbound("confirm-delete", "确认")); err != nil {
					t.Fatal(err)
				}
				coordinator.execute(ctx, claimOnlyConversationJob(t, db))
			}
			var wantWrites int32
			if tc.wantID != "" {
				wantWrites = 1
			}
			if reads.Load() != tc.reads || writes.Load() != wantWrites {
				t.Errorf("reads=%d writes=%d, want reads=%d writes=%d", reads.Load(), writes.Load(), tc.reads, wantWrites)
			}
		})
	}
}
