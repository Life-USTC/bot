package botapp

import (
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestReceiptsKeepSeparateIdenticalQueries(t *testing.T) {
	db := newCoordinatorStore(t)
	ctx := t.Context()
	ident := store.Identity{Platform: "napcat", UserID: "receipts", ConversationType: "private", ConversationID: "receipts"}
	job, _, err := db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{Identity: ident, SourceEventID: "queries", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	claim, err := db.ClaimConversationJob(ctx, ident)
	if err != nil || claim == nil {
		t.Fatalf("claim=%v err=%v", claim, err)
	}
	for _, call := range []string{"first", "second"} {
		execution, _, err := db.PrepareCapabilityExecution(ctx, store.CapabilityExecutionPrepare{Identity: ident, JobID: job.ID, LeaseToken: claim.LeaseToken, DedupeKey: call, ToolCallID: call, Capability: "bus", Arguments: []string{"西区", "高新区"}, Effect: "read"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.FinishCapabilityExecution(ctx, execution.ID, claim.LeaseToken, "result", nil); err != nil {
			t.Fatal(err)
		}
	}
	receipts, err := (&Coordinator{jobs: db}).unsentExecutionReceipts(ctx, job.ID, false)
	if err != nil || len(receipts.IDs) != 2 || len(receipts.Lines) != 0 || receipts.IDs[0] == receipts.IDs[1] {
		t.Fatalf("query records lost or exposed: %#v err=%v", receipts, err)
	}
}

func TestExecutionReceiptFormatsBotReadAndMutationInvocation(t *testing.T) {
	read, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "bus", Arguments: []string{"西区", "高新区"}, State: store.CapabilityExecutionSucceeded,
	})
	if !visible || read != "#校车 西区 高新区（已完成）" {
		t.Fatalf("Bot read receipt=%q visible=%v", read, visible)
	}

	pending, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "subscription", Arguments: []string{"import", "MATH1006.01"},
		State:   store.CapabilityExecutionAwaitingConfirmation,
		Receipt: store.CapabilityReceipt{Subject: "数学分析（程艺，2026年秋季学期）"},
	})
	wantPending := "#收藏班级（待确认）\nMATH1006.01\n数学分析（程艺，2026年秋季学期）"
	if !visible || pending != wantPending {
		t.Fatalf("Bot pending receipt=%q visible=%v want=%q", pending, visible, wantPending)
	}

	withSpaces, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "todo", Arguments: []string{"add", "写 实验 报告"}, State: store.CapabilityExecutionSucceeded,
	})
	if !visible || withSpaces != "#添加待办（已完成）\n写 实验 报告" {
		t.Fatalf("Bot argument receipt=%q visible=%v", withSpaces, visible)
	}
}

func TestExecutionReceiptFormatsMCPAndAuxiliaryToolInvocations(t *testing.T) {
	read, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "mcp:catalog_rooms_map", Arguments: []string{`{"campus":"高新区","confirmed":false}`}, State: store.CapabilityExecutionSucceeded,
	})
	if !visible || read != "查教室位置（已完成）\n校区 高新区" {
		t.Fatalf("MCP read receipt=%q visible=%v", read, visible)
	}

	tool, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "tool:get_current_time", Arguments: []string{`{"timezone":"Asia/Shanghai"}`}, State: store.CapabilityExecutionSucceeded,
	})
	if !visible || tool != "查看时间（已完成）\n时区 Asia/Shanghai" {
		t.Fatalf("auxiliary tool receipt=%q visible=%v", tool, visible)
	}

	withCredentials, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "mcp:catalog_rooms_map",
		Arguments:  []string{`{"url":"https://life.example/rooms","access_token":"private-value","nested":{"authorization":"Bearer private-token"}}`},
		State:      store.CapabilityExecutionSucceeded,
	})
	wantCredentials := `<catalog_rooms_map({"access_token":"<redacted>","nested":{"authorization":"<redacted>"},"url":"https://life.example/rooms"})>（已完成）`
	if !visible || withCredentials != wantCredentials {
		t.Fatalf("MCP argument receipt=%q visible=%v want=%q", withCredentials, visible, wantCredentials)
	}

	mutation, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "mcp:update_todo", Arguments: []string{`{"title":"整理实验数据"}`}, State: store.CapabilityExecutionDenied,
	})
	if !visible || mutation != `<update_todo({"title":"整理实验数据"})>（已拒绝）` {
		t.Fatalf("MCP mutation receipt=%q visible=%v", mutation, visible)
	}
}

func TestExecutionReceiptReportsErrorsWithoutRawResultOrCredentials(t *testing.T) {
	failure, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "mcp:update_todo", Arguments: []string{`{"title":"整理实验数据"}`}, State: store.CapabilityExecutionFailed,
		Error: `request failed: https://example.invalid token=secret-token`, Result: `{"secret":"business-result"}`,
	})
	if !visible || failure != `<update_todo({"title":"整理实验数据"})>（失败）` {
		t.Fatalf("MCP failed receipt=%q visible=%v", failure, visible)
	}
	for _, leaked := range []string{"business-result", "example.invalid", "secret-token", `{"secret"`} {
		if strings.Contains(failure, leaked) {
			t.Fatalf("MCP receipt leaked %q: %q", leaked, failure)
		}
	}

	unknown, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "bus", Arguments: []string{"东区", "西区"}, State: store.CapabilityExecutionUnknown,
	})
	if !visible || unknown != "#校车 东区 西区（结果未知）" {
		t.Fatalf("unknown receipt=%q visible=%v", unknown, visible)
	}
}

func TestExecutionReceiptKeepsLongConfirmationTarget(t *testing.T) {
	target := strings.Repeat("课程目标", 300) + "-target-at-end"
	receipt, visible := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "todo", Arguments: []string{"delete", target}, State: store.CapabilityExecutionAwaitingConfirmation,
		Receipt: store.CapabilityReceipt{Subject: target},
	})
	if !visible || strings.Count(receipt, target) != 1 || !strings.HasSuffix(receipt, target) {
		t.Fatalf("long confirmation receipt length=%d suffix=%v", len([]rune(receipt)), strings.HasSuffix(receipt, target))
	}
	receipt, visible = formatExecutionReceipt(store.CapabilityExecution{
		Capability: "mcp:delete_todo", Arguments: []string{`{"id":9007199254740993,"title":"` + target + `"}`},
		State: store.CapabilityExecutionAwaitingConfirmation,
	})
	if !visible || !strings.Contains(receipt, `"id":9007199254740993`) || !strings.Contains(receipt, target) {
		t.Fatal("MCP confirmation changed or truncated the target")
	}
}

func TestAppendReceiptLinesKeepsModelResponseAndReceiptSeparate(t *testing.T) {
	response := appendReceiptLines(
		commands.Response{Text: "模型结果", Data: map[string]any{"answer": "private"}},
		"",
		executionReceipts{Lines: []string{`<update_todo({"title":"整理实验数据"})>（已完成）`}},
	)
	if response.Text != "模型结果\n\n<update_todo({\"title\":\"整理实验数据\"})>（已完成）" {
		t.Fatalf("response text=%q", response.Text)
	}
	if response.Data == nil || response.Kind != "agent_receipt" {
		t.Fatalf("response metadata=%#v", response)
	}
}

func TestMalformedMCPReceiptArgumentsDoNotExposeCredentials(t *testing.T) {
	for _, raw := range []string{`{"access_token":"secret"`, `{"authorization":"Bearer secret"} trailing`, `password=secret`} {
		line, visible := formatMCPExecutionReceipt("catalog_search", []string{raw}, "失败")
		if !visible || strings.Contains(line, "secret") || !strings.Contains(line, "<invalid arguments>") {
			t.Fatalf("unsafe receipt: %q", line)
		}
	}
}

func TestPendingMCPReceiptDoesNotReplayRawSubject(t *testing.T) {
	args := `{"title":"归还图书","accessToken":"sensitive-1","more":[{"client_secret":"sensitive-2","apiKey":"sensitive-3","authorization":"Bearer sensitive-4"}],"url":"https://example.test/?token=sensitive-5","confirmed":true,"id":9007199254740993}`
	line, ok := formatExecutionReceipt(store.CapabilityExecution{
		Capability: "mcp:workspace_todo_update", Arguments: []string{args}, Effect: "write", State: store.CapabilityExecutionAwaitingConfirmation,
		Receipt: store.CapabilityReceipt{Subject: "workspace_todo_update 参数=" + args},
	})
	if !ok || strings.Contains(line, "sensitive") || strings.Contains(line, "confirmed") || strings.Count(line, "归还图书") != 1 || !strings.Contains(line, "9007199254740993") || !strings.Contains(line, "待确认") {
		t.Fatalf("unsafe or incomplete receipt: %q", line)
	}
}

func TestFriendlyToolReceiptPreservesEveryChangeAndUnknownState(t *testing.T) {
	execution := store.CapabilityExecution{
		Capability: "mcp:workspace_todo_update", State: store.CapabilityExecutionAwaitingConfirmation, Effect: "write",
		Arguments: []string{`{"title":"归还图书","completed":false,"id":"abc","content":"第一行\n第二行","dueAt":null}`},
	}
	line, ok := formatExecutionReceipt(execution)
	if !ok {
		t.Fatal("missing pending receipt")
	}
	for _, part := range []string{"修改待办（待确认）", "标题 归还图书", "状态 未完成", "编号 abc", `内容 "第一行\n第二行"`, "截止时间 清空"} {
		if !strings.Contains(line, part) {
			t.Errorf("missing %q: %s", part, line)
		}
	}
	execution.Arguments = []string{`{"title":"归还图书","future":{"assignee":"test-owner"}}`}
	execution.State = store.CapabilityExecutionUnknown
	line, ok = formatExecutionReceipt(execution)
	if !ok || !strings.Contains(line, "workspace_todo_update") || !strings.Contains(line, "test-owner") || !strings.Contains(line, "结果未知") || !strings.Contains(line, "勿重复提交") {
		t.Errorf("unknown outcome %q", line)
	}
}

func TestConfirmationPlacesTheTargetBeforeReplyInstructions(t *testing.T) {
	command := commands.ParseCommand("取消收藏 MATH1006.01").Invocation
	op := store.CapabilityExecution{Capability: command.Name, Arguments: command.Args, State: store.CapabilityExecutionAwaitingConfirmation, Effect: "destructive", Receipt: store.CapabilityReceipt{Subject: "数学分析（程老师，2026年秋季学期）"}}
	line, ok := formatExecutionReceipt(op)
	if !ok || !strings.Contains(line, "取消收藏班级") || !strings.Contains(line, "MATH1006.01") || !strings.Contains(line, "数学分析（程老师，2026年秋季学期）") {
		t.Fatal(line)
	}
	response := appendReceiptLines(commands.Response{Kind: "agent_confirmation"}, confirmationPrompt, executionReceipts{Lines: []string{line}})
	if !strings.HasPrefix(response.Text, line) || !strings.HasSuffix(response.Text, confirmationPrompt) || !strings.Contains(response.Text, "「确认」") || !strings.Contains(response.Text, "「取消」") {
		t.Error(response.Text)
	}
}

func TestAgentOmitsQueryChatterAndKeepsChanges(t *testing.T) {
	reads := []store.CapabilityExecution{
		{ID: "1", Effect: "read", Capability: "bus", State: store.CapabilityExecutionSucceeded},
		{ID: "2", Effect: "read", Capability: "mcp:catalog_rooms_map", State: store.CapabilityExecutionSucceeded},
		{ID: "3", Effect: "read", Capability: "tool:search_bot_commands", State: store.CapabilityExecutionFailed},
		{ID: "4", Effect: "read", Capability: "tool:run_bot_command", State: store.CapabilityExecutionFailed},
	}
	answer := commands.Response{Text: "首班车是 8 点。", TextOrigin: commands.ResponseTextOriginLLM}
	receipts := collectExecutionReceipts(reads, false, "")
	out := appendReceiptLines(answer, "", receipts)
	if len(receipts.IDs) != len(reads) || len(receipts.Lines) != 0 || len(out.Parts) != 0 || out.Text != answer.Text {
		t.Fatal(out, receipts)
	}
	if empty := appendReceiptLines(commands.Response{}, "", receipts); empty.Text == "" {
		t.Fatal("empty reply")
	}
	for _, state := range []store.CapabilityExecutionState{store.CapabilityExecutionSucceeded, store.CapabilityExecutionFailed, store.CapabilityExecutionUnknown, store.CapabilityExecutionAwaitingConfirmation} {
		mixed := append(reads, store.CapabilityExecution{ID: "5", Effect: "destructive", Capability: "todo", Arguments: []string{"delete", "1"}, State: state})
		r := collectExecutionReceipts(mixed, true, "")
		if len(r.IDs) != 5 || len(r.Lines) != 1 || !strings.Contains(r.Lines[0], capabilityExecutionActionReceiptStatus(state)) {
			t.Fatal(r)
		}
	}
	failed := collectExecutionReceipts([]store.CapabilityExecution{{ID: "6", Effect: "read", Capability: "mcp:unknown_lookup", State: store.CapabilityExecutionFailed}}, false, "")
	if len(failed.Lines) != 1 || strings.Contains(failed.Lines[0], "unknown_lookup") || !strings.Contains(failed.Lines[0], "失败") {
		t.Fatal(failed)
	}
}

func TestPrivateWorkspaceReceipts(t *testing.T) {
	for _, tc := range []struct{ name, args, want string }{
		{"workspace_saved_item_set", `{"id":"3A204","type":"room","saved":false,"mode":"full"}`, "取消收藏（待确认）\n类型 教室\n编号 3A204"},
		{"workspace_notice_keyword_set", `{"keyword":"奖学金","subscribed":true}`, "关注公告关键词（待确认）\n关键词 奖学金"},
		{"workspace_notice_keyword_set", `{"keyword":"奖学金","subscribed":false}`, "取消关注公告关键词（待确认）\n关键词 奖学金"},
		{"workspace_young_notification_read", `{"id":13}`, "标记活动通知已读（待确认）\n编号 13"},
	} {
		got, ok := formatMCPExecutionReceipt(tc.name, []string{tc.args}, "待确认")
		if !ok || got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestDraftErrorsDoNotEmitQueryFailures(t *testing.T) {
	var executions []store.CapabilityExecution
	for _, name := range []string{"tool:render_typst", "tool:inspect_image", "tool:lookup_typst_docs", "bus"} {
		executions = append(executions, store.CapabilityExecution{ID: name, Capability: name, Arguments: []string{"{}"}, State: store.CapabilityExecutionFailed, Effect: "read"})
	}
	got := collectExecutionReceipts(executions, false, "")
	if len(got.IDs) != 4 || len(got.Lines) != 1 {
		t.Fatal(got)
	}
}
