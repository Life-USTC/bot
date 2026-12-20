package store

import (
	"errors"
	"testing"
	"time"
)

func seedLegacyRule(t *testing.T, db *Store, id Identity) RecurringReminder {
	t.Helper()
	uid, err := db.EnsureUser(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	next := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	row := recurringReminderRow{UserID: uid, Platform: id.Platform, ExternalUserID: id.UserID, ConversationType: id.ConversationType, ConversationID: id.ConversationID, Text: "记录", Frequency: "daily", TimeOfDay: "20:00", Timezone: "Asia/Shanghai", Revision: 2, NextAt: &next}
	if err := db.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return recurringReminder(row)
}

func TestLegacyRulesStayPrivateAndRequireCurrentRevision(t *testing.T) {
	db, s, _ := campusFixture(t)
	ctx := t.Context()
	rule := seedLegacyRule(t, db, s.Identity)
	other := s.Identity
	other.UserID, other.ConversationID = "another", "another"
	if got, err := db.RecurringReminders(ctx, other); err != nil || len(got) != 0 {
		t.Fatalf("other user: %+v %v", got, err)
	}
	if err := db.DeleteRecurringReminderRevision(ctx, other, rule.ID, rule.Revision); !errors.Is(err, ErrRecurringReminderNotFound) {
		t.Fatal(err)
	}
	group := s.Identity
	group.ConversationType = "group"
	if _, err := db.RecurringReminder(ctx, group, rule.ID); err == nil {
		t.Fatal("group could read private rule")
	}
	for _, revision := range []uint64{0, rule.Revision - 1} {
		if err := db.DeleteRecurringReminderRevision(ctx, s.Identity, rule.ID, revision); !errors.Is(err, ErrLocalReminderChanged) {
			t.Fatal(err)
		}
	}
	if got, err := db.RecurringReminders(ctx, s.Identity); err != nil || len(got) != 1 || got[0].Text != rule.Text {
		t.Fatalf("owner: %+v %v", got, err)
	}
	if err := db.DeleteRecurringReminderRevision(ctx, s.Identity, rule.ID, rule.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecurringReminder(ctx, s.Identity, rule.ID); !errors.Is(err, ErrRecurringReminderNotFound) {
		t.Fatal(err)
	}
}

func TestRecurringReminderRejectsInvalidRules(t *testing.T) {
	for _, spec := range []RecurringReminderSpec{
		{Text: "", Frequency: "daily", TimeOfDay: "09:00"},
		{Text: "提醒", Frequency: "monthly", TimeOfDay: "09:00"},
		{Text: "提醒", Frequency: "daily", TimeOfDay: "25:00"},
		{Text: "提醒", Frequency: "daily", TimeOfDay: "9:00"},
		{Text: "提醒", Frequency: "weekly", TimeOfDay: "09:00"},
		{Text: "提醒", Frequency: "weekly", Weekday: new(time.Weekday(8)), TimeOfDay: "09:00"},
		{Text: "提醒", Frequency: "daily", TimeOfDay: "09:00", Timezone: "missing/timezone"},
		{Text: "提醒", Frequency: "daily", TimeOfDay: "09:00", EndDate: "2026-02-30"},
	} {
		if _, err := normalizeRecurringReminderSpec(spec); err == nil {
			t.Errorf("accepted invalid rule: %#v", spec)
		}
	}
}
