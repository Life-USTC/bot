package main

import (
	"context"

	"github.com/Life-USTC/Bot/internal/botapp"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/notify"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
)

// Only local help and invalid input use the command handler. Do not fetch
// personal data, start device login, execute a mutation, or contact a model.
func conversationCards() []fixture {
	cards := []fixture{
		helpCard("help-group", "群聊菜单", "帮助", "group"),
		helpCard("help-group-bus", "群聊 · 校车", "帮助 校车", "group"),
		helpCard("help-shortcuts", "快捷入口", "帮助 快捷入口", "private"),
	}
	seen := make(map[string]bool)
	for _, descriptor := range commands.CapabilityDescriptors() {
		h := descriptor.Help
		if h.Topic == "" || seen[h.Topic] || len(h.Examples) == 0 {
			continue
		}
		seen[h.Topic] = true
		cards = append(cards, helpCard("help-"+h.Topic, h.Title, "帮助 "+h.Title, "private"))
	}
	return append(cards,
		fixture{"host-confirmation", "删除前确认", actions, "待办删除2", confirmationImage, fixtureNow},
	)
}

func helpCard(name, title, input, audience string) fixture {
	return commandCard(name, title, input, audience, help, commands.CapabilityOutcomeSuccess)
}

func correctionText(name, title, input string) example {
	id := store.Identity{Platform: "napcat", UserID: "sample", ConversationType: "private", ConversationID: "sample"}
	out, _ := (commands.Handler{}).HandleOutcome(context.Background(), commands.Input{Identity: id, Text: input, SuppressLog: true})
	return example{Name: name, Title: title, Section: actions, Input: input, Text: out.Response.Text}
}

func commandCard(name, title, input, audience, section string, want commands.CapabilityOutcomeStatus) fixture {
	prompt := input
	if audience == "group" {
		prompt = "@Bot " + input
	}
	return fixture{name, title, section, prompt, func() *responses.Image {
		id := store.Identity{Platform: "napcat", UserID: "sample", ConversationType: audience, ConversationID: "sample"}
		outcome, handled := (commands.Handler{}).HandleOutcome(context.Background(), commands.Input{Identity: id, Text: input, SuppressLog: true})
		if !handled || outcome.Status != want || outcome.Response.Text == "" {
			return nil
		}
		return responseImage(outcome.Response)
	}, fixtureNow}
}

func responseImage(reply commands.Response) *responses.Image {
	if reply.Image != nil {
		return reply.Image
	}
	return responses.NewTextCardImage(reply.Kind, reply.Text)
}

func confirmationImage() *responses.Image {
	reply, ids := botapp.CommandConfirmation(commands.Response{}, []store.CapabilityExecution{{
		ID: "example", Capability: string(commands.CapabilityTodo), Arguments: []string{"delete", "id:sample"},
		Effect: string(commands.EffectDestructive), State: store.CapabilityExecutionAwaitingConfirmation,
		Receipt: store.CapabilityReceipt{Subject: "第 2 条 · 提交实验报告"},
	}})
	if len(ids) != 1 {
		return nil
	}
	return responseImage(reply)
}

func textExamples() []example {
	const badCron = "cron 0 30 8 * * 1-5 晨会"
	cron, _ := (commands.Handler{}).HandleResponse(context.Background(), commands.Input{Identity: store.Identity{Platform: "napcat", UserID: "sample", ConversationType: "private", ConversationID: "sample"}, Text: badCron, SuppressLog: true})
	const loginURL = "https://life.example.test/oauth/device?user_code=ABCD-EFGH"
	const calendarURL = "https://life.example.test/demo.ics"
	client := life.NewClient("https://life.example.test", nil)
	rain := life.WorkspaceNotification{
		Kind: "weather_rain_start", Title: "降雨提醒", Href: "/catalog/weather",
		Body: "本部开始下雨，出门请带伞。（高德实况 15:00）",
	}
	return []example{
		{Name: "help-menu", Title: "私聊上手", Section: help, Input: "帮助", Text: commands.HelpOverview(false)},
		correctionText("host-error", "缺少目的地", "校车 下一班 东区"),
		correctionText("host-weather", "校区名称有误", "天气 南区"),
		correctionText("host-homework", "缺少作业序号", "作业 完成"),
		correctionText("host-notify", "通知开关有误", "通知 课表 随便"),
		correctionText("host-subscription", "缺少班级代码", "订阅 添加"),
		correctionText("host-schedule", "日期有误", "课表 随便"),
		{Name: "notify-rain", Title: "降雨提醒", Section: reminders, Link: client.NotificationURL(rain.Href),
			Text: notify.WorkspaceNoticeText(client, rain, 700)},
		{Name: "host-cron", Title: "Cron 多写了秒", Section: actions, Input: badCron, Text: cron.Text},
		{Name: "host-login", Title: "授权后继续", Section: actions, Input: "明天课表", Link: loginURL,
			Text: commands.LoginResumeInstructions(store.LoginSession{VerificationURIComplete: loginURL, UserCode: "ABCD-EFGH"})},
		{Name: "host-calendar", Title: "私有日历订阅", Section: actions, Input: "日历链接", Link: calendarURL,
			Text: commands.CalendarLinkText(calendarURL)},
	}
}
