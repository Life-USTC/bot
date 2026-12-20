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
	for _, command := range []string{"帮助 周期提醒", "周期提醒 帮助", "reminder help", "帮助 cron", "cron", "cron help"} {
		t.Run(command, func(t *testing.T) {
			response, handled := (Handler{}).HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: command})
			if !handled || response.Image == nil || response.Image.Kind != "help" || !strings.Contains(response.Image.RichText, "每天9点提醒我喝水") || !strings.Contains(response.Image.RichText, "暂停提醒1") || !strings.Contains(response.Image.RichText, "cron 30 8 * * 1-5 晨会") {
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
	for _, raw := range []string{"每天9点提醒我喝水", "cron 30 8 * * 1-5 晨会", "开天气提醒", "开降雨提醒", "周期提醒 添加 每天 09:00 喝水", "周期提醒 本地 添加 每天 09:00 喝水", "周期提醒 本地 恢复 1", "通知 关"} {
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

func TestCronCommandsUseThePrivateReminderPolicy(t *testing.T) {
	for _, test := range []struct{ command, expression, body string }{
		{"cron 30 8 * * 1-5 晨会", "30 8 * * 1-5", "晨会"},
		{"/CRON 30 8 * * MON-FRI 晨会", "30 8 * * MON-FRI", "晨会"},
		{"周期提醒 Cron */10 9-16 * jan,mar mon-fri 记录数据", "*/10 9-16 * jan,mar mon-fri", "记录数据"},
		{"周期提醒 添加 cron 0 9,17 * * 7 喝水 时间", "0 9,17 * * 7", "喝水 时间"},
		{"reminder edit 3 cron '30 8 * * 1-5' 7 号楼", "30 8 * * 1-5", "7 号楼"},
		{"cron 30 8 * * 1-5 -- 7 号楼", "30 8 * * 1-5", "7 号楼"},
		{"周期提醒 cron 30 8 * * 1-5 -- 吃早餐了吗？", "30 8 * * 1-5", "吃早餐了吗？"},
		{"周一到周五 8 点半提醒我晨会", "30 8 * * 1-5", "晨会"},
		{"每周一至周五00:00提醒我签到", "0 0 * * 1-5", "签到"},
	} {
		inv, ok := ParseInvocation(test.command)
		if !ok || inv.ID() != CapabilityReminder || inv.Policy().Effect != EffectWrite || inv.Policy().DataScope != DataScopeUserPrivate {
			t.Errorf("%s: not a private reminder write", test.command)
			continue
		}
		q, err := parseRecurringReminderArgs(inv.Args)
		if err != nil || q.Spec.CronExpression != test.expression || q.Spec.Frequency != "cron" || q.Spec.TimeOfDay != "" || q.Spec.Text != test.body {
			t.Errorf("%s: %+v, %v", test.command, q, err)
		}
	}
	for _, s := range []string{"cron 30 8 * * 1-5 是什么意思？", "周一到周五8点半提醒我晨会吗", "周一至周五8点提醒我签到，再提醒喝水"} {
		if inv, ok := ParseInvocation(s); ok && inv.Policy().Effect != EffectRead {
			t.Errorf("question became a write: %q", s)
		}
	}
}

func TestCronQuestionsUseHelpAcrossAliases(t *testing.T) {
	h := reminderHandler(t)
	for _, raw := range []string{
		"cron 30 8 * * 1-5 怎么用", "周期提醒 cron 30 8 * * 1-5 什么意思",
		"周期提醒 添加 CRON 30 8 * * 1-5 这样可以吗", "reminder edit 3 cron 0 9 * * * 喝水？",
	} {
		inv, ok := ParseInvocation(raw)
		if !ok || inv.Policy().Effect != EffectRead {
			t.Errorf("question interpreted as write: %s", raw)
			continue
		}
		out, handled := h.Handle(t.Context(), Input{Identity: testIdentity(), Text: raw})
		if !handled || !strings.Contains(out, cronExample) {
			t.Errorf("%q did not offer help: %s", raw, out)
		}
	}
}

func TestInvalidCronHasACopyableCorrectionAndNoWrite(t *testing.T) {
	h := reminderHandler(t)
	for _, raw := range []string{
		"cron 30 8 * * 1-5", "cron 0 30 8 * * 1-5 晨会", "cron 0 30 8 * * MON-FRI 晨会",
		"周期提醒 添加 cron 0 30 8 * * * 晨会", "周期提醒 修改 42 cron 0 9 * * 晨会",
		"cron 0 8 * * ? 晨会", "cron @daily 喝水", "cron 0 8 * * * 截止=错误",
		"cron " + strings.Repeat("1,", 132) + "2 8 * * * 晨会",
	} {
		out, ok := h.HandleOutcome(t.Context(), Input{Identity: testIdentity(), Text: raw})
		if !ok || out.Status != CapabilityOutcomeInvalidInput || out.Response.Image != nil || !strings.Contains(out.Response.Text, "cron 30 8 * * 1-5 晨会") {
			t.Errorf("%q: unexpected correction %#v", raw, out)
		}
	}
	for suffix, hint := range map[string]string{"": "提醒内容", " 开会 时区=无效": "时区", " 开会 截止=2099-02-31": "截止", " 7 号楼开会": "--"} {
		out, _ := h.HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: "cron 30 8 * * 1-5" + suffix})
		if !strings.Contains(out.Text, hint) {
			t.Errorf("%q missing %q in %s", suffix, hint, out.Text)
		}
	}
	group := testIdentity()
	group.ConversationType = "group"
	got, ok := h.Handle(t.Context(), Input{Identity: group, Text: "cron 30 8 * * 1-5 晨会"})
	if !ok || !strings.Contains(got, "私聊") || strings.Contains(got, "晨会") {
		t.Fatalf("group: %s", got)
	}
}

func TestReminderModelDistinguishesSundayFromACronSchedule(t *testing.T) {
	for _, tc := range []struct{ command, frequency string }{
		{"cron 0 9,17 * * MON-FRI 喝水", "cron"},
		{"周期提醒 添加 每周 周日 09:00 喝水", "weekly"},
		{"每天9点提醒我喝水", "daily"},
	} {
		t.Run(tc.frequency, func(t *testing.T) {
			h, _ := notificationHandler(t, nil, testIdentity())
			out, ok := h.HandleResponse(t.Context(), Input{Identity: testIdentity(), Text: tc.command})
			if !ok {
				t.Fatal("command was ignored")
			}
			var result struct {
				Result struct{ Reminder map[string]any }
			}
			if err := json.Unmarshal([]byte(out.ModelResult("reminder", "success", time.Now())), &result); err != nil {
				t.Fatal(err)
			}
			fields := result.Result.Reminder
			if fields["frequency"] != tc.frequency || fields["nextAt"] == nil {
				t.Fatalf("incomplete reminder: %v", fields)
			}
			if tc.frequency == "weekly" {
				if fields["weekday"] != float64(0) {
					t.Fatalf("lost Sunday: %v", fields)
				}
			} else if fields["weekday"] != nil {
				t.Fatalf("reported an unrelated weekday: %v", fields)
			}
			if tc.frequency == "cron" {
				if _, ok := fields["timeOfDay"]; ok || fields["cronExpression"] != "0 9,17 * * MON-FRI" {
					t.Fatalf("ambiguous schedule: %v", fields)
				}
			} else if fields["timeOfDay"] != "09:00" || fields["cronExpression"] != nil {
				t.Fatalf("lost local clock: %v", fields)
			}
		})
	}
}
