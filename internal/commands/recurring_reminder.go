package commands

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

type recurringReminderQuery struct {
	Local                   bool
	Action                  string
	ID                      int64
	Spec                    store.RecurringReminderSpec
	TimezoneSet, EndDateSet bool
}

func normalizeRecurringReminderArgs(args []string) []string {
	args = append([]string(nil), args...)
	if len(args) == 0 {
		return args
	}
	switch strings.ToLower(args[0]) {
	case "本地", "local":
		args[0] = "local"
		if len(args) > 1 && !firstArgIn(args[1:], "本地", "local") {
			args = append([]string{"local"}, normalizeRecurringReminderArgs(args[1:])...)
		}
	case "同步", "迁移", "sync":
		args[0] = "sync"
	case "cron":
		args = append([]string{"add"}, args...)
	case "添加", "新建", "create", "add":
		args[0] = "add"
	case "修改", "编辑", "update", "edit":
		args[0] = "edit"
	case "暂停", "pause":
		args[0] = "pause"
	case "恢复", "resume":
		args[0] = "resume"
	case "删除", "delete":
		args[0] = "delete"
	case "列表", "list":
		args[0] = "list"
	case "帮助", "help":
		args[0] = "help"
	}
	// Handle questions before assigning write permissions to any alias.
	// An explicit -- lets the reminder text itself be a question.
	switch args[0] {
	case "add":
		if cronQuestion(args[1:]) {
			return []string{"help"}
		}
	case "edit":
		if len(args) > 1 && cronQuestion(args[2:]) {
			return []string{"help"}
		}
	}
	return args
}

func cronQuestion(schedule []string) bool {
	if len(schedule) == 0 || !strings.EqualFold(schedule[0], "cron") {
		return false
	}
	fields := strings.Fields(strings.Join(schedule[1:], " "))
	if len(fields) <= 5 || fields[5] == "--" {
		return false
	}
	body := strings.Join(fields[5:], " ")
	return strings.ContainsAny(body, "?？") || strings.HasSuffix(body, "吗") ||
		strings.HasSuffix(body, "什么意思") || strings.HasSuffix(body, "怎么用")
}

const cronExample = "cron 30 8 * * 1-5 晨会"

var errCronSyntax = errors.New("请填写五段 Cron，不含秒。依次写分、时、日、月、星期，再写内容。")

// A sixth field is often a weekday after an extra seconds field. Reject ambiguous
// input instead of silently putting it in the text of a different schedule.
// Use -- before a message that starts with a weekday or number.
var extraCronField = regexp.MustCompile(`(?i)^(?:[0-9*/?,\-]+|(?:sun|mon|tue|wed|thu|fri|sat)(?:[,\-](?:sun|mon|tue|wed|thu|fri|sat))*(?:/[0-9]+)?)$`)

func cronArgs(args []string) (string, []string, error) {
	fields := strings.Fields(strings.Join(args, " "))
	if len(fields) < 5 {
		return "", nil, errCronSyntax
	}
	expr := strings.Join(fields[:5], " ")
	rest := fields[5:]
	quoted := false
	for _, pair := range [][2]string{{"\"", "\""}, {"'", "'"}, {"“", "”"}} {
		if strings.HasPrefix(expr, pair[0]) && strings.HasSuffix(expr, pair[1]) {
			expr = strings.TrimSuffix(strings.TrimPrefix(expr, pair[0]), pair[1])
			quoted = true
			break
		}
	}
	if !textutil.IsCronExpression(expr) {
		return "", nil, errCronSyntax
	}
	if len(rest) == 0 {
		return "", nil, errors.New("请在 Cron 表达式后写上提醒内容。")
	}
	if rest[0] == "--" {
		rest = rest[1:]
	} else if !quoted && extraCronField.MatchString(rest[0]) {
		return "", nil, errors.New("请检查是否多写了秒。Cron 只用五段，正文以数字或星期起头时，请在正文前加 --。")
	}
	return expr, rest, nil
}

func parseRecurringReminderArgs(args []string) (recurringReminderQuery, error) {
	args = normalizeRecurringReminderArgs(args)
	query := recurringReminderQuery{Action: "list"}
	if firstArgIs(args, "local") {
		query.Local = true
		args = args[1:]
		if firstArgIs(args, "sync") {
			return query, errors.New("同步请使用“周期提醒 同步 编号”")
		}
	}
	if len(args) == 0 {
		return query, nil
	}
	query.Action = args[0]
	args = args[1:]
	if query.Action == "list" || query.Action == "help" {
		if len(args) != 0 {
			return query, errors.New("查看周期提醒时不需要其他参数")
		}
		return query, nil
	}
	if query.Action != "add" {
		if len(args) == 0 {
			return query, errors.New("请填写周期提醒编号")
		}
		var err error
		query.ID, err = strconv.ParseInt(args[0], 10, 64)
		if err != nil || query.ID <= 0 {
			return query, errors.New("周期提醒编号必须是正整数")
		}
		args = args[1:]
	}
	switch query.Action {
	case "pause", "resume", "delete", "sync":
		if len(args) != 0 {
			return query, errors.New("此操作只需要周期提醒编号")
		}
		return query, nil
	case "add", "edit":
	default:
		return query, errors.New("支持添加、列表、修改、暂停、恢复、删除和同步")
	}
	if len(args) == 0 || len(args) < 3 && !strings.EqualFold(args[0], "cron") {
		return query, errors.New("请填写时间和内容，例如「每天9点提醒我喝水」。")
	}
	switch strings.ToLower(args[0]) {
	case "cron":
		query.Spec.Frequency = "cron"
		var err error
		query.Spec.CronExpression, args, err = cronArgs(args[1:])
		if err != nil {
			return query, err
		}
	case "每天", "每日", "daily":
		query.Spec.Frequency = "daily"
		query.Spec.TimeOfDay, args = args[1], args[2:]
	case "每周", "weekly":
		query.Spec.Frequency = "weekly"
		if len(args) < 4 {
			return query, errors.New("每周提醒还需要星期几，例如：每周 周一 09:00 写周报")
		}
		weekdays := map[string]time.Weekday{"周日": time.Sunday, "周天": time.Sunday, "星期日": time.Sunday, "sun": time.Sunday, "0": time.Sunday, "7": time.Sunday,
			"周一": time.Monday, "星期一": time.Monday, "mon": time.Monday, "1": time.Monday,
			"周二": time.Tuesday, "星期二": time.Tuesday, "tue": time.Tuesday, "2": time.Tuesday,
			"周三": time.Wednesday, "星期三": time.Wednesday, "wed": time.Wednesday, "3": time.Wednesday,
			"周四": time.Thursday, "星期四": time.Thursday, "thu": time.Thursday, "4": time.Thursday,
			"周五": time.Friday, "星期五": time.Friday, "fri": time.Friday, "5": time.Friday,
			"周六": time.Saturday, "星期六": time.Saturday, "sat": time.Saturday, "6": time.Saturday}
		day, ok := weekdays[strings.ToLower(args[1])]
		if !ok {
			return query, errors.New("星期几请使用周一到周日")
		}
		query.Spec.Weekday = &day
		query.Spec.TimeOfDay, args = args[2], args[3:]
	default:
		return query, errors.New("频率请使用每天、每周或 Cron")
	}
	var content []string
	for _, token := range args {
		key, value, hasValue := strings.Cut(token, "=")
		switch {
		case hasValue && (key == "时区" || key == "timezone"):
			if query.TimezoneSet || value == "" {
				return query, errors.New("时区只能填写一次且不能为空")
			}
			query.Spec.Timezone, query.TimezoneSet = value, true
		case hasValue && (key == "截止" || key == "until"):
			if query.EndDateSet || value == "" {
				return query, errors.New("截止日期只能填写一次；使用截止=无清除")
			}
			if value == "无" || value == "none" {
				value = ""
			}
			query.Spec.EndDate, query.EndDateSet = value, true
		default:
			content = append(content, token)
		}
	}
	query.Spec.Text = strings.Join(content, " ")
	return query, query.Spec.Validate()
}

func recurringReminderPolicy(inv Invocation) CapabilityPolicy {
	query, _ := parseRecurringReminderArgs(inv.Args)
	if query.Local || query.Action == "sync" {
		// Retired notes are visible only through explicit host commands.
		effect := EffectDestructive
		if query.Action == "list" {
			effect = EffectRead
		}
		return policyFor(inv, effect, DataScopeUserPrivate, ExposureHostOnly)
	}
	if query.Action == "delete" {
		return privateWritePolicy(inv, EffectDestructive)
	}
	if query.Action == "add" || query.Action == "edit" || query.Action == "pause" || query.Action == "resume" {
		return privateWritePolicy(inv, EffectWrite)
	}
	return readPolicy(inv, DataScopeUserPrivate)
}

func (h Handler) recurringReminder(ctx context.Context, ident store.Identity, args []string) string {
	query, err := parseRecurringReminderArgs(args)
	if err != nil {
		return h.invalidInput(err.Error())
	}
	if query.Action == "help" {
		return h.helpFor(store.IsSharedConversation(ident), string(CapabilityReminder))
	}
	if h.Store == nil || !store.IsDirectConversation(ident) {
		return h.forbidden("周期提醒只能在私聊中管理。")
	}
	binding, err := h.reminderTarget(ctx, ident, query)
	if err != nil {
		if query.Action == "list" && errors.Is(err, errReminderGrant) {
			count, lookErr := h.Store.LegacyReminderCount(ctx, ident)
			if lookErr == nil && count > 0 {
				return h.reminderWriteError(err) + "。旧提醒已停发，发「旧提醒」查看。"
			}
		}
		return h.recurringReminderError(err)
	}
	if !query.Local {
		return h.platformReminder(ctx, binding, query)
	}
	return h.legacyReminder(ctx, ident, query)
}

func (h Handler) legacyReminder(ctx context.Context, ident store.Identity, q recurringReminderQuery) string {
	if q.Action == "list" {
		rows, err := h.Store.RecurringReminders(ctx, ident)
		if err != nil {
			return h.recurringReminderError(err)
		}
		h.markData(map[string]any{"operation": "recurring_reminder_list", "source": "legacy", "count": len(rows)})
		if len(rows) == 0 {
			return "暂无待迁移的旧提醒。"
		}
		parts := []string{"旧周期提醒 · 已停发"}
		for _, r := range rows {
			status := "待迁移"
			if r.Paused {
				status = "待迁移 · 已暂停"
			}
			parts = append(parts, formatReminderWithStatus(r, status))
		}
		parts = append(parts, fmt.Sprintf("登录后发「迁移提醒%d」移到平台，或发「周期提醒 本地 删除 %d」删除旧记录。", rows[0].ID, rows[0].ID))
		return strings.Join(parts, "\n\n")
	}
	if q.Action != "delete" {
		return h.failed(errLocalRetired.Error())
	}
	row, err := h.Store.RecurringReminder(ctx, ident, q.ID)
	if err != nil {
		return h.recurringReminderError(err)
	}
	if !h.matchesReminderReceipt("local", "", row) {
		return h.failed("旧提醒已改变，请重新核对。")
	}
	if err = h.Store.DeleteRecurringReminderRevision(ctx, ident, q.ID, row.Revision); err != nil {
		return h.recurringReminderError(err)
	}
	h.markData(map[string]any{"operation": "recurring_reminder_delete", "source": "legacy", "reminder": row})
	return fmt.Sprintf("已删除旧提醒 #%d。", row.ID)
}

func (h Handler) recurringReminderError(err error) string {
	if errors.Is(err, store.ErrLocalReminderChanged) {
		return h.failed(err.Error())
	}
	if errors.Is(err, store.ErrRecurringReminderNotFound) {
		return h.notFound(err.Error())
	}
	if errors.Is(err, errLocalRetired) {
		return h.invalidInput(err.Error())
	}
	return h.reminderWriteError(err)
}

func formatRecurringReminder(rule store.RecurringReminder) string {
	status := "已结束"
	if rule.Paused {
		status = "已暂停"
	} else if rule.NextAt != nil {
		location, err := time.LoadLocation(rule.Timezone)
		if err != nil {
			location = time.UTC
			rule.Timezone = "UTC"
		}
		status = "下次 " + rule.NextAt.In(location).Format("2006-01-02 15:04")
	}
	return formatReminderWithStatus(rule, status)
}

func formatReminderWithStatus(rule store.RecurringReminder, status string) string {
	frequency := "每天"
	if rule.Frequency == "weekly" && rule.Weekday != nil && *rule.Weekday >= time.Sunday && *rule.Weekday <= time.Saturday {
		frequency = "每周" + []string{"日", "一", "二", "三", "四", "五", "六"}[*rule.Weekday]
	}
	zone := rule.Timezone
	if zone == "Asia/Shanghai" {
		zone = "北京时间"
	}
	title := fmt.Sprintf("#%d %s", rule.ID, rule.Text)
	schedule := frequency + " " + rule.TimeOfDay + " · " + zone
	if rule.Frequency == "cron" {
		title += " · " + zone
		schedule = "Cron " + rule.CronExpression
	}
	text := strings.Join([]string{title, schedule, status}, "\n")
	if rule.EndDate != "" {
		text += "\n截止 " + rule.EndDate + "（含当天）"
	}
	return text
}
