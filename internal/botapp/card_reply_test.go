package botapp

import (
	"encoding/json"
	"fmt"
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
	"github.com/Life-USTC/Bot/internal/notify"
	"github.com/Life-USTC/Bot/internal/store"
)

type cardConversation struct {
	db     *store.Store
	bot    *Coordinator
	server *httptest.Server
	path   string
}

func newCardConversation(t *testing.T, handler http.HandlerFunc) *cardConversation {
	t.Helper()
	server := httptest.NewServer(handler)
	c := &cardConversation{server: server, path: t.TempDir() + "/chat.db"}
	t.Cleanup(func() {
		if c.db != nil {
			_ = c.db.Close()
		}
		server.Close()
	})
	c.reopen(t)
	credential := store.Credential{ClientID: "fixture", AccessToken: "access", Resource: server.URL, ExpiresAt: time.Now().Add(time.Hour), Scope: notify.WorkspaceWriteScope}
	if err := c.db.SaveCredential(t.Context(), identityForInbound(jobInbound("start", "")), credential); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *cardConversation) reopen(t *testing.T) {
	t.Helper()
	if c.db != nil {
		if err := c.db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(c.path)
	if err != nil {
		t.Fatal(err)
	}
	c.db = db
	h := commands.Handler{Store: db, Life: life.NewClient(c.server.URL, c.server.Client()), Auth: &auth.Manager{Store: db, Server: c.server.URL, HTTPClient: c.server.Client()}}
	c.bot, err = NewCoordinator(CoordinatorConfig{Jobs: db, Outputs: db, Replies: db, Commands: h})
	if err != nil {
		t.Fatal(err)
	}
}

// Drive the real admission, durable execution, acceptance receipt, and
// subsequent quote. Reuse a source event to exercise gateway redelivery.
func (c *cardConversation) turn(t *testing.T, event, text, replyTo string) string {
	t.Helper()
	ctx := t.Context()
	in := jobInbound(event, text)
	if replyTo != "" {
		in.ReplyTo = &message.ReplyRef{MessageID: replyTo}
	}
	if err := c.bot.Enqueue(ctx, in); err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, c.db)
	c.bot.execute(ctx, job)
	records, err := c.db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
	if err != nil || len(records) != 1 {
		t.Fatalf("%s: outputs=%d err=%v", text, len(records), err)
	}
	rec := records[0]
	result := rec.Message.Content.TextContent()
	if err := c.db.Complete(ctx, rec.ID, delivery.Outcome{State: delivery.OutcomeAccepted, Receipt: message.Receipt{PlatformMessageID: event, AcceptedAt: time.Now().UTC()}}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := c.bot.Enqueue(ctx, in); err != nil {
		t.Fatal(err)
	}
	if duplicate, err := c.db.ClaimNextConversationJob(ctx); err != nil || duplicate != nil {
		t.Fatalf("%s replayed %v, err %v", text, duplicate, err)
	}
	return result
}

func TestPrivateInboxFollowsDeliveredPageAcrossRestart(t *testing.T) {
	var reads, writes atomic.Int32
	chat := newCardConversation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" {
			t.Error("missing user credential")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/notifications":
			reads.Add(1)
			q := r.URL.Query()
			if q.Get("unread") != "true" || q.Get("pageSize") != "5" {
				t.Errorf("lost inbox filter %s", q)
			}
			page := 1
			n := 5
			if q.Get("page") == "2" {
				page = 2
				n = 1
			}
			data := make([]map[string]any, n)
			for i := range data {
				data[i] = map[string]any{"id": fmt.Sprintf("CaseSensitive:%d-%d", page, i+1), "title": fmt.Sprintf("提醒 %d-%d", page, i+1), "kind": "exam_changed", "body": "考试地点调整", "href": "/catalog/sections/7#exams", "createdAt": "2026-12-20T01:07:00Z"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "pagination": map[string]int{"page": page, "pageSize": 5, "total": 6, "totalPages": 2}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspace/notifications/CaseSensitive:2-1/read":
			writes.Add(1)
			_, _ = fmt.Fprint(w, `{"id":"CaseSensitive:2-1","success":true}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspace/notifications/CaseSensitive:1-2/read":
			writes.Add(1)
			_, _ = fmt.Fprint(w, `{"id":"wrong","success":true}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	})
	first := chat.turn(t, "first", "未读", "")
	if !strings.Contains(first, "已读1") || !strings.Contains(first, "下一页") || !strings.Contains(first, "/catalog/sections/7#exams") || strings.Contains(first, "CaseSensitive:") || writes.Load() != 0 {
		t.Fatalf("first reply %q", first)
	}
	chat.reopen(t)
	second := chat.turn(t, "second", "下一页", "first")
	if !strings.Contains(second, "提醒 2-1") || !strings.Contains(second, "上一页") || strings.Contains(second, "下一页") || writes.Load() != 0 {
		t.Fatalf("second reply %q", second)
	}
	for _, tc := range []struct{ event, text, quote string }{
		{"missing", "已读1", ""}, {"wrong", "通知已读1", "gone"}, {"absent", "已读2", "second"}, {"zero", "已读0", "first"},
	} {
		if msg := chat.turn(t, tc.event, tc.text, tc.quote); !strings.Contains(msg, "回复") || writes.Load() != 0 {
			t.Errorf("%s should only guide: %q", tc.text, msg)
		}
	}
	if msg := chat.turn(t, "mark", "已读１", "second"); !strings.Contains(msg, "已标为已读") || strings.Contains(msg, "CaseSensitive") || writes.Load() != 1 {
		t.Fatalf("expected matching read: %q writes %d", msg, writes.Load())
	}
	if msg := chat.turn(t, "bad-receipt", "已读2", "first"); !strings.Contains(msg, "未能确认") || strings.Contains(msg, "已标为已读") || writes.Load() != 2 {
		t.Fatalf("mismatched receipt %q writes %d", msg, writes.Load())
	}
	if reads.Load() != 2 {
		t.Fatalf("re-read inbox instead of binding original page: %d", reads.Load())
	}
}

func TestQuotedHomeworkDoesNotRetargetAReorderedList(t *testing.T) {
	for _, op := range []string{"完成2", "作业完成2", "恢复2", "作业 恢复 2"} {
		t.Run(op, func(t *testing.T) {
			var reads, writes atomic.Int32
			restore := strings.Contains(op, "恢复")
			chat := newCardConversation(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/homeworks":
					row := func(id string) map[string]any {
						return map[string]any{"id": id, "title": id, "submissionDueAt": "2099-01-01T12:00:00Z", "completionRequired": true, "isCompleted": restore}
					}
					rows := []map[string]any{row("first"), row("original")}
					if reads.Add(1) > 1 {
						rows = []map[string]any{row("first"), row("replacement"), row("original")}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": rows, "pagination": map[string]int{"page": 1, "totalPages": 1}})
				case r.Method == http.MethodPut && r.URL.Path == "/api/workspace/homeworks/original/completion":
					var body struct {
						Completed *bool `json:"completed"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Completed == nil || *body.Completed == restore {
						t.Errorf("unexpected completion %v %v", body, err)
					}
					writes.Add(1)
					_, _ = fmt.Fprintf(w, `{"completed":%t}`, !restore)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			})
			card := chat.turn(t, "list", "全部作业", "")
			if !strings.Contains(card, "original") || !strings.Contains(card, "回复") {
				t.Fatal(card)
			}
			if msg := chat.turn(t, "wrong", "完成3", "list"); !strings.Contains(msg, "序号") || writes.Load() != 0 {
				t.Fatalf("missing position %q", msg)
			}
			if msg := chat.turn(t, "action", op, "list"); writes.Load() != 1 || !strings.Contains(msg, "original") || strings.Contains(msg, "replacement") {
				t.Fatalf("action=%s result=%q writes=%d", op, msg, writes.Load())
			}
		})
	}
}

func TestQuotedTodoPageRetainsFiltersAndDetailIdentity(t *testing.T) {
	var reads, details atomic.Int32
	chat := newCardConversation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected mutation: %s", r.Method)
		}
		switch r.URL.Path {
		case "/api/workspace/todos":
			reads.Add(1)
			data := []map[string]any{{"id": "wrong", "title": "其他日期", "priority": "high", "dueAt": "2027-01-01T12:00:00+08:00"}}
			for i := 1; i <= 31; i++ {
				data = append(data, map[string]any{"id": fmt.Sprint("original-", i), "title": fmt.Sprint("计划", i), "priority": "high", "completed": i%2 == 0, "dueAt": "2027-01-02T16:00:00+08:00"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"todos": data})
		case "/api/workspace/todos/original-31":
			details.Add(1)
			_, _ = fmt.Fprint(w, `{"id":"original-31","title":"计划31","content":"带学生证","completed":false,"priority":"high","dueAt":null,"createdAt":"2027-01-01T03:00:00Z","updatedAt":"2027-01-01T04:00:00Z"}`)
		default:
			t.Errorf("unexpected lookup: %s", r.URL)
			http.NotFound(w, r)
		}
	})
	first := chat.turn(t, "first", "td high all after 2027-01-02 before 2027-01-02", "")
	if !strings.Contains(first, "下一页") || strings.Contains(first, "其他日期") || strings.Contains(first, "计划31") {
		t.Fatal(first)
	}
	second := chat.turn(t, "second", "下一页", "first")
	if !strings.Contains(second, "上一页") || !strings.Contains(second, "计划31") || !strings.Contains(second, "查看32") || strings.Contains(second, "计划30") {
		t.Fatal(second)
	}
	for i, request := range []string{"查看32", "待办32", "待办 查看 32"} {
		if got := chat.turn(t, fmt.Sprintf("read-%d", i), request, "second"); !strings.Contains(got, "带学生证") {
			t.Fatalf("%s => %s", request, got)
		}
	}
	if got := chat.turn(t, "missing", "待办1", "second"); !strings.Contains(got, "序号") {
		t.Fatalf("missing position: %s", got)
	}
	if got := chat.turn(t, "last", "下一页", "second"); !strings.Contains(got, "没有下一页") {
		t.Fatalf("last page: %s", got)
	}
	if got := chat.turn(t, "previous", "上一页", "second"); !strings.Contains(got, "下一页") || strings.Contains(got, "其他日期") {
		t.Fatal(got)
	}
	if reads.Load() != 3 || details.Load() != 3 {
		t.Errorf("reads=%d details=%d", reads.Load(), details.Load())
	}
}

func TestQuotedAgendaDayIsAnAuthenticatedSingleDayRead(t *testing.T) {
	var calls atomic.Int32
	chat := newCardConversation(t, func(w http.ResponseWriter, r *http.Request) {
		day := fmt.Sprintf("2027-01-0%d", calls.Add(1))
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/api/workspace/calendar/events" || q.Get("dateFrom") != day || q.Get("dateTo") != day || r.Header.Get("Authorization") != "Bearer access" {
			t.Errorf("unexpected day read: %s %s", r.Method, r.URL)
		}
		_, _ = fmt.Fprint(w, `{"data":[],"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":1}}`)
	})
	chat.turn(t, "jan1", "日程 2027-01-01", "")
	chat.turn(t, "jan2", "那2027-01-02呢？", "jan1")
	if calls.Load() != 2 {
		t.Errorf("calendar queries=%d, want 2", calls.Load())
	}
}

func TestOnlyUnambiguousVisibleRowsCanBindAReply(t *testing.T) {
	inv, _ := commands.ParseInvocation("全部作业")
	for _, rows := range [][]map[string]any{
		{{"id": "a", "number": 0}}, {{"id": " ", "number": 1}},
		{{"id": "a", "number": 1}, {"id": "b", "number": 1}},
		{{"id": "a", "number": 1}, {"id": "a", "number": 2}},
	} {
		res := commands.Response{Kind: "homework", Data: map[string]any{"operation": "list", "items": rows}}
		if c := privateResponseContext("42", inv, res); c != nil {
			t.Errorf("unsafe rows %v were bound", rows)
		}
	}
	for _, tc := range []struct{ cmd, operation string }{
		{"考试第2页", "exams"}, {"作业 全部 第2页", "list"}, {"待办 全部 第2页", "list"},
	} {
		base, ok := commands.ParseInvocation(tc.cmd)
		if !ok {
			t.Fatal(tc.cmd)
		}
		data := map[string]any{"operation": tc.operation, "page": 2, "pageSize": 30, "total": 67}
		ctx := privateResponseContext("42", base, commands.Response{Kind: string(base.ID()), Data: data})
		ref := ctx.PrivateFor("42")
		if ref == nil || ctx.PrivateFor("other") != nil {
			t.Fatalf("%q: invalid scope: %#v", tc.cmd, ctx)
		}
		for page, args := range map[int][]string{1: ref.Previous, 3: ref.Next} {
			actual, ok := commands.NewInvocation(base.ID(), args)
			want, _ := commands.ParseInvocation(strings.Replace(tc.cmd, "第2页", fmt.Sprintf("第%d页", page), 1))
			if !ok || actual.Policy().Effect != commands.EffectRead || actual.CanonicalCommand() != want.CanonicalCommand() {
				t.Errorf("%q => %v, want %v", tc.cmd, args, want.Args)
			}
		}
	}
}

func TestQuotedHomeworkDetailUsesTheAcceptedListAfterRestart(t *testing.T) {
	var reads atomic.Int32
	chat := newCardConversation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/homeworks" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(400)
			return
		}
		row := func(name string) map[string]any {
			return map[string]any{"id": name, "title": name, "submissionDueAt": "2099-01-01T12:00:00Z", "completionRequired": true}
		}
		rows := []map[string]any{row("first")}
		n := reads.Add(1)
		if n > 1 {
			rows = append(rows, row("replacement"))
		}
		if n < 4 {
			rows = append(rows, row("original"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": rows, "pagination": map[string]int{"page": 1, "totalPages": 1}})
	})
	if got := chat.turn(t, "list", "作业", ""); !strings.Contains(got, "查看1") {
		t.Fatal(got)
	}
	chat.reopen(t)
	for _, tt := range []struct{ msg, quote string }{{"作业2", "missing"}, {"查看3", "list"}, {"待办2", "list"}} {
		if got := chat.turn(t, "invalid-"+tt.msg, tt.msg, tt.quote); !strings.Contains(got, "序号") || reads.Load() != 1 {
			t.Fatalf("%s changed target: %s", tt.msg, got)
		}
	}
	for _, msg := range []string{"查看2", "作业2"} {
		if got := chat.turn(t, "detail-"+msg, msg, "list"); !strings.Contains(got, "original") || strings.Contains(got, "replacement") {
			t.Fatalf("%s => %s", msg, got)
		}
	}
	if got := chat.turn(t, "removed", "详情2", "list"); !strings.Contains(got, "作业") || strings.Contains(got, "replacement") {
		t.Fatal(got)
	}
}
