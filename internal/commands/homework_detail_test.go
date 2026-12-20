package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPersonalListShortcutsSelectPrivateReads(t *testing.T) {
	for input, want := range map[string]string{
		"作业1": "homework get 1", "作业 １": "homework get 1", "作业 查看 1": "homework get 1",
		"查看作业2": "homework get 2", "作业查看1": "homework get 1", "hw 2": "homework get 2", "作业 1？": "homework get 1",
		"消息": "notify list", "消息中心第2页": "notify list 2", "消息第２页": "notify list 2", "未读第二页": "notify unread 2", "未读消息 第2页": "notify unread 2",
		"通知 未读 第2页": "notify unread 2", "通知 全部 第2页": "notify list 2",
	} {
		inv, ok := ParseInvocation(input)
		if !ok || inv.CanonicalCommand() != want || inv.Policy().DataScope != DataScopeUserPrivate || inv.Policy().Effect != EffectRead {
			t.Errorf("%q became %q, want %s (private read)", input, inv.CanonicalCommand(), want)
		}
	}
}

func TestUnusableListPositionsNeedNoLoginOrRequests(t *testing.T) {
	for _, input := range []string{"作业0", "作业 查看 0", "作业 完成 0", "作业恢复０", "作业 查看 1,2", "待办0", "待办删除0", "待办 完成 1,0", "待办 修改 0 标题 新名字", "待办 99999999999999999999999", "未读第0页", "消息第100001页"} {
		result, handled := (Handler{}).HandleOutcome(t.Context(), Input{Identity: testIdentity(), Text: input, SuppressLog: true})
		if !handled || result.Status != CapabilityOutcomeInvalidInput || strings.Contains(result.Response.Text, "登录") {
			t.Errorf("%q => %v %s", input, result.Status, result.Response.Text)
		}
	}
}

func TestHomeworkDetailsUseOriginalNumbersAndCopyableDescriptions(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.Path != "/api/workspace/homeworks" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(400)
			return
		}
		var rows []map[string]any
		for i, body := range []string{"课前复习第二章。", "https://life.example.test/sample", "", strings.Repeat("另起一行。\n", 40)} {
			row := map[string]any{"id": []string{"a", "b", "c", "d"}[i], "title": "阅读材料", "submissionDueAt": "2099-01-21T03:30:00Z", "completionRequired": true, "section": map[string]any{"course": map[string]string{"namePrimary": "数学分析"}}, "description": map[string]any{"content": body, "createdById": "internal-only"}}
			if i == 2 {
				row["completion"] = map[string]string{"completedAt": "2026-12-20T01:00:00Z"}
			}
			rows = append(rows, row)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": rows, "pagination": map[string]int{"page": 1, "totalPages": 1}})
	}))
	defer server.Close()
	id := testIdentity()
	h := testAuthedHandler(t, server, id)
	for _, tt := range []struct {
		input, want string
		copyable    bool
	}{
		{"作业1", "课前复习第二章。", false}, {"作业 get id:b", "https://life.example.test/sample", true}, {"作业 get id:c", "已完成", false}, {"作业 get id:d", "另起一行。", true},
	} {
		out, handled := h.HandleOutcome(t.Context(), Input{Identity: id, Text: tt.input})
		r := out.Response
		if !handled || out.Status != CapabilityOutcomeSuccess || !strings.Contains(r.Text, tt.want) || !strings.Contains(r.Text, "数学分析") || !strings.Contains(r.Text, "2099-01-21 11:30") || !strings.Contains(r.Text, "阅读材料") || (r.Image == nil) != tt.copyable {
			t.Fatalf("%q => %s %+v", tt.input, out.Status, r)
		}
		data, err := json.Marshal(r.Data)
		if err != nil || strings.Contains(string(data), "internal-only") || !strings.Contains(string(data), `"operation":"detail"`) {
			t.Errorf("unexpected detail metadata %s", data)
		}
	}
	out, _ := h.HandleOutcome(t.Context(), Input{Identity: id, Text: "作业7"})
	if out.Status != CapabilityOutcomeNotFound || !strings.Contains(out.Response.Text, "作业") {
		t.Fatalf("missing index: %+v", out)
	}
	before := calls.Load()
	id.ConversationType = "group"
	out, _ = h.HandleOutcome(t.Context(), Input{Identity: id, Text: "作业1"})
	if out.Status != CapabilityOutcomeForbidden || calls.Load() != before || strings.Contains(out.Response.Text, "数学分析") {
		t.Fatalf("group request leaked: %+v", out)
	}
}

func TestMistypedListActionsCannotCreateTasks(t *testing.T) {
	for _, input := range []string{
		"待办 完成-1", "待办 删除-1", "待办 完成+1", "待办 修改-1", "待办 查看-1", "待办 取消1",
		"待办 已完成1", "待办 请删除第一条", "待办 做完1", "待办 1,2", "待办 编号1", "待办 1/2", "待办 完成一", "待办 删除第一条",
	} {
		out, ok := (Handler{}).HandleOutcome(t.Context(), Input{Identity: testIdentity(), Text: input, SuppressLog: true})
		if !ok || out.Status != CapabilityOutcomeInvalidInput || !strings.Contains(out.Response.Text, "待办") {
			t.Errorf("%s => %v %q", input, out.Status, out.Response.Text)
		}
	}
	for _, title := range []string{"取消1", "1,2", "1/2", "完成-1", "完成一篇读书报告", "0"} {
		inv, ok := ParseInvocation("待办 添加 " + title)
		if !ok || inv.CanonicalCommand() != "todo add "+title {
			t.Errorf("%s => %s", title, inv.CanonicalCommand())
		}
	}
	for _, input := range []string{"待办 完成一篇读书报告", "待办 取消1月的预订", "待办 写报告"} {
		inv, ok := ParseInvocation(input)
		if !ok || inv.ID() != CapabilityTodo || inv.Policy().Effect != EffectWrite {
			t.Errorf("title lost: %s", input)
		}
	}
}
