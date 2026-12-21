package commands

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// AmbiguousWrite protects both direct dispatch and model tool calls. Free-form
// task titles double as an implicit add. Require an explicit action when a
// question or refusal could otherwise become the title or a mutation target.
func AmbiguousWrite(raw string, parsed ParseResult) bool {
	inv := parsed.Invocation
	if !parsed.Valid() || inv.Policy().Effect == EffectRead {
		return false
	}
	switch inv.ID() {
	case CapabilityTodo:
		if firstArgIn(inv.Args, "add", "update") {
			return false
		}
	case CapabilityHomework:
	default:
		return false
	}
	return conversationalText(raw)
}

// PreferConversation only applies to private chat. Explicit commands, host
// controls and web links retain their own validation and payload syntax.
func PreferConversation(raw string, parsed ParseResult, enabled bool) bool {
	inv := parsed.Invocation
	if !parsed.Recognized() || strings.HasPrefix(strings.TrimSpace(raw), "/") || inv.IsDirectoryLink() || inv.ID() == CapabilityFeedback || inv.ID() == CapabilityHelp || inv.NaturalRoute == "calendar_link" {
		return false
	}
	if parsed.Valid() && inv.Policy().Effect != EffectRead {
		if AmbiguousWrite(raw, parsed) {
			return true
		}
		return enabled && inv.ID() == CapabilityTodo && !firstArgIn(inv.Args, "add", "done", "undo", "delete", "update") && firstArgIs(strings.Fields(raw), "待办")
	}
	if !enabled {
		return false
	}
	if conversationalText(raw) {
		return true
	}
	if !parsed.Valid() {
		// Keep short typos and structured arguments on the local correction path.
		for _, word := range strings.Fields(raw) {
			if inv.ID() != CapabilityReminder && utf8.RuneCountInString(word) > 4 && strings.ContainsFunc(word, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				return true
			}
		}
		return false
	}
	switch inv.NaturalRoute {
	case "schedule", "bus":
		return true
	case "room_map":
		return containsAny(raw, []string{"帮", "查", "请", "我", "走", "告诉"})
	}
	return false
}

func conversationalText(raw string) bool {
	text := strings.TrimSpace(raw)
	return strings.HasSuffix(text, "吗") || strings.HasSuffix(text, "呢") || containsAny(text, []string{
		"？", "?", "怎么", "如何", "什么", "哪些", "多少", "几个", "几点", "在哪", "哪里", "有没有", "能不能", "还有", "有啥", "是不是", "可不可以",
		"帮我", "帮忙", "麻烦", "我想", "我需要", "我能", "顺便", "同时", "然后", "以及", "并且", "能否", "请问", "看看", "查一下", "提醒我",
		"别删", "不要", "不用", "别再", "别加", "不想", "先别", "不需要", "别动", "算了",
	})
}
