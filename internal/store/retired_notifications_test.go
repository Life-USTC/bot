package store

import (
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
)

func TestOpenExpiresOnlyRetiredPendingUserReminders(t *testing.T) {
	path := t.TempDir() + "/upgrade.db"
	ctx := t.Context()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	type sample struct {
		kind, key     string
		before, after delivery.Status
	}
	cases := []sample{
		{"notification.recurring", "recurring:1:1:clock", delivery.StatusPending, delivery.StatusExpired},
		{"notification.weather", "weather:1", delivery.StatusRetryWait, delivery.StatusExpired},
		{"notification.rain", "rain:1", delivery.StatusDelivering, delivery.StatusExpired},
		{"notification.exam", "notification:napcat:private:42:exam:reauth-scope|missing", delivery.StatusPending, delivery.StatusExpired},
		{"notification.rain", "rain:history", delivery.StatusAccepted, delivery.StatusAccepted},
		{"notification.personal", "notification:napcat:private:42:reminder:1", delivery.StatusPending, delivery.StatusPending},
		{"notification.weather_daily", "notification:napcat:private:42:campus:daily", delivery.StatusPending, delivery.StatusPending},
		{"notification.weather_rain", "notification:napcat:private:42:campus:rain", delivery.StatusPending, delivery.StatusPending},
		{"admin.heartbeat", "admin.heartbeat:napcat:private:42:1", delivery.StatusPending, delivery.StatusPending},
	}
	for _, s := range cases {
		out := message.Outbound{Kind: s.kind, DedupeKey: s.key, Target: message.Conversation{Platform: "napcat", Type: "private", ID: "42"}, Content: message.Content{Parts: []message.ContentPart{{Text: "test"}}}, ExpiresAt: time.Now().Add(time.Hour)}
		r, created, err := db.Enqueue(ctx, out)
		if err != nil || !created {
			t.Fatalf("seed %s: %v", s.kind, err)
		}
		if err := db.db.Model(&outgoingMessageRow{}).Where("id=?", r.ID).Update("status", s.before).Error; err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		db = reopened
		for _, s := range cases {
			var row outgoingMessageRow
			if err := db.db.Where("dedupe_key=?", s.key).Take(&row).Error; err != nil || row.Status != string(s.after) {
				t.Errorf("%s after restart: %s %v", s.key, row.Status, err)
			}
		}
	}
}
