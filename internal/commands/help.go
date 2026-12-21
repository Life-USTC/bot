package commands

import (
	"strings"
	"sync"
)

type helpRow struct {
	topic       string
	commandName string
	command     string
	description string
	scope       DataScope
}

type helpSection struct {
	title string
	rows  []helpRow
}

func helpOverviewSections() []helpSection {
	return generatedHelpOverviewSections(false)
}

// The registry binds access policy to examples once at startup. Reuse that
// decision in every help view instead of reparsing display strings.
var helpDetailSections = sync.OnceValue(generatedHelpDetailSections)

// The overview is a short list of things a person can actually send. The
// descriptor supplies its topic, title and audience. The detailed help and
// command manual still come from the full registry below.
type menuEntry struct {
	id       CapabilityID
	examples string
}

var menuGroups = []struct {
	title   string
	entries []menuEntry
}{
	{"日常安排", []menuEntry{
		{CapabilitySchedule, "明天课表 · 下节课"},
		{CapabilityCalendar, "日程 · 明天日程"},
		{CapabilityTodo, "待办 · 全部待办"},
		{CapabilityHomework, "作业 · 全部作业"},
		{CapabilityExam, "考试"},
		{CapabilitySubscription, "我的班级 · 日历链接"},
		{CapabilityYoungSubscription, "我的活动 · 我的主办方"},
	}},
	{"校园查询", []menuEntry{
		{CapabilityBus, "西区到高新 · 下一班西区到高新"},
		{CapabilityWeather, "天气 · 高新天气"},
		{CapabilityRoomMap, "3A204在哪"},
		{CapabilitySemester, "学期 · 第几周"},
	}},
	{"账户与通知", []menuEntry{
		{CapabilityLogin, "我的 · 登录状态"},
		{CapabilityNotify, "未读 · 消息中心 · 天气提醒"},
		{CapabilityReminder, "我的提醒 · 帮助 周期提醒"},
		{CapabilityFeedback, "帮助 反馈"},
	}},
}

func generatedHelpOverviewSections(shared bool) []helpSection {
	var sections []helpSection
	for _, group := range menuGroups {
		section := helpSection{title: group.title}
		if shared && group.title == "账户与通知" {
			section.title = "联系与反馈"
		}
		for _, entry := range group.entries {
			descriptor, ok := descriptorForID(string(entry.id))
			if !ok || shared && descriptor.Requirements.DataScope != DataScopePublic {
				continue
			}
			section.rows = append(section.rows, helpRow{
				topic: descriptor.Help.Topic, commandName: string(entry.id),
				command: descriptor.Help.Title, description: entry.examples,
			})
		}
		if len(section.rows) > 0 {
			sections = append(sections, section)
		}
	}
	return sections
}

func helpSummary(descriptor CapabilityDescriptor, shared bool) string {
	if shared && descriptor.ID == CapabilityBus {
		return "按日期、服务日或路线查询校车时刻"
	}
	return descriptor.Help.Summary
}

func generatedHelpDetailSections() []helpSection {
	sections := []helpSection{{title: "快捷入口", rows: nil}}
	seenTopics := map[string]int{}
	seenCommands := map[string]map[string]bool{}
	for _, descriptor := range capabilityDescriptors {
		for _, shortcut := range descriptor.Help.Shortcuts {
			sections[0].rows = append(sections[0].rows, helpRow{
				topic: "shortcuts", commandName: string(descriptor.ID),
				command: shortcut.Command, description: shortcut.Description, scope: shortcut.DataScope,
			})
		}
		if descriptor.Help.Topic == "" || len(descriptor.Help.Examples) == 0 {
			continue
		}
		index, ok := seenTopics[descriptor.Help.Topic]
		if !ok {
			sections = append(sections, helpSection{title: descriptor.Help.Title})
			index = len(sections) - 1
			seenTopics[descriptor.Help.Topic] = index
			seenCommands[descriptor.Help.Topic] = map[string]bool{}
		}
		for _, example := range descriptor.Help.Examples {
			command := strings.TrimSpace(example.Command)
			if seenCommands[descriptor.Help.Topic][command] {
				continue
			}
			seenCommands[descriptor.Help.Topic][command] = true
			sections[index].rows = append(sections[index].rows, helpRow{
				topic: descriptor.Help.Topic, commandName: string(example.Capability),
				command: example.Command, description: example.Description, scope: example.DataScope,
			})
		}
	}
	return sections
}

func (h Handler) help(args ...string) string {
	return h.helpFor(false, args...)
}

func (h Handler) helpFor(shared bool, args ...string) string {
	if path := catalogPage(args); path != "" {
		if h.Life == nil {
			return h.failed("暂时无法打开 Life@USTC，请稍后再试。")
		}
		link := h.Life.WebURL(path)
		h.markData(map[string]any{"type": "web_link", "url": link})
		return h.copyableAction(link)
	}
	// Help is a local capability, so expose its command document directly
	// instead of asking a model to recover it from the rendered table below.
	h.markData(structuredHelpDataFor(shared, args...))
	if isHelpOverview(args) {
		if h.CommandOnly {
			return commandOverview(shared)
		}
		return HelpOverview(shared)
	}
	topic := helpTopicCommand(args)
	text := formatHelpTopicFor(topic, shared)
	if text == "" {
		if title, known := helpTopicTitles[topic]; shared && known {
			return h.forbidden(title + " 帮助：\n请私聊 Presto 发送「帮助 " + title + "」查看用法。")
		}
		if !shared && !h.CommandOnly {
			return h.notFound("直接说你想做什么就好，也可以发语音。")
		}
		return h.notFound("没有找到这个主题。发「帮助」查看用法。")
	}
	return text
}

func isHelpOverview(args []string) bool {
	return len(args) == 0 || len(args) == 1 && isHelpToken(args[0])
}

func structuredHelpDataFor(shared bool, args ...string) map[string]any {
	topic := ""
	overview := isHelpOverview(args)
	if !overview {
		topic = helpTopicCommand(args)
	}
	documentation := []CapabilityDocumentation{}
	if overview || topic != "" {
		documentation = documentationForTopic(shared, topic, 0)
	}
	return map[string]any{
		"type":     "command_help",
		"topic":    topic,
		"commands": documentation,
		"shared":   shared,
		"query":    strings.TrimSpace(strings.Join(args, " ")),
	}
}

func topicFooter(topic string) string {
	var tip string
	switch topic {
	case "account":
		tip = "操作确认默认关闭。发「操作确认」查看，发「开启操作确认」或「关闭操作确认」切换。"
	case "subscription":
		tip = "收藏后，课表、考试和作业会加入日程。发送「我的收藏 班级」管理身份。"
	case "young_subscription":
		tip = "收藏活动会加入日程并开启提醒。收藏主办方可收到新活动通知。发送「我的收藏」打开网页管理。"
	case "bus":
		tip = "回复两站间的查询，发「下一班」「返程呢」或「周日呢」。"
	case "schedule", "agenda":
		tip = "换一天看？回复原消息发「明天呢」。"
	case "todo":
		tip = "回复列表发「查看1」看详情，或发「完成1」改状态。"
	case "homework":
		tip = "回复列表发「查看1」「完成1」或「下一页」。"
	case "notifications":
		tip = "回复消息列表发「已读1」标记第 1 条，发「下一页」翻页。"
	}
	const back = "发「帮助」查看更多用法。"
	if tip == "" {
		return back
	}
	return tip + "\n" + back
}

func formatHelpTopic(topic string) string {
	return formatHelpTopicFor(topic, false)
}

func formatHelpTopicFor(topic string, shared bool) string {
	title, ok := helpTopicTitles[topic]
	if !ok {
		return ""
	}
	rows := helpDetailRowsFor(topic, shared)
	if len(rows) == 0 {
		return ""
	}
	lines := []string{title + " 帮助：", "命令\t说明"}
	for _, row := range rows {
		lines = append(lines, row.command+"\t"+row.description)
	}
	lines = append(lines, "", topicFooter(topic))
	return strings.Join(lines, "\n")
}

func invalidCapabilityUsageResponse(id CapabilityID) Response {
	descriptor, ok := CapabilityDescriptorFor(id)
	if !ok {
		return Response{
			Text: "没有找到这个能力。请先发送“帮助”查看可用命令。",
			Data: map[string]any{"type": "unknown_capability", "id": id},
			Kind: string(id),
		}
	}
	data := structuredHelpDataFor(false, string(id))
	lines := []string{descriptor.Help.Title + "的参数无法识别。"}
	examples := descriptor.Help.Examples
	if len(examples) == 0 {
		if help := formatHelpTopic(descriptor.Help.Topic); help != "" {
			lines = append(lines, "", help)
		}
		return Response{Text: strings.Join(lines, "\n"), Data: data, Kind: string(id)}
	}
	lines = append(lines, "", "可以这样发送：")
	for _, example := range examples {
		command := strings.TrimSpace(example.Command)
		if command == "" {
			continue
		}
		line := command
		if description := strings.TrimSpace(example.Description); description != "" {
			line += "：" + description
		}
		lines = append(lines, line)
	}
	return Response{Text: strings.Join(lines, "\n"), Data: data, Kind: string(id)}
}

func helpIntroduction(shared bool) string {
	if shared {
		return "群里 @我 试试「高新天气」。个人事务请私聊。更多用法见「帮助 校车」。"
	}
	return "试试「明天课表」。详见「帮助 课表」。"
}

// HelpOverview renders the user-facing command menu. Shared conversations
// receive only public capabilities, while private conversations include the
// personal Life and notification operations.
func HelpOverview(shared bool) string {
	if !shared {
		return conversationOverview(false)
	}
	return commandOverview(shared)
}

// Plain text and the QQ card share the same conversational examples.
func conversationOverview(rich bool) string {
	title := "你好，我是 Presto"
	if rich {
		title = "# " + title
	}
	lines := []string{title, "发语音或打字都行，直接说你想做什么。", ""}
	if rich {
		lines = append(lines, markdownRichTableRow([]string{"想做什么", "试着说"}), markdownRichTableRow([]string{"---", "---"}))
	}
	for _, row := range [][2]string{
		{"日程", "明天上午有课吗？"},
		{"任务", "有哪些作业和待办快到期了？"},
		{"提醒", "每天早上八点给我发天气提醒"},
		{"消息", "最近有什么未读消息？"},
		{"收藏", "我收藏了哪些教室？"},
		{"校园", "从西区去高新，下一班车几点？"},
	} {
		if rich {
			lines = append(lines, markdownRichTableRow(row[:]))
		} else {
			lines = append(lines, strings.Join(row[:], "\t"))
		}
	}
	lines = append(lines, "", "接着问「那返程呢？」，不用重复地点。", "", "查个人信息先发「登录」。更多见「帮助 快捷」。")
	return strings.Join(lines, "\n")
}

func commandOverview(shared bool) string {
	lines := []string{
		"Bot 帮助：",
		helpIntroduction(shared),
	}
	for _, section := range generatedHelpOverviewSections(shared) {
		if len(section.rows) == 0 {
			continue
		}
		lines = append(lines, "", section.title+"：", "功能\t可以这样发")
		for _, row := range section.rows {
			lines = append(lines, row.command+"\t"+row.description)
		}
	}
	return strings.Join(lines, "\n")
}

func helpRichText(shared bool, args ...string) string {
	if isHelpOverview(args) {
		if !shared {
			return conversationOverview(true)
		}
		return helpOverviewRichText(shared)
	}
	topic := helpTopicCommand(args)
	title, ok := helpTopicTitles[topic]
	rows := helpDetailRowsFor(topic, shared)
	if !ok || len(rows) == 0 {
		return ""
	}
	lines := []string{
		"# " + title + " 帮助",
		"",
		markdownRichTableRow([]string{"命令", "说明"}),
		markdownRichTableRow([]string{"---", "---"}),
	}
	for _, row := range rows {
		lines = append(lines, markdownRichTableRow([]string{row.command, row.description}))
	}
	lines = append(lines, "", topicFooter(topic))
	return strings.Join(lines, "\n")
}

func helpOverviewRichText(shared bool) string {
	lines := []string{
		"# Bot 帮助",
		helpIntroduction(shared),
	}
	for _, section := range generatedHelpOverviewSections(shared) {
		if len(section.rows) == 0 {
			continue
		}
		lines = append(lines,
			"",
			"## "+section.title,
			markdownRichTableRow([]string{"功能", "可以这样发"}),
			markdownRichTableRow([]string{"---", "---"}),
		)
		for _, row := range section.rows {
			lines = append(lines, markdownRichTableRow([]string{row.command, row.description}))
		}
	}
	return strings.Join(lines, "\n")
}

var helpTopicAliases = map[string]string{
	"快捷入口":         "shortcuts",
	"快捷":           "shortcuts",
	"shortcuts":    "shortcuts",
	"shortcut":     "shortcuts",
	"日程":           "agenda",
	"agenda":       "agenda",
	"课表":           "schedule",
	"schedule":     "schedule",
	"kb":           "schedule",
	"待办":           "todo",
	"todo":         "todo",
	"作业":           "homework",
	"homework":     "homework",
	"考试":           "exam",
	"exam":         "exam",
	"学期":           "semester",
	"semester":     "semester",
	"我的班级":         "subscription",
	"班级收藏":         "subscription",
	"订阅":           "subscription",
	"subscription": "subscription",
	"天气提醒":         "weather",
	"每日天气":         "weather",
	"每日天气提醒":       "weather",
	"降雨提醒":         "weather",
	"通知":           "notifications",
	"提醒":           "notifications",
	"notify":       "notifications",
	"周期提醒":         "reminder",
	"cron":         "reminder",
	"reminder":     "reminder",
	"校车":           "bus",
	"bus":          "bus",
	"天气":           "weather",
	"weather":      "weather",
	"教室":           "room",
	"地图":           "room",
	"room":         "room",
	"room_map":     "room",
	"我的活动":         "young_subscription",
	"我的主办方":        "young_subscription",
	"活动跟踪":         "young_subscription",
	"主办方关注":        "young_subscription",
	"活动收藏":         "young_subscription",
	"主办方收藏":        "young_subscription",
	"账户":           "account",
	"账号":           "account",
	"account":      "account",
	"反馈":           "feedback",
	"feedback":     "feedback",
}

func helpTopicCommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	key := commandToken(args[0])
	if topic, ok := helpTopicAliases[key]; ok {
		return topic
	}
	if _, ok := helpTopicTitles[key]; ok {
		return key
	}
	if name, _, ok := normalizeJoinedCommand(args[0], args[1:]); ok {
		return capabilityTopic(name)
	}
	name, _ := normalizeCommand(args[0], args[1:])
	return capabilityTopic(name)
}

func capabilityTopic(name string) string {
	descriptor, ok := descriptorForID(name)
	if !ok {
		return ""
	}
	return descriptor.Help.Topic
}

var helpTopicTitles = map[string]string{
	"shortcuts":          "快捷入口",
	"agenda":             "日程",
	"schedule":           "课表",
	"todo":               "待办",
	"homework":           "作业",
	"exam":               "考试",
	"semester":           "学期",
	"subscription":       "我的班级",
	"notifications":      "通知",
	"reminder":           "周期提醒",
	"bus":                "校车",
	"weather":            "天气",
	"room":               "教室",
	"young_subscription": "我的活动",
	"account":            "账户",
	"feedback":           "反馈",
}

func helpDetailRowsFor(topic string, shared bool) []helpRow {
	var rows []helpRow
	for _, section := range helpDetailSections() {
		for _, row := range section.rows {
			if row.topic != topic || shared && row.scope != DataScopePublic {
				continue
			}
			rows = append(rows, row)
		}
	}
	return rows
}
