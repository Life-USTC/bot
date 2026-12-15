package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestYoungCommandHierarchyAndPrivacy(t *testing.T) {
	tests := []struct {
		input  string
		id     CapabilityID
		args   []string
		public bool
	}{
		{input: "第二课堂 主办方 查看 org-1", id: CapabilityYoungOrganizer, args: []string{"查看", "org-1"}, public: true},
		{input: "第二课堂 日历 周 2026-09-14 报名", id: CapabilityYoungCalendar, args: []string{"周", "2026-09-14", "报名"}, public: true},
		{input: "第二课堂 订阅 活动 event-1 开", id: CapabilityYoungSubscription, args: []string{"活动", "event-1", "开"}, public: false},
		{input: "第二课堂 收藏 活动 event-1 开", id: CapabilityYoungSubscription, args: []string{"活动", "event-1", "开"}, public: false},
		{input: "活动收藏 event-1 开", id: CapabilityYoungSubscription, args: []string{"event-1", "开"}, public: false},
		{input: "第二课堂 收藏 主办方 org-1 开", id: CapabilityYoungSubscription, args: []string{"主办方", "org-1", "开"}, public: false},
		{input: "主办方收藏 org-1 关", id: CapabilityYoungSubscription, args: []string{"主办方", "org-1", "关"}, public: false},
		{input: "第二课堂 订阅 关注 org-1 取关", id: CapabilityYoungSubscription, args: []string{"关注", "org-1", "取关"}, public: false},
		{input: "young_subscription organizer org-1 off", id: CapabilityYoungSubscription, args: []string{"organizer", "org-1", "off"}, public: false},
		{input: "第二课堂 通知 未读", id: CapabilityYoungNotification, args: []string{"未读"}, public: false},
		{input: "第二课堂 评论 event-1 回复 comment-1 好", id: CapabilityYoungComment, args: []string{"event-1", "回复", "comment-1", "好"}, public: false},
	}
	for _, test := range tests {
		inv, ok := ParseInvocation(test.input)
		if !ok || inv.ID() != test.id || strings.Join(inv.Args, " ") != strings.Join(test.args, " ") {
			t.Fatalf("ParseInvocation(%q) = %#v, ok=%v", test.input, inv, ok)
		}
		if (inv.Policy().DataScope == DataScopePublic) != test.public || sharedCommandAllowed(inv) != test.public {
			t.Fatalf("policy %q = %#v", test.input, inv.Policy())
		}
	}

}

func TestYoungCalendarBoundsUseShanghaiMondayAndMonth(t *testing.T) {
	loc := lifedata.ChinaLocation()
	sunday := time.Date(2026, 9, 20, 12, 0, 0, 0, loc)
	query, err := parseYoungCalendarQuery([]string{"周"}, sunday)
	if err != nil {
		t.Fatal(err)
	}
	from, to := youngCalendarBounds(query)
	if from != "2026-09-14" || to != "2026-09-20" {
		t.Fatalf("week bounds = %s..%s", from, to)
	}
	query, err = parseYoungCalendarQuery([]string{"月", "2026-02-11"}, sunday)
	if err != nil {
		t.Fatal(err)
	}
	from, to = youngCalendarBounds(query)
	if from != "2026-02-01" || to != "2026-02-28" {
		t.Fatalf("month bounds = %s..%s", from, to)
	}
}

func TestYoungCalendarCacheCrossesShanghaiBoundaries(t *testing.T) {
	type bounds struct{ from, to string }
	for _, test := range []struct {
		name, option, period, basis string
		midnight                    time.Time
		before, after               bounds
	}{
		{"day", "", "day", "activity", time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC),
			bounds{"2026-12-31", "2026-12-31"}, bounds{"2027-01-01", "2027-01-01"}},
		{"week", "周", "week", "activity", time.Date(2027, 1, 3, 16, 0, 0, 0, time.UTC),
			bounds{"2026-12-28", "2027-01-03"}, bounds{"2027-01-04", "2027-01-10"}},
		{"month", "月 报名", "month", "registration", time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC),
			bounds{"2026-12-01", "2026-12-31"}, bounds{"2027-01-01", "2027-01-31"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := make(chan bounds, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/api/catalog/young-events" ||
					query.Get("timeBasis") != test.basis || query.Get("page") != "1" ||
					r.Header.Get("Authorization") != "" {
					t.Errorf("unexpected public calendar request: %s %s", r.Method, r.URL.RequestURI())
				}
				window := bounds{query.Get("dateFrom"), query.Get("dateTo")}
				requests <- window
				_, _ = fmt.Fprintf(w, `{"data":[{"youngId":"fixture-%s","name":"测试活动 %s","startAt":"%sT10:00:00+08:00","applyStartAt":"%sT10:00:00+08:00"}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`,
					window.from, window.from, window.from, window.from)
			}))
			defer server.Close()
			database, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := database.Close(); err != nil {
					t.Error(err)
				}
			}()

			cache := NewPublicCommandCache(database, "young-calendar-midnight", 5*time.Minute, nil)
			now := test.midnight.Add(-time.Second)
			cache.now = func() time.Time { return now }
			handler := Handler{Life: life.NewClient(server.URL, server.Client()), PublicCache: cache}
			input := Input{
				Text:        "第二课堂 日历 " + test.option,
				Identity:    store.Identity{Platform: "test", UserID: "reader", ConversationType: "group", ConversationID: "public"},
				SuppressLog: true,
			}
			check := func(outcome CapabilityOutcome, anchor string, window bounds) {
				t.Helper()
				if outcome.Status != CapabilityOutcomeSuccess || !strings.Contains(outcome.Response.Text, window.from+" 至 "+window.to) ||
					!strings.Contains(outcome.Response.Text, "测试活动 "+window.from) || outcome.Response.Image != nil {
					t.Fatalf("calendar reply %q, status %s", outcome.Response.Text, outcome.Status)
				}
				var data struct {
					Date, DateFrom, DateTo, Period, TimeBasis string
				}
				encoded, err := json.Marshal(outcome.Response.Data)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &data); err != nil {
					t.Fatal(err)
				}
				if data.Date != anchor || data.DateFrom != window.from || data.DateTo != window.to ||
					data.Period != test.period || data.TimeBasis != test.basis {
					t.Fatalf("unexpected calendar data: %s", encoded)
				}
			}

			oldDate := now.In(lifedata.ChinaLocation()).Format(time.DateOnly)
			before, ok := handler.HandleOutcome(t.Context(), input)
			if !ok {
				t.Fatal("first public calendar command was unhandled")
			}
			check(before, oldDate, test.before)

			now = test.midnight.Add(time.Second)
			newDate := now.In(lifedata.ChinaLocation()).Format(time.DateOnly)
			after, err := handler.ExecuteCapability(t.Context(), input, CapabilityYoungCalendar, strings.Fields(test.option))
			if err != nil {
				t.Fatal(err)
			}
			check(after, newDate, test.after)
			repeated, ok := handler.HandleOutcome(t.Context(), input)
			if !ok || repeated.Response.Text != after.Response.Text {
				t.Fatalf("same-day calendar changed: %q", repeated.Response.Text)
			}
			check(repeated, newDate, test.after)
			input.Text += " " + oldDate
			explicit, ok := handler.HandleOutcome(t.Context(), input)
			if !ok || explicit.Response.Text != before.Response.Text {
				t.Fatalf("explicit date changed: %q", explicit.Response.Text)
			}
			check(explicit, oldDate, test.before)

			if len(requests) != 2 {
				t.Fatalf("got %d upstream requests, want only one per date", len(requests))
			}
			if first, last := <-requests, <-requests; first != test.before || last != test.after {
				t.Fatalf("outgoing calendar bounds were %v and %v", first, last)
			}
			t.Logf("before:\n%s\nafter:\n%s", before.Response.Text, after.Response.Text)
		})
	}
}

func TestYoungSubscriptionReminderOptionsDoNotForceOtherReminders(t *testing.T) {
	query, err := parseYoungSubscriptionArgs([]string{"活动", "event-1", "开", "报名提醒", "关", "开始提醒=开"})
	if err != nil {
		t.Fatal(err)
	}
	if query.Action != "set" || query.RemindSignup == nil || *query.RemindSignup || query.RemindDeadline != nil || query.RemindStart == nil || !*query.RemindStart {
		t.Fatalf("query = %#v", query)
	}
	query, err = parseYoungSubscriptionArgs([]string{"活动", "event-1", "关"})
	if err != nil {
		t.Fatal(err)
	}
	if query.RemindSignup != nil || query.RemindDeadline != nil || query.RemindStart != nil {
		t.Fatalf("unsubscribe unexpectedly changed reminders: %#v", query)
	}
}

func TestYoungSourceShowsCampusTimeAndLocalizesMissingOrOldData(t *testing.T) {
	const unknown = "同步状态未知，请以校方第二课堂为准。"
	const stale = "活动信息可能已过期，请以校方第二课堂为准。"
	for _, tc := range []struct {
		source map[string]any
		want   string
	}{
		{nil, ""},
		{map[string]any{"status": "", "lastSyncedAt": nil}, ""},
		{map[string]any{"status": "fresh", "lastSyncedAt": "2026-12-31T16:08:00Z"}, "上次同步（北京时间）：2027-01-01 00:08"},
		{map[string]any{"status": "stale", "lastSyncedAt": "2027-01-01T00:08:00+08:00"}, "上次同步（北京时间）：2027-01-01 00:08\n" + stale},
		{map[string]any{"status": "stale"}, stale},
		{map[string]any{"status": "unknown", "lastSyncedAt": nil}, unknown},
		{map[string]any{"status": "fresh", "lastSyncedAt": "invalid"}, unknown},
		{map[string]any{"status": "fresh", "lastSyncedAt": "2026-12-31"}, unknown},
		{map[string]any{"status": "unsupported"}, unknown},
	} {
		if got := formatYoungSource(tc.source); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestYoungCalendarGroupsShanghaiDatesAndShowsSourceAndUnknowns(t *testing.T) {
	start := time.Date(2026, 9, 15, 1, 0, 0, 0, time.UTC)
	collection := life.YoungEventCollection{
		Data: []life.YoungEvent{
			{YoungID: "event-1", Name: "上海日期活动", StartAt: &start},
			{YoungID: "event-2", Name: "未知日期活动", DateUnknown: true},
		},
		UnknownDateCount: 2,
		Source:           map[string]any{"status": "stale", "lastSyncedAt": "2026-09-14T10:00:00+08:00"},
	}
	reply := formatYoungCalendar(collection, "2026-09-14", "2026-09-20", "activity", func(id string) string { return "https://life.test/" + id })
	for _, want := range []string{"上次同步（北京时间）：2026-09-14 10:00", "活动信息可能已过期", "2026-09-15：", "上海日期活动", "日期待核实（2）", "第二课堂 列表 日期未知", "未知日期活动"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("calendar missing %q: %s", want, reply)
		}
	}
}

func TestYoungSubscriptionCommandControlsReminderFields(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/workspace/young-event-subscriptions/event-1" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer access" {
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["subscribed"] != true || body["remindSignup"] != false || body["remindStart"] != true {
			t.Fatalf("body = %#v", body)
		}
		if _, exists := body["remindDeadline"]; exists {
			t.Fatalf("unspecified deadline reminder was sent: %#v", body)
		}
		_, _ = w.Write([]byte(`{"youngId":"event-1","subscribed":true,"remindSignup":false,"remindDeadline":true,"remindStart":true}`))
	}))
	defer server.Close()
	handler := testAuthedHandler(t, server, ident)
	for _, form := range []string{"第二课堂 收藏 活动", "第二课堂 订阅 活动", "young_subscription event"} {
		reply, ok := handler.Handle(ctx, Input{Text: form + " event-1 开 报名提醒 关 开始提醒 开", Identity: ident})
		if !ok || !strings.Contains(reply, "活动收藏 event-1：已收藏") ||
			!strings.Contains(reply, "报名提醒：关") || !strings.Contains(reply, "开始提醒：开") {
			t.Fatalf("%s: reply=%q ok=%v", form, reply, ok)
		}
	}
}

func TestYoungOrganizerFavoriteUsesExistingPrivateSubscription(t *testing.T) {
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/workspace/young-organizer-subscriptions/org-1":
			var body struct {
				Subscribed bool `json:"subscribed"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode subscription request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(life.YoungOrganizerSubscription{OrganizerID: "org-1", Subscribed: body.Subscribed})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/young-organizer-subscriptions":
			_, _ = w.Write([]byte(`{"data":[{"organizerId":"org-1","createdAt":"2026-10-13T10:00:00Z","organizer":{"id":"org-1","name":"活动组委会"}}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`))
		default:
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	handler := testAuthedHandler(t, server, ident)
	for _, test := range []struct{ input, want string }{
		{"第二课堂 收藏 主办方 org-1 开", "主办方收藏 org-1：已收藏"},
		{"第二课堂 订阅 关注 org-1 关注", "主办方收藏 org-1：已收藏"},
		{"young_subscription organizer org-1 off", "主办方收藏 org-1：未收藏"},
		{"主办方收藏", "第二课堂主办方收藏：\n1. 活动组委会（org-1）"},
	} {
		out, ok := handler.HandleOutcome(t.Context(), Input{Text: test.input, Identity: ident})
		if !ok || out.Response.Text != test.want {
			t.Fatalf("%q: reply=%q ok=%v", test.input, out.Response.Text, ok)
		}
		if test.input == "主办方收藏" {
			data, err := json.Marshal(out.Response.Data)
			if err != nil || !strings.Contains(string(data), `"subscribed":true`) {
				t.Fatalf("favorite missing confirmed state: %s (%v)", data, err)
			}
		}
	}
}

func TestYoungCalendarFetchesAllPagesAndDisplaysMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/young-events" || r.URL.Query().Get("dateFrom") != "2026-09-14" || r.URL.Query().Get("dateTo") != "2026-09-20" || r.URL.Query().Get("timeBasis") != "activity" || r.URL.Query().Get("pageSize") != "100" {
			t.Fatalf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		page := r.URL.Query().Get("page")
		if page == "1" {
			_, _ = w.Write([]byte(`{"data":[{"youngId":"event-1","name":"周一活动","startAt":"2026-09-14T10:00:00+08:00","endAt":null,"applyStartAt":null,"applyEndAt":null,"dateUnknown":false}],"pagination":{"page":1,"pageSize":100,"total":2,"totalPages":2},"meta":{"unknownDateCount":1,"source":{"status":"fresh","lastSyncedAt":"2026-09-14T08:00:00+08:00"}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"youngId":"event-2","name":"周二活动","startAt":"2026-09-15T10:00:00+08:00","endAt":null,"applyStartAt":null,"applyEndAt":null,"dateUnknown":false}],"pagination":{"page":2,"pageSize":100,"total":2,"totalPages":2},"meta":{"unknownDateCount":1,"source":{"status":"fresh","lastSyncedAt":"2026-09-14T08:00:00+08:00"}}}`))
	}))
	defer server.Close()
	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	reply, ok := handler.Handle(context.Background(), Input{Text: "第二课堂 日历 周 2026-09-14", Identity: store.Identity{Platform: "test", UserID: "group", ConversationType: "group", ConversationID: "group"}})
	if !ok {
		t.Fatal("calendar command was not handled")
	}
	for _, want := range []string{"2026-09-14：", "周一活动", "2026-09-15：", "周二活动", "上次同步（北京时间）：2026-09-14 08:00", "日期待核实（1）"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q: %s", want, reply)
		}
	}
}

func TestYoungCommentListDisplaysActionableIDs(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/community/comments" || r.URL.Query().Get("targetType") != "young-event" || r.URL.Query().Get("youngId") != "event-1" {
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"comment-1","body":"可以一起参加"}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`))
	}))
	defer server.Close()
	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "第二课堂 评论 event-1", Identity: ident})
	if !ok || !strings.Contains(reply, "commentId：comment-1") || !strings.Contains(reply, "可以一起参加") {
		t.Fatalf("reply=%q ok=%v", reply, ok)
	}
}

func TestYoungCommentListDisplaysChildrenAndDeletedPlaceholders(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/community/comments" || r.URL.Query().Get("targetType") != "young-event" || r.URL.Query().Get("youngId") != "event-1" {
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"comment-1","body":"根评论","replies":[{"id":"comment-2","parentId":"comment-1","body":"回复内容","replies":[]},{"id":"comment-3","parentId":"comment-1","status":"deleted","deletedAt":"2026-09-15T10:00:00+08:00","body":"","replies":[]}]}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`))
	}))
	defer server.Close()
	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "第二课堂 评论 event-1", Identity: ident})
	if !ok {
		t.Fatalf("comment list was not handled: %q", reply)
	}
	for _, want := range []string{
		"commentId：comment-1 根评论",
		"commentId：comment-2 parentId：comment-1 回复内容",
		"commentId：comment-3 parentId：comment-1 （评论已删除）",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q: %s", want, reply)
		}
	}
}

func TestOrganizerSignupListCountDoesNotClaimOngoingEvents(t *testing.T) {
	const organizer = `{"id":"org-1","name":"社团","activeCount":2,"upcomingCount":3,"historyCount":4}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("public organizer command sent credentials")
		}
		switch r.URL.Path {
		case "/api/catalog/young-organizers":
			_, _ = w.Write([]byte(`{"data":[` + organizer + `],"pagination":{"page":1,"totalPages":1}}`))
		case "/api/catalog/young-organizers/org-1":
			_, _ = w.Write([]byte(organizer))
		case "/api/catalog/young-events":
			_, _ = w.Write([]byte(`{"data":[],"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":1}}`))
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	for _, command := range []string{"第二课堂 主办方", "第二课堂 主办方 查看 org-1"} {
		reply, ok := handler.Handle(t.Context(), Input{Text: command})
		if !ok || !strings.Contains(reply, "报名列表 2") || strings.Contains(reply, "进行中") || strings.Contains(reply, "报名中") {
			t.Errorf("%q gave %q", command, reply)
		}
	}
}
