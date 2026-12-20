package commands

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRecurringReminderResponseKeepsStructuredDataAndSelectableImage(t *testing.T) {
	h, p := notificationHandler(t, nil, testIdentity())
	response, handled := h.HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: "周期提醒 添加 每天 09:00 喝水"})
	if !handled || response.Image == nil || response.Image.Kind != "reminder" || !strings.Contains(response.Image.RichText, "喝水") {
		t.Fatalf("reminder presentation=%#v handled=%v", response, handled)
	}
	if rule, ok := p.Rule(); !ok || rule.Text != "喝水" {
		t.Fatal("platform did not receive creation")
	}
	var result struct {
		Result struct {
			Operation string
			Reminder  map[string]any
		}
	}
	if err := json.Unmarshal([]byte(response.ModelResult("reminder", "success", time.Now())), &result); err != nil {
		t.Fatal(err)
	}
	if result.Result.Operation != "recurring_reminder_add" || result.Result.Reminder["text"] != "喝水" || result.Result.Reminder["frequency"] != "daily" || result.Result.Reminder["timeOfDay"] != "09:00" || result.Result.Reminder["timezone"] != "Asia/Shanghai" || result.Result.Reminder["nextAt"] == nil {
		t.Fatalf("model result=%#v", result)
	}
}

func TestRecurringReminderHelpFormsExposeCommands(t *testing.T) {
	for _, command := range []string{"帮助 周期提醒", "周期提醒 帮助", "reminder help"} {
		t.Run(command, func(t *testing.T) {
			response, handled := (Handler{}).HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: command})
			if !handled || response.Image == nil || response.Image.Kind != "help" || !strings.Contains(response.Image.RichText, "每天9点提醒我喝水") || !strings.Contains(response.Image.RichText, "暂停提醒1") {
				t.Fatalf("help=%#v handled=%v", response, handled)
			}
		})
	}
}

func TestRecurringReminderPreflightDescribesOwnedContent(t *testing.T) {
	h, _ := notificationHandler(t, nil, testIdentity())
	ident := testIdentity()
	checkReminderCommand(t, h, "周期提醒 添加 每周 周一 09:00 写周报", "写周报")
	description, err := h.DescribeInvocation(t.Context(), Input{Identity: ident}, CapabilityReminder, []string{"delete", "42"})
	if err != nil || description.Receipt == nil || description.Receipt.Action != "删除" || !strings.Contains(description.Receipt.Subject, "写周报") || !strings.Contains(description.Receipt.Subject, "42") {
		t.Fatalf("delete preflight=%#v err=%v", description, err)
	}
	other := ident
	other.UserID, other.ConversationID = "other", "other"
	if _, err := h.DescribeInvocation(t.Context(), Input{Identity: other}, CapabilityReminder, []string{"delete", "42"}); err == nil {
		t.Fatal("preflight exposed another owner's reminder")
	}
}

func TestRecurringReminderCommandPoliciesAndValidation(t *testing.T) {
	for _, tt := range []struct {
		command string
		effect  CapabilityEffect
	}{
		{"周期提醒", EffectRead},
		{"周期提醒 添加 每天 09:00 喝水", EffectWrite},
		{"周期提醒 添加 每周 周一 09:00 写周报 时区=America/New_York 截止=2099-12-31", EffectWrite},
		{"周期提醒 修改 1 每天 10:00 新内容", EffectWrite},
		{"周期提醒 暂停 1", EffectWrite},
		{"周期提醒 恢复 1", EffectWrite},
		{"周期提醒 删除 1", EffectDestructive},
	} {
		inv, ok := ParseInvocation(tt.command)
		if !ok || inv.ID() != CapabilityReminder || inv.Policy().Effect != tt.effect || inv.Policy().DataScope != DataScopeUserPrivate {
			t.Errorf("%s: %#v ok=%v", tt.command, inv, ok)
		}
	}
	for _, raw := range []string{"周期提醒 添加 每天 25:00 喝水", "周期提醒 添加 每周 周八 09:00 喝水", "周期提醒 添加 每天 09:00", "周期提醒 删除 0", "周期提醒 添加 每天 09:00 喝水 时区=未知"} {
		if _, ok := ParseInvocation(raw); ok {
			t.Errorf("accepted invalid reminder: %s", raw)
		}
	}
	if inv, ok := ParseInvocation("提醒 课表 开"); !ok || inv.ID() != CapabilityNotify {
		t.Fatal("existing notification alias changed")
	}
}

func TestGuestCommandsCannotCreateOrRunLocalSchedules(t *testing.T) {
	h, _ := notificationHandler(t, nil, testIdentity())
	h.Auth = nil // Inspect the non-interactive login hint without starting OAuth.
	guest := testIdentity()
	guest.UserID, guest.ConversationID = "guest", "guest"
	for _, raw := range []string{"每天9点提醒我喝水", "开天气提醒", "开降雨提醒", "周期提醒 添加 每天 09:00 喝水", "周期提醒 本地 添加 每天 09:00 喝水", "周期提醒 本地 恢复 1", "通知 关"} {
		got, handled := h.Handle(t.Context(), Input{Identity: guest, Text: raw, Origin: InvocationOriginDirectCommand})
		if !handled || (!strings.Contains(got, "登录") && !strings.Contains(got, "停发")) {
			t.Fatalf("%s: %s", raw, got)
		}
	}
	if rows, err := h.Store.RecurringReminders(t.Context(), guest); err != nil || len(rows) > 0 {
		t.Fatalf("private rule persisted without grant: %+v %v", rows, err)
	}
}

func TestLegacyRuleContentsAreHostOnly(t *testing.T) {
	for _, raw := range []string{"迁移提醒1？", "迁移提醒0", "迁移提醒", "迁移提醒1 2"} {
		if inv, ok := ParseInvocation(raw); ok && inv.Policy().Effect != EffectRead {
			t.Errorf("implicit transfer: %s", raw)
		}
	}
	for _, command := range []string{"旧提醒", "迁移提醒1", "周期提醒 本地 列表", "周期提醒 本地 删除 1", "周期提醒 同步 1"} {
		inv, ok := ParseInvocation(command)
		if !ok || inv.Policy().Exposure != ExposureHostOnly {
			t.Fatalf("legacy command exposed: %s", command)
		}
	}
}
