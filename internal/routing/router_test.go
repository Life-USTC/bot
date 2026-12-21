package routing

import (
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
)

func groupMessage(text string) message.Inbound {
	return message.Inbound{
		Actor:        message.Actor{Platform: "napcat", UserID: "42"},
		Conversation: message.Conversation{Platform: "napcat", Type: "group", ID: "100"},
		Text:         text,
	}
}

func TestSharedConversationActivationMatrix(t *testing.T) {
	tests := []struct {
		name       string
		text       string
		mentioned  bool
		wantAction Action
		wantID     commands.CapabilityID
	}{
		{name: "unaddressed former directory", text: "课程", wantAction: ActionIgnore},
		{name: "former directory in chat", text: "老师 今天不上课", wantAction: ActionIgnore},
		{name: "unaddressed discovery", text: "大家知道有哪些教学班吗", wantAction: ActionIgnore},
		{name: "addressed discovery", text: "帮我查一下有哪些教学班", mentioned: true, wantAction: ActionCommand, wantID: commands.CapabilityHelp},
		{name: "explicit old lookup", text: "课程 搜索 数学分析", wantAction: ActionCommand, wantID: commands.CapabilityHelp},
		{name: "explicit old slash", text: "/teacher 张", wantAction: ActionCommand, wantID: commands.CapabilityHelp},
		{name: "unaddressed former edit", text: "活动收藏 event-1 开", wantAction: ActionIgnore},
		{name: "personal event list", text: "活动收藏", wantAction: ActionIgnore},
		{name: "exact public command", text: "校车", wantAction: ActionCommand, wantID: commands.CapabilityBus},
		{name: "bare room code", text: "5201", wantAction: ActionIgnore},
		{name: "bare fullwidth room code", text: "ｇｔ－ｂ１１０", wantAction: ActionIgnore},
		{name: "room announcement", text: "明天在5201上课", wantAction: ActionIgnore},
		{name: "ordinary number", text: "2026", wantAction: ActionIgnore},
		{name: "room map command", text: "教室 3A204", wantAction: ActionCommand, wantID: commands.CapabilityRoomMap},
		{name: "room map natural query", text: "3A204 在哪里？", wantAction: ActionIgnore},
		{name: "public command with route", text: "校车 西区 高新区", wantAction: ActionCommand, wantID: commands.CapabilityBus},
		{name: "strict public natural query", text: "查一下周六西区到高新区的校车", wantAction: ActionIgnore},
		{name: "addressed public natural query", text: "查一下周六西区到高新区的校车", mentioned: true, wantAction: ActionCommand, wantID: commands.CapabilityBus},
		{name: "addressed room lookup", text: "3A204 在哪里？", mentioned: true, wantAction: ActionCommand, wantID: commands.CapabilityRoomMap},
		{name: "ambient opinion", text: "今天校车好挤", wantAction: ActionIgnore},
		{name: "ambient plan", text: "大家周六坐校车去聚餐", wantAction: ActionIgnore},
		{name: "announcement containing query word", text: "周六校车还有调整通知", wantAction: ActionIgnore},
		{name: "unknown ambient text", text: "晚上一起吃饭吗", wantAction: ActionIgnore},
		{name: "addressed unknown request", text: "这个安排合理吗", mentioned: true, wantAction: ActionAgent},
		{name: "exact private command redirects", text: "课表", wantAction: ActionIgnore},
		{name: "addressed private command", text: "课表", mentioned: true, wantAction: ActionCommand, wantID: commands.CapabilitySchedule},
		{name: "unaddressed private natural request", text: "帮我查一下明天的课表", wantAction: ActionIgnore},
		{name: "addressed private natural request", text: "帮我查一下明天的课表", mentioned: true, wantAction: ActionCommand, wantID: commands.CapabilitySchedule},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			inbound := groupMessage(test.text)
			inbound.BotMentioned = test.mentioned
			decision := Decide(inbound, nil)
			if decision.Action != test.wantAction || decision.Invocation.ID() != test.wantID {
				t.Fatalf("Decide(%q) = %#v, want action=%q id=%q", test.text, decision, test.wantAction, test.wantID)
			}
		})
	}
}

func TestPublicBusReplyReplacesDateAndKeepsRoute(t *testing.T) {
	inbound := groupMessage("周日呢")
	context := &message.ResponseContext{
		Capability: string(commands.CapabilityBus),
		Arguments:  []string{"周六", "西区", "高新区"},
	}
	decision := Decide(inbound, context)
	if decision.Action != ActionCommand || decision.Activation != ActivationReply || decision.Invocation.ID() != commands.CapabilityBus {
		t.Fatalf("decision = %#v", decision)
	}
	got := strings.Join(decision.Invocation.Args, " ")
	if got != "西区 高新区 周日" {
		t.Fatalf("follow-up args = %q", got)
	}
}

func TestVerifiedReplyToAgentOutputActivatesAgent(t *testing.T) {
	inbound := groupMessage("这个结果是什么意思")
	decision := Decide(inbound, &message.ResponseContext{})
	if decision.Action != ActionAgent || decision.Activation != ActivationReply {
		t.Fatalf("decision = %#v", decision)
	}
}

func TestSharedBareHelpAndUnknownSlashAreIgnoredUnlessAddressed(t *testing.T) {
	for _, text := range []string{"?", "？", "/unknown"} {
		t.Run(text, func(t *testing.T) {
			inbound := groupMessage(text)
			if decision := Decide(inbound, nil); decision.Action != ActionIgnore {
				t.Fatalf("unaddressed %q = %#v", text, decision)
			}
			inbound.BotMentioned = true
			if decision := Decide(inbound, nil); decision.Action != ActionAgent {
				t.Fatalf("addressed %q = %#v", text, decision)
			}
		})
	}
}

func TestSharedFuzzyPublicLookupNeedsAddressing(t *testing.T) {
	for _, text := range []string{"5201", "3A204 在哪里？", "查一下周六西区到高新区的校车"} {
		inbound := groupMessage(text)
		if decision := Decide(inbound, nil); decision.Action != ActionIgnore {
			t.Fatalf("unaddressed fuzzy lookup %q = %#v", text, decision)
		}
		inbound.BotMentioned = true
		if decision := Decide(inbound, nil); decision.Action != ActionCommand {
			t.Fatalf("addressed fuzzy lookup %q = %#v", text, decision)
		}
	}
}

func TestConversationSurfaceDrivesOneRouter(t *testing.T) {
	channel := groupMessage("校车 西区 高新区")
	channel.Conversation.Type = "channel"
	if decision := Decide(channel, nil); decision.Action != ActionCommand {
		t.Fatalf("channel decision = %#v", decision)
	}

	direct := groupMessage("帮我规划明天")
	direct.Conversation.Type = "guild_private"
	if decision := Decide(direct, nil); decision.Action != ActionAgent || decision.Activation != ActivationDirect {
		t.Fatalf("guild direct decision = %#v", decision)
	}
}

func TestMediaOnlyMessagesRespectConversationActivation(t *testing.T) {
	inbound := message.Inbound{Conversation: message.Conversation{Type: "private"}, Media: []message.InputMedia{{Kind: message.InputMediaFile, Name: "report.pdf"}}}
	if got := Decide(inbound, nil); got.Action != ActionAgent {
		t.Fatalf("private file decision=%#v", got)
	}
	inbound.Conversation.Type = "group"
	if got := Decide(inbound, nil); got.Action != ActionIgnore {
		t.Fatalf("ambient group file activated agent=%#v", got)
	}
	inbound.BotMentioned = true
	if got := Decide(inbound, nil); got.Action != ActionAgent {
		t.Fatalf("addressed group file decision=%#v", got)
	}
}

func TestMixedMessagesRespectAudienceAndIntent(t *testing.T) {
	for _, text := range []string{"待办 写计划\n退出", "帮助\r\n天气", "天气\r退出", "课程 高数\n教师 王老师"} {
		in := groupMessage(text)
		if got := Decide(in, nil); got.Action != ActionIgnore {
			t.Errorf("ambient %q: %+v", text, got)
		}
		in.BotMentioned = true
		if got := Decide(in, nil); got.Action != ActionGuide || got.Guide != commands.MultipleCommandsGuide || got.Invocation.Name != "" {
			t.Errorf("addressed %q: %+v", text, got)
		}
		in.BotMentioned = false
		if got := Decide(in, &message.ResponseContext{}); got.Action != ActionGuide || got.Activation != ActivationReply {
			t.Errorf("reply %q: %+v", text, got)
		}
	}
	for _, part := range []message.InputPart{{ForwardID: "123"}, {Forward: &message.ForwardedMessage{}}, {Media: &message.InputMedia{Kind: message.InputMediaImage}}} {
		in := privateReply("待办 写计划")
		in.Parts = []message.InputPart{part}
		for _, text := range []string{"待办 写计划", "退出", "登录", "已读１", "删2", "待办完成1", "反馈 希望改进"} {
			in.Text = text
			if d := Decide(in, nil); d.Action != ActionGuide || !strings.Contains(d.Guide, "未执行") {
				t.Errorf("caption %q: %+v", text, d)
			}
		}
		in.Text = "帮我总结这段材料"
		if d := Decide(in, nil); d.Action != ActionAgent {
			t.Errorf("reading: %+v", d)
		}
		in.Text = "天气"
		if d := Decide(in, nil); d.Action != ActionCommand || d.Invocation.ID() != commands.CapabilityWeather {
			t.Errorf("read-only: %+v", d)
		}
	}
}

func TestConfirmationSettingOnlyAcceptsPrivateStandaloneText(t *testing.T) {
	in := groupMessage("关闭操作确认")
	if Decide(in, nil).Action == ActionConfirmationSetting {
		t.Fatal("group changed preference")
	}
	in.Conversation.Type = "private"
	if Decide(in, nil).Action != ActionConfirmationSetting {
		t.Fatal("missing private control")
	}
	in.ImageURLs = []string{"https://example.invalid/image"}
	if Decide(in, nil).Action != ActionGuide {
		t.Fatal("attachment changed setting")
	}
	in.ImageURLs = nil
	in.Text = "关闭操作确认\n待办删除1"
	if Decide(in, nil).Action == ActionConfirmationSetting {
		t.Fatal("mixed message changed preference")
	}
}

func TestPrivatePlatformRequestsReachAgent(t *testing.T) {
	for _, q := range []string{"我收藏了哪些教室", "我关注了哪些公告关键词", "帮我关注公告关键词 奖学金", "把最新一条二课通知标为已读", "帮我取消收藏教室 3A204", "我有没有收藏3A204教室"} {
		in := groupMessage(q)
		if d := Decide(in, nil); d.Action != ActionIgnore {
			t.Errorf("shared %q: %v", q, d.Action)
		}
		in.Conversation.Type = "private"
		if d := Decide(in, nil); d.Action != ActionAgent {
			t.Errorf("private %q: %v %s", q, d.Action, d.Invocation.Name)
		}
	}
}

func TestPrivateConversationAndExplicitShortcuts(t *testing.T) {
	for _, tc := range []struct {
		text            string
		online, offline Action
	}{
		{"明天上午有课吗？", ActionAgent, ActionAgent},
		{"有哪些作业和待办快到期了？", ActionAgent, ActionAgent},
		{"每天早上八点给我发天气提醒", ActionAgent, ActionAgent},
		{"最近有什么未读消息？", ActionAgent, ActionAgent},
		{"我收藏了哪些教室？", ActionAgent, ActionAgent},
		{"从西区去高新，下一班车几点？", ActionAgent, ActionAgent},
		{"帮我查一下明天的课表", ActionAgent, ActionCommand},
		{"帮我看周六校车", ActionAgent, ActionCommand},
		{"今天有什么安排", ActionAgent, ActionCommand},
		{"待办 有哪些快到期的？", ActionAgent, ActionAgent},
		{"待办 别删了", ActionAgent, ActionAgent},
		{"待办 写报告", ActionAgent, ActionCommand},
		{"待办 添加 你在哪里？", ActionCommand, ActionCommand},
		{"td 写报告", ActionCommand, ActionCommand},
		{"课表 随便", ActionCommand, ActionCommand},
		{"课表 明天还有空去打球吗", ActionAgent, ActionCommand},
		{"明天课表", ActionCommand, ActionCommand},
		{"教师 搜索 张", ActionCommand, ActionCommand},
		{"反馈 怎么收不到消息？", ActionCommand, ActionCommand},
		{"/课表 随便看看", ActionCommand, ActionCommand},
		{"登录", ActionCommand, ActionCommand},
		{"每天9点提醒我喝水", ActionCommand, ActionCommand},
	} {
		in := groupMessage(tc.text)
		in.Conversation.Type = "private"
		for enabled, want := range map[bool]Action{true: tc.online, false: tc.offline} {
			if got := DecideWithAgent(in, nil, enabled); got.Action != want {
				t.Errorf("%q enabled=%t got %s (%s), want %s", tc.text, enabled, got.Action, got.Invocation.Name, want)
			}
		}
	}
}
