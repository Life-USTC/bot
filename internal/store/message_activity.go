package store

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Life-USTC/Bot/internal/activity"
)

type messageActivityRow struct {
	Hour     time.Time `gorm:"primaryKey;not null"`
	Platform string    `gorm:"primaryKey;not null"`
	Surface  string    `gorm:"primaryKey;not null"`
	Stage    string    `gorm:"primaryKey;not null"`
	Feature  string    `gorm:"primaryKey;not null"`
	Count    int64     `gorm:"not null"`
}

func (messageActivityRow) TableName() string { return "hourly_message_activity" }

func (s *Store) SaveMessageActivity(ctx context.Context, counters []activity.Counter) error {
	return saveMessageActivity(s.db.WithContext(ctx), counters)
}

func saveMessageActivity(db *gorm.DB, counters []activity.Counter) error {
	rows := make([]messageActivityRow, 0, len(counters))
	for _, x := range counters {
		rows = append(rows, messageActivityRow{
			Hour: x.Hour, Platform: x.Platform, Surface: x.Surface, Stage: x.Stage, Feature: x.Feature, Count: x.Count,
		})
	}
	if len(rows) == 0 {
		return nil
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "hour"}, {Name: "platform"}, {Name: "surface"}, {Name: "stage"}, {Name: "feature"}},
		DoUpdates: clause.Assignments(map[string]any{"count": gorm.Expr("hourly_message_activity.count + excluded.count")}),
	}).CreateInBatches(&rows, 100).Error
}

func recordOutboxActivity(tx *gorm.DB, rows []outgoingMessageRow, at time.Time, stage string) error {
	counts := make(map[activity.Bucket]int64)
	for _, row := range rows {
		key := activity.Bucket{Hour: at.UTC().Truncate(time.Hour), Platform: row.Platform, Surface: row.ConversationType, Stage: "outbox_" + stage, Feature: row.Kind}
		counts[key]++
	}
	counters := make([]activity.Counter, 0, len(counts))
	for bucket, count := range counts {
		counters = append(counters, activity.Counter{Bucket: bucket, Count: count})
	}
	return saveMessageActivity(tx, counters)
}

func (s *Store) MessageActivitySince(ctx context.Context, since time.Time) ([]activity.Counter, error) {
	var rows []messageActivityRow
	if err := s.db.WithContext(ctx).Where("hour >= ?", since.UTC().Truncate(time.Hour)).
		Order("hour, platform, surface, stage, feature").Find(&rows).Error; err != nil {
		return nil, err
	}
	result := make([]activity.Counter, 0, len(rows))
	for _, row := range rows {
		result = append(result, activity.Counter{Bucket: activity.Bucket{
			Hour: row.Hour, Platform: row.Platform, Surface: row.Surface, Stage: row.Stage, Feature: row.Feature,
		}, Count: row.Count})
	}
	return result, nil
}
