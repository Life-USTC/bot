package routing

import (
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
)

func privateReply(text string) message.Inbound {
	in := groupMessage(text)
	in.Conversation.Type = "private"
	in.Conversation.ID = in.Actor.UserID
	in.ReplyTo = &message.ReplyRef{MessageID: "one"}
	return in
}

func TestQuotedTripDoesNotForgetTheRoute(t *testing.T) {
	for _, shared := range []bool{true, false} {
		for _, tc := range []struct{ request, want string }{
			{"周日呢", "西区 高新区 周日"},
			{"返程呢", "周六 高新区 西区"},
			{"下一班", "下一班 周六 西区 高新区"},
		} {
			in := privateReply(tc.request)
			if shared {
				in = groupMessage(tc.request)
				in.ReplyTo = &message.ReplyRef{MessageID: "one"}
			}
			d := Decide(in, &message.ResponseContext{Capability: "bus", Arguments: []string{"周六", "西区", "高新区"}})
			if d.Action != ActionCommand || d.Activation != ActivationReply || d.Invocation.ID() != commands.CapabilityBus || d.Invocation.Policy().DataScope != commands.DataScopePublic || strings.Join(d.Invocation.Args, " ") != tc.want {
				t.Errorf("shared=%v %s => %s %s %q", shared, tc.request, d.Action, d.Activation, d.Invocation.CanonicalCommand())
			}
		}
	}
}

func TestQuotedReadScopeAndQuestionBoundaries(t *testing.T) {
	for _, tc := range []struct{ base, request, want string }{
		{"schedule", "明天呢？", "schedule tomorrow"},
		{"schedule", "第3周呢", "schedule week-number:3"},
		{"schedule", "那下周呢", "schedule next-week"},
		{"nextclass", "明天呢", "schedule tomorrow"},
		{"calendar", "那明天呢？", "calendar 明天"},
		{"calendar", "2027-02-03呢", "calendar 2027-02-03"},
		{"todo", "待办2", "todo get id:real"},
		{"todo", "查看２", "todo get id:real"},
		{"homework", "查看２", "homework get id:real"},
		{"homework", "作业2", "homework get id:real"},
		{"notify", "已读2", "notify read real"},
	} {
		ref := &message.ResponseContext{Private: &message.PrivateReply{UserID: "42", Capability: tc.base, IDs: map[int]string{2: "real"}}}
		d := Decide(privateReply(tc.request), ref)
		if d.Action != ActionCommand || d.Activation != ActivationReply || d.Invocation.CanonicalCommand() != tc.want {
			t.Errorf("%s %s => %q want %q", tc.base, tc.request, d.Invocation.CanonicalCommand(), tc.want)
		}
		ref.Private.UserID = "99"
		if d := Decide(privateReply(tc.request), ref); d.Invocation.CanonicalCommand() == tc.want {
			t.Errorf("%q reused another user's receipt", tc.request)
		}
		if d := Decide(groupMessage(tc.request), ref); d.Invocation.CanonicalCommand() == tc.want {
			t.Errorf("%q reused a private receipt in a group", tc.request)
		}
	}
	legacy := &message.ResponseContext{TodoList: &message.PrivateReply{UserID: "42", IDs: map[int]string{2: "original"}}}
	if d := Decide(privateReply("查看2"), legacy); d.Invocation.CanonicalCommand() != "todo get id:original" {
		t.Errorf("old delivered card was lost: %+v", d)
	}
	for _, text := range []string{"完成2吗", "别完成2", "只想问怎么删除2", "删除2？", "不要已读2", "2", "帮我总结这些通知", "完成2\n删除2"} {
		if d := Decide(privateReply(text), legacy); d.Action == ActionCommand {
			t.Errorf("ambiguous %s became %q", text, d.Invocation.CanonicalCommand())
		}
	}
	for _, text := range []string{"完成2", "已读2", "查看2", "删除2"} {
		in := privateReply(text)
		in.ReplyTo = nil
		if d := Decide(in, legacy); d.Action != ActionGuide || !strings.Contains(d.Guide, "回复") {
			t.Errorf("%s should only guide without a quote: %+v", text, d)
		}
	}
}
