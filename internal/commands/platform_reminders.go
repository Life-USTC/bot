package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/notify"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/client-core/server/openapi"
	"github.com/google/uuid"
	"github.com/oapi-codegen/runtime/types"
)

var errLocalRetired = errors.New("本地提醒已停发。请发「登录」使用平台提醒，或发「旧提醒」查看旧规则。")

var errReminderGrant = errors.New("请发送“登录”授权管理平台周期提醒")

// Device login registers a fresh OAuth client. Refresh keeps that client,
// whereas a new login on the same QQ account may select another owner.
type reminderBinding struct {
	id       store.Identity
	clientID string
}

func (h Handler) reminderTarget(ctx context.Context, id store.Identity, q recurringReminderQuery) (reminderBinding, error) {
	local := reminderBinding{id: id}
	if q.Local {
		if q.Action != "list" && q.Action != "delete" {
			return local, errLocalRetired
		}
		return local, nil
	}
	cred, err := h.Store.Credential(ctx, id)
	if err != nil {
		return local, err
	}
	if cred == nil || cred.ClientID == "" || !notify.CanReadReminders(cred.Scope) {
		return local, errReminderGrant
	}
	if h.Life == nil || h.Auth == nil || q.Action != "list" && !notify.CanWriteReminders(cred.Scope) {
		return local, errReminderGrant
	}
	return reminderBinding{id: id, clientID: cred.ClientID}, nil
}

var errReminderLoginChanged = errors.New("登录账号已更改，请重新查看并确认周期提醒。")

func (b reminderBinding) check(ctx context.Context, db *store.Store) error {
	cred, err := db.Credential(ctx, b.id)
	if err != nil {
		return err
	}
	if cred == nil || cred.ClientID != b.clientID {
		return errReminderLoginChanged
	}
	return nil
}

func sharedRule(r life.Reminder) store.RecurringReminder {
	spec := store.RecurringReminderSpec{Text: r.Text, Frequency: string(r.Frequency), Timezone: r.Timezone}
	if r.CronExpression != nil {
		// The first selected clock is a web editing aid. A model should
		// receive only the actual schedule.
		spec.CronExpression = *r.CronExpression
	} else {
		spec.TimeOfDay = r.TimeOfDay
	}
	if r.Weekday != nil {
		spec.Weekday = new(time.Weekday(*r.Weekday))
	}
	if r.EndDate != nil {
		spec.EndDate = r.EndDate.String()
	}
	return store.RecurringReminder{ID: int64(r.Id), Revision: uint64(r.Version), Paused: r.Paused, NextAt: r.NextAt, RecurringReminderSpec: spec}
}

func platformRule(rule store.RecurringReminder) (life.Reminder, error) {
	spec := rule.RecurringReminderSpec
	if spec.Timezone == "" {
		spec.Timezone = "Asia/Shanghai"
	}
	if err := spec.Validate(); err != nil {
		return life.Reminder{}, err
	}
	// The web editor and schema both count UTF-16 code units.
	if len(utf16.Encode([]rune(strings.TrimSpace(spec.Text)))) > 500 || strings.ContainsRune(spec.Text, 0) {
		return life.Reminder{}, errors.New("提醒内容过长或含有无效字符，请缩短后再试。")
	}
	result := life.Reminder{Id: int32(rule.ID), Version: int32(rule.Revision), Text: strings.TrimSpace(spec.Text), Frequency: openapi.ScheduledReminderFrequency(spec.Frequency), TimeOfDay: spec.TimeOfDay, Timezone: spec.Timezone, Paused: rule.Paused}
	if spec.Frequency == "cron" {
		result.CronExpression = &spec.CronExpression
	}
	if spec.Frequency == "weekly" {
		result.Weekday = new(int32(*spec.Weekday))
	}
	if spec.EndDate != "" {
		date, err := time.Parse(time.DateOnly, spec.EndDate)
		if err != nil {
			return life.Reminder{}, err
		}
		result.EndDate = &types.Date{Time: date}
	}
	return result, nil
}

func (h Handler) platformRules(ctx context.Context, binding reminderBinding, token string) ([]store.RecurringReminder, string, error) {
	data, token, err := auth.WithRefreshToken(ctx, h.Auth, binding.id, token, func(access string) ([]life.Reminder, error) {
		if err := binding.check(ctx, h.Store); err != nil {
			return nil, err
		}
		items, err := h.Life.PersonalReminders(ctx, access)
		return items, targetReadError(ctx, err)
	})
	if err != nil {
		return nil, token, err
	}
	if err := binding.check(ctx, h.Store); err != nil {
		return nil, token, err
	}
	rows := make([]store.RecurringReminder, len(data))
	for i, rule := range data {
		rows[i] = sharedRule(rule)
	}
	return rows, token, nil
}

func (h Handler) loadPlatformRule(ctx context.Context, binding reminderBinding, token string, number int64) (store.RecurringReminder, string, error) {
	rows, token, err := h.platformRules(ctx, binding, token)
	if err != nil {
		return store.RecurringReminder{}, token, err
	}
	for _, r := range rows {
		if r.ID == number {
			return r, token, nil
		}
	}
	return store.RecurringReminder{}, token, store.ErrRecurringReminderNotFound
}

func (h Handler) matchesReminderReceipt(source, clientID string, rule store.RecurringReminder) bool {
	if h.execution == nil || h.execution.preparedReceipt == nil {
		return true
	}
	receipt := h.execution.preparedReceipt
	return receipt.ReminderClientID == clientID && receipt.ReminderStore == source && receipt.ReminderID == rule.ID && receipt.ReminderRevision == rule.Revision
}

func (h Handler) platformReminder(ctx context.Context, binding reminderBinding, q recurringReminderQuery) string {
	id := binding.id
	token, err := h.accessToken(ctx, id)
	if err != nil {
		return h.loginFailure(err)
	}
	if q.Action == "list" {
		rules, _, err := h.platformRules(ctx, binding, token)
		if err != nil {
			return h.recurringReminderError(err)
		}
		localCount, err := h.Store.LegacyReminderCount(ctx, id)
		if err != nil {
			return h.recurringReminderError(err)
		}
		h.markData(map[string]any{"operation": "recurring_reminder_list", "source": "platform", "reminders": rules, "local_count": localCount})
		parts := []string{fmt.Sprintf("平台周期提醒（%d 条）", len(rules))}
		for _, r := range rules {
			parts = append(parts, formatRecurringReminder(r))
		}
		if len(rules) == 0 {
			parts = append(parts, "试试「每天9点提醒我喝水」。")
		}
		parts = append(parts, "网页消息中心可管理同一组提醒。发「开周期提醒」允许 QQ 推送。")
		if localCount > 0 {
			parts = append(parts, fmt.Sprintf("另有 %d 条旧提醒已停发。发「旧提醒」查看，按提示逐条迁移。", localCount))
		}
		return strings.Join(parts, "\n\n")
	}
	var rule store.RecurringReminder
	source := "platform"
	if q.Action == "sync" {
		source = "local"
		rule, err = h.Store.RecurringReminder(ctx, id, q.ID)
	} else if q.ID != 0 {
		rule, token, err = h.loadPlatformRule(ctx, binding, token, q.ID)
	}
	if err != nil {
		return h.recurringReminderError(err)
	}
	if !h.matchesReminderReceipt(source, binding.clientID, rule) {
		return h.failed("提醒内容或保存位置已改变，请重新查看并确认。")
	}
	if q.Action == "delete" {
		err = auth.WithRefreshVoid(ctx, h.Auth, id, token, func(access string) error {
			if err := binding.check(ctx, h.Store); err != nil {
				return err
			}
			return h.Life.DeletePersonalReminder(ctx, access, int32(rule.ID), int32(rule.Revision))
		})
		if err != nil {
			return h.recurringReminderError(err)
		}
		h.markData(map[string]any{"operation": "recurring_reminder_delete", "source": "platform", "reminder": rule})
		return fmt.Sprintf("已删除平台周期提醒 #%d 及其消息记录。", rule.ID)
	}
	var requestID uuid.UUID
	localID, localRevision := rule.ID, rule.Revision
	switch q.Action {
	case "sync":
		// Replaying the same transfer after a lost acknowledgement must not
		// create another remote rule. Do not use the private text as an ID.
		requestID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("life-ustc:reminder:%q:%q:%d:%d", id.Platform, id.UserID, localID, localRevision)))
		rule.ID, rule.Revision = 0, 0
	case "add":
		requestID = uuid.New()
		rule.RecurringReminderSpec = q.Spec
	case "edit":
		if !q.TimezoneSet {
			q.Spec.Timezone = rule.Timezone
		}
		if !q.EndDateSet {
			q.Spec.EndDate = rule.EndDate
		}
		rule.RecurringReminderSpec = q.Spec
	case "pause", "resume":
		rule.Paused = q.Action == "pause"
	}
	input, err := platformRule(rule)
	if err != nil {
		return h.invalidInput(err.Error())
	}
	result, err := auth.WithRefresh(ctx, h.Auth, id, token, func(access string) (life.Reminder, error) {
		if err := binding.check(ctx, h.Store); err != nil {
			return life.Reminder{}, err
		}
		return h.Life.SavePersonalReminder(ctx, access, input, requestID)
	})
	if err != nil {
		if e, ok := errors.AsType[life.HTTPError](err); ok && e.StatusCode == http.StatusBadRequest && input.CronExpression != nil {
			return h.invalidInput("请检查 Cron 的分、时、日、月、星期，以及时区和截止日期。\n" + cronExample)
		}
		return h.recurringReminderError(err)
	}
	saved := sharedRule(result)
	if q.Action == "sync" {
		if err = binding.check(ctx, h.Store); err != nil {
			return h.failed("平台已保存，但登录已改变，本地提醒已保留。")
		}
		if err = h.Store.DeleteRecurringReminderRevision(ctx, id, localID, localRevision); err != nil {
			return h.failed(fmt.Sprintf("已保存平台提醒 #%d。本地规则有变化或未能清除，请发「旧提醒」核对。", saved.ID))
		}
	}
	h.markData(map[string]any{"operation": "recurring_reminder_" + q.Action, "source": "platform", "reminder": saved})
	reply := "平台周期提醒\n" + formatRecurringReminder(saved)
	if q.Action == "sync" {
		reply += fmt.Sprintf("\n已移除本地提醒 #%d。", localID)
	}
	if !saved.Paused {
		reply += "\n发「开周期提醒」允许 QQ 推送。"
	}
	return reply
}

func (h Handler) reminderWriteError(err error) string {
	if errors.Is(err, errReminderLoginChanged) {
		return h.failed(errReminderLoginChanged.Error())
	}
	if errors.Is(err, errReminderGrant) {
		h.markOutcome(CapabilityOutcomeAuthRequired)
		return errReminderGrant.Error()
	}
	if result, ok := errors.AsType[life.HTTPError](err); ok {
		switch result.StatusCode {
		case http.StatusBadRequest:
			return h.invalidInput("请检查提醒内容、时区和截止日期，确认还有未来的提醒时间。")
		case http.StatusNotFound:
			return h.notFound("平台上没有这条周期提醒。")
		case http.StatusConflict:
			return h.failed("这条周期提醒已更改，请发送“周期提醒”查看后重试。")
		}
	}
	return h.commandError("周期提醒操作失败。", err)
}
