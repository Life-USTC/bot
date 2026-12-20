package commands

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/textutil"
)

func notifyArgsAcceptable(args []string) bool {
	if !hasArgs(args) {
		return true
	}
	if firstArgIs(args, "read") {
		return len(args) == 2 && strings.TrimSpace(args[1]) != ""
	}
	if firstArgIn(args, "unread", "list") {
		if len(args) == 1 {
			return true
		}
		page, err := strconv.Atoi(args[1])
		return len(args) == 2 && err == nil && page > 0 && page <= 100000
	}
	if firstArgIn(args, "status", "help") {
		return len(args) == 1
	}
	if firstArgIn(args, "on", "off") {
		return len(args) == 1
	}
	if args[0] == "weather" {
		_, valid := parseDailyWeather(args)
		return valid
	}
	if args[0] == "rain" {
		if len(args) == 1 || (len(args) == 2 && firstArgIn(args[1:], "status", "on", "off")) {
			return true
		}
		if len(args) == 3 && args[1] == "on" {
			_, ok := weatherLocationFilter(args[2:])
			return ok
		}
		return false
	}
	if firstArgIn(args, "classes", "exams", "homework", "young", "todos", "changes", "recurring") {
		return len(args) == 1 || len(args) == 2 && (args[1] == "on" || args[1] == "off")
	}
	return false
}

// A numbered action is different from a free-form title. A question or a
// second number without a separator must not become a fuzzy title match.
var unclearTaskNumber = regexp.MustCompile(`^[+-]?[0-9０-９]+(?:[?？!！。吗呢]|\s+(?:[0-9０-９]|和|或))`)

// Numeric targets are display positions. Reject zero, negative and oversized
// positions before auth or preflight, without affecting titles or explicit IDs.
func invalidTaskPosition(value string) bool {
	n := textutil.PlainDigits(strings.TrimSpace(value))
	if !targetNumberPattern.MatchString(n) {
		return false
	}
	position, err := strconv.Atoi(n)
	return err != nil || position < 1
}

func taskTargetAcceptable(args []string) bool {
	target := strings.TrimSpace(joinedArgs(args))
	if target == "" || strings.ContainsAny(target, "?？") {
		return false
	}
	for _, part := range splitTodoTargets(target) {
		if unclearTaskNumber.MatchString(part) || invalidTaskPosition(part) {
			return false
		}
	}
	return true
}

// When a short action isn't recognized, it must not silently become a title.
// Anchor the whole phrase so real titles such as 完成一篇读书报告 still work.
var ambiguousTaskAction = regexp.MustCompile(`^(?:请)?(?:删除|删|完成|已完成|做完|恢复|撤销|取消|查看|打开|编号|修改|更新|改)\s*第?[+-]?[0-9０-９零一二两三四五六七八九十]+条?[?？!！。]?$`)
var multipleTaskNumbers = regexp.MustCompile(`^[0-9０-９]+(?:\s*[,，;；、/]\s*[0-9０-９]+)+$`)

func todoArgsAcceptable(args []string) bool {
	switch {
	case firstArgIn(args, "done", "undo", "delete"):
		return taskTargetAcceptable(args[1:])
	case firstArgIs(args, "add"):
		return len(args) >= 2 && strings.TrimSpace(joinedArgs(args[1:])) != ""
	case firstArgIs(args, "update"):
		return len(args) >= 3 && !invalidTaskPosition(args[1])
	case hasArgs(args):
		// A typo after an action (e.g. 完成1？) is not a new title.
		if firstArgIs(args, "get") {
			return !unclearTaskNumber.MatchString(joinedArgs(args[1:])) && !invalidTaskPosition(joinedArgs(args[1:]))
		}
		title := joinedArgs(args)
		return !malformedTaskAction.MatchString(args[0]) && !unclearTaskNumber.MatchString(title) &&
			!ambiguousTaskAction.MatchString(title) && !multipleTaskNumbers.MatchString(title)
	default:
		return true
	}
}

func homeworkArgsAcceptable(args []string) bool {
	if !hasArgs(args) {
		return true
	}
	if firstArgIsHelp(args) {
		return len(args) == 1
	}
	switch normToken(args[0]) {
	case "done", "undo":
		return taskTargetAcceptable(args[1:])
	case "get":
		if len(args) != 2 {
			return false
		}
		if id, explicit := todoTargetID(args[1]); explicit {
			return id != "" && !strings.ContainsAny(id, ",，;；\r\n\t")
		}
		return targetNumberPattern.MatchString(args[1]) && !invalidTaskPosition(args[1])
	}
	_, err := parseHomeworkListArgs(args)
	return err == nil
}

func scheduleArgsAcceptable(args []string) bool {
	if !hasArgs(args) || firstArgIsHelp(args) {
		return true
	}
	if len(args) > 1 {
		return false
	}
	arg := args[0]
	if _, ok := normalizeScheduleDay(normToken(arg)); ok {
		return true
	}
	switch arg {
	case "this-week", "next-week":
		return true
	}
	if strings.HasPrefix(arg, "week-date:") || strings.HasPrefix(arg, "week-number:") || strings.HasPrefix(arg, "date:") || strings.HasPrefix(arg, "semester:") {
		return true
	}
	if _, ok := normalizeScheduleWeekTarget(arg); ok {
		return true
	}
	if _, ok := normalizeScheduleDateToken(arg); ok {
		return true
	}
	return false
}

func busCommandArgsAcceptable(args []string) bool {
	if !hasArgs(args) || firstArgIsHelp(args) {
		return true
	}
	if busPreferenceArgs(args) {
		return busPreferenceArgsAcceptable(args)
	}
	routeArgs, options := busQueryArgs(args, time.Now())
	if options.QueryError != "" {
		return false
	}
	return busRouteArgsAcceptable(routeArgs)
}

func busRouteArgsAcceptable(args []string) bool {
	for _, arg := range args {
		if knownCampusName(arg) {
			continue
		}
		switch normToken(arg) {
		case "from", "to", "从", "到", "去", "往":
			continue
		default:
			return false
		}
	}
	return true
}

func busPreferenceArgsAcceptable(args []string) bool {
	args = copyArgs(args)
	if firstArgIn(args, "preference", "preferences", "pref", "prefs", "偏好", "默认") {
		args = args[1:]
	}
	if len(args) == 0 {
		return true
	}
	switch normToken(args[0]) {
	case "set", "设置":
		args = args[1:]
		if _, ok := parseBusShowSouth(args); ok {
			return len(args) == 2
		}
		// Timetable queries stop after the first two campuses. A preference
		// write must account for every argument, including repeated switches.
		campuses := 0
		departed := false
		for i := 0; i < len(args); i++ {
			switch normToken(args[i]) {
			case "show-departed", "departed", "已发车", "已出发":
				if departed {
					return false
				}
				departed = true
				if i+1 < len(args) && busBoolArg(args[i+1]) {
					i++
				}
			default:
				if !knownCampusName(args[i]) {
					return false
				}
				campuses++
			}
		}
		return campuses == 2 || (campuses == 0 && departed)
	case "show-departed", "departed", "已发车", "已出发":
		return len(args) == 1 || len(args) == 2 && busBoolArg(args[1])
	case "南区", "南区校车", "show-south", "south-campus":
		return len(args) == 2 && busBoolArg(args[1])
	default:
		return false
	}
}

func subscriptionArgsAcceptable(args []string) bool {
	if !hasArgs(args) {
		return true
	}
	if firstArgIsHelp(args) {
		return len(args) == 1
	}
	switch args[0] {
	case "link", "链接", "日历":
		return len(args) == 1
	case "import", "导入", "添加", "新增", "remove", "取消", "删除", "移除", "退订":
		targetArgs, _, ok := splitSubscriptionMutationArgs(args[1:])
		return ok && sectionCodeListAcceptable(joinedArgs(targetArgs))
	default:
		return false
	}
}

func sectionCodeListAcceptable(raw string) bool {
	return len(extractSectionCodes(raw)) > 0
}

func examArgsAcceptable(args []string) bool {
	if !hasArgs(args) {
		return true
	}
	if firstArgIsHelp(args) {
		return len(args) == 1
	}
	remaining, _, err := extractListPage(args)
	return err == nil && len(remaining) == 0
}

func acceptedCommandResult(raw, name string, args []string) ParseResult {
	if name == "" {
		return ParseResult{Status: ParseStatusUnknown}
	}
	descriptor, ok := descriptorForID(name)
	if !ok {
		return ParseResult{Status: ParseStatusUnknown}
	}
	args = copyArgs(args)
	if descriptor.Normalize != nil {
		args = descriptor.Normalize(args)
	}
	result := ParseResult{
		Status: ParseStatusValid,
		Invocation: Invocation{
			Capability: descriptor,
			Name:       string(descriptor.ID),
			Args:       args,
			Raw:        raw,
		},
	}
	if !descriptor.Accepts(args) {
		result.Status = ParseStatusInvalid
	}
	return result
}

func acceptedCommand(raw, name string, args []string) (Invocation, bool) {
	result := acceptedCommandResult(raw, name, args)
	if !result.Valid() {
		return Invocation{}, false
	}
	return result.Invocation, true
}
