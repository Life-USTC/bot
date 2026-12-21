package commands

import (
	"strings"

	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
)

// Chat needs one actionable correction. The structured result still carries
// the audience-filtered help entry, and explicit help shows the full topic.
func commandCorrection(inv Invocation, shared bool) Response {
	if inv.ID() == CapabilityReminder {
		query, err := parseRecurringReminderArgs(inv.Args)
		if query.Spec.Frequency == "cron" && err != nil {
			// Keep the fixed example copyable in chat.
			return Response{Kind: inv.Name, Text: err.Error() + "\n" + cronExample, Data: structuredHelpDataFor(shared, inv.Name)}
		}
	}
	title, example := correctionExample(inv)
	if example == "" {
		title = "请检查输入"
		example = "发送「帮助」查看可用命令。"
	}
	separator := "。"
	if strings.HasSuffix(title, "？") {
		separator = ""
	}
	if brief := title + separator + example; message.IsBriefStatus(brief) {
		return Response{Kind: inv.Name, Text: brief, Data: structuredHelpDataFor(shared, inv.Name)}
	}
	text := title + "\n" + example
	return Response{Kind: inv.Name, Text: text, Data: structuredHelpDataFor(shared, inv.Name),
		Image: responses.NewRichTextImage("help", "# "+title+"\n\n"+example, text)}
}

func correctionExample(inv Invocation) (string, string) {
	args := inv.Args
	switch inv.ID() {
	case CapabilityTodo, CapabilityHomework:
		name := "待办"
		if inv.ID() == CapabilityHomework {
			name = "作业"
		}
		if len(args) >= 2 && firstArgIn(args, "get", "done", "undo", "delete", "update") && invalidTaskPosition(args[1]) {
			return "序号从 1 开始", "发「" + name + "」核对序号，再回复列表发「查看1」。"
		}
		switch {
		case firstArgIs(args, "get"):
			return "要查看哪一条" + name + "？", "发「" + name + "」看序号，例如「" + name + "1」。"
		case firstArgIs(args, "done"):
			return "要完成哪一条" + name + "？", "发「" + name + "」看序号，例如「" + name + "完成1」。"
		case firstArgIs(args, "undo"):
			return "要恢复哪一条" + name + "？", "发「全部" + name + "」看序号，例如「" + name + "恢复1」。"
		case firstArgIs(args, "delete"):
			return "要删除哪一条待办？", "发「待办」看序号，例如「待办删除1」。"
		case firstArgIs(args, "update"):
			return "要修改哪一条待办？", "例如「待办 修改 1 标题 交报告」。"
		case firstArgIs(args, "add"):
			return "想记下什么？", "例如「待办 写报告」。"
		}
		if inv.ID() == CapabilityTodo {
			return "请核对待办序号", "看第 1 条发「待办1」。要把原文记为标题，请发「待办 添加 标题」。"
		}
		return "没有识别出" + name + "指令", "发「" + name + "」看未完成项。\n发「全部" + name + "」看全部。"
	case CapabilityBus, CapabilityBusRoutes:
		if nextBusRequested(args) {
			stops := busCampusesFromArgs(args)
			if len(stops) == 1 {
				from, to := stops[0], "西区"
				if from == to {
					to = "东区"
				}
				if firstArgIn(args, "到", "to") || strings.Contains(joinedArgs(args), "到 ") {
					from, to = to, from
					return "还缺出发站", "从" + from + "出发可发「下一班" + from + "到" + to + "」。"
				}
				return "还缺目的地", "去" + to + "可发「下一班" + from + "到" + to + "」。"
			}
			return "请指定两个不同的站点", "例如「下一班东区到西区」。指定日期可发「校车 下一班 明天 东区 西区」。"
		}
		if busPreferenceArgs(args) {
			return "校车偏好没有改动", "设置常用路线可发「校车 设置 东区 西区」。其他选项见「帮助 校车」。"
		}
		return "没有识别出路线或日期", "发「校车」看今天的班次，也可以发「西区到高新」或「周六校车」。"
	case CapabilitySchedule, CapabilityNextClass:
		return "没有识别出课表时间", "试试「明天课表」或「课表 第3周」。"
	case CapabilityCalendar:
		return "请指定一天", "例如「明天日程」或「日程 9-20」。"
	case CapabilityNotify:
		if firstArgIs(args, "read") {
			return "要标记哪条消息？", "发「未读」查看消息，再回复该列表发「已读1」。"
		}
		if firstArgIs(args, "weather") {
			return "每日天气设置没有改动", "发「天气提醒」查看设置，发「开天气提醒」开启。\n指定校区和时间可发「开高新天气提醒 7:30」。"
		}
		if firstArgIs(args, "rain") {
			return "请选择降雨提醒的校区", "高新发「开高新降雨提醒」。\n本部发「开本部降雨提醒」。"
		}
		if firstArgIn(args, "list", "unread") {
			return "页码从 1 开始", "例如「未读第2页」或「消息第2页」。"
		}
		return "通知设置没有改动", "试试「开课表提醒」或「帮助 通知」。"
	case CapabilityReminder:
		return "请检查时间和内容", "例如「每天9点提醒我喝水」或「每周一9点半提醒我写周报」。"
	case CapabilitySubscription:
		if firstArgIs(args, "remove") {
			return "要取消收藏哪个班级？", "发「我的班级」查看代码。\n再发「取消收藏 MATH1001.01」。"
		}
		return "请填写教学班代码", "例如「收藏 MATH1001.01」。"
	case CapabilityExam:
		return "请检查考试页码", "发「考试」看近期安排，发「考试第2页」翻页。"
	case CapabilityWeather:
		return "请选择校区", "发「天气」或「高新天气」。"
	case CapabilityListSemesters, CapabilitySemester:
		return "学期数量限 1–100", "发「学期」看当前学期，或发「学期 列表 10」看最近 10 个学期。"
	case CapabilityRoomMap:
		return "要找哪间教室？", "直接发教室号，例如「3A204」。"
	case CapabilityLogin, CapabilityAccount, CapabilityLogout:
		return "请检查账户指令", "发「登录」开始授权，发「登录状态」查看进度，发「我的」查看账号。"
	case CapabilityYoungSubscription:
		return "要查看活动还是主办方？", "发「我的活动」或「我的主办方」。"
	case CapabilityYoungNotification:
		return "请检查活动通知指令", "发「活动通知」或「活动通知 未读」。"
	}
	return "", ""
}
