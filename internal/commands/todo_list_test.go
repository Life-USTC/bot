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
			_, _ = w.Write([]byte("{}"))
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
