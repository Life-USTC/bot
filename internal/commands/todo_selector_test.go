package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTodoShortListSelectors(t *testing.T) {
	todos := make([]map[string]any, 31)
	for i := range todos {
		todos[i] = map[string]any{"title": fmt.Sprintf("记录%d", i+1)}
	}
	todos[30] = map[string]any{"title": "归还图书", "priority": "high", "dueAt": "2026-12-13T23:59:59.999+08:00"}
	run := todoListCommand(t, todos)
	for _, command := range []string{
		"td before 2026-12-13", "待办 截止前 2026-12-13", "td dueBefore 2026-12-13",
		"td after 2026-12-13", "待办 截止后 2026-12-13", "td dueAfter 2026-12-13T15:59:59.999Z",
		"td after 2026-12-13 before 2026-12-13 high", "待办 截止后 2026-12-13 优先级 高",
		"td page 2", "待办 页 2", "待办 第2页", "td 2页", "待办 第２页", "待办 𝟸页",
	} {
		t.Run(command, func(t *testing.T) {
			reply := run(t, command, 1)
			if !strings.Contains(reply, "31.\t截止 12-13 23:59\t归还图书") || strings.Contains(reply, "记录") {
				t.Errorf("unexpected filtered reply %q", reply)
			}
		})
	}
}

func TestTodoShortListSelectorErrors(t *testing.T) {
	run := todoListCommand(t, nil)
	for _, tc := range []struct{ command, want string }{
		{"td before 2026-02-29", "日期格式"}, {"待办 截止后 2026-13-01", "日期格式"},
		{"td after 2026/06/10", "日期格式"}, {"td before", "缺少日期"},
		{"td after 2026-xx-xx", "日期格式"}, {"待办 截止后 2026年6月10日", "日期格式"},
		{"td before 2026-12-13 18:00", "T18:00"}, {"待办 截止后 2026-12-13 10:00:00+08:00", "T18:00"},
		{"td page", "缺少页码"}, {"待办 页", "缺少页码"}, {"待办 第0页", "页码"},
		{"td page -2", "页码"}, {"待办 页 abc", "页码"}, {"td -3页", "页码"},
		{"待办 1.5页", "页码"}, {"待办 第x页", "页码"}, {"待办 第2页 第3页", "一个页码"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			if reply := run(t, tc.command, 0); !strings.Contains(reply, tc.want) {
				t.Fatalf("got %q, want %q", reply, tc.want)
			}
		})
	}
}

func TestTodoShortListSelectorTitles(t *testing.T) {
	for _, tc := range []struct{ command, title string }{
		{"td after lunch", "after lunch"}, {"td before 2026-12-13 提交作业", "before 2026-12-13 提交作业"},
		{"待办 练习第2页", "练习第2页"}, {"td 网页", "网页"}, {"td 2D网页", "2D网页"},
		{"td get groceries", "get groceries"}, {"待办 添加 查看 id:示例", "查看 id:示例"},
		{"td add before 2026-12-13", "before 2026-12-13"}, {"待办 添加 第2页", "第2页"},
		{"td add page -3", "page -3"}, {"td page 2 写报告", "page 2 写报告"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			policy := ParseCommand(tc.command).Invocation.Policy()
			if policy.Effect != EffectWrite || policy.DataScope != DataScopeUserPrivate {
				t.Fatal(policy)
			}
			var writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.RequestURI() != "/api/workspace/todos" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				writes.Add(1)
				var body struct{ Title string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Title != tc.title {
					t.Errorf("body=%+v err=%v", body, err)
				}
				_, _ = w.Write([]byte(`{"id":"saved"}`))
			}))
			defer server.Close()
			ident := testIdentity()
			handler := testAuthedHandler(t, server, ident)
			reply, ok := handler.HandleResponse(t.Context(), Input{Identity: ident, Text: tc.command})
			if !ok || reply.Text != "已加待办："+tc.title || reply.Image != nil {
				t.Fatalf("got %q (handled=%t, image=%t)", reply.Text, ok, reply.Image != nil)
			}
			if writes.Load() != 1 {
				t.Fatalf("got %d creates, want 1", writes.Load())
			}
		})
	}
}
