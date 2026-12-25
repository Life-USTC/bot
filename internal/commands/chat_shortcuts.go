package commands

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Life-USTC/Bot/internal/textutil"
)

// Short forms use the same descriptors, target validation and confirmation
// policy as the long forms. Natural phrases shouldn't activate an idle group.
func chatShortcut(raw string, fields []string) ParseResult {
	if strings.ContainsAny(raw, "\r\n") || strings.HasPrefix(raw, "/") {
		return ParseResult{Status: ParseStatusUnknown}
	}
	route := func(id CapabilityID, args ...string) ParseResult {
		result := acceptedCommandResult(raw, string(id), args)
		result.Invocation.NaturalRoute = "shortcut"
		return result
	}
	// Only trim question punctuation for reads. For example, a question
	// about deleting an item must never be interpreted as an instruction.
	text := strings.TrimRight(raw, "？?。！!")
	switch text {
	case "开始使用", "新手引导", "新手", "用法", "你能做什么", "你会什么", "你有什么功能", "你能干什么", "怎么用", "使用帮助":
		return route(CapabilityHelp)
	case "登录状态", "登陆状态":
		return route(CapabilityLogin, "status")
	case "我的账号", "我的账户":
		return route(CapabilityAccount)
	case "下一节", "下节课", "下节课在哪", "下节课在哪里", "下节课在哪上", "下节课几点", "下一节课在哪", "下一节课在哪里", "下一节课在哪上", "下一节课几点", "我下一节课几点", "我下节课在哪":
		return route(CapabilityNextClass)
	case "空教室", "自习室", "查空教室", "哪里有空教室":
		return route(CapabilityRoomMap)
	case "查日程", "我的日程":
		return route(CapabilityCalendar)
	case "我的考试", "考试安排", "最近有什么考试", "最近有哪些考试":
		return route(CapabilityExam)
	case "我的作业", "还有什么作业", "有哪些作业", "作业有哪些", "还有什么要交的", "未完成作业":
		return route(CapabilityHomework)
	case "作业全部", "全部作业":
		return route(CapabilityHomework, "all")
	case "我的待办", "待办列表", "有哪些待办":
		return route(CapabilityTodo)
	case "待办全部", "全部待办":
		return route(CapabilityTodo, "all")
	case "已完成待办", "待办已完成":
		return route(CapabilityTodo, "completed")
	case "未完成待办", "待办未完成":
		return route(CapabilityTodo, "pending")
	case "未读", "未读消息", "未读通知", "通知未读":
		return route(CapabilityNotify, "unread")
	case "消息", "我的通知", "消息中心", "全部消息", "全部通知", "通知全部":
		return route(CapabilityNotify, "list")
	case "旧提醒":
		return route(CapabilityReminder, "local", "list")
	case "降雨提醒":
		return route(CapabilityNotify, "rain", "status")
	case "提醒列表", "我的提醒":
		return route(CapabilityReminder)
	case "我选了什么课", "我选了哪些课", "我的课程", "已选课":
		return route(CapabilityMySubscribedSections)
	case "日历订阅", "课表链接":
		return route(CapabilitySubscription, "link")
	case "我跟踪的活动", "我收藏的活动":
		return route(CapabilityYoungSubscription)
	case "我关注的主办方", "我收藏的主办方":
		return route(CapabilityYoungSubscription, "主办方")
	case "第几周", "第几周了", "这周是第几周", "现在第几周", "今天第几周", "现在是第几周", "本周是第几周", "现在是第几教学周":
		return route(CapabilitySemester, "week")
	case "当前学期", "现在什么学期":
		return route(CapabilitySemester)
	case "班车", "今天的校车":
		return route(CapabilityBus)
	case "我的校车":
		return route(CapabilityBus, "我的路线")
	case "下一班", "下一班校车", "校车下一班", "校车 下一班":
		return route(CapabilityBus, "下一班", "我的路线")
	}
	if m := agendaPhrase.FindStringSubmatch(text); m != nil {
		return route(CapabilityCalendar, m[1])
	}
	if m := weatherPhrase.FindStringSubmatch(text); m != nil && raw != "天气" {
		location := m[1] + m[2]
		if location == "" {
			return route(CapabilityWeather)
		}
		return route(CapabilityWeather, location)
	}
	if m := listPagePhrase.FindStringSubmatch(text); m != nil {
		page := textutil.PlainDigits(m[2])
		if n, ok := chineseScheduleWeekNumber(page); ok {
			page = strconv.Itoa(n)
		}
		switch m[1] {
		case "全部待办":
			return route(CapabilityTodo, "all", "第"+page+"页")
		case "已完成待办":
			return route(CapabilityTodo, "completed", "第"+page+"页")
		case "全部作业":
			return route(CapabilityHomework, "all", "第"+page+"页")
		case "消息", "消息中心", "全部消息", "全部通知", "通知全部":
			return route(CapabilityNotify, "list", page)
		case "未读", "未读消息", "未读通知", "通知未读":
			return route(CapabilityNotify, "unread", page)
		}
		id := map[string]CapabilityID{"待办": CapabilityTodo, "作业": CapabilityHomework, "考试": CapabilityExam}[m[1]]
		return route(id, "第"+page+"页")
	}
	if args, ok := compactBusArgs(text, fields); ok {
		return route(CapabilityBus, args...)
	}
	switch raw {
	case "登陆":
		return route(CapabilityLogin)
	case "退出登录", "登出":
		return route(CapabilityLogout)
	}
	if len(fields) > 1 && firstArgIn(fields, "添加待办", "待办添加", "加个待办") {
		return route(CapabilityTodo, append([]string{"add"}, fields[1:]...)...)
	}
	if m := numberedAction.FindStringSubmatch(raw); m != nil {
		id := CapabilityTodo
		if m[1]+m[4] == "作业" {
			id = CapabilityHomework
		}
		action := m[2] + m[3]
		if id == CapabilityHomework && action == "删除" {
			return ParseResult{Status: ParseStatusUnknown}
		}
		if action == "查看" {
			action = "get"
		}
		return route(id, action, textutil.PlainDigits(m[5]))
	}
	if m := taskNumber.FindStringSubmatch(text); m != nil {
		id := CapabilityTodo
		if m[1] == "作业" {
			id = CapabilityHomework
		}
		return route(id, "get", textutil.PlainDigits(m[2]))
	}
	if m := favoriteCode.FindStringSubmatch(raw); m != nil {
		action := "import"
		if m[1] == "移出日程" || m[1] == "取消收藏" {
			action = "remove"
		}
		return route(CapabilitySubscription, action, m[2])
	}
	if args := dailyWeatherShortcut(raw, fields); args != nil {
		return route(CapabilityNotify, args...)
	}
	if m := notificationSwitch.FindStringSubmatch(raw); m != nil {
		args := []string{m[3], m[1]}
		if m[2] != "" {
			args = append(args, m[2])
		}
		return route(CapabilityNotify, args...)
	}
	if rest, ok := strings.CutPrefix(raw, "通知"); ok && len(fields) == 1 {
		if kind, state, ok := splitCompactNotificationArg(rest); ok {
			return route(CapabilityNotify, kind, state)
		}
		if m := rainSwitch.FindStringSubmatch(rest); m != nil {
			return route(CapabilityNotify, "rain", m[1], m[2])
		}
	}
	if m := reminderAction.FindStringSubmatch(raw); m != nil {
		return route(CapabilityReminder, m[1], m[2])
	}
	if args, ok := shortReminder(raw); ok {
		return route(CapabilityReminder, args...)
	}
	return ParseResult{Status: ParseStatusUnknown}
}

// H:MM, H点, H点半 and H点M分 use the same clock in forecast and text reminders.
const reminderClockPattern = `([0-9]{1,2})\s*(?:[:：]([0-9]{2})|点(半|[0-9]{1,2}分?)?)`

var (
	agendaPhrase       = regexp.MustCompile(`^我?(今天|今日|明天|明日|后天)(?:的?日程|的?安排|有什么安排|有哪些安排|有什么事)$`)
	weatherPhrase      = regexp.MustCompile(`^(?:今天|今日)?(?:(本部|主校区|高新|高新区|高新校区|高新园区)的?天气|天气(本部|主校区|高新|高新区|高新校区|高新园区)?)(?:怎么样|如何|预报)?$`)
	listPagePhrase     = regexp.MustCompile(`^(待办|全部待办|已完成待办|作业|全部作业|考试|消息|消息中心|全部消息|全部通知|通知全部|未读|未读消息|未读通知|通知未读)\s*第([0-9０-９一二两三四五六七八九十]+)页$`)
	numberedAction     = regexp.MustCompile(`^(?:(待办|作业)\s*(完成|恢复|删除|查看)|(完成|恢复|删除|查看)(待办|作业))\s*([0-9０-９]+)$`)
	taskNumber         = regexp.MustCompile(`^(待办|作业)\s*([0-9０-９]+)$`)
	favoriteCode       = regexp.MustCompile(`^(加入日程|移出日程|收藏|取消收藏)\s*([a-zA-Z0-9_-]+\.[a-zA-Z0-9]{2})$`)
	notificationSwitch = regexp.MustCompile(`^(开|关|打开|开启|关闭)(本部|高新)?(课表|上课|待办|作业|考试|活动|降雨|变更|周期)(?:提醒|通知)$`)
	rainSwitch         = regexp.MustCompile(`^降雨(开|关)(本部|高新)$`)
	reminderAction     = regexp.MustCompile(`^(暂停|恢复|删除|迁移)(?:周期)?提醒\s*([0-9]+)$`)
	reminderPhrase     = regexp.MustCompile(`^(每天|每日|每周[一二三四五六日天]|每?周一[到至]周五)\s*` + reminderClockPattern + `\s*提醒我\s*(.+)$`)
)

func reminderClock(hours, minutes, spokenMinutes string) string {
	hour, _ := strconv.Atoi(hours)
	minute, _ := strconv.Atoi(minutes + strings.TrimSuffix(spokenMinutes, "分"))
	if spokenMinutes == "半" {
		minute = 30
	}
	return fmt.Sprintf("%02d:%02d", hour, minute)
}

func shortReminder(raw string) ([]string, bool) {
	m := reminderPhrase.FindStringSubmatch(raw)
	if m == nil || strings.ContainsAny(m[5], "？?=\r\n") || containsAny(m[5], []string{"提醒我", "再提醒", "然后", "顺便", "并且", "可以吗", "能不能"}) || strings.HasSuffix(m[5], "吗") {
		return nil, false
	}
	clock := reminderClock(m[2], m[3], m[4])
	if strings.Contains(m[1], "到") || strings.Contains(m[1], "至") {
		hour, minute, _ := strings.Cut(clock, ":")
		args := []string{"add", "cron", strings.TrimPrefix(minute, "0"), strings.TrimPrefix(hour, "0"), "*", "*", "1-5", "--"}
		return append(args, strings.Fields(m[5])...), true
	}
	args := []string{"add", "每天"}
	if strings.HasPrefix(m[1], "每周") {
		args = []string{"add", "每周", strings.TrimPrefix(m[1], "每")}
	}
	args = append(args, clock)
	return append(args, strings.Fields(m[5])...), true
}

// Compact travel queries consume the whole phrase. In particular a casual
// sentence mentioning two stops must not be turned into a shuttle request.
func compactBusArgs(text string, fields []string) ([]string, bool) {
	// A date-first request can be spaced like a command or dictated as a
	// sentence. Only consume the date if the remaining route validates below.
	var args []string
	if span := busScheduleSelectorRE.FindStringIndex(text); span != nil && span[0] == 0 {
		args = append(args, text[:span[1]])
		text = strings.TrimPrefix(strings.TrimSpace(text[span[1]:]), "的")
	} else if len(fields) > 2 || (len(fields) == 2 && fields[0] != "校车" && fields[0] != "班车" && fields[0] != "下一班") {
		return nil, false
	}
	text = strings.Join(strings.Fields(text), "")
	shuttle := false
	for _, noun := range []string{"校车", "班车"} {
		if rest, ok := strings.CutPrefix(text, noun); ok {
			shuttle = true
			text = rest
			break
		}
		if rest, ok := strings.CutSuffix(text, noun); ok {
			shuttle = true
			text = strings.TrimSuffix(rest, "的")
			break
		}
	}
	if text == "" && shuttle && len(args) > 0 {
		return args, true
	}
	if len(args) > 0 && !shuttle && len(fields) > 1 {
		return nil, false
	}
	next := strings.HasPrefix(text, "下一班") || strings.HasSuffix(text, "下一班")
	if next {
		args = append([]string{"下一班"}, args...)
		text = trimFirstPrefix(text, []string{"下一班"})
		text = strings.TrimSuffix(text, "下一班")
	}
	if shuttle {
		text = strings.NewReplacer("开往", "到", "去", "到", "往", "到").Replace(text)
	}
	text = strings.NewReplacer("→", "到", "->", "到", "至", "到").Replace(text)
	from, to, split := strings.Cut(strings.TrimPrefix(text, "从"), "到")
	if !split && shuttle {
		for _, alias := range campusAliases() {
			if rest, found := strings.CutPrefix(text, alias); found && knownCampusName(rest) {
				from, to = alias, rest
				break
			}
		}
	}
	// Single-character campus nicknames are useful in an explicit command
	// but are too easy to match inside a sentence without spaces.
	if len([]rune(from)) < 2 || len([]rune(to)) < 2 || !knownCampusName(from) || !knownCampusName(to) || campusName(from) == campusName(to) {
		return nil, false
	}
	return append(args, campusName(from), campusName(to)), true
}

var malformedTaskAction = regexp.MustCompile(`(?i)^(?:done|undo|delete|del|完成|恢复|删除|查看|修改|更新|改)[+-]?[0-9０-９]`)

var attachedAction = regexp.MustCompile(`(?i)^(done|undo|delete|del|完成|恢复|删除|查看)([0-9０-９]+)$`)

func attachedTaskNumber(arg string) (string, string, bool) {
	m := attachedAction.FindStringSubmatch(arg)
	if m == nil {
		return "", "", false
	}
	action := map[string]string{"done": "done", "完成": "done", "undo": "undo", "恢复": "undo", "del": "delete", "delete": "delete", "删除": "delete", "查看": "get"}[normToken(m[1])]
	return action, textutil.PlainDigits(m[2]), true
}
