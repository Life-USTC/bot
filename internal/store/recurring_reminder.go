package store

import (
	"errors"
	"strings"
	"time"
	_ "time/tzdata"
)

// RecurringReminderSpec describes a platform rule in its local timezone.
// EndDate includes that date in Timezone.
type RecurringReminderSpec struct {
	Text      string       `json:"text"`
	Frequency string       `json:"frequency"`
	Weekday   time.Weekday `json:"weekday"`
	TimeOfDay string       `json:"timeOfDay"`
	Timezone  string       `json:"timezone"`
	EndDate   string       `json:"endDate"`
}

func (spec RecurringReminderSpec) Validate() error {
	_, err := normalizeRecurringReminderSpec(spec)
	return err
}

func normalizeRecurringReminderSpec(spec RecurringReminderSpec) (RecurringReminderSpec, error) {
	spec.Text = strings.TrimSpace(spec.Text)
	spec.Timezone = strings.TrimSpace(spec.Timezone)
	if spec.Timezone == "" {
		spec.Timezone = "Asia/Shanghai"
	}
	if spec.Text == "" {
		return spec, errors.New("提醒内容不能为空")
	}
	if spec.Frequency != "daily" && spec.Frequency != "weekly" {
		return spec, errors.New("提醒频率只能是每天或每周")
	}
	if spec.Frequency == "weekly" && (spec.Weekday < time.Sunday || spec.Weekday > time.Saturday) {
		return spec, errors.New("每周提醒需要有效的星期几")
	}
	if spec.Frequency == "daily" {
		spec.Weekday = time.Sunday
	}
	if _, err := time.Parse("15:04", spec.TimeOfDay); err != nil || len(spec.TimeOfDay) != 5 {
		return spec, errors.New("提醒时间请使用 HH:MM，例如 09:00")
	}
	if _, err := time.LoadLocation(spec.Timezone); err != nil || spec.Timezone == "Local" {
		return spec, errors.New("请使用有效的 IANA 时区，例如 Asia/Shanghai")
	}
	if spec.EndDate != "" {
		if _, err := time.Parse(time.DateOnly, spec.EndDate); err != nil {
			return spec, errors.New("截止日期请使用有效的 YYYY-MM-DD 日期")
		}
	}
	return spec, nil
}
