package commands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/textutil"
)

func withAgendaRand(t *testing.T, value float64) {
	t.Helper()
	old := agendaRandFloat
	agendaRandFloat = func() float64 { return value }
	t.Cleanup(func() { agendaRandFloat = old })
}

func TestAgendaDateParsesSupportedForms(t *testing.T) {
	base := time.Date(2026, 9, 18, 10, 0, 0, 0, lifedata.ChinaLocation())
	tests := []struct {
		args []string
		want string
		ok   bool
	}{
		{nil, "2026-09-18", true},
		{[]string{"今天"}, "2026-09-18", true},
		{[]string{"今日"}, "2026-09-18", true},
		{[]string{"明天"}, "2026-09-19", true},
		{[]string{"后天"}, "2026-09-20", true},
		{[]string{"9-20"}, "2026-09-20", true},
		{[]string{"9月20日"}, "2026-09-20", true},
		{[]string{"2026-09-20"}, "2026-09-20", true},
		{[]string{"概览"}, "", false},
		{[]string{"9-20", "多余"}, "", false},
	}
	for _, test := range tests {
		got, ok := agendaDate(test.args, base)
		if ok != test.ok {
			t.Fatalf("agendaDate(%v) ok = %v, want %v", test.args, ok, test.ok)
		}
		if ok && got.Format("2006-01-02") != test.want {
			t.Fatalf("agendaDate(%v) = %s, want %s", test.args, got.Format("2006-01-02"), test.want)
		}
	}
}

func TestAgendaRecoversOnlyTheInterruptedPage(t *testing.T) {
	withAgendaRand(t, 1)
	const date = "2027-01-01"
	var requests []string
	var guard sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		guard.Lock()
		defer guard.Unlock()
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/calendar/events" ||
			q.Get("dateFrom") != date || q.Get("dateTo") != date {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		page := q.Get("page")
		requests = append(requests, page)
		switch {
		case page == "1":
			_, _ = w.Write([]byte(`{"data":[{"id":"first","type":"schedule","title":"数学分析","at":"2027-01-01T14:00:00+08:00"}],"pagination":{"page":1,"pageSize":1,"total":2,"totalPages":2}}`))
		case page == "2" && len(requests) == 2:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
		case page == "2":
			_, _ = w.Write([]byte(`{"data":[{"id":"second","type":"todo_due","title":"归还图书","at":"2027-01-01T18:00:00+08:00"}],"pagination":{"page":2,"pageSize":1,"total":2,"totalPages":2}}`))
		default:
			t.Errorf("unexpected page %q", page)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	owner := testIdentity()
	result, handled := testAuthedHandler(t, server, owner).HandleOutcome(t.Context(), Input{Identity: owner, Text: "日程 " + date})
	guard.Lock()
	defer guard.Unlock()
	if !handled || result.Response.Image == nil || !slices.Equal(requests, []string{"1", "2", "2"}) {
		t.Fatalf("requests %v, reply %q", requests, result.Response.Text)
	}
	for _, item := range []string{"数学分析", "归还图书"} {
		if strings.Count(result.Response.Text, item) != 1 || strings.Count(result.Response.Image.AltText, item) != 1 {
			t.Fatalf("expected %q once in the reported agenda and its text alternative: %q", item, result.Response.Text)
		}
	}
}

func TestAgendaDeadlineGuidanceUsesTheActionLists(t *testing.T) {
	withAgendaRand(t, 1)
	// Each deadline is the only one on this date but number 2 in its list.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write %s %s", r.Method, r.URL)
			http.Error(w, "read only", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/api/workspace/calendar/events":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"homework-h-b","type":"homework_due","title":"实验报告","at":"2027-01-01T17:00:00+08:00","target":{"kind":"homework","id":"h-b"}},
				{"id":"todo-t-b","type":"todo_due","title":"归还图书","at":"2027-01-01T18:00:00+08:00","target":{"kind":"todo","id":"t-b"}}
			],"pagination":{"page":1,"pageSize":100,"total":2,"totalPages":1}}`))
		case "/api/workspace/todos":
			_, _ = w.Write([]byte(`{"todos":[{"id":"t-a","title":"复习"},{"id":"t-b","title":"归还图书","dueAt":"2027-01-01T18:00:00+08:00"}]}`))
		case "/api/workspace/homeworks":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"h-a","title":"练习","completionRequired":true,"submissionDueAt":"2026-12-31T17:00:00+08:00"},
				{"id":"h-b","title":"实验报告","completionRequired":true,"submissionDueAt":"2027-01-01T17:00:00+08:00"}
			],"pagination":{"page":1,"totalPages":1}}`))
		default:
			t.Errorf("unexpected read %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	agenda, ok := h.HandleResponse(t.Context(), Input{Text: "日程 2027-01-01", Identity: ident})
	if !ok || agenda.Image == nil {
		t.Fatal("expected a daily calendar with a fallback")
	}
	guide, ok := h.Handle(t.Context(), Input{Identity: ident, Text: "帮助 日程"})
	if !ok {
		t.Fatal("expected agenda help")
	}
	for _, tc := range []struct{ topic, title, id string }{
		{"作业", "实验报告", "h-b"}, {"待办", "归还图书", "t-b"},
	} {
		command := "全部" + tc.topic
		for _, line := range []string{textutil.PlainMonospace(agenda.Text), agenda.Image.RichText, agenda.Image.AltText} {
			if strings.Contains(line, "1.") || strings.Contains(line, tc.id) || !strings.Contains(line, tc.title) || !strings.Contains(line, command) {
				t.Errorf("expected %s guidance without daily numbers or IDs: %q", command, line)
			}
		}
		help, ok := h.Handle(t.Context(), Input{Identity: ident, Text: "帮助 " + tc.topic})
		if !ok || !strings.Contains(help, command) || !strings.Contains(guide, command) {
			t.Errorf("missing %q in help", command)
		}
		list, ok := h.HandleResponse(t.Context(), Input{Identity: ident, Text: command})
		data, _ := list.Data.(map[string]any)
		items, _ := data["items"].([]map[string]any)
		if !ok || len(items) != 2 || items[1]["number"] != 2 || items[1]["id"] != tc.id ||
			!strings.Contains(textutil.PlainMonospace(list.Text), "2.") {
			t.Fatalf("%q did not locate the item at 2: %q", command, list.Text)
		}
		input := Input{Text: tc.topic + " 完成 2", Identity: ident}
		inv := ParseCommand(input.Text).Invocation
		desc, err := h.DescribeInvocation(t.Context(), input, inv.ID(), inv.Args)
		if err != nil || desc.Receipt == nil || len(desc.Invocation.Args) != 2 || desc.Invocation.Args[1] != "id:"+tc.id {
			t.Errorf("%q preview did not select %s: %v", input.Text, tc.id, err)
		}
	}
}

func TestAgendaListHintsRemainPrivate(t *testing.T) {
	group := testIdentity()
	group.ConversationType = "group"
	for _, command := range []string{"日程", "作业 全部", "待办 全部"} {
		text, ok := (Handler{}).Handle(t.Context(), Input{Identity: group, Text: command})
		if !ok || !strings.Contains(text, "请私聊") {
			t.Errorf("%q in group: %q", command, text)
		}
	}
}

func TestAgendaGroupsAllEventTypes(t *testing.T) {
	withAgendaRand(t, 0.99) // 不触发链接追加
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/calendar/events" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("dateFrom") == "" || q.Get("dateFrom") != q.Get("dateTo") || q.Get("pageSize") != "100" {
			t.Fatalf("query = %s", q.Encode())
		}
		_, _ = w.Write([]byte(`{"data":[
			{"id":"s1","type":"schedule","at":"2026-09-18T09:50:00+08:00","endsAt":"2026-09-18T11:25:00+08:00","title":"计算机导论","location":"3A101"},
			{"id":"e1","type":"exam","at":"2026-09-18T14:30:00+08:00","endsAt":"2026-09-18T16:30:00+08:00","title":"数学分析","location":"GT-B112"},
			{"id":"h1","type":"homework_due","at":"2026-09-18T23:59:00+08:00","title":"作业一"},
			{"id":"t1","type":"todo_due","at":"2026-09-18T18:00:00+08:00","title":"写报告"},
			{"id":"y1","type":"young_event","at":"2026-09-18T10:00:00+08:00","title":"讲座","location":"东区"}
		],"pagination":{"page":1,"pageSize":100,"total":5,"totalPages":1}}`))
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "日程 今天", Identity: ident})
	if !ok {
		t.Fatalf("not handled: %q", reply)
	}
	reply = textutil.PlainMonospace(reply)
	for _, want := range []string{"课程 (1)：", "计算机导论", "09:50", "3A101", "考试 (1)：", "数学分析", "作业截止 (1)：", "作业一", "待办截止 (1)：", "写报告", "第二课堂 (1)：", "讲座", "东区"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q: %q", want, reply)
		}
	}
	if strings.Contains(reply, "youngId") || strings.Contains(reply, "日历订阅链接") {
		t.Fatalf("unexpected content: %q", reply)
	}
	// 分组顺序：课程在考试前，考试在作业截止前
	if strings.Index(reply, "课程 (1)：") > strings.Index(reply, "考试 (1)：") ||
		strings.Index(reply, "考试 (1)：") > strings.Index(reply, "作业截止 (1)：") {
		t.Fatalf("group order wrong: %q", reply)
	}
}

func TestAgendaOvernightBoundsAreRelativeToTheSelectedShanghaiDay(t *testing.T) {
	day := time.Date(2027, 1, 1, 12, 0, 0, 0, lifedata.ChinaLocation())
	for _, tc := range []struct {
		kind, start, end, want string
	}{
		{"exam", "2026-12-31T15:00:00Z", "2026-12-31T17:00:00Z", "前一天 23:00–当日 01:00"},
		{"exam", "2027-01-01T15:00:00Z", "2027-01-01T17:00:00Z", "23:00–次日 01:00"},
		{"exam", "2027-01-01T09:00:00+08:00", "", "09:00–…"},
		{"exam", "", "2027-01-01T06:30:00Z", "…–14:30"},
		{"todo_due", "2027-01-01T10:00:00Z", "", "18:00"},
		{"young_event", "2026-12-27T09:00:00+08:00", "2027-01-03T15:00:00+08:00", "2026-12-27 09:00–2027-01-03 15:00"},
	} {
		event := life.PersonalCalendarEvent{Type: tc.kind, At: tc.start, EndsAt: tc.end}
		if got := agendaTimeRange(day, event); got != tc.want {
			t.Errorf("%+v became %q, want %q", tc, got, tc.want)
		}
	}
}

func TestAgendaPreservesPublishedClocksAndSectionsInTextCardAndData(t *testing.T) {
	withAgendaRand(t, 0.99)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/calendar/events" || r.URL.Query().Get("dateFrom") != "2027-01-01" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":[
			{"id":"e1","type":"exam","at":"2027-01-01T00:00:00+08:00","hasTime":false,"title":"网络","sectionCode":"CS3001.01","location":"3A101"},
			{"id":"e2","type":"exam","at":"2027-01-01T00:00:00+08:00","hasTime":false,"endsAt":"2027-01-01T14:30:00+08:00","title":"网络","sectionCode":"CS3001.02","subscriptionKind":"teaching_assistant"},
			{"id":"e3","type":"exam","at":"2027-01-01T00:00:00+08:00","hasTime":true,"endsAt":"2027-01-01T00:45:00+08:00","title":"数学分析","location":"3A203"},
			{"id":"e4","type":"exam","at":"2027-01-01T08:30:00+08:00","title":"软件工程"}
		],"pagination":{"page":1,"pageSize":100,"total":4,"totalPages":1}}`))
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	reply, ok := h.HandleResponse(t.Context(), Input{Text: "日程 2027-01-01", Identity: ident})
	if !ok || reply.Image == nil {
		t.Fatalf("expected a calendar card, got %+v", reply)
	}
	for _, answer := range []string{textutil.PlainMonospace(reply.Text), reply.Image.RichText} {
		for _, want := range []string{"2027-01-01 日程", "00:00–00:45", "…–14:30", "08:30–…", "时间待定", "网络（助教）", "CS3001.01", "CS3001.02", "3A101"} {
			if !strings.Contains(answer, want) || strings.Count(answer, "00:00") != 1 {
				t.Fatalf("missing %q or unexpected midnight in %q", want, answer)
			}
		}
	}
	if !strings.Contains(reply.Image.RichText, "| 时间待定 | 1. 网络\u2029CS3001.01 | 3A101 |") ||
		!strings.Contains(reply.Image.RichText, "| 00:00–00:45 | 3. 数学分析 | 3A203 |") {
		t.Fatalf("misaligned calendar columns in %q", reply.Image.RichText)
	}
	raw, err := json.Marshal(reply.Data)
	if err != nil || !strings.Contains(string(raw), `"hasTime":false`) || !strings.Contains(string(raw), `"sectionCode":"CS3001.01"`) {
		t.Fatalf("calendar metadata missing from structured result %s, %v", raw, err)
	}
}

func TestAgendaEmptyDay(t *testing.T) {
	withAgendaRand(t, 0) // 即使掷中也不应追加链接
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/calendar/events" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"data":[],"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":0}}`))
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "日程", Identity: ident})
	if !ok || !strings.Contains(reply, "暂无安排") || strings.Contains(reply, "日历订阅链接") {
		t.Fatalf("reply = %q, ok = %v", reply, ok)
	}
}

func TestAgendaDoesNotPublishIncompleteDays(t *testing.T) {
	withAgendaRand(t, 0) // Even a selected link must wait for a complete day.
	for _, tc := range []struct {
		input string
		pages []string
	}{
		{"日程 2026-09-18", []string{
			`{"data":[],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`,
		}},
		{"calendar 2026-09-18", []string{
			`{"data":[{"id":"s1","title":"示例课程","type":"schedule"}],"pagination":{"page":1,"pageSize":1,"total":2,"totalPages":2}}`,
			`{"data":[],"pagination":{"page":2,"pageSize":1,"total":2,"totalPages":2}}`,
		}},
	} {
		t.Run(tc.input, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != "/api/workspace/calendar/events" || requests > len(tc.pages) {
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(tc.pages[requests-1]))
			}))
			defer server.Close()
			id := testIdentity()
			h := testAuthedHandler(t, server, id)
			out, ok := h.HandleOutcome(t.Context(), Input{Identity: id, Text: tc.input})
			reply := out.Response
			if !ok || out.Status != CapabilityOutcomeFailed || requests != len(tc.pages) ||
				reply.Data != nil || reply.Image != nil || reply.Text != "日程查不到。\n服务暂时不可用，请稍后再试。" {
				t.Fatalf("requests = %d, outcome = %+v", requests, out)
			}
		})
	}
}

func TestAgendaAppendsCalendarLinkWhenDiceHits(t *testing.T) {
	withAgendaRand(t, 0) // 必中（0 < 1/16）
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspace/calendar/events":
			_, _ = w.Write([]byte(`{"data":[{"id":"t1","type":"todo_due","at":"2026-09-18T18:00:00+08:00","title":"写报告"}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`))
		case "/api/workspace/subscriptions/current":
			_, _ = w.Write([]byte(`{"subscription":{"calendarUrl":"https://life.example/ical/test.ics"}}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "日程", Identity: ident})
	if !ok || !strings.Contains(reply, "写报告") || !strings.Contains(reply, "日历订阅链接：https://life.example/ical/test.ics") {
		t.Fatalf("reply = %q, ok = %v", reply, ok)
	}
	recent, err := handler.Store.RecentHandledInteractions(ctx, ident, 1)
	if err != nil {
		t.Fatal(err)
	}
	withoutLink := strings.Replace(reply, "日历订阅链接：https://life.example/ical/test.ics", "[私有日历订阅链接已发送]", 1)
	if len(recent) != 1 || recent[0].Reply != withoutLink {
		t.Fatal("the stored agenda summary must retain the schedule and use the calendar receipt")
	}
}

func TestAgendaLinkCommandShowsSubscriptionLink(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/subscriptions/current" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"subscription":{"calendarUrl":"https://life.example/ical/test.ics"}}`))
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "日程 链接", Identity: ident})
	if !ok || !strings.Contains(reply, "https://life.example/ical/test.ics") {
		t.Fatalf("reply = %q, ok = %v", reply, ok)
	}
}
