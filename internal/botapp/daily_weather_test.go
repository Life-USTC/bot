package botapp

import (
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/testplatform"
)

func reminderCommands(t *testing.T, db *store.Store) commands.Handler {
	t.Helper()
	p := testplatform.New(t, db, store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"})
	return commands.Handler{Store: db, Auth: p.Auth, Life: p.Life}
}

func TestDailyWeatherDirectMessagesAreSingleInlineReplies(t *testing.T) {
	db := newCoordinatorStore(t)
	c, err := NewCoordinator(CoordinatorConfig{Jobs: db, Commands: reminderCommands(t, db), Outputs: db, Replies: db})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, tc := range []struct{ command, want string }{
		{"开天气提醒", "07:00 发双校区预报"},
		{"开高新天气提醒 7:30", "07:30 发高新校区预报"},
		{"天气提醒", "关天气提醒"},
		{"关天气提醒", "已关闭每日天气"},
		{"每日天气提醒", "开天气提醒"},
		{"开高新降雨提醒", "高新校区降雨提醒"},
		{"通知 降雨 状态", "关降雨提醒"},
		{"关降雨提醒", "站内和 QQ"},
		{"开周期提醒", "已开启 QQ 周期提醒"},
		{"通知 关", "站内提醒和周期规则保留"},
	} {
		in := jobInbound(tc.command, tc.command)
		if err := c.Enqueue(ctx, in); err != nil {
			t.Fatal(err)
		}
		c.execute(ctx, claimOnlyConversationJob(t, db))
		records, err := db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
		if err != nil || len(records) != 1 {
			t.Fatalf("%q outputs=%d, %v", tc.command, len(records), err)
		}
		out := records[0].Message
		if out.TextPolicy != message.TextPolicyStatus || len(out.Content.Parts) != 1 || out.Content.Parts[0].Attachment != nil || !strings.Contains(out.Content.ExplicitTextContent(), tc.want) {
			t.Fatalf("%q policy=%q text=%q", tc.command, out.TextPolicy, out.Content.TextContent())
		}
		acceptCoordinatorOutputs(t, db, records)
		if err := c.Enqueue(ctx, in); err != nil {
			t.Fatal(err)
		}
		if job, err := db.ClaimNextConversationJob(ctx); err != nil || job != nil {
			t.Fatalf("duplicate delivery scheduled another job: %v %v", job, err)
		}
	}
}

func TestDailyWeatherMutationReceipt(t *testing.T) {
	for _, tc := range []struct {
		args           []string
		action, target string
	}{
		{[]string{"weather", "on", "高新校区", "07:30"}, "开启每日天气", "高新校区 07:30（站内和 QQ）"},
		{[]string{"weather", "off"}, "关闭每日天气", "站内和 QQ"},
		{[]string{"rain", "on", "高新校区"}, "开启降雨提醒", "高新校区（站内和 QQ）"},
		{[]string{"rain", "off"}, "关闭降雨提醒", "站内和 QQ"},
		{[]string{"off"}, "关闭全部 QQ 通知", "保留站内提醒"},
		{[]string{"weather", "status"}, "", ""},
	} {
		action, target := botMutationLabel(store.CapabilityExecution{Capability: string(commands.CapabilityNotify), Arguments: tc.args})
		if action != tc.action || target != tc.target {
			t.Fatalf("%v: %q %q", tc.args, action, target)
		}
	}
}
