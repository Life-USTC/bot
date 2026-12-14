package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestTodoRemindersFilterDedupeAndReschedule(t *testing.T) {
	now := time.Date(2026, 9, 16, 14, 0, 0, 0, lifedata.ChinaLocation())
	publisher := &fakePublisher{}
	poller := &Poller{Publisher: publisher}
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	todo := func(id string, due time.Time, completed bool) map[string]any {
		return map[string]any{"id": id, "title": "写报告", "dueAt": due.Format(time.RFC3339), "completed": completed}
	}
	items := []map[string]any{todo("valid", now.Add(time.Hour), false), todo("done", now.Add(time.Hour), true), todo("past", now.Add(-time.Minute), false), todo("now", now, false), todo("later", now.Add(25*time.Hour), false), {"id": "undated", "title": "无日期"}, {"id": "invalid", "dueAt": "invalid"}}
	for i := 0; i < 2; i++ {
		if err := poller.notifyTodos(context.Background(), ident, items, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(publisher.messages) != 1 {
		t.Fatalf("messages = %#v", publisher.messages)
	}
	outbound := publisher.messages[0]
	if !strings.Contains(outbound.Content.TextContent(), "待办提醒") || len(outbound.Content.Parts[0].Attachment.RenderPayload) == 0 || !outbound.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("outbound = %#v", outbound)
	}
	if err := poller.notifyTodos(context.Background(), ident, []map[string]any{todo("valid", now.Add(2*time.Hour), false)}, now); err != nil {
		t.Fatal(err)
	}
	if len(publisher.messages) != 2 {
		t.Fatal("changed deadline did not get its own reminder")
	}
}

func TestTodoReminderPollReadsCompleteDeadlineWindow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		total int
	}{
		{name: "one summary read", total: 37},
		{name: "exactly full summary", total: 200},
		{name: "later pages and recovery", total: 337},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 14, 9, 0, 0, 0, lifedata.ChinaLocation())
			var reads atomic.Int32
			var duplicate atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				q := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/todos" || q.Get("completed") != "false" ||
					q.Get("dueAfter") != now.Format(time.RFC3339) || q.Get("dueBefore") != now.Add(24*time.Hour).Format(time.RFC3339) {
					t.Errorf("unexpected deadline read: %s %s", r.Method, r.URL)
					http.Error(w, "unexpected read", http.StatusBadRequest)
					return
				}
				page, _ := strconv.Atoi(q.Get("page"))
				offset, count := 0, min(200, tc.total)
				if page == 0 && (q.Get("limit") != "200" || q.Has("pageSize")) {
					t.Errorf("unexpected summary: %s", r.URL)
				}
				if page > 0 {
					if page < 3 || page > 4 || q.Get("pageSize") != "100" || q.Has("limit") {
						t.Errorf("unexpected page: %s", r.URL)
						http.Error(w, "unexpected page", http.StatusBadRequest)
						return
					}
					offset = (page - 1) * 100
					count = max(0, min(100, tc.total-offset))
				}
				rows := make([]map[string]any, 0, count)
				for row := range count {
					id := offset + row + 1
					if page == 4 && row == 0 && duplicate.Load() {
						id = 200
					}
					rows = append(rows, map[string]any{
						"id": fmt.Sprintf("due-%d", id), "title": fmt.Sprintf("task %d", id),
						"dueAt": now.Add(time.Hour + time.Duration(id)*time.Second).Format(time.RFC3339), "completed": false,
					})
				}
				counts := map[string]int{"incomplete": 900, "completed": 150}
				if page == 0 {
					_ = json.NewEncoder(w).Encode(map[string]any{"todos": rows, "counts": counts})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": rows, "meta": map[string]any{"counts": counts},
					"pagination": map[string]int{"page": page, "pageSize": 100, "total": tc.total, "totalPages": (tc.total + 99) / 100},
				})
			}))
			defer server.Close()
			db, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			identity := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
			ctx := t.Context()
			if err := db.SaveCredential(ctx, identity, store.Credential{ClientID: "client", AccessToken: "fixture", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL}); err != nil {
				t.Fatal(err)
			}
			settings := store.NotificationSettings{Identity: identity, TodosEnabled: true}
			publisher := &fakePublisher{}
			poller := &Poller{Life: life.NewClient(server.URL, server.Client()), Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db}, Store: db, Publisher: publisher, Now: func() time.Time { return now }}
			if tc.total > 300 {
				duplicate.Store(true)
				poller.notifyUser(ctx, settings)
				if len(publisher.messages) != 0 || reads.Load() != 3 {
					t.Fatalf("inconsistent pages made %d reads and enqueued %d reminders, want 3 reads and no reminders", reads.Load(), len(publisher.messages))
				}
				duplicate.Store(false)
				poller.clearPollFailureKey(notificationIdentityKey(identity) + "|" + KindTodo)
				reads.Store(0)
			}
			poller.notifyUser(ctx, settings)
			poller.notifyUser(ctx, settings)
			wantReads := 1
			if tc.total >= 200 {
				wantReads = max(2, (tc.total+99)/100-1)
			}
			if len(publisher.messages) != tc.total || reads.Load() != int32(2*wantReads) {
				t.Fatalf("enqueued %d reminders with %d reads, want %d reminders and %d reads", len(publisher.messages), reads.Load(), tc.total, 2*wantReads)
			}
			last := publisher.messages[tc.total-1]
			if !strings.Contains(last.DedupeKey, fmt.Sprintf("due-%d|", tc.total)) {
				t.Errorf("last reminder key = %q", last.DedupeKey)
			}
		})
	}
}

func TestHomeworkReminderRescheduledDeadline(t *testing.T) {
	now := time.Date(2026, 9, 16, 14, 0, 0, 0, lifedata.ChinaLocation())
	publisher := &fakePublisher{}
	poller := &Poller{Publisher: publisher}
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	homework := map[string]any{"id": "hw", "title": "报告", "submissionDueAt": now.Add(time.Hour).Format(time.RFC3339)}
	for _, due := range []time.Time{now.Add(time.Hour), now.Add(time.Hour), now.Add(2 * time.Hour)} {
		homework["submissionDueAt"] = due.Format(time.RFC3339)
		if err := poller.notifyHomeworks(context.Background(), ident, []map[string]any{homework}, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(publisher.messages) != 2 {
		t.Fatalf("reminders = %d, want 2 deadlines", len(publisher.messages))
	}
}

func TestClassReminderAcrossMidnightUsesActualDate(t *testing.T) {
	now := time.Date(2026, 9, 16, 23, 50, 0, 0, lifedata.ChinaLocation())
	publisher := &fakePublisher{}
	poller := &Poller{Publisher: publisher}
	schedules := []map[string]any{
		{"date": "2026-09-17T00:00:00+08:00", "startTime": "00:10", "section": map[string]any{"id": 1}},
		{"date": "2026-09-16T00:00:00+08:00", "startTime": "00:10", "section": map[string]any{"id": 2}},
		{"date": "invalid", "startTime": "23:55", "section": map[string]any{"id": 3}},
	}
	if err := poller.notifyClasses(context.Background(), store.Identity{Platform: "napcat", ConversationType: "private", ConversationID: "42"}, schedules, now); err != nil {
		t.Fatal(err)
	}
	if len(publisher.messages) != 1 || !publisher.messages[0].ExpiresAt.Equal(now.Add(20*time.Minute)) {
		t.Fatalf("messages = %#v", publisher.messages)
	}
}

func TestReminderSourcesFailAndBackOffIndependently(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			now := time.Date(2026, 9, 16, 23, 50, 0, 0, lifedata.ChinaLocation())
			requests := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests[r.URL.Path]++
				switch r.URL.Path {
				case "/api/workspace/schedules":
					_, end := lifedata.DayRFC3339Range(now.Add(30 * time.Minute))
					if r.URL.Query().Get("dateTo") != end {
						t.Errorf("dateTo = %s", r.URL.Query().Get("dateTo"))
					}
					_, _ = fmt.Fprint(w, `{"schedules":[{"date":"2026-09-17T00:00:00+08:00","startTime":"00:10","section":{"id":1}}]}`)
				case "/api/workspace/homeworks":
					http.Error(w, "unavailable", status)
				case "/api/workspace/young-notifications":
					http.Error(w, "unavailable", status)
				case "/api/workspace/todos":
					query := r.URL.Query()
					if query.Get("completed") != "false" || query.Get("dueAfter") != now.Format(time.RFC3339) || query.Get("dueBefore") != now.Add(24*time.Hour).Format(time.RFC3339) {
						t.Errorf("todo query = %s", r.URL.RawQuery)
					}
					_, _ = fmt.Fprint(w, `{"todos":[{"id":"todo","title":"报告","dueAt":"2026-09-17T10:00:00+08:00","completed":false}]}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			db, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
			ctx := context.Background()
			if err := db.SaveCredential(ctx, ident, store.Credential{ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL}); err != nil {
				t.Fatal(err)
			}
			if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: ident, ClassesEnabled: true, HomeworkEnabled: true, TodosEnabled: true, YoungEnabled: true}); err != nil {
				t.Fatal(err)
			}
			publisher := &fakePublisher{}
			poller := &Poller{Life: life.NewClient(server.URL, server.Client()), Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db}, Store: db, Publisher: publisher, Now: func() time.Time { return now }}
			poller.tick(ctx)
			poller.tick(ctx)
			if len(publisher.messages) != 2 {
				t.Fatalf("messages = %#v", publisher.messages)
			}
			for _, path := range []string{"/api/workspace/schedules", "/api/workspace/todos"} {
				if requests[path] != 2 {
					t.Errorf("healthy %s requests = %d", path, requests[path])
				}
			}
			for _, path := range []string{"/api/workspace/homeworks", "/api/workspace/young-notifications"} {
				if requests[path] != 1 {
					t.Errorf("failed %s requests = %d", path, requests[path])
				}
			}
			now = now.Add(pollFailureBaseDelay)
			poller.tick(ctx)
			if requests["/api/workspace/homeworks"] != 2 {
				t.Fatal("failed source did not retry")
			}
		})
	}
}

func TestReminderDedupeSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Now().In(lifedata.ChinaLocation())
	path := t.TempDir() + "/bot.db"
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	items := []map[string]any{{"id": "todo", "title": "报告", "dueAt": now.Add(time.Hour).Format(time.RFC3339), "completed": false}}
	for i := 0; i < 2; i++ {
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		poller := &Poller{Publisher: db}
		if err := poller.notifyTodos(ctx, ident, items, now); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if i == 1 {
			records, err := db.ClaimDue(ctx, now.Add(time.Minute), 10)
			if err != nil {
				_ = db.Close()
				t.Fatal(err)
			}
			if len(records) != 1 {
				t.Fatalf("pending after restart = %d, want 1", len(records))
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPollerSkipsSourceMissingScopeAndNotifiesOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 18, 9, 0, 0, 0, lifedata.ChinaLocation())
	requests := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests[r.URL.Path]++
		switch r.URL.Path {
		case "/api/workspace/schedules":
			_, _ = fmt.Fprint(w, `{"schedules":[]}`)
		case "/api/workspace/homeworks":
			_, _ = fmt.Fprint(w, `{"data":[],"pagination":{"page":1,"pageSize":50,"total":0,"totalPages":1}}`)
		case "/api/workspace/todos":
			_, _ = fmt.Fprint(w, `{"todos":[]}`)
		case "/api/workspace/young-notifications":
			_, _ = fmt.Fprint(w, `{"data":[],"pagination":{}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	staleScope := "openid workspace.schedule:read workspace.exam:read workspace.homework:read workspace.todo:read"
	credential := store.Credential{ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL, Scope: staleScope}
	if err := db.SaveCredential(ctx, ident, credential); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: ident, ClassesEnabled: true, HomeworkEnabled: true, TodosEnabled: true, YoungEnabled: true}); err != nil {
		t.Fatal(err)
	}
	publisher := &fakePublisher{}
	poller := &Poller{Life: life.NewClient(server.URL, server.Client()), Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db}, Store: db, Publisher: publisher, Now: func() time.Time { return now }}
	poller.tick(ctx)
	poller.tick(ctx)
	if requests["/api/workspace/young-notifications"] != 0 {
		t.Errorf("young requests = %d, want the stale grant to skip the source", requests["/api/workspace/young-notifications"])
	}
	for _, path := range []string{"/api/workspace/schedules", "/api/workspace/homeworks", "/api/workspace/todos"} {
		if requests[path] != 2 {
			t.Errorf("%s requests = %d, want 2", path, requests[path])
		}
	}
	if len(publisher.messages) != 1 {
		t.Fatalf("messages = %#v, want one reauth notice", publisher.messages)
	}
	notice := publisher.messages[0]
	text := notice.Content.TextContent()
	if !strings.Contains(text, "第二课堂提醒") || !strings.Contains(text, "登录") || !strings.Contains(text, "其他提醒不受影响") {
		t.Fatalf("notice text = %q", text)
	}
	if !strings.Contains(notice.DedupeKey, "reauth-scope|workspace.young-notification:read") {
		t.Fatalf("notice dedupe key = %q", notice.DedupeKey)
	}
	// A re-login that stores the current scope set resumes the source with no
	// manual reset and no repeated notice.
	credential.Scope = staleScope + " workspace.young-notification:read"
	if err := db.SaveCredential(ctx, ident, credential); err != nil {
		t.Fatal(err)
	}
	poller.tick(ctx)
	if requests["/api/workspace/young-notifications"] != 1 {
		t.Errorf("young requests after re-login = %d, want 1", requests["/api/workspace/young-notifications"])
	}
	if len(publisher.messages) != 1 {
		t.Errorf("messages after re-login = %d, want the notice not repeated", len(publisher.messages))
	}
}

func TestGrantIncludesScope(t *testing.T) {
	cases := []struct {
		grant, scope string
		want         bool
	}{
		{"", "workspace.young-notification:read", true},
		{"  ", "workspace.young-notification:read", true},
		{"openid workspace.young-notification:read", "workspace.young-notification:read", true},
		{"openid workspace.young-notification:write", "workspace.young-notification:read", false},
		{"workspace.young-notification:readx", "workspace.young-notification:read", false},
	}
	for _, c := range cases {
		if got := grantIncludesScope(c.grant, c.scope); got != c.want {
			t.Errorf("grantIncludesScope(%q, %q) = %v, want %v", c.grant, c.scope, got, c.want)
		}
	}
}

func TestMissingSourceScopes(t *testing.T) {
	if got := MissingSourceScopes(""); got != nil {
		t.Errorf("unknown grant missing = %v, want none", got)
	}
	grant := "openid workspace.schedule:read workspace.exam:read workspace.homework:read workspace.todo:read"
	got := MissingSourceScopes(grant)
	if len(got) != 1 || got[0] != KindYoung {
		t.Errorf("missing = %v, want [%s]", got, KindYoung)
	}
}
