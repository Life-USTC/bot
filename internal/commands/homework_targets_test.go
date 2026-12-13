package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/textutil"
)

// Optional assignments are grouped by due date. A past or completed row can
// disappear from the pending view without being last in that group.
func optionalHomeworkHandler(t *testing.T) (Handler, func() []string) {
	t.Helper()
	var rows []map[string]any
	future := chinaNow().Add(30 * 24 * time.Hour)
	for n := 1; n <= 34; n++ {
		due := future.Add(time.Duration(n) * time.Hour)
		if n == 1 {
			due = chinaNow().Add(-time.Hour)
		}
		row := map[string]any{
			"id": fmt.Sprintf("h-%d", n), "title": fmt.Sprintf("报告 %02d", n),
			"completionRequired": false, "submissionDueAt": due.Format(time.RFC3339),
			"section": map[string]any{"semester": map[string]int{"id": n%2 + 1, "jwId": 202501 + n%2}},
		}
		if n == 4 {
			row["completion"] = map[string]any{"completedAt": chinaNow().Format(time.RFC3339)}
		}
		rows = append(rows, row)
	}
	var mu sync.Mutex
	var writes []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/api/workspace/homeworks"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == prefix:
			_ = json.NewEncoder(w).Encode(map[string]any{"pagination": map[string]int{"page": 1, "totalPages": 1}, "data": rows})
		case r.Method == http.MethodPut && r.URL.Path == prefix+"/completions":
			var req struct {
				Items []struct {
					HomeworkID string
					Completed  bool
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			var results []map[string]any
			mu.Lock()
			for _, item := range req.Items {
				writes = append(writes, item.HomeworkID)
				results = append(results, map[string]any{"homeworkId": item.HomeworkID, "completed": item.Completed, "success": true, "completedAt": "2026-12-01T10:30:00+08:00"})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, prefix+"/") && strings.HasSuffix(r.URL.Path, "/completion"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix+"/"), "/completion")
			var req struct{ Completed bool }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			writes = append(writes, id)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(req)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(s.Close)
	return testAuthedHandler(t, s, testIdentity()), func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := writes
		writes = nil
		return out
	}
}

func TestHomeworkVisibleRowsAndStructuredDataShareNumbers(t *testing.T) {
	h, writes := optionalHomeworkHandler(t)
	for _, tc := range []struct {
		command                         string
		page, total, count, first, last int
	}{
		{"作业", 1, 32, 30, 2, 32},
		{"作业 第2页", 2, 32, 2, 33, 34},
		{"作业 all", 1, 34, 30, 1, 30},
		{"作业 semester_id 1", 1, 16, 16, 2, 34},
		{"作业 all semester_jw_id 202502", 1, 17, 17, 1, 33},
		{"作业 semester_id 9", 1, 0, 0, 0, 0},
	} {
		out, ok := h.HandleOutcome(t.Context(), Input{Identity: testIdentity(), Text: tc.command})
		data, _ := out.Response.Data.(map[string]any)
		items, _ := data["items"].([]map[string]any)
		if !ok || out.Status != CapabilityOutcomeSuccess || data["total"] != tc.total || data["page"] != tc.page || data["pageSize"] != 30 || len(items) != tc.count {
			t.Fatalf("%q status=%s total=%v page=%v count=%d", tc.command, out.Status, data["total"], data["page"], len(items))
		}
		plain := textutil.PlainMonospace(out.Response.Text)
		for i, item := range items {
			n, _ := item["number"].(int)
			if (i == 0 && n != tc.first) || (i == len(items)-1 && n != tc.last) || item["id"] != fmt.Sprintf("h-%d", n) || !strings.Contains(plain, fmt.Sprintf("%d.", n)) || !strings.Contains(plain, fmt.Sprintf("报告 %02d", n)) {
				t.Fatalf("%q item=%d number=%d id=%v reply=%s", tc.command, i, n, item["id"], plain)
			}
		}
	}
	bad, ok := h.HandleOutcome(t.Context(), Input{Identity: testIdentity(), Text: "作业 第3页"})
	if !ok || bad.Status != CapabilityOutcomeInvalidInput || bad.Response.Data != nil || len(writes()) != 0 {
		t.Fatalf("unexpected page result %+v", bad)
	}
}

func TestHomeworkNumberPreviewAndExecutionAgree(t *testing.T) {
	h, writes := optionalHomeworkHandler(t)
	for _, tc := range []struct{ command, id string }{
		{"作业 done ２", "h-2"}, {"hw done 𝟹", "h-3"}, {"作业 done 34", "h-34"},
		{"作业 done id:h-5", "h-5"}, {"作业 done 报告 06", "h-6"}, {"作业 undo 4", "h-4"},
		{"作业 done 1", ""}, {"作业 done 4", ""}, {"作业 done id:h-1", ""}, {"作业 done 报告 04", ""}, {"作业 done 报告", ""},
	} {
		input := Input{Identity: testIdentity(), Text: tc.command}
		inv := ParseCommand(tc.command).Invocation
		desc, err := h.DescribeInvocation(t.Context(), input, inv.ID(), inv.Args)
		if len(writes()) != 0 {
			t.Fatalf("%q preview wrote", tc.command)
		}
		out, ok := h.HandleOutcome(t.Context(), input)
		got := writes()
		if tc.id == "" {
			if !errors.Is(err, errCapabilityPersonalTarget) || desc.Receipt != nil || !ok || out.Status != CapabilityOutcomeNotFound || out.Response.Data != nil || len(got) != 0 {
				t.Fatalf("%q rejected: %+v outcome=%+v writes=%v", tc.command, desc, out, got)
			}
			continue
		}
		if err != nil || desc.Receipt == nil || desc.Invocation.Args[1] != "id:"+tc.id || !ok || out.Status != CapabilityOutcomeSuccess || !slices.Equal(got, []string{tc.id}) {
			t.Fatalf("%q preview=%+v err=%v status=%v writes=%v", tc.command, desc, err, out.Status, got)
		}
	}
	for _, tc := range []struct {
		command string
		ids     []string
		status  CapabilityOutcomeStatus
	}{
		{"作业 done 2,3,34", []string{"h-2", "h-3", "h-34"}, CapabilityOutcomeSuccess},
		{"作业 done 1,3,4", []string{"h-3"}, CapabilityOutcomeFailed},
		{"作业 done 1,4", nil, CapabilityOutcomeNotFound},
	} {
		out, ok := h.HandleOutcome(t.Context(), Input{Identity: testIdentity(), Text: tc.command})
		if got := writes(); !ok || out.Status != tc.status || !slices.Equal(got, tc.ids) {
			t.Fatalf("%q status=%v writes=%v", tc.command, out.Status, got)
		}
	}
}
