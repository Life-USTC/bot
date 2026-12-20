package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

var ErrRecurringReminderNotFound = errors.New("找不到这条周期提醒")

// RecurringReminder is an inert legacy record. Only its owner may inspect,
// transfer or discard it. The platform schedules all new occurrences.
type RecurringReminder struct {
	ID int64 `json:"id"`
	RecurringReminderSpec
	Paused   bool       `json:"paused"`
	Revision uint64     `json:"revision"`
	NextAt   *time.Time `json:"nextAt"`
}

type recurringReminderRow struct {
	ID               int64      `gorm:"primaryKey"`
	UserID           int64      `gorm:"not null;index:idx_recurring_reminders_owner"`
	Platform         string     `gorm:"not null"`
	ExternalUserID   string     `gorm:"not null"`
	ConversationType string     `gorm:"not null"`
	ConversationID   string     `gorm:"not null"`
	Text             string     `gorm:"not null"`
	Frequency        string     `gorm:"not null"`
	Weekday          int        `gorm:"not null"`
	TimeOfDay        string     `gorm:"not null"`
	Timezone         string     `gorm:"not null"`
	EndDate          string     `gorm:"not null"`
	Paused           bool       `gorm:"not null;index:idx_recurring_reminders_due,priority:1"`
	Revision         uint64     `gorm:"not null"`
	NextAt           *time.Time `gorm:"index:idx_recurring_reminders_due,priority:2"`
}

func (recurringReminderRow) TableName() string { return "recurring_reminders" }

func recurringReminder(row recurringReminderRow) RecurringReminder {
	var weekday *time.Weekday
	if row.Frequency == "weekly" {
		weekday = new(time.Weekday(row.Weekday))
	}
	return RecurringReminder{ID: row.ID, RecurringReminderSpec: RecurringReminderSpec{
		Text: row.Text, Frequency: row.Frequency, Weekday: weekday, TimeOfDay: row.TimeOfDay, Timezone: row.Timezone, EndDate: row.EndDate,
	}, Paused: row.Paused, Revision: row.Revision, NextAt: row.NextAt}
}

func recurringReminderOwner(ident Identity) (Identity, error) {
	ident = normalizeIdentity(ident)
	if !IsDirectConversation(ident) {
		return ident, errors.New("周期提醒只能在私聊中管理")
	}
	return ident, validateConversationIdentity(ident)
}

func findRecurringReminder(tx *gorm.DB, ident Identity, id int64) (recurringReminderRow, error) {
	var row recurringReminderRow
	err := tx.Where("id = ? AND platform = ? AND external_user_id = ?", id, ident.Platform, ident.UserID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = ErrRecurringReminderNotFound
	}
	return row, err
}

// LegacyReminderCount keeps the login hint and platform lists independent
// of the contents of private notes.
func (s *Store) LegacyReminderCount(ctx context.Context, ident Identity) (int64, error) {
	ident, err := recurringReminderOwner(ident)
	if err != nil {
		return 0, err
	}
	var count int64
	err = s.db.WithContext(ctx).Model(&recurringReminderRow{}).Where("platform = ? AND external_user_id = ?", ident.Platform, ident.UserID).Count(&count).Error
	return count, err
}

func (s *Store) RecurringReminders(ctx context.Context, ident Identity) ([]RecurringReminder, error) {
	ident, err := recurringReminderOwner(ident)
	if err != nil {
		return nil, err
	}
	var rows []recurringReminderRow
	if err := s.db.WithContext(ctx).Where("platform = ? AND external_user_id = ?", ident.Platform, ident.UserID).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	result := make([]RecurringReminder, 0, len(rows))
	for _, row := range rows {
		result = append(result, recurringReminder(row))
	}
	return result, nil
}

func (s *Store) RecurringReminder(ctx context.Context, ident Identity, id int64) (RecurringReminder, error) {
	ident, err := recurringReminderOwner(ident)
	if err != nil {
		return RecurringReminder{}, err
	}
	row, err := findRecurringReminder(s.db.WithContext(ctx), ident, id)
	return recurringReminder(row), err
}

var ErrLocalReminderChanged = errors.New("本地提醒已改变，请重新查看并确认。")

// A server acknowledgement may arrive after a local edit. Do not delete that
// newer content when completing a transfer.
func (s *Store) DeleteRecurringReminderRevision(ctx context.Context, ident Identity, id int64, version uint64) error {
	ident, err := recurringReminderOwner(ident)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := findRecurringReminder(tx, ident, id)
		if err != nil {
			return err
		}
		if version == 0 || row.Revision != version {
			return ErrLocalReminderChanged
		}
		return tx.Delete(&row).Error
	})
}
