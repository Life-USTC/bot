package botapp

import (
	"context"

	"strings"

	"testing"

	"github.com/Life-USTC/Bot/internal/commands"

	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestPresentationKeepsOnlyExplicitLLMText(t *testing.T) {
	coordinator := &Coordinator{}
	content, err := coordinator.presentationContentFor(context.Background(), commands.Response{Parts: []commands.Response{
		{Text: "宿主错误", Kind: "agent_error"},
		{Text: "这是模型回答", Kind: "agent", TextOrigin: commands.ResponseTextOriginLLM},
	}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Parts) != 2 || content.Parts[0].Attachment == nil || content.Parts[0].Text != "" || content.Parts[1].Text != "这是模型回答" || content.Parts[1].Attachment != nil {
		t.Fatalf("content = %#v", content)
	}
}

func TestPresentationPrefersSpecializedImageOverSyntheticCaption(t *testing.T) {
	coordinator := &Coordinator{}
	content, err := coordinator.presentationContentFor(context.Background(), commands.Response{
		Text: "不应重复发送", Kind: "bus", Image: responses.NewTextImage("bus", "校车", "图卡内容"),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Parts) != 1 || content.Parts[0].Attachment == nil || content.Parts[0].Text != "" {
		t.Fatalf("content = %#v", content)
	}
}

func TestPresentationSendsURLBearingHostTextAsPlainText(t *testing.T) {
	coordinator := &Coordinator{}
	content, err := coordinator.presentationContentFor(context.Background(), commands.Response{
		Text: "需要登录 Life @ USTC：\nhttps://life-ustc.tiankaima.dev/oauth/device?code=H9WH-487Q&step=approve",
		Kind: commands.ResponseKindAuthWait,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Parts) != 1 || content.Parts[0].Text == "" || content.Parts[0].Attachment != nil {
		t.Fatalf("content = %#v", content)
	}
}

func TestPresentationSendsCopyableActionsAsHostText(t *testing.T) {
	coordinator := &Coordinator{}
	response := commands.Response{
		Text: "待办 完成 1", Kind: "todo", TextOrigin: commands.ResponseTextOriginHostAction,
	}
	job := store.ConversationJob{Invocation: store.ConversationJobInvocation{Name: "todo"}}
	chat := message.Conversation{Platform: "napcat", Type: "group", ID: "100"}
	outbounds, _, err := coordinator.responseOutbounds(t.Context(), job, message.Inbound{Conversation: chat}, response, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(outbounds) != 1 || outbounds[0].TextPolicy != message.TextPolicyLLM || len(outbounds[0].Content.Parts) != 1 {
		t.Fatalf("outbounds = %+v", outbounds)
	}
	if part := outbounds[0].Content.Parts[0]; part.Text != response.Text || part.Attachment != nil {
		t.Fatalf("copyable host action = %+v", part)
	}
}

func TestURLBearingCommandResponseKeepsClickableText(t *testing.T) {
	coordinator := &Coordinator{}
	job := store.ConversationJob{Invocation: store.ConversationJobInvocation{Name: "subscription"}}
	outbounds, _, err := coordinator.responseOutbounds(context.Background(), job, message.Inbound{Conversation: message.Conversation{Platform: "napcat", Type: "private", ID: "42"}}, commands.Response{Text: "日历订阅链接：\nhttps://life-ustc.example/ical/feed.ics", Kind: "subscription"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(outbounds) != 1 || outbounds[0].TextPolicy != message.TextPolicyLink ||
		len(outbounds[0].Content.Parts) != 1 || !strings.Contains(outbounds[0].Content.Parts[0].Text, "https://life-ustc.example/ical/feed.ics") {
		t.Fatalf("outbounds = %#v", outbounds)
	}
}

func TestImageOnlyOutboundPolicyIsExplicitlyMarked(t *testing.T) {
	coordinator := &Coordinator{}
	outbounds, _, err := coordinator.responseOutbounds(context.Background(), store.ConversationJob{}, message.Inbound{Conversation: message.Conversation{Platform: "napcat", Type: "private", ID: "42"}}, commands.Response{Text: "宿主提示", Kind: "error"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(outbounds) != 1 || outbounds[0].TextPolicy != message.TextPolicyImageOnly || outbounds[0].Content.Parts[0].Text != "" {
		t.Fatalf("outbounds = %#v", outbounds)
	}
}

func TestFlattenResponsePartsPreservesLeadingFields(t *testing.T) {
	image := responses.NewTextImage("bus", "校车", "校车图卡")
	parts := flattenResponseParts(commands.Response{
		Text: "前置说明", Image: image, Kind: "agent",
		Parts: []commands.Response{{Text: "后续回答", TextOrigin: commands.ResponseTextOriginLLM}},
	})
	if len(parts) != 2 || parts[0].Text != "前置说明" || parts[0].Image != image || parts[1].Text != "后续回答" {
		t.Fatalf("parts = %#v", parts)
	}
}

func TestBriefCommandStatusUsesPlainText(t *testing.T) {
	for _, tc := range []struct {
		name, command, kind, text string
		plain                     bool
	}{
		{"already logged in", "login", "login", "已登录 Life @ USTC。", true},
		{"pending", "login", commands.ResponseKindAuthWait, "请在授权页确认登录，系统会自动检查结果。", true},
		{"setting", "notify", "notify", "已开启作业提醒。", true},
		{"limit", "notify", "notify", strings.Repeat("信", 32), true},
		{"long", "notify", "notify", strings.Repeat("信", 33), false},
		{"table", "todo", "todo", "序号\t标题", false},
		{"multi-line", "todo", "todo", "待办\n作业", false},
		{"confirmation", "logout", "command_confirmation", "确认退出？", false},
		{"help", "help", "help", "使用说明", false},
		{"synthetic agent error", "", "agent_error", "暂时不可用。", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Coordinator{}
			job := store.ConversationJob{Invocation: store.ConversationJobInvocation{Name: tc.command}}
			out, _, err := c.responseOutbounds(t.Context(), job, jobInbound("e", ""), commands.Response{Kind: tc.kind, Text: tc.text}, 0)
			if err != nil || len(out) != 1 || len(out[0].Content.Parts) != 1 {
				t.Fatalf("out=%#v err=%v", out, err)
			}
			p := out[0].Content.Parts[0]
			if tc.plain {
				if p.Text != tc.text || p.Attachment != nil || out[0].TextPolicy != message.TextPolicyStatus {
					t.Fatalf("expected a text status: %+v", out[0])
				}
			} else if p.Attachment == nil || p.Text != "" || out[0].TextPolicy != message.TextPolicyImageOnly {
				t.Fatalf("expected an image: %+v", out[0])
			}
		})
	}
}
