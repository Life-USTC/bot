package routing

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/textutil"
)

var numberedReply = regexp.MustCompile(`^(完成|恢复|删除|删|查看|详情|已读|标为已读|通知\s*已读)\s*([0-9]+)$`)

func replyCommand(inv commands.Invocation) (Decision, bool) {
	return Decision{Action: ActionCommand, Activation: ActivationReply, Invocation: inv}, true
}

func replyGuide(text string) (Decision, bool) {
	return Decision{Action: ActionGuide, Activation: ActivationDirect, Guide: text}, true
}

func privateFollowUp(in message.Inbound, reply *message.ResponseContext, parsed commands.ParseResult) (Decision, bool) {
	if strings.ContainsAny(in.Text, "\r\n") || len(in.Media) > 0 || len(in.Forwarded) > 0 || len(in.ImageURLs) > 0 || len(in.DeferredMedia) > 0 {
		return Decision{}, false
	}
	if in.ReplyTo == nil || strings.TrimSpace(in.ReplyTo.MessageID) == "" {
		reply = nil
	}
	ref := reply.PrivateFor(in.Actor.UserID)
	text := textutil.PlainDigits(strings.TrimSpace(in.Text))
	if reply != nil {
		if base, ok := commands.NewInvocation(commands.CapabilityID(reply.Capability), reply.Arguments); ok {
			if inv, ok := commands.ParsePublicFollowUp(base, text); ok {
				return replyCommand(inv)
			}
		}
	}
	if ref != nil {
		if inv, ok := commands.PrivateDateReply(commands.CapabilityID(ref.Capability), text); ok {
			return replyCommand(inv)
		}
	}
	if text == "下一页" || text == "下页" || text == "上一页" || text == "上页" {
		if ref == nil {
			return replyGuide("请回复要翻页的那条列表，再发「" + text + "」。")
		}
		args := ref.Next
		if strings.HasPrefix(text, "上") {
			args = ref.Previous
		}
		if len(args) > 0 {
			inv, ok := commands.NewInvocation(commands.CapabilityID(ref.Capability), args)
			if ok && inv.Policy().Effect == commands.EffectRead {
				return replyCommand(inv)
			}
		}
		return replyGuide("这张卡片没有" + text + "。")
	}
	// A detail lookup in reply to a card is also positional. Never reinterpret
	// it against a newer list if the card has expired or the actor differs.
	if inv := parsed.Invocation; in.ReplyTo != nil && parsed.Valid() && inv.ID() == commands.CapabilityTodo && len(inv.Args) == 2 && inv.Args[0] == "get" {
		var ids map[int]string
		if ref != nil && ref.Capability == string(commands.CapabilityTodo) {
			ids = ref.IDs
		}
		bound, err := commands.BindQuotedTaskNumber(inv, ids)
		if err != nil {
			return replyGuide("请发「待办」，再回复有这个序号的列表查看详情。")
		}
		return replyCommand(bound)
	}
	match := numberedReply.FindStringSubmatch(text)
	if match == nil {
		return Decision{}, false
	}
	return numberedCardAction(ref, match[1], match[2])
}

func numberedCardAction(ref *message.PrivateReply, action, position string) (Decision, bool) {
	n, err := strconv.Atoi(position)
	if err != nil || n < 1 {
		return replyGuide("请回复列表，并使用列表中显示的正整数序号。")
	}
	if strings.HasSuffix(action, "已读") {
		if ref == nil || ref.Capability != string(commands.CapabilityNotify) || ref.IDs[n] == "" {
			return replyGuide("先发「未读」查看消息，再回复该列表发「已读1」标记第 1 条。")
		}
		inv, ok := commands.NewInvocation(commands.CapabilityNotify, []string{"read", ref.IDs[n]})
		if !ok {
			return replyGuide("无法定位这条消息。请重新发送「未读」。")
		}
		return replyCommand(inv)
	}
	if ref == nil || ref.Capability != string(commands.CapabilityTodo) && ref.Capability != string(commands.CapabilityHomework) {
		source := "「待办」"
		if action == "完成" || action == "恢复" {
			source += "或「作业」"
		}
		return replyGuide("请先发" + source + "，再回复对应的列表发「" + action + position + "」。")
	}
	id := commands.CapabilityID(ref.Capability)
	if ref.IDs[n] == "" {
		return replyGuide("这张列表没有第 " + position + " 条，请回复包含该序号的那一页。")
	}
	switch action {
	case "查看", "详情":
		if id != commands.CapabilityTodo {
			return replyGuide("这张作业列表可以回复「完成" + position + "」或「恢复" + position + "」。")
		}
		inv, ok := commands.NewInvocation(id, []string{"get", "id:" + ref.IDs[n]})
		if ok {
			return replyCommand(inv)
		}
	case "删除", "删":
		if id != commands.CapabilityTodo {
			return replyGuide("不能在这里删除作业。作业状态没有改变。")
		}
		action = "删除"
	}
	// The coordinator resolves the reference again at mutation preflight,
	// just like for a fully spelled command, including the confirmation gate.
	inv, ok := commands.NewInvocation(id, []string{action, position})
	if !ok || inv.Policy().Effect == commands.EffectRead {
		return replyGuide("请重新查看列表后再试。")
	}
	return replyCommand(inv)
}
