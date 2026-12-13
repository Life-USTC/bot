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

func runBatchCommand(t *testing.T, command string, status int, reply string, wantReads, wantWrites int32) CapabilityOutcome {
	t.Helper()
	var reads, writes atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/workspace/todos":
			reads.Add(1)
			_, _ = w.Write([]byte(`{"todos":[{"id":"a","title":"图书"},{"id":"b","title":"报告"}]}`))
		case "GET /api/workspace/homeworks":
			reads.Add(1)
			_, _ = w.Write([]byte(`{"pagination":{"page":1,"totalPages":1},"data":[{"id":"a","title":"数学","completionRequired":true,"submissionDueAt":"2026-12-12T12:00:00+08:00"},{"id":"b","title":"物理","completionRequired":true,"submissionDueAt":"2026-12-13T12:00:00+08:00"}]}`))
		case "PATCH /api/workspace/todos/batch", "PUT /api/workspace/homeworks/completions":
			writes.Add(1)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(reply))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, s, ident)
	outcome, ok := h.HandleOutcome(t.Context(), Input{Text: command, Identity: ident})
	if !ok || reads.Load() != wantReads || writes.Load() != wantWrites {
		t.Fatalf("%s: handled=%t reads=%d writes=%d outcome=%+v", command, ok, reads.Load(), writes.Load(), outcome)
	}
	raw, err := json.Marshal(outcome)
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatalf("leaked server data: %s err=%v", raw, err)
	}
	return outcome
}

func TestCompletionBatchReportsConfirmedChangesOnly(t *testing.T) {
	for _, tc := range []struct {
		command, reply, wantText, key, title, code string
	}{
		{"待办 完成 1,2,9", `{"results":[
   {"todoId":"b","success":false,"completed":true,"error":{"code":"forbidden","message":"private"}},
   {"todoId":"a","success":true,"completed":true,"todo":{"id":"a","completed":true,"content":"private"}}
  ]}`, "已完成 1 条：\n- 图书\n更新失败 1 条：\n- 报告（无权限）\n未匹配：9", "TodoID", "图书", "forbidden"},
		{"作业 undo 1,2,9", `{"results":[
   {"homeworkId":"b","success":false,"completed":false,"error":{"code":"deleted","message":"private"}},
   {"homeworkId":"a","success":true,"completed":false,"completedAt":null}
  ]}`, "已取消完成 1 条作业：\n- 数学\n更新失败 1 条作业：\n- 物理（已删除）\n未匹配：9", "HomeworkID", "数学", "deleted"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			out := runBatchCommand(t, tc.command, 200, tc.reply, 1, 1)
			if out.Status != CapabilityOutcomeFailed || out.Response.Text != tc.wantText {
				t.Fatalf("outcome=%+v", out)
			}
			var report struct {
				Items            []map[string]any
				Targets, Missing []string
				Results          []struct {
					ID, ErrorCode string
					Success       bool
				}
			}
			raw, err := json.Marshal(out.Response.Data)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Items) != 1 || report.Items[0][tc.key] != "a" || len(report.Targets) != 1 || report.Targets[0] != tc.title || len(report.Missing) != 1 || report.Missing[0] != "9" {
				t.Fatalf("report=%s", raw)
			}
			if len(report.Results) != 2 || report.Results[0].ID != "a" || !report.Results[0].Success || report.Results[1].ID != "b" || report.Results[1].Success || report.Results[1].ErrorCode != tc.code {
				t.Fatalf("results=%s", raw)
			}
		})
	}
}

func TestCompletionBatchNeverAssumesSuccessOrRetries(t *testing.T) {
	for _, tc := range []struct {
		command         string
		status          int
		reply, fragment string
		want            CapabilityOutcomeStatus
	}{
		{"td done 1,2", 200, `{"results":[]}`, "td all", CapabilityOutcomeUnknown},
		{"作业 done 1,2", 200, `{"results":[{"homeworkId":"private"}]}`, "作业 all", CapabilityOutcomeUnknown},
		{"td undo 1,2", 503, "private", "不会自动重试", CapabilityOutcomeUnknown},
		{"作业 done 1,2", 400, "private", "批量更新失败", CapabilityOutcomeFailed},
		{"作业 done 1,2", 200, `{"results":[
   {"homeworkId":"a","success":false,"completed":true,"error":{"code":"not_found","message":"private"}},
   {"homeworkId":"b","success":false,"completed":true,"error":{"code":"deleted","message":"private"}}
  ]}`, "更新失败 2 条作业", CapabilityOutcomeFailed},
	} {
		out := runBatchCommand(t, tc.command, tc.status, tc.reply, 1, 1)
		if out.Status != tc.want || !strings.Contains(out.Response.Text, tc.fragment) || strings.Contains(out.Response.Text, "已完成") {
			t.Fatalf("outcome=%+v", out)
		}
		if tc.want == CapabilityOutcomeUnknown && out.Response.Data != nil {
			t.Fatalf("unconfirmed data=%+v", out.Response.Data)
		}
	}
}

func TestCompletionBatchExplicitIDsAndValidation(t *testing.T) {
	out := runBatchCommand(t, "td undo id:a,id:b", 200, `{"results":[
  {"todoId":"b","success":true,"completed":false,"todo":{"id":"b","completed":false}},
  {"todoId":"a","success":true,"completed":false,"todo":{"id":"a","completed":false}}
 ]}`, 0, 1)
	if out.Status != CapabilityOutcomeSuccess || out.Response.Text != "已恢复 2 条：\n- a\n- b" {
		t.Fatalf("outcome=%+v", out)
	}
	var ids []string
	for i := 0; i < 101; i++ {
		ids = append(ids, fmt.Sprintf("id:t-%d", i))
	}
	for _, tc := range []struct {
		command string
		reads   int32
	}{
		{"td done 1,id:a", 1},
		{"作业 done 1,数学", 1},
		{"td undo id:a,id:", 0},
		{"td done " + strings.Join(ids, ","), 0},
	} {
		out := runBatchCommand(t, tc.command, 200, "", tc.reads, 0)
		if out.Status != CapabilityOutcomeInvalidInput || out.Response.Data != nil {
			t.Fatalf("invalid target: %+v", out)
		}
	}
}
