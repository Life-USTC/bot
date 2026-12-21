package botapp

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

const confirmationPrompt = "本项请回复「确认」或「取消」。"

type executionReceipts struct {
	Lines []string
	IDs   []string
}

// formatExecutionReceipt renders the invocation stored in a durable execution.
// The execution result is deliberately kept out of the invocation itself: the
// host already sends the model-facing result, while this line records which
// command or tool was actually run and its terminal state.
func formatExecutionReceipt(execution store.CapabilityExecution) (string, bool) {
	line, visible := executionReceiptLine(execution)
	if visible && execution.State == store.CapabilityExecutionUnknown && (execution.Effect == "write" || execution.Effect == "destructive") {
		line += "\n请先核对结果，勿重复提交。"
	}
	return line, visible
}

func executionReceiptLine(execution store.CapabilityExecution) (string, bool) {
	status := capabilityExecutionActionReceiptStatus(execution.State)
	capability := strings.TrimSpace(execution.Capability)
	prefix, name, prefixed := strings.Cut(capability, ":")
	if prefixed && (strings.EqualFold(prefix, "mcp") || strings.EqualFold(prefix, "tool")) {
		// The legacy MCP subject can be an unredacted second copy of the
		// arguments. Render only the structured, redacted invocation.
		return formatMCPExecutionReceipt(name, execution.Arguments, status)
	}
	if label, target := botMutationLabel(execution); label != "" {
		line := "#" + label + "（" + status + "）"
		if target != "" {
			line += "\n" + target
		}
		return line, true
	}
	command := botExecutionCommand(capability, execution.Arguments)
	return formatBotExecutionReceipt(command, status, capabilityExecutionActionReceiptDetail(execution))
}

// Only shorten an invocation when the visible target and operation are
// unambiguous. Unrecognized and multi-field edits retain their arguments.
func botMutationLabel(execution store.CapabilityExecution) (string, string) {
	inv, valid := commands.NewInvocation(commands.CapabilityID(execution.Capability), execution.Arguments)
	if !valid || inv.Policy().Effect == commands.EffectRead {
		return "", ""
	}
	label := commands.ReceiptForInvocation(inv)
	target := strings.TrimSpace(execution.Receipt.Subject)
	if target == "" {
		target = label.Subject
	}
	if strings.ContainsAny(target, "\r\n\t") || strings.HasPrefix(target, "## ") || strings.HasPrefix(target, "|") {
		target = strconv.Quote(target)
	}
	args := inv.Args
	switch inv.ID() {
	case commands.CapabilityTodo, commands.CapabilityHomework:
		if len(args) >= 2 && args[0] != "update" && target != "" {
			// Earlier releases appended the opaque ID to an already named
			// task. Keep it for confirmation if no position is available.
			if id, ok := strings.CutPrefix(args[1], "id:"); ok && execution.State == store.CapabilityExecutionSucceeded {
				if title, found := strings.CutSuffix(target, " ("+id+")"); found && strings.TrimSpace(title) != "" {
					target = title
				}
			}
			return label.Action + label.Resource, target
		}
	case commands.CapabilitySubscription:
		if len(args) >= 2 && target != "" && (args[0] == "import" || args[0] == "remove") {
			action := "收藏班级"
			if args[0] == "remove" {
				action = "取消收藏班级"
			}
			if target == args[1] {
				return action, target
			}
			return action, args[1] + "\n" + target
		}
	case commands.CapabilityReminder:
		if label.Action == "删除" || label.Action == "暂停" || label.Action == "恢复" {
			return label.Action + "周期提醒", target
		}
	case commands.CapabilityNotify:
		if len(args) == 1 && args[0] == "off" {
			return "关闭全部 QQ 通知", "保留站内提醒"
		}
		if len(args) >= 2 && (args[0] == "weather" || args[0] == "rain") {
			name := "每日天气"
			if args[0] == "rain" {
				name = "降雨提醒"
			}
			if args[1] == "off" {
				return "关闭" + name, "站内和 QQ"
			}
			subject, _, _ := strings.Cut(target, "：")
			return "开启" + name, strings.TrimLeft(strings.TrimPrefix(subject, name), " ·")
		}
		if len(args) == 2 && args[0] == "read" && execution.State != store.CapabilityExecutionAwaitingConfirmation {
			return "消息标为已读", ""
		}
		if len(args) == 2 && (args[1] == "on" || args[1] == "off") {
			topic, _, _ := strings.Cut(label.Subject, "：")
			if topic != "" && topic != "提醒" {
				action := "开启"
				if args[1] == "off" {
					action = "关闭"
				}
				return action + topic + "通知", ""
			}
		}
	case commands.CapabilityLogout:
		if execution.State == store.CapabilityExecutionAwaitingConfirmation {
			return "退出当前账户", ""
		}
	}
	return "", ""
}

func botExecutionCommand(capability string, arguments []string) string {
	capability = strings.TrimSpace(capability)
	invocation, ok := commands.NewInvocation(commands.CapabilityID(capability), arguments)
	if !ok {
		invocation, ok = commands.RestoreInvocation(commands.CapabilityID(capability), arguments)
	}
	if !ok {
		parts := make([]string, 0, len(arguments)+1)
		if capability != "" {
			parts = append(parts, capability)
		}
		for _, argument := range arguments {
			argument = strings.TrimSpace(argument)
			if strings.ContainsAny(argument, " \t\r\n\"") {
				argument = strconv.Quote(argument)
			}
			if argument != "" {
				parts = append(parts, argument)
			}
		}
		return strings.TrimSpace(strings.Join(parts, " "))
	}
	parts := make([]string, 0, len(invocation.Args)+1)
	name := string(invocation.ID())
	if descriptor, found := commands.CapabilityDescriptorFor(invocation.ID()); found {
		for _, form := range descriptor.Forms {
			if strings.IndexFunc(form, func(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }) >= 0 {
				name = form
				break
			}
		}
	}
	parts = append(parts, name)
	for _, argument := range invocation.Args {
		argument = strings.TrimSpace(argument)
		if strings.ContainsAny(argument, " \t\r\n\"") {
			argument = strconv.Quote(argument)
		}
		if argument != "" {
			parts = append(parts, argument)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func formatMCPExecutionReceipt(name string, arguments []string, status string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	argumentText := formatMCPExecutionArguments(arguments)
	if line, ok := friendlyToolReceipt(name, argumentText, status); ok {
		return line, true
	}
	invocation := "<" + name + "()>"
	if argumentText != "" {
		invocation = "<" + name + "(" + argumentText + ")>"
	}
	return invocation + formatCapabilityExecutionActionReceiptStatus(status, ""), true
}

func formatMCPExecutionArguments(arguments []string) string {
	if len(arguments) == 0 {
		return ""
	}
	values := make([]any, len(arguments))
	for index, argument := range arguments {
		var value any
		decoder := json.NewDecoder(strings.NewReader(argument))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil || !json.Valid([]byte(argument)) {
			// Malformed JSON cannot be safely redacted by field name.
			values[index] = "<invalid arguments>"
			continue
		}
		if index == 0 {
			if object, ok := value.(map[string]any); ok {
				// confirmed is a host-only authorization marker and is not an
				// argument supplied by the model.
				delete(object, "confirmed")
				if len(object) == 0 {
					value = nil
				}
			}
		}
		values[index] = redactReceiptArgument(value)
	}
	var value any = values
	if len(values) == 1 {
		if values[0] == nil {
			return ""
		}
		value = values[0]
	}
	var encoded strings.Builder
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(encoded.String(), "\n")
}

func redactReceiptArgument(value any) any {
	switch value := value.(type) {
	case map[string]any:
		redacted := make(map[string]any, len(value))
		for key, nested := range value {
			if receiptSecretKey(key) {
				redacted[key] = "<redacted>"
				continue
			}
			redacted[key] = redactReceiptArgument(nested)
		}
		return redacted
	case []any:
		redacted := make([]any, len(value))
		for index, nested := range value {
			redacted[index] = redactReceiptArgument(nested)
		}
		return redacted
	case string:
		return textutil.RedactCredentials(value)
	default:
		return value
	}
}

func receiptSecretKey(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	normalized = strings.NewReplacer("-", "", "_", "", " ", "").Replace(normalized)
	switch normalized {
	case "authorization", "apikey", "password", "passwd", "cookie", "credential",
		"credentials", "devicecode", "usercode", "privatekey", "setcookie":
		return true
	default:
		return strings.HasSuffix(normalized, "token") || strings.HasSuffix(normalized, "secret")
	}
}

func formatBotExecutionReceipt(command, status, detail string) (string, bool) {
	command = strings.TrimSpace(command)
	if command == "" {
		return "", false
	}
	return "#" + command + formatCapabilityExecutionActionReceiptStatus(status, detail), true
}

func formatCapabilityExecutionActionReceiptStatus(status, detail string) string {
	label := strings.TrimSpace(status)
	if label == "" {
		label = "状态未知"
	}
	if strings.HasPrefix(label, "待确认") {
		if displayDetail := receiptDisplayDetail(detail); displayDetail != "" {
			label += "：" + displayDetail
		}
	}
	return "（" + label + "）"
}

func receiptDisplayDetail(detail string) string {
	return strings.TrimSpace(detail)
}

func capabilityExecutionActionReceiptStatus(state store.CapabilityExecutionState) string {
	switch state {
	case store.CapabilityExecutionSucceeded:
		return "已完成"
	case store.CapabilityExecutionFailed:
		return "失败"
	case store.CapabilityExecutionAwaitingConfirmation:
		return "待确认"
	case store.CapabilityExecutionDenied:
		return "已拒绝"
	case store.CapabilityExecutionUnknown:
		return "结果未知"
	case store.CapabilityExecutionCancelled:
		return "已取消"
	case store.CapabilityExecutionExpired:
		return "已过期"
	case store.CapabilityExecutionWaitingAuth:
		return "等待登录"
	case store.CapabilityExecutionApproved, store.CapabilityExecutionRunning:
		return "执行中"
	default:
		return "状态未知"
	}
}

func capabilityExecutionActionReceiptDetail(execution store.CapabilityExecution) string {
	switch execution.State {
	case store.CapabilityExecutionAwaitingConfirmation:
		// The descriptor-owned subject may contain the authoritative target
		// resolved during preflight. Keep it beside the real invocation so a
		// confirmation receipt cannot hide which item will be changed.
		return strings.TrimSpace(execution.Receipt.Subject)
	default:
		return ""
	}
}

func (c *Coordinator) unsentExecutionReceipts(ctx context.Context, jobID int64, includeOnePending bool) (executionReceipts, error) {
	return c.unsentExecutionReceiptsForEffect(ctx, jobID, includeOnePending, "")
}

func (c *Coordinator) unsentExecutionReceiptsForEffect(ctx context.Context, jobID int64, includeOnePending bool, effect string) (executionReceipts, error) {
	executions, err := c.jobs.UnsentCapabilityExecutionsForJob(ctx, jobID)
	if err != nil {
		return executionReceipts{}, markConversationPersistenceError(err)
	}
	return collectExecutionReceipts(executions, includeOnePending, effect), nil
}

func collectExecutionReceipts(executions []store.CapabilityExecution, includeOnePending bool, effect string) executionReceipts {
	result := executionReceipts{}
	pendingIncluded := false
	for _, execution := range executions {
		// Ordinary direct writes normally present their own result. When opted
		// in, the confirmation prompt and cancellation must also be delivered.
		decision := execution.State == store.CapabilityExecutionAwaitingConfirmation || execution.State == store.CapabilityExecutionDenied
		showDecision := decision && execution.Effect == string(commands.EffectWrite)
		if !showDecision && effect != "" && !strings.EqualFold(strings.TrimSpace(execution.Effect), strings.TrimSpace(effect)) {
			continue
		}
		if execution.State == store.CapabilityExecutionAwaitingConfirmation {
			if !includeOnePending || pendingIncluded {
				continue
			}
			pendingIncluded = true
		}
		line, visible := formatExecutionReceipt(execution)
		if !visible {
			continue
		}
		// The answer covers successful reads. Commit every execution ID with
		// that answer so a resumed job cannot surface old query receipts.
		result.IDs = append(result.IDs, execution.ID)
		if execution.Effect == "read" {
			if execution.State == store.CapabilityExecutionSucceeded {
				continue
			}
			if execution.State == store.CapabilityExecutionFailed {
				switch execution.Capability {
				case "tool:render_typst", "tool:inspect_image", "tool:lookup_typst_docs",
					"tool:search_bot_commands", "tool:search_campus_tools", "tool:run_bot_command", "tool:call_campus_tool":
					continue
				}
				if strings.HasPrefix(line, "<") {
					line = "有一项查询失败，请稍后再试。"
				}
			}
		}
		result.Lines = append(result.Lines, line)
	}
	return result
}

// CommandConfirmation presents the next pending destructive command alongside
// any unsent results, returning only the receipt IDs shown to the user.
func CommandConfirmation(response commands.Response, unsent []store.CapabilityExecution) (commands.Response, []string) {
	receipts := collectExecutionReceipts(unsent, true, string(commands.EffectDestructive))
	if !responseHasContent(response) {
		response.Kind = "command_confirmation"
	}
	return appendReceiptLines(response, confirmationPrompt, receipts), receipts.IDs
}

func appendReceiptLines(response commands.Response, prompt string, receipts executionReceipts) commands.Response {
	parts := make([]string, 0, 2)
	if len(receipts.Lines) > 0 {
		parts = append(parts, strings.Join(receipts.Lines, "\n"))
	}
	if prompt = strings.TrimSpace(prompt); prompt != "" {
		parts = append(parts, prompt)
	}
	receiptText := strings.Join(parts, "\n\n")
	if receiptText == "" {
		if len(receipts.IDs) > 0 && !responseHasContent(response) {
			return commands.Response{Kind: "agent", Text: "这次没有可显示的结果，请换个说法再试。", TextOrigin: commands.ResponseTextOriginHostAction}
		}
		return response
	}
	if len(response.Parts) > 0 {
		if receiptText != "" {
			response.Parts = append(response.Parts, commands.Response{Text: receiptText, Kind: "agent_receipt"})
		}
		return response
	}
	if response.Image != nil && receiptText != "" {
		return commands.Response{Parts: []commands.Response{
			response,
			{Text: receiptText, Kind: "agent_receipt"},
		}}
	}
	if response.TextOrigin == commands.ResponseTextOriginLLM && receiptText != "" {
		return commands.Response{Parts: []commands.Response{
			response,
			{Text: receiptText, Kind: "agent_receipt"},
		}}
	}
	if text := strings.TrimSpace(response.Text); text != "" {
		if receiptText != "" {
			response.Text = text + "\n\n" + receiptText
		} else {
			response.Text = text
		}
	} else {
		response.Text = receiptText
	}
	if response.Kind == "" {
		response.Kind = "agent_receipt"
	}
	return response
}

func combineResponses(responses ...commands.Response) commands.Response {
	parts := make([]commands.Response, 0, len(responses))
	for _, response := range responses {
		for _, item := range flattenResponseParts(response) {
			if strings.TrimSpace(item.Text) == "" && item.Image == nil {
				continue
			}
			parts = append(parts, item)
		}
	}
	if len(parts) == 0 {
		return commands.Response{}
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return commands.Response{Parts: parts}
}
