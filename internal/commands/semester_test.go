package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
)

func TestSemesterIDsStayStructuredAndLegacySubscriptionStillSelectsTerm(t *testing.T) {
	const term = `{"id":17,"jwId":461,"code":"202601","nameCn":"2026年秋季学期","startDate":"2026-08-30T16:00:00Z","endDate":"2027-01-23T15:59:59Z"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Errorf("expected anonymous GET for %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/catalog/semesters/current":
			_, _ = w.Write([]byte(term))
		case "/api/catalog/semesters":
			if r.URL.Query().Get("pageSize") != "100" || r.URL.Query().Get("page") != "1" {
				t.Errorf("list query = %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"data":[` + term + `],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`))
		case "/api/catalog/sections":
			if r.URL.Query().Get("semesterId") != "17" || r.URL.Query().Get("search") != "CONT5103P.01" {
				t.Errorf("section query = %s", r.URL.RawQuery)
			}
			section := academicTestSection(12, 17, "数学分析")
			section["code"] = "CONT5103P.01"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []any{section}, "pagination": map[string]int{"page": 1, "totalPages": 1, "total": 1, "pageSize": 100},
			})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	group := ident
	group.ConversationType = "group"
	for _, query := range []string{"学期", "学期 当前", "学期 列表 100", "list_semesters +100"} {
		out, ok := h.HandleOutcome(t.Context(), Input{Text: query, Identity: group})
		text := out.Response.Text
		if !ok || out.Status != CapabilityOutcomeSuccess || !strings.Contains(text, "2026年秋季学期") || strings.Contains(text, "学期 ID") ||
			!strings.Contains(text, "2026-08-31 至 2027-01-23") || strings.Contains(text, "461") {
			t.Fatalf("%q returned %q (%s)", query, text, out.Status)
		}
		data, err := json.Marshal(out.Response.Data)
		if err != nil || !strings.Contains(string(data), `"jwId":461`) || !strings.Contains(string(data), `"id":17`) {
			t.Fatalf("raw semester missing identifiers: %s (%v)", data, err)
		}
	}
	const command = "班级收藏 添加 CONT5103P.01 semester_id 17"
	if strings.Contains(h.helpFor(false, "订阅"), "semester_id") || strings.Contains(h.helpFor(true, "订阅"), command) {
		t.Fatal("internal semester identifiers should stay out of chat help")
	}
	if out, ok := h.HandleOutcome(t.Context(), Input{Text: command, Identity: group}); !ok || out.Status != CapabilityOutcomeForbidden {
		t.Fatalf("unexpected group action: %s", out.Status)
	}
	cmd, ok := h.parse(command)
	if !ok {
		t.Fatalf("could not parse %q", command)
	}
	desc, err := h.DescribeInvocation(t.Context(), Input{Identity: ident}, cmd.ID(), cmd.Args)
	if err != nil || desc.Receipt == nil || !strings.HasSuffix(desc.Invocation.CanonicalCommand(), " semester_id 17") {
		t.Fatalf("unexpected preview: %+v, err = %v", desc, err)
	}
}

func TestSemesterLabelAndDatesRequireUsableValues(t *testing.T) {
	for _, invalid := range []any{nil, float64(17.1), -1, 0, "2147483648", "17x"} {
		term := map[string]any{"id": invalid, "jwId": 461, "nameCn": "秋季\n学期"}
		if got := semesterLabel(term); got != "秋季 学期" {
			t.Errorf("semesterLabel(%v) = %q", invalid, got)
		}
	}
	for _, tc := range []struct{ start, end, want string }{
		{"2026-02-22T16:00:00Z", "", "2026-02-23 起"},
		{"invalid", "2027-01-23", "截至 2027-01-23"},
		{"", "", ""},
	} {
		if got := semesterDates(map[string]any{"startDate": tc.start, "endDate": tc.end}); got != tc.want {
			t.Errorf("semesterDates(%q, %q) = %q, want %q", tc.start, tc.end, got, tc.want)
		}
	}
}

func TestSemesterListRejectsInvalidCountWithReadableHelp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid count reached server: %s", r.URL)
		http.NotFound(w, r)
	}))
	defer server.Close()
	h := Handler{Life: life.NewClient(server.URL, server.Client())}
	for _, scope := range []string{"private", "group"} {
		in := Input{Identity: testIdentity()}
		in.Identity.ConversationType = scope
		for _, count := range []string{"0", "-1", "101", "1.1", "18446744073709551616"} {
			in.Text = "学期 列表 " + count
			out, ok := h.HandleOutcome(t.Context(), in)
			card := out.Response.Image
			if !ok || out.Status != CapabilityOutcomeInvalidInput || card == nil || card.Kind != "help" ||
				!strings.Contains(out.Response.Text, "1–100") || !strings.Contains(card.RichText, "学期 列表 10") || len([]rune(out.Response.Text)) > 90 {
				t.Fatalf("%s %q returned %s, %q", scope, in.Text, out.Status, out.Response.Text)
			}
			out, err := h.ExecuteCapability(t.Context(), in, CapabilityListSemesters, []string{count})
			if err != nil || out.Status != CapabilityOutcomeInvalidInput || !strings.Contains(out.Response.Text, "1–100") {
				t.Fatalf("structured list %q returned %s, %q (%v)", count, out.Status, out.Response.Text, err)
			}
		}
	}
}

func academicTestSection(id, semester int, name string) map[string]any {
	return map[string]any{
		"id": id, "jwId": id, "code": "001548." + strconv.Itoa(id),
		"semester": map[string]any{"id": semester, "nameCn": "2026秋"},
		"course":   map[string]any{"jwId": 1548, "code": "001548", "nameCn": name},
		"teachers": []any{map[string]any{"nameCn": "张老师"}},
		"campus":   map[string]any{"nameCn": "西区"},
		"exams":    []any{},
	}
}

func TestTeachingWeekMatchesScheduleBoundariesInShanghai(t *testing.T) {
	term := map[string]any{"nameCn": "2026年秋季学期", "startDate": "2026-08-30T16:00:00Z", "endDate": "2027-01-23T15:59:59Z"}
	for _, tc := range []struct{ utc, want string }{
		{"2026-08-30T15:59:59Z", "不在当前学期"},
		{"2026-08-30T16:00:00Z", "第 1 周\n08/30-09/05"},
		{"2026-09-05T15:59:59Z", "第 1 周\n08/30-09/05"},
		{"2026-09-05T16:00:00Z", "第 2 周\n09/06-09/12"},
		{"2027-01-23T15:59:59Z", "第 21 周"},
		{"2027-01-23T16:00:00Z", "不在当前学期"},
	} {
		now, err := time.Parse(time.RFC3339, tc.utc)
		if err != nil {
			t.Fatal(err)
		}
		if got := (Handler{}).currentTeachingWeek(t.Context(), term, now); !strings.Contains(got, tc.want) {
			t.Errorf("%s got %q want %q", tc.utc, got, tc.want)
		}
	}
	for _, unknown := range []map[string]any{nil, {}, {"startDate": "2026-08-31"}, {"startDate": "2026-09-10", "endDate": "2026-09-05"}} {
		if got := (Handler{}).currentTeachingWeek(t.Context(), unknown, time.Now()); strings.Contains(got, "第 ") {
			t.Errorf("invented a teaching week for %v: %s", unknown, got)
		}
	}
}
