package commands

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
)

func TestSectionMeetingsKeepShanghaiDatesAndChronologicalOrder(t *testing.T) {
	section := map[string]any{"code": "CS3001.01", "course": map[string]any{"namePrimary": "计算机网络"}}
	rows := []map[string]any{
		{"id": 4, "weekday": 3, "startTime": "19:00", "customPlace": "东区 活动中心"},
		{"id": 3, "date": "2027-01-04T08:00:00+08:00", "startTime": "08:30", "endTime": "10:10", "room": map[string]any{"namePrimary": "西区 教学楼"}},
		{"id": 2, "date": "2026-12-13T16:00:00Z", "startTime": "23:00", "endTime": "00:00", "customPlace": "校外"},
		{"id": 1, "date": "2026-12-14T08:00:00+08:00", "startTime": "09:45", "endTime": "11:20"},
	}
	for _, row := range rows {
		row["section"] = section
	}
	lines, ordered := sectionMeetingLines(rows)
	text := strings.Join(lines, "\n")
	for _, want := range []string{"计算机网络 · CS3001.01", "2026-12-14 周一", "23:00–00:00 (+1) · 校外", "2027-01-04 周一", "西区 教学楼", "日期待定", "周三 · 19:00–…"} {
		if strings.Count(text, want) != 1 {
			t.Errorf("expected %q once in %s", want, text)
		}
	}
	if len(ordered) != len(rows) || strings.Index(text, "09:45") > strings.Index(text, "23:00") {
		t.Fatalf("meeting order or count changed: %s", text)
	}
	for i, row := range ordered {
		if row["id"] != i+1 {
			t.Errorf("position %d in model data has meeting %v", i, row["id"])
		}
	}
}

func TestWeekListsUnassignedMeetingOnce(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/schedules" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"schedules":[
			{"date":"2026-12-13T16:00:00Z","startTime":"09:45","endTime":"11:20","section":{"course":{"namePrimary":"计算机网络"}}},
			{"date":null,"weekday":3,"startTime":"14:00","endTime":"15:35","customPlace":"东区 活动中心","section":{"course":{"namePrimary":"大学英语"}}}
		]}`)
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	response, ok := h.HandleResponse(t.Context(), Input{Text: "课表 2026.12.14", Identity: ident})
	if !ok || response.Image == nil {
		t.Fatalf("missing schedule response: %q", response.Text)
	}
	for _, reply := range []string{response.Text, response.Image.RichText} {
		for _, want := range []string{"周一 12-14", "计算机网络", "日期待定", "周三 · 大学英语", "东区 活动中心"} {
			if strings.Count(reply, want) != 1 {
				t.Errorf("expected %q once in %q", want, reply)
			}
		}
		if strings.Contains(reply, "没有课") {
			t.Errorf("uncertain day declared empty: %s", reply)
		}
	}
}

func TestNextClassRangeCrossesNewYear(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if r.URL.Path != "/api/workspace/schedules" || q.Get("dateFrom") != "2026-12-30T16:00:00Z" || q.Get("dateTo") != "2027-01-07T15:59:59Z" || q.Get("limit") != "8" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"schedules":[
			{"date":"2027-01-02T08:00:00+08:00","startTime":"09:30","section":{"course":{"namePrimary":"后天"}}},
			{"date":"2026-12-31T08:00:00+08:00","startTime":"23:00","section":{"course":{"namePrimary":"已结束"}}},
			{"date":"2026-12-31T16:00:00Z","startTime":"00:00","endTime":"01:00","section":{"course":{"namePrimary":"新年第一课"}}}
		]}`)
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	h.execution = &capabilityExecutionState{}
	now := time.Date(2026, 12, 31, 15, 30, 0, 0, time.UTC)
	reply := h.nextClassAt(t.Context(), ident, now)
	data, ok := h.execution.data.(map[string]any)
	if calls.Load() != 1 || !strings.Contains(reply, "明天下一节") || !strings.Contains(reply, "新年第一课") || !ok || data["date"] != "2027-01-01" {
		t.Fatalf("requests=%d, reply=%q, data=%v", calls.Load(), reply, data)
	}
}

func TestNextClassDoesNotMistakeAFullPastPageForAnEmptyWeek(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			past := `{"date":"2026-12-14T08:00:00+08:00","startTime":"09:00"}`
			_, _ = io.WriteString(w, `{"schedules":[`+strings.Repeat(past+",", 7)+past+`]}`)
			return
		}
		if r.URL.Query().Get("limit") != "300" {
			t.Errorf("expected a full daily read, got %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"schedules":[{"date":"2026-12-14T08:00:00+08:00","startTime":"10:00","section":{"course":{"namePrimary":"现在开课"}}}]}`)
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	reply := h.nextClassAt(t.Context(), ident, time.Date(2026, 12, 14, 10, 0, 0, 0, lifedata.ChinaLocation()))
	if calls.Load() != 2 || !strings.Contains(reply, "现在开课") {
		t.Fatalf("requests=%d reply=%q", calls.Load(), reply)
	}
}

func TestIncompleteSubscribedSchedulesDoNotLookEmpty(t *testing.T) {
	for _, test := range []struct {
		name, input, message string
	}{
		{"next", "下一节课", "下一节课查不到。\n服务暂时不可用，请稍后再试。"},
		{"day", "课表 今天", "课表查不到。\n服务暂时不可用，请稍后再试。"},
		{"week", "课表 2026.12.14", "课表查不到。\n服务暂时不可用，请稍后再试。"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/workspace/schedules":
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer access" {
						t.Errorf("unexpected timetable request: %s %s", r.Method, r.URL)
					}
					_, _ = io.WriteString(w, `{"message":"synthetic incomplete response"}`)
				case "/api/workspace/subscriptions/current":
					_, _ = io.WriteString(w, `{"subscription":{"sections":[{"id":305}]}}`)
				case "/api/catalog/semesters/current":
					_, _ = io.WriteString(w, `{"id":17}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
			}))
			defer fixture.Close()
			owner := testIdentity()
			result, handled := testAuthedHandler(t, fixture, owner).HandleOutcome(
				t.Context(), Input{Text: test.input, Identity: owner},
			)
			if !handled || result.Status != CapabilityOutcomeFailed ||
				result.Response.Text != test.message || result.Response.Data != nil ||
				calls.Load() != 1 {
				t.Fatalf("incomplete schedule: handled=%v status=%s reply=%q data=%v requests=%d",
					handled, result.Status, result.Response.Text, result.Response.Data, calls.Load())
			}
		})
	}
}

func TestNextClassOnlyFallsBackForAnUnavailableEndpoint(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch r.URL.Path {
				case "/api/workspace/schedules":
					http.Error(w, "unavailable", status)
				case "/api/workspace/subscriptions/current":
					_, _ = io.WriteString(w, `{"subscription":{"sections":[{"id":305}]}}`)
				case "/api/catalog/schedules":
					if r.URL.Query().Get("sectionId") != "305" {
						t.Errorf("unexpected request %s", r.URL)
					}
					_, _ = io.WriteString(w, `{"data":[{"date":"2026-12-14T08:00:00+08:00","startTime":"11:00","section":{"course":{"namePrimary":"线性代数"}}}]}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			}))
			defer server.Close()
			ident := testIdentity()
			h := testAuthedHandler(t, server, ident)
			reply := h.nextClassAt(t.Context(), ident, time.Date(2026, 12, 14, 10, 0, 0, 0, lifedata.ChinaLocation()))
			if status == http.StatusServiceUnavailable {
				if calls.Load() != 1 || !strings.Contains(reply, "下一节课查不到") {
					t.Fatalf("requests=%d reply=%s", calls.Load(), reply)
				}
			} else if calls.Load() != 3 || !strings.Contains(reply, "线性代数") {
				t.Fatalf("requests=%d reply=%s", calls.Load(), reply)
			}
		})
	}
}
