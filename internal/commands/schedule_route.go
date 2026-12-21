package commands

import "strings"

var naturalSchedulePrefixes = []string{
	"麻烦帮我查询一下", "可以帮我查询一下", "帮我查询一下", "麻烦查询一下", "请查询一下",
	"请帮我查询", "帮我查询", "麻烦查询", "请查询",
	"麻烦帮我查一下", "麻烦帮我看一下", "可以帮我查一下", "可以帮我看一下",
	"我想知道", "我想看看", "我想查查", "我想看", "我想查", "帮我查一下", "帮我看一下",
	"麻烦查一下", "麻烦看一下", "请帮我查", "请帮我看", "请查一下", "请看一下",
	"想知道", "想看看", "想查查", "查一下", "看一下", "帮我查", "帮我看",
	"麻烦查", "麻烦看", "请查", "请看", "查询", "查查", "看看", "想看", "想查", "查", "看",
}

var naturalScheduleSuffixes = []string{"可以吗", "好吗", "谢谢", "吧", "呢", "呀", "吗"}

var ambiguousScheduleMarkers = []string{
	"还有", "顺便", "并且", "同时", "以及", "然后", "提醒", "添加", "修改", "删除",
	"为什么", "怎么", "如何", "解释", "比较", "推荐", "天气", "校车", "作业", "考试", "待办", "日程",
}

// parseNaturalScheduleIntent only accepts a narrow read-only grammar, then
// delegates target normalization to the canonical schedule command parser.
func parseNaturalScheduleIntent(raw string) ParseResult {
	text := strings.Join(strings.Fields(strings.TrimSpace(raw)), "")
	text = strings.Trim(text, "，,。！？!?；;")
	if text == "" || containsAny(text, ambiguousScheduleMarkers) {
		return ParseResult{Status: ParseStatusUnknown}
	}
	withoutPrefix := trimFirstPrefix(text, naturalSchedulePrefixes)
	explicitRequest := withoutPrefix != text
	text = withoutPrefix
	text = trimFirstPrefix(text, []string{"我的", "我"})
	text = trimFirstSuffix(text, naturalScheduleSuffixes)
	text = strings.Trim(text, "，,。！？!?；;")

	for _, ending := range []string{"有什么课", "有哪些课", "上什么课", "上哪些课", "有哪些课程", "有什么课程", "有课", "有几节课", "的课"} {
		if target, ok := strings.CutSuffix(text, ending); ok {
			if target == "" && strings.HasSuffix(ending, "课程") {
				break
			}
			if target == "" && (ending == "有课" || ending == "的课") {
				return ParseResult{Status: ParseStatusUnknown}
			}
			// “老师的课” and “这门课有哪些课程” aren't personal schedules.
			// Only accept the broader endings for known dates or weeks.
			if ending == "的课" || strings.HasSuffix(ending, "课程") {
				return routedScheduleCommand(raw, target+"课表", false)
			}
			return routedScheduleCommand(raw, target+"课表", explicitRequest)
		}
	}

	if strings.Count(text, "课表") != 1 {
		return ParseResult{Status: ParseStatusUnknown}
	}
	text = strings.Replace(text, "个人课表", "课表", 1)
	text = strings.ReplaceAll(text, "的课表", "课表")
	return routedScheduleCommand(raw, text, explicitRequest)
}

func routedScheduleCommand(raw, compact string, acceptInvalid bool) ParseResult {
	if compact == "课表" {
		result := acceptedCommandResult(raw, "schedule", nil)
		result.Invocation.NaturalRoute = "schedule"
		return result
	}
	name, args, ok := normalizeJoinedCommand(compact, nil)
	if !ok || name != "schedule" {
		if !acceptInvalid {
			return ParseResult{Status: ParseStatusUnknown}
		}
		target := strings.TrimSpace(strings.Replace(compact, "课表", "", 1))
		result := acceptedCommandResult(raw, "schedule", []string{target})
		result.Invocation.NaturalRoute = "schedule"
		return result
	}
	result := acceptedCommandResult(raw, name, args)
	result.Invocation.NaturalRoute = "schedule"
	return result
}

func trimFirstPrefix(value string, prefixes []string) string {
	for _, prefix := range prefixes {
		if strings.HasPrefix(value, prefix) {
			return strings.TrimPrefix(value, prefix)
		}
	}
	return value
}

func trimFirstSuffix(value string, suffixes []string) string {
	for _, suffix := range suffixes {
		if strings.HasSuffix(value, suffix) {
			return strings.TrimSuffix(value, suffix)
		}
	}
	return value
}

func containsAny(value string, markers []string) bool {
	for _, marker := range markers {
		if strings.Contains(value, marker) {
			return true
		}
	}
	return false
}
