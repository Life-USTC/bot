package commands

import (
	"net/url"
	"regexp"
	"strings"
)

// These are destinations for former commands, not capabilities. They are
// deliberately absent from discovery, completion, help cards and tool calls.
const (
	coursesPage         = "/catalog/courses"
	sectionsPage        = "/catalog/sections"
	teachersPage        = "/catalog/teachers"
	eventsPage          = "/catalog/young-events"
	organizersPage      = "/catalog/young-organizers"
	savedSectionsPage   = sectionsPage + "?list=saved"
	savedEventsPage     = eventsPage + "?list=saved"
	savedOrganizersPage = organizersPage + "?list=saved"
)

var (
	catalogNumber  = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	catalogSlug    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,96}$`)
	catalogFilter  = regexp.MustCompile(`(?:[\p{Han}_]id|编号)$|^第[0-9]+页$`)
	catalogKeyword = regexp.MustCompile(`^[\p{Han}A-Za-z0-9.+_()（）-]{1,64}$`)
)

// catalogPage recognizes only explicit legacy entries. Never treat an
// arbitrary path, comment body or account parameter as a link destination.
func catalogPage(fields []string) string {
	if len(fields) == 0 {
		return ""
	}
	name, args := commandToken(fields[0]), fields[1:]
	switch name {
	case "我的收藏", "全部收藏", "收藏夹", "saved":
		return savedDirectory(args)
	case "我的班级", "班级收藏", "订阅", "subscription", "课程订阅":
		return classRolePage(args)
	case "课程", "course", "课程搜索", "course_search", "课程编号", "course_by_jw_id":
		if firstArgIn(args, "订阅", "收藏") {
			return classRolePage(args[1:])
		}
		return academicPage(coursesPage, args, name != "课程搜索" && name != "course_search", "")
	case "教学班", "班级", "课堂", "section", "教学班搜索", "section_search", "教学班编号", "section_by_jw_id":
		return academicPage(sectionsPage, args, name != "教学班搜索" && name != "section_search", "")
	case "教学班课表", "section_schedules":
		return academicPage(sectionsPage, args, true, "#schedule")
	case "教学班考试", "section_exams":
		return academicPage(sectionsPage, args, true, "#exams")
	case "教学班作业", "section_homeworks":
		return academicPage(sectionsPage, args, true, "#homework")
	case "老师", "教师", "teacher", "老师搜索", "教师搜索", "teacher_search", "老师编号", "教师编号", "teacher_by_id":
		return academicPage(teachersPage, args, name == "老师编号" || name == "教师编号" || name == "teacher_by_id", "")
	case "第二课堂", "二课", "young_event":
		if len(args) > 0 {
			switch commandToken(args[0]) {
			case "主办方", "组织", "organizer", "organizers":
				return eventPage(organizersPage, args[1:])
			case "日历", "日程", "calendar":
				return eventsPage + "/calendar"
			case "主办方关注", "主办方收藏":
				return activityFavoritePage(args[1:], true)
			case "跟踪", "活动跟踪", "收藏", "活动收藏", "订阅", "活动订阅", "subscription":
				return activityFavoritePage(args[1:], false)
			case "通知", "活动通知", "notification", "notifications":
				return notificationPage(args[1:])
			case "评论", "评论区", "comment", "comments":
				return eventDetail(eventsPage, args[1:])
			}
		}
		return eventPage(eventsPage, args)
	case "主办方", "第二课堂主办方", "young_organizer":
		return eventPage(organizersPage, args)
	case "第二课堂日历", "活动日历", "young_calendar":
		return eventsPage + "/calendar"
	case "活动评论", "第二课堂评论", "young_comment":
		return eventDetail(eventsPage, args)
	case "我的主办方", "主办方关注", "主办方收藏":
		return activityFavoritePage(args, true)
	case "我的活动", "活动跟踪", "活动收藏", "第二课堂收藏", "第二课堂订阅", "活动订阅", "young_subscription":
		return activityFavoritePage(args, false)
	case "活动通知", "第二课堂通知", "young_notification":
		return notificationPage(args)
	}
	return ""
}

func academicPage(page string, args []string, detail bool, tab string) string {
	if firstArgIn(args, "查看", "详情", "编号", "get", "detail", "view") {
		detail = true
		args = args[1:]
	}
	if page != teachersPage {
		for i, part := range args {
			switch part {
			case "课表":
				tab = "#schedule"
			case "考试":
				tab = "#exams"
			case "作业":
				tab = "#homework"
			default:
				continue
			}
			page, detail = sectionsPage, true
			if i == 0 {
				args = args[1:]
			} else {
				args = args[:i]
			}
			break
		}
	}
	if len(args) > 0 {
		if id, jw := strings.CutPrefix(args[0], "jw:"); (detail || jw) && catalogNumber.MatchString(id) {
			return page + "/" + id + tab
		}
	}
	return catalogSearchPage(page, args)
}

func eventPage(page string, args []string) string {
	if firstArgIn(args, "查看", "详情", "get", "view", "detail") {
		return eventDetail(page, args[1:])
	}
	return catalogSearchPage(page, args)
}

func eventDetail(page string, args []string) string {
	if len(args) > 0 && catalogSlug.MatchString(args[0]) {
		return page + "/" + args[0]
	}
	return page
}

// Only link to fixed views. Never include free text, a record ID or any
// viewer state in a saved-directory response, even in a private chat.
func savedDirectory(args []string) string {
	if len(args) == 1 {
		switch commandToken(args[0]) {
		case "教学班", "班级", "section":
			return savedSectionsPage
		case "课程", "course":
			return coursesPage + "?list=saved"
		case "教师", "老师", "teacher":
			return teachersPage + "?list=saved"
		case "活动", "二课", "event":
			return savedEventsPage
		case "主办方", "组织", "organizer":
			return savedOrganizersPage
		case "教室", "room":
			return "/catalog/rooms?list=saved"
		case "新闻", "公告", "publication":
			return "/news?list=saved"
		}
	}
	return "/search?list=saved"
}

func classRolePage(args []string) string {
	if firstArgIn(args, "身份", "kind") {
		return savedSectionsPage
	}
	return ""
}

func activityFavoritePage(args []string, organizer bool) string {
	if youngSubscriptionArgsAcceptable(args) {
		return ""
	}
	if organizer || organizerFavorites(args) {
		return savedOrganizersPage
	}
	return savedEventsPage
}

func notificationPage(args []string) string {
	if firstArgIn(args, "已读", "read") {
		return "/workspace/notifications"
	}
	return ""
}

func catalogSearchPage(page string, args []string) string {
	if firstArgIn(args, "搜索", "查询", "search") {
		args = args[1:]
	}
	if firstArgIn(args, "关键词", "keyword") {
		args = args[1:]
	}
	// Preserve only simple names and codes. Filters, free-form comments,
	// account data and subcommands must not become part of a shared URL.
	var words []string
	for _, arg := range args {
		key := normToken(arg)
		switch key {
		case "列表", "list", "分页", "模块", "级别", "日期未知", "数量", "limit",
			"院系", "学期", "校区", "分类", "类别", "课堂类型", "培养层次", "课程类别",
			"老师代码", "教师代码", "teacher_code", "评论", "报名", "收藏", "通知":
			return withSearch(page, words)
		}
		if isHelpToken(arg) || catalogFilter.MatchString(key) {
			break
		}
		if containsAny(key, []string{"验证码", "密码", "令牌", "token", "bearer", "cookie"}) {
			return page
		}
		word := strings.TrimPrefix(arg, "code:")
		if !catalogKeyword.MatchString(word) || strings.Contains(word, "..") || len(words) >= 6 {
			return page
		}
		words = append(words, word)
	}
	return withSearch(page, words)
}

func withSearch(page string, words []string) string {
	if len(words) == 0 {
		return page
	}
	return page + "?search=" + url.QueryEscape(strings.Join(words, " "))
}

// A legacy link uses the local help handler so it is replayable but is
// never a registered or searchable tool in its own right.
func (i Invocation) IsDirectoryLink() bool {
	return i.ID() == CapabilityHelp && catalogPage(i.Args) != ""
}

// Only unambiguous directory requests qualify. Personal schedules and
// composite tasks must still reach their normal command or the assistant.
func directoryTopic(text string) string {
	if strings.ContainsAny(text, "\r\n") {
		return ""
	}
	compact := strings.Join(strings.Fields(text), "")
	if containsAny(compact, []string{"我的", "我上", "我要上", "我选", "已选", "已修", "已报名", "收藏", "订阅",
		"通知", "提醒", "课表", "待办", "日程", "作业", "考试", "顺便", "并且", "然后", "以及", "同时", "，", "；"}) ||
		!containsAny(compact, []string{"查询", "查一下", "查找", "搜索", "有哪些", "搜一下", "查查", "帮我查"}) {
		return ""
	}
	switch {
	case strings.Contains(compact, "第二课堂") || (strings.Contains(compact, "二课") && !containsAny(compact, []string{"周二课", "星期二课", "礼拜二课"})):
		if strings.Contains(compact, "主办方") {
			return "主办方"
		}
		if strings.Contains(compact, "日历") {
			return "活动日历"
		}
		return "第二课堂"
	case strings.Contains(compact, "教学班"):
		return "教学班"
	case containsAny(compact, []string{"今天", "今日", "明天", "明日", "后天", "这周", "本周", "下周", "周一", "周二", "周三", "周四", "周五", "周六", "周日", "星期", "上课", "我有"}):
		return ""
	case strings.Contains(compact, "老师") || strings.Contains(compact, "教师"):
		return "老师"
	case strings.Contains(compact, "课程"):
		return "课程"
	}
	return ""
}

// DirectoryLink also handles requests sent to the assistant directly, without
// forwarding names or search terms to the model or a catalog API.
func (h Handler) DirectoryLink(text string) string {
	if h.Life != nil {
		if topic := directoryTopic(text); topic != "" {
			return h.Life.WebURL(catalogPage([]string{topic}))
		}
	}
	return ""
}
