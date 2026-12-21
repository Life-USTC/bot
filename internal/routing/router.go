package routing

import (
	"strings"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

type Action string

const (
	ActionConfirmationSetting Action = "confirmation_setting"
	ActionIgnore              Action = "ignore"
	ActionGuide               Action = "guide"
	ActionCommand             Action = "command"
	ActionAgent               Action = "agent"
)

type Activation string

const (
	ActivationDirect      Activation = "direct"
	ActivationCommand     Activation = "command"
	ActivationPublicQuery Activation = "public_query"
	ActivationMention     Activation = "mention"
	ActivationReply       Activation = "reply"
)

type Decision struct {
	Action     Action
	Activation Activation
	Invocation commands.Invocation
	Guide      string
}

// Decide is the single pre-persistence routing decision. Ambient shared-chat
// text must leave here as Ignore; execution never performs a second fallback.
func Decide(inbound message.Inbound, replyContext *message.ResponseContext) Decision {
	return DecideWithAgent(inbound, replyContext, true)
}

// DecideWithAgent retains deterministic queries on command-only installations.
func DecideWithAgent(inbound message.Inbound, replyContext *message.ResponseContext, enabled bool) Decision {
	identity := store.Identity{ConversationType: inbound.Conversation.Type}
	switch store.SurfaceForConversation(identity) {
	case store.ConversationSurfaceDirect:
		return decideDirect(inbound, replyContext, enabled)
	case store.ConversationSurfaceShared:
		return decideShared(inbound, replyContext)
	default:
		return Decision{Action: ActionIgnore}
	}
}

// CommandGuide checks the original message, before normalization can lose a
// second command or turn an attachment caption into an authorized write. Also
// used for jobs admitted by an older version but not yet executed.
func CommandGuide(in message.Inbound, inv commands.Invocation) string {
	if strings.ContainsAny(in.Text, "\r\n") && commands.HasAdditionalCommandLine(in.Text) {
		return commands.MultipleCommandsGuide
	}
	if !in.HasAttachments() {
		return ""
	}
	isWrite := inv.Capability != nil && inv.Policy().Effect != commands.EffectRead
	if isWrite || numberedReply.MatchString(textutil.PlainDigits(strings.TrimSpace(in.Text))) {
		return "消息里有附件，未执行操作。\n请单独发送文字指令。"
	}
	return ""
}

// ConfirmationSetting is a host control. It is intentionally absent from
// the model's tool registry and accepts only standalone private text.
func ConfirmationSetting(text string) (*bool, bool) {
	var enable bool
	switch strings.TrimSpace(text) {
	case "操作确认", "操作确认状态":
		return nil, true
	case "开启操作确认", "打开操作确认", "操作确认 开":
		enable = true
	case "关闭操作确认", "操作确认 关":
		enable = false
	default:
		return nil, false
	}
	return &enable, true
}

func decideDirect(inbound message.Inbound, reply *message.ResponseContext, enabled bool) Decision {
	if _, ok := ConfirmationSetting(inbound.Text); ok {
		if inbound.HasAttachments() {
			return Decision{Action: ActionGuide, Activation: ActivationDirect, Guide: "请单独发送文字设置操作确认。"}
		}
		return Decision{Action: ActionConfirmationSetting, Activation: ActivationDirect}
	}
	parsed := commands.ParseCommand(inbound.Text)
	if guide := CommandGuide(inbound, parsed.Invocation); guide != "" {
		return Decision{Action: ActionGuide, Activation: ActivationDirect, Guide: guide}
	}
	if d, ok := privateFollowUp(inbound, reply, parsed); ok {
		return d
	}
	if commands.PreferConversation(inbound.Text, parsed, enabled) {
		return Decision{Action: ActionAgent, Activation: ActivationDirect}
	}
	if parsed.Recognized() {
		return Decision{Action: ActionCommand, Activation: ActivationDirect, Invocation: parsed.Invocation}
	}
	if strings.TrimSpace(inbound.Text) == "" && !inbound.HasAttachments() {
		return Decision{Action: ActionIgnore}
	}
	return Decision{Action: ActionAgent, Activation: ActivationDirect}
}

func decideShared(inbound message.Inbound, replyContext *message.ResponseContext) Decision {
	addressed := inbound.BotMentioned || replyContext != nil
	if !addressed && bareHelpRequest(inbound.Text) {
		return Decision{Action: ActionIgnore}
	}
	parsed := commands.ParseCommand(inbound.Text)
	if guide := CommandGuide(inbound, parsed.Invocation); guide != "" {
		if !addressed {
			return Decision{Action: ActionIgnore}
		}
		activation := ActivationReply
		if inbound.BotMentioned {
			activation = ActivationMention
		}
		return Decision{Action: ActionGuide, Activation: activation, Guide: guide}
	}
	if replyContext != nil && !inbound.HasAttachments() {
		if base, ok := commands.NewInvocation(commands.CapabilityID(replyContext.Capability), replyContext.Arguments); ok {
			if invocation, ok := commands.ParsePublicFollowUp(base, inbound.Text); ok {
				return Decision{Action: ActionCommand, Activation: ActivationReply, Invocation: invocation}
			}
		}
	}

	if !addressed && unknownSlashRequest(inbound.Text, parsed) {
		return Decision{Action: ActionIgnore}
	}
	if parsed.Recognized() {
		policy := parsed.Invocation.Policy()
		explicit := parsed.Invocation.NaturalRoute == ""
		if policy.DataScope == commands.DataScopePublic {
			// Exact public commands are intentionally available in a group. A
			// natural-language match is a retrieval aid and must still be
			// explicitly addressed before it can activate the bot.
			if !explicit && !addressed {
				return Decision{Action: ActionIgnore}
			}
			activation := ActivationCommand
			if !explicit {
				activation = ActivationPublicQuery
			}
			if inbound.BotMentioned {
				activation = ActivationMention
			} else if replyContext != nil {
				activation = ActivationReply
			}
			return Decision{Action: ActionCommand, Activation: activation, Invocation: parsed.Invocation}
		}
		if policy.DataScope == commands.DataScopeUserPrivate && addressed {
			activation := ActivationCommand
			if inbound.BotMentioned {
				activation = ActivationMention
			} else if replyContext != nil {
				activation = ActivationReply
			}
			return Decision{Action: ActionCommand, Activation: activation, Invocation: parsed.Invocation}
		}
		return Decision{Action: ActionIgnore}
	}

	if addressed {
		activation := ActivationReply
		if inbound.BotMentioned {
			activation = ActivationMention
		}
		return Decision{Action: ActionAgent, Activation: activation}
	}
	return Decision{Action: ActionIgnore}
}

func bareHelpRequest(text string) bool {
	switch strings.TrimSpace(text) {
	case "?", "？":
		return true
	default:
		return false
	}
}

func unknownSlashRequest(text string, parsed commands.ParseResult) bool {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return false
	}
	if parsed.Invocation.ID() != commands.CapabilityHelp || parsed.Invocation.IsDirectoryLink() {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(fields[0])) {
	case "/help", "/?":
		return false
	default:
		return true
	}
}
