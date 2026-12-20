package commands

import "regexp"

const (
	calendarLinkHeading = "日历订阅链接："
	calendarLinkHelp    = "使用方法：复制链接，在日历应用中选择“通过 URL 添加/订阅日历（iCalendar）”，粘贴并保存。\n" +
		"iCalendar 订阅会自动更新，不需要反复导入。\n" +
		"链接包含私密凭证，请勿公开或转发。"
	calendarLinkReceipt = "[私有日历订阅链接已发送]"

	standaloneCalendarValue = `\n[ \t]*[^ \t\r\n][^\r\n]*`
	presentedCalendarURL    = `\n?(?i:https?|webcal)://\S+`
)

// The standalone reply has always been identified by its heading at the
// beginning. Inside other replies, the heading must be followed by a URL.
var calendarLinkPresentation = regexp.MustCompile(
	`(?m)(?:\A` + regexp.QuoteMeta(calendarLinkHeading) + standaloneCalendarValue +
		`|^` + regexp.QuoteMeta(calendarLinkHeading) + presentedCalendarURL + `)(?:\n` +
		regexp.QuoteMeta(calendarLinkHelp) + `)?$`,
)

// CalendarLinkText keeps the private URL on a line of its own for copying.
func CalendarLinkText(calendarURL string) string {
	return calendarLinkHeading + "\n" + calendarURL + "\n" + calendarLinkHelp
}

// InteractionReply summarizes calendar links for diagnostics and feedback.
func InteractionReply(reply string) string {
	return calendarLinkPresentation.ReplaceAllString(reply, calendarLinkReceipt)
}
