package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/weather"
	"gorm.io/gorm"
)

const DefaultWeatherTime = "07:00"
const dailyWeatherWindow = 15 * time.Minute
const dailyWeatherKind = "notification.weather"

// Weather subscriptions belong to the private chat identity and are independent
// of the campus account, rain transitions and user-authored recurring text.
type DailyWeatherSettings struct {
	Identity  Identity `gorm:"embedded;embeddedPrefix:target_" json:"-"`
	Enabled   bool     `gorm:"not null;index:idx_daily_weather_due,priority:1"`
	Campus    string   `gorm:"not null"`
	TimeOfDay string   `gorm:"not null;index:idx_daily_weather_due,priority:2"`
	Revision  uint64   `gorm:"not null" json:"-"`
}

type dailyWeatherRow struct {
	UserID               int64 `gorm:"primaryKey;autoIncrement:false"`
	DailyWeatherSettings `gorm:"embedded"`
	FirstOn              string `gorm:"not null"`
	LastQueuedOn         string `gorm:"not null"`
}

func (dailyWeatherRow) TableName() string { return "daily_weather_settings" }

func (s *Store) DailyWeatherSettings(ctx context.Context, ident Identity) (DailyWeatherSettings, error) {
	ident = normalizeIdentity(ident)
	if !IsDirectConversation(ident) {
		return DailyWeatherSettings{}, errors.New("每日天气只能在私聊中管理")
	}
	if err := validateConversationIdentity(ident); err != nil {
		return DailyWeatherSettings{}, err
	}
	id, found, err := s.userID(ctx, ident)
	if err != nil {
		return DailyWeatherSettings{}, err
	}
	var row dailyWeatherRow
	if found {
		if err := s.db.WithContext(ctx).Where("user_id = ?", id).Limit(1).Find(&row).Error; err != nil {
			return DailyWeatherSettings{}, err
		}
	}
	if row.UserID == 0 {
		return DailyWeatherSettings{Identity: ident, Campus: weather.Both, TimeOfDay: DefaultWeatherTime}, nil
	}
	return row.DailyWeatherSettings, nil
}

// SaveDailyWeatherSettings keeps a repeat command idempotent and withdraws
// pending forecasts for the old schedule before changing the binding.
func (s *Store) SaveDailyWeatherSettings(ctx context.Context, settings DailyWeatherSettings, now time.Time) (DailyWeatherSettings, error) {
	ident := normalizeIdentity(settings.Identity)
	if !IsDirectConversation(ident) || weather.Name(settings.Campus) == "" {
		return DailyWeatherSettings{}, errors.New("invalid daily weather target")
	}
	if err := validateConversationIdentity(ident); err != nil {
		return DailyWeatherSettings{}, err
	}
	if _, err := time.Parse("15:04", settings.TimeOfDay); err != nil || len(settings.TimeOfDay) != 5 {
		return DailyWeatherSettings{}, errors.New("invalid daily weather time")
	}
	settings.Identity = ident
	var row dailyWeatherRow
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		id, err := ensureUser(tx, ident, now.UTC())
		if err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", id).Limit(1).Find(&row).Error; err != nil {
			return err
		}
		if row.Revision != settings.Revision {
			return ErrNotificationSettingsChanged
		}
		if row.DailyWeatherSettings == settings {
			return nil
		}
		if row.Enabled {
			pending := tx.Model(&outgoingMessageRow{}).
				Where("kind = ? AND dedupe_key LIKE ?", dailyWeatherKind, fmt.Sprintf("weather:%d:%%", id)).
				Where("status IN ?", []string{string(delivery.StatusPending), string(delivery.StatusRetryWait), string(delivery.StatusDelivering)})
			if err := expireCampusMessages(tx, pending, now.UTC()); err != nil {
				return err
			}
		}
		// Opting in after today's time must never trigger a belated first push.
		first := now.In(lifedata.ChinaLocation())
		if first.Format("15:04") >= settings.TimeOfDay {
			first = first.AddDate(0, 0, 1)
		}
		settings.Revision++
		row.UserID = id
		row.DailyWeatherSettings = settings
		row.FirstOn = first.Format(time.DateOnly)
		return tx.Save(&row).Error
	})
	return row.DailyWeatherSettings, err
}

type DailyWeatherOccurrence struct {
	DailyWeatherSettings
	userID  int64
	date    string
	at      time.Time
	expires time.Time
}

// The fixed-width local clock is indexed. Restrict the window to today so
// downtime never causes a burst of old forecasts on restart.
func (s *Store) DueDailyWeather(ctx context.Context, now time.Time) ([]DailyWeatherOccurrence, error) {
	local := now.In(lifedata.ChinaLocation())
	date := local.Format(time.DateOnly)
	start := local.Add(-dailyWeatherWindow)
	after := ""
	if start.Format(time.DateOnly) == date {
		after = start.Format("15:04")
	}
	var rows []dailyWeatherRow
	err := s.db.WithContext(ctx).Where("enabled = ? AND time_of_day > ? AND time_of_day <= ? AND first_on <= ? AND last_queued_on < ?", true, after, local.Format("15:04"), date, date).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	var due []DailyWeatherOccurrence
	midnight := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, local.Location())
	for _, row := range rows {
		at, err := time.ParseInLocation("2006-01-02 15:04", date+" "+row.TimeOfDay, local.Location())
		if err != nil || !IsDirectConversation(row.Identity) || weather.Name(row.Campus) == "" {
			continue
		}
		expires := at.Add(dailyWeatherWindow)
		if midnight.Before(expires) {
			expires = midnight
		}
		due = append(due, DailyWeatherOccurrence{
			DailyWeatherSettings: row.DailyWeatherSettings,
			userID:               row.UserID, date: date, at: at, expires: expires,
		})
	}
	return due, nil
}

// EnqueueDailyWeather rechecks the subscription after the network request.
// The queue insert and date watermark commit together, including after a
// restart, a clock change or a same-day off/on cycle.
func (s *Store) EnqueueDailyWeather(ctx context.Context, due DailyWeatherOccurrence, part message.ContentPart, now time.Time) error {
	if now.Before(due.at) || !now.Before(due.expires) || !IsDirectConversation(due.Identity) {
		return nil
	}
	policy := message.TextPolicyImageOnly
	if part.Attachment == nil {
		if !message.ContainsURL(part.Text) {
			return errors.New("missing daily weather link")
		}
		policy = message.TextPolicyLink
	} else if part.Text != "" || len(part.Attachment.RenderPayload) == 0 {
		return errors.New("expected one daily weather card")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row dailyWeatherRow
		if err := tx.Where("user_id = ? AND enabled = ? AND revision = ? AND last_queued_on < ?", due.userID, true, due.Revision, due.date).Limit(1).Find(&row).Error; err != nil {
			return err
		}
		if row.UserID == 0 || row.DailyWeatherSettings != due.DailyWeatherSettings {
			return nil
		}
		out := message.Outbound{
			Kind:       dailyWeatherKind,
			TextPolicy: policy,
			Target:     message.Conversation{Platform: row.Identity.Platform, Type: row.Identity.ConversationType, ID: row.Identity.ConversationID},
			Content:    message.Content{Parts: []message.ContentPart{part}},
			DedupeKey:  fmt.Sprintf("weather:%d:%s", row.UserID, due.date),
			ExpiresAt:  due.expires.UTC(),
		}
		if _, _, err := enqueueWithDB(tx, out, now.UTC()); err != nil {
			return err
		}
		return tx.Model(&row).Update("last_queued_on", due.date).Error
	})
}
