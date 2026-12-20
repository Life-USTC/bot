package botapp

import (
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestDailyWeatherDirectMessagesAreSingleInlineReplies(t *testing.T) {
	db := newCoordinatorStore(t)
	c, err := NewCoordinator(CoordinatorConfig{Jobs: db, Commands: commands.Handler{Store: db}, Outputs: db, Replies: db})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, tc := range []struct{ command, want string }{
		{"开天气提醒", "07:00 发送双校区天气"},
		{"开高新天气提醒 7:30", "07:30 发送高新校区天气"},
		{"天气提醒", "关天气提醒"},
		{"关天气提醒", "已关闭每日天气提醒"},
		{"每日天气提醒", "开天气提醒"},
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
		{[]string{"weather", "on", "高新校区", "07:30"}, "开启每日天气", "高新校区 07:30"},
		{[]string{"weather", "off"}, "关闭每日天气", ""},
		{[]string{"weather", "status"}, "", ""},
	} {
		action, target := botMutationLabel(store.CapabilityExecution{Capability: string(commands.CapabilityNotify), Arguments: tc.args})
		if action != tc.action || target != tc.target {
			t.Fatalf("%v: %q %q", tc.args, action, target)
		}
	}
}
