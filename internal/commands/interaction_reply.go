package commands

import "regexp"

const (
	calendarLinkHeading = "日历订阅链接："
	calendarLinkHelp    = "使用方法：复制链接，在日历应用中选择“通过 URL 添加/订阅日历（iCalendar）”，粘贴并保存。\n" +
		"iCalendar 订阅会自动更新，不需要反复导入。\n" +
		"链接包含私密凭证，请勿公开或转发。"
	calendarLinkReceipt = "[私有日历订阅链接已发送]"
)

// Both the standalone link and the agenda link occupy their own lines.
var calendarLinkPresentation = regexp.MustCompile(
	`(?m)^` + regexp.QuoteMeta(calendarLinkHeading) +
		`\n?https?://\S+(?:\n` + regexp.QuoteMeta(calendarLinkHelp) + `)?$`,
)

// InteractionReply summarizes calendar links for diagnostics and feedback.
func InteractionReply(reply string) string {
	return calendarLinkPresentation.ReplaceAllString(reply, calendarLinkReceipt)
}
