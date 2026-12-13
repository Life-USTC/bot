package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Life-USTC/Bot/internal/textutil"
)

func todoListCommand(t *testing.T, todos []map[string]any) func(*testing.T, string, int32) string {
	t.Helper()
	for i, todo := range todos {
		if _, ok := todo["id"]; !ok {
			todo["id"] = fmt.Sprintf("task-%d", i+1)
		}
	}
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/workspace/todos?limit=200" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reads.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"todos": todos})
	}))
	t.Cleanup(server.Close)
	ident := testIdentity()
	handler := testAuthedHandler(t, server, ident)
	return func(t *testing.T, command string, wantReads int32) string {
		t.Helper()
		policy := ParseCommand(command).Invocation.Policy()
		if policy.Effect != EffectRead || policy.DataScope != DataScopeUserPrivate {
			t.Fatalf("%q policy=%+v", command, policy)
		}
		before := reads.Load()
		reply, ok := handler.Handle(t.Context(), Input{Text: command, Identity: ident})
		if got := reads.Load() - before; !ok || got != wantReads {
			t.Fatalf("%q handled=%v, reads=%d, want %d, reply=%q", command, ok, got, wantReads, reply)
		}
		return textutil.PlainMonospace(reply)
	}
}

func TestTodoDeadlineCommands(t *testing.T) {
	todos := []map[string]any{
		{"title": "前一天", "dueAt": "2026-12-12T15:59:59.999Z", "priority": "low"},
		{"title": "零点", "dueAt": "2026-12-12T16:00:00Z", "priority": "high"},
		{"title": "白天", "dueAt": "2026-12-13T10:00:00+08:00", "priority": "low"},
		{"title": "已办", "dueAt": "2026-12-13T11:00:00+08:00", "priority": "high", "completed": true},
		{"title": "夜间", "dueAt": "2026-12-13T23:59:59.999+08:00", "priority": "high"},
		{"title": "次日", "dueAt": "2026-12-13T16:00:00Z", "priority": "high"},
		{"title": "未定", "priority": "high"},
	}
	run := todoListCommand(t, todos)
	for _, tc := range []struct {
		command string
		want    []int
	}{
		{"td list after 2026-12-13 before 2026-12-13", []int{2, 3, 5}},
		{"待办 列表 截止后 2026-12-13 截止前 2026-12-13", []int{2, 3, 5}},
		{"td high before 2026-12-13", []int{2, 5}},
		{"待办 高 全部 截止前 2026-12-13 截止后 2026-12-13", []int{2, 4, 5}},
		{"td high completed after 2026-12-13", []int{4}},
		{"td list priority low after 2026-12-13", []int{3}},
		{"td list after 2026-12-12T11:00:00-05:00 before 2026-12-13T02:00:00Z", []int{2}},
		{"td high after 2026-12-13T15:59:59.999Z before 2026-12-14T00:00:00+08:00", []int{5}},
		{"td list after 2026-12-13T10:00 before 2026-12-13T23:59:59.999+08:00", []int{3}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			reply := run(t, tc.command, 1)
			var got []int
			for i, item := range todos {
				if strings.Contains(reply, item["title"].(string)) {
					got = append(got, i+1)
					if !strings.Contains(reply, fmt.Sprintf("\n%d. ", i+1)) {
						t.Errorf("lost global number %d in %q", i+1, reply)
					}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got tasks %v, want %v in %q", got, tc.want, reply)
			}
		})
	}
}

func TestTodoDeadlineErrorsBeforeReads(t *testing.T) {
	run := todoListCommand(t, nil)
	for _, tc := range []struct{ command, want string }{
		{"td high after 2026-02-29", "截止后日期格式"},
		{"待办 列表 截止前 2026-04-31", "截止前日期格式"},
		{"td high before", "缺少日期"},
		{"td high after 2026-12-14 before 2026-12-13", "时间范围"},
		{"td list after 2026-12-13T08:00:00+08:00 before 2026-12-13T00:00:00Z", "时间范围"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			if reply := run(t, tc.command, 0); !strings.Contains(reply, tc.want) {
				t.Fatalf("want %q in %q", tc.want, reply)
			}
		})
	}
}

func TestTodoDeadlinePaginationKeepsCalendarDates(t *testing.T) {
	todos := []map[string]any{{"title": "前一天", "dueAt": "2026-12-12T12:00:00Z", "priority": "high"}}
	for i := 1; i <= 31; i++ {
		todos = append(todos, map[string]any{
			"title": fmt.Sprintf("作业%d", i), "dueAt": "2026-12-13T23:59:59.999+08:00",
			"priority": "high", "completed": i%2 == 0,
		})
	}
	run := todoListCommand(t, todos)
	first := run(t, "td high all after 2026-12-13 before 2026-12-13", 1)
	next := "待办 列表 全部 优先级 高 截止前 2026-12-13 截止后 2026-12-13 第2页"
	if !strings.Contains(first, next) || strings.Contains(first, "作业31") {
		t.Fatalf("unexpected first page %q", first)
	}
	if last := run(t, next, 1); !strings.Contains(last, "32.\t截止 12-13 23:59\t作业31") || strings.Contains(last, "作业30") {
		t.Fatalf("unexpected last page %q", last)
	}
}
