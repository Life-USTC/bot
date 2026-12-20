package store

import "time"

// Keep the v15 tables readable across upgrades and rollback. These rows
// are never consulted to schedule, authorize or deliver notifications.
type rainSettingRow struct {
	UserID           int64  `gorm:"primaryKey;autoIncrement:false"`
	Platform         string `gorm:"not null"`
	ExternalUserID   string `gorm:"not null"`
	ConversationType string `gorm:"not null"`
	ConversationID   string `gorm:"not null"`
	Enabled          bool   `gorm:"not null"`
	Campus           string `gorm:"not null"`
	Revision         uint64 `gorm:"not null"`
	Session          string `gorm:"not null"`
	ObservedAt       *time.Time
	Raining          bool `gorm:"not null"`
}

func (rainSettingRow) TableName() string { return "rain_settings" }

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
