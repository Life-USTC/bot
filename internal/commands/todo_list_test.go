package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Life-USTC/Bot/internal/textutil"
)

// Two tasks share a title across the initial limit. Only the later one has
// high priority. The 32 completed tasks fill a second display page.
func pagedTodoHandler(t *testing.T, mode string) (Handler, *atomic.Int32) {
	t.Helper()
	rows := make([]map[string]any, 237)
	for i := range rows {
		rows[i] = map[string]any{"id": strconv.Itoa(i + 1), "title": fmt.Sprintf("作业 %d", i+1), "completed": i >= 205}
	}
	rows[0]["title"], rows[200]["title"], rows[200]["priority"] = "归还图书", "归还图书", "high"
	counts := map[string]int{"incomplete": 205, "completed": 32}
	writes := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodGet:
			writes.Add(1)
			if r.Method != http.MethodPatch || r.URL.Path != "/api/workspace/todos/201" {
				t.Errorf("unexpected write %s %s", r.Method, r.URL)
			}
			_, _ = w.Write([]byte(`{"success":true,"todo":{"id":"201","completed":true}}`))
		case r.URL.RawQuery == "limit=200":
			first := map[string]any{"todos": rows[:200]}
			if mode != "legacy" {
				first["counts"] = counts
			}
			_ = json.NewEncoder(w).Encode(first)
		case r.URL.RawQuery == "page=3&pageSize=100" && mode != "legacy":
			if mode == "failed" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": rows[200:], "meta": map[string]any{"counts": counts},
				"pagination": map[string]int{"page": 3, "pageSize": 100, "total": 237, "totalPages": 3},
			})
		default:
			t.Errorf("unexpected read %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	return testAuthedHandler(t, server, testIdentity()), writes
}

func TestTodoStructuredResultMatchesDisplayedPage(t *testing.T) {
	h, writes := pagedTodoHandler(t, "complete")
	for _, tc := range []struct {
		command                   string
		page, total, first, count int
	}{
		{"td", 1, 205, 1, 30},
		{"td high", 1, 1, 201, 1},
		{"待办 已完成 第2页", 2, 32, 236, 2},
		{"td all page 8", 8, 237, 211, 27},
	} {
		response, ok := h.HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: tc.command})
		data, _ := response.Data.(map[string]any)
		items, _ := data["items"].([]map[string]any)
		if !ok || data["operation"] != "list" || data["total"] != tc.total || data["page"] != tc.page || data["limited"] != false || len(items) != tc.count {
			t.Fatalf("%q: %s, page=%v, total=%v items=%d", tc.command, response.Text, data["page"], data["total"], len(items))
		}
		for i, row := range items {
			n := tc.first + i
			if row["number"] != n || row["id"] != strconv.Itoa(n) || !strings.Contains(textutil.PlainMonospace(response.Text), fmt.Sprintf("\n%d.", n)) {
				t.Errorf("%q: item %d = %v", tc.command, n, row)
			}
		}
	}
	if writes.Load() != 0 {
		t.Fatalf("reads issued %d writes", writes.Load())
	}
}

func TestTodoLegacyLimitDoesNotClaimLastPage(t *testing.T) {
	h, writes := pagedTodoHandler(t, "legacy")
	outcome, ok := h.HandleOutcome(t.Context(), Input{Identity: testIdentity(), Text: "td high page 2"})
	if !ok || outcome.Status != CapabilityOutcomeInvalidInput || !strings.Contains(outcome.Response.Text, "读取上限") ||
		strings.Contains(outcome.Response.Text, "最后一页") || outcome.Response.Data != nil || writes.Load() != 0 {
		t.Fatalf("outcome=%+v writes=%d", outcome, writes.Load())
	}
}

func TestTodoListCardsDistinguishMatchingTasksAndShortcuts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/workspace/todos?limit=200" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"todos":[
			{"id":"a","title":"归还图书","dueAt":"2026-12-12T16:00:00+08:00","completed":false},
			{"id":"b","title":"归还图书","dueAt":"2026-12-12T16:00:00+08:00","completed":true}
		]}`))
	}))
	defer server.Close()
	h := testAuthedHandler(t, server, testIdentity())
	read := func(command string) Response {
		t.Helper()
		reply, ok := h.HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: command})
		if !ok || reply.Image == nil {
			t.Fatalf("expected a list card for %q, got %q", command, reply.Text)
		}
		return reply
	}

	all := read("td all")
	plain := textutil.PlainMonospace(all.Text)
	if !strings.Contains(plain, "未完成：\n1.") || !strings.Contains(plain, "已完成：\n2.") {
		t.Errorf("missing state in text: %s", plain)
	}
	pending, finished, ok := strings.Cut(all.Image.RichText, "## 已完成")
	if !ok || !strings.Contains(pending, "## 未完成") || !strings.Contains(pending, "| 1 | 12-12 16:00 | 归还图书 |") ||
		!strings.Contains(finished, "| 2 | 12-12 16:00 | 归还图书 |") {
		t.Errorf("missing state in card: %s", all.Image.RichText)
	}
	data, _ := all.Data.(map[string]any)
	items, _ := data["items"].([]map[string]any)
	if len(items) != 2 || items[1]["number"] != 2 || items[1]["id"] != "b" || items[1]["title"] != "归还图书" || items[1]["completed"] != true {
		t.Errorf("unexpected structured items: %v", items)
	}
	for _, pair := range [][2]string{
		{"td before 2026-12-13", "td list before 2026-12-13"},
		{"待办 截止后 2026-12-12", "待办 列表 截止后 2026-12-12"},
		{"待办 第1页", "待办 列表 第1页"},
	} {
		short, full := read(pair[0]), read(pair[1])
		if short.Text != full.Text || short.Image.RichText != full.Image.RichText {
			t.Errorf("different presentations for %q and %q", pair[0], pair[1])
		}
	}
	empty, ok := h.HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: "td completed before 2026-12-01"})
	if !ok || empty.Image != nil || empty.Text != "没有已完成的待办。" {
		t.Errorf("empty filtered reply: %+v", empty)
	}
}

func TestTodoListCardsKeepStateAndReadLimitsOnLaterPages(t *testing.T) {
	for _, tc := range []struct {
		mode, command, heading, row string
	}{
		{"complete", "td all page 8", "## 已完成", "| 211 |  | 作业 211 |"},
		{"complete", "待办 已完成 第2页", "# 已完成的待办", "| 236 |  | 作业 236 |"},
		{"legacy", "td page 7", "已达到读取上限", "| 200 |  | 作业 200 |"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			h, writes := pagedTodoHandler(t, tc.mode)
			reply, ok := h.HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: tc.command})
			if !ok || reply.Image == nil || writes.Load() != 0 {
				t.Fatalf("reply=%s writes=%d", reply.Text, writes.Load())
			}
			if card := reply.Image.RichText; !strings.Contains(card, tc.heading) || !strings.Contains(card, tc.row) || !strings.Contains(card, "上一页") {
				t.Errorf("missing heading, task or page hint: %s", card)
			}
		})
	}
}

func TestTodoLaterPageConfirmationAndCompletion(t *testing.T) {
	h, writes := pagedTodoHandler(t, "complete")
	input := Input{Identity: testIdentity(), Text: "td done 201"}
	desc, err := h.DescribeInvocation(t.Context(), input, CapabilityTodo, []string{"done", "201"})
	if err != nil || desc.Receipt == nil || desc.Invocation.Args[1] != "id:201" || !strings.Contains(desc.Receipt.Subject, "归还图书") {
		t.Fatalf("description=%+v error=%v", desc, err)
	}
	outcome, ok := h.HandleOutcome(t.Context(), input)
	if !ok || outcome.Status != CapabilityOutcomeSuccess || writes.Load() != 1 {
		t.Fatalf("outcome=%+v writes=%d", outcome, writes.Load())
	}
}

func TestTodoIncompleteOrAmbiguousLookupStopsChanges(t *testing.T) {
	for _, mode := range []string{"complete", "legacy", "failed"} {
		t.Run(mode, func(t *testing.T) {
			h, writes := pagedTodoHandler(t, mode)
			target := "1"
			want := CapabilityOutcomeFailed
			if mode == "complete" {
				target = "归还图书"
				want = CapabilityOutcomeNotFound
			}
			for _, command := range []string{"td done " + target, "td undo " + target, "td delete " + target, "td update " + target + " title 新标题"} {
				input := Input{Text: command, Identity: testIdentity()}
				inv := ParseCommand(command).Invocation
				desc, err := h.DescribeInvocation(t.Context(), input, inv.ID(), inv.Args)
				if err == nil || desc.Receipt != nil || (mode == "complete" && !errors.Is(err, errCapabilityPersonalTarget)) {
					t.Errorf("%s prepared a target or returned unexpected error: %+v, %v", command, desc, err)
				}
				outcome, handled := h.HandleOutcome(t.Context(), input)
				if !handled || outcome.Status != want || outcome.Response.Data != nil {
					t.Errorf("%s: status=%v data=%T", command, outcome.Status, outcome.Response.Data)
				}
			}
			if writes.Load() != 0 {
				t.Fatalf("unexpected writes: %d", writes.Load())
			}
		})
	}
}
