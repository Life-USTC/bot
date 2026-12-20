package store

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/weather"
)

func TestSchemaMaintenanceV14AddsOnlyEmptyWeatherSettings(t *testing.T) {
	db, settings, out := campusFixture(t)
	ctx := t.Context()
	if err := db.SaveRainSettings(ctx, RainSettings{Identity: settings.Identity, Enabled: true, Campus: weather.Gaoxin}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Enqueue(ctx, out); err != nil {
		t.Fatal(err)
	}
	if err := db.db.Exec("DROP TABLE daily_weather_settings; PRAGMA user_version = 14").Error; err != nil {
		t.Fatal(err)
	}
	before := snapshotSchemaDatabase(t, db)
	if err := db.migrateSchema(); err == nil {
		t.Fatal("normal startup must not migrate an existing database")
	}
	assertSchemaVersion(t, db, 14)
	for range 2 {
		if err := db.PrepareSchemaForMaintenance(ctx); err != nil {
			t.Fatal(err)
		}
		assertSchemaVersion(t, db, CurrentSchemaVersion)
		after := snapshotSchemaDatabase(t, db)
		removeWeatherSchemaAdditions(t, &after)
		if !reflect.DeepEqual(before, after) {
			t.Fatal("weather migration changed other tables, indexes, sequences or rows")
		}
	}
	got, err := db.DailyWeatherSettings(ctx, settings.Identity)
	if err != nil || got.Enabled || got.Revision != 0 || got.Campus != weather.Both || got.TimeOfDay != "07:00" {
		t.Fatalf("existing rain subscriber: %#v %v", got, err)
	}
}

func TestWeatherUpgradeRollsBackOnIndexConflict(t *testing.T) {
	db, _, _ := campusFixture(t)
	if err := db.db.Exec("DROP TABLE daily_weather_settings; CREATE INDEX idx_daily_weather_due ON outgoing_messages(status); PRAGMA user_version=14").Error; err != nil {
		t.Fatal(err)
	}
	before := snapshotSchemaDatabase(t, db)
	if err := db.PrepareSchemaForMaintenance(t.Context()); err == nil {
		t.Fatal("expected migration to reject conflicting index")
	}
	assertSchemaVersion(t, db, 14)
	if !reflect.DeepEqual(snapshotSchemaDatabase(t, db), before) {
		t.Fatal("failed migration left a partial schema")
	}
}

func TestDailyWeatherSettingsAndDueWindow(t *testing.T) {
	db, binding, _ := campusFixture(t)
	ctx := t.Context()
	day := time.Date(2026, 12, 31, 7, 0, 0, 0, lifedata.ChinaLocation())
	settings := DailyWeatherSettings{Identity: binding.Identity, Enabled: true, Campus: weather.Main, TimeOfDay: "07:00"}
	for _, clock := range []string{"", "7:00", "24:00", "17:60", "7:3", "-1:00"} {
		bad := settings
		bad.TimeOfDay = clock
		if _, err := db.SaveDailyWeatherSettings(ctx, bad, day); err == nil {
			t.Fatalf("accepted %q", clock)
		}
	}
	bad := settings
	bad.Campus = "elsewhere"
	if _, err := db.SaveDailyWeatherSettings(ctx, bad, day); err == nil {
		t.Fatal("accepted invalid campus")
	}
	bad = settings
	bad.Identity.ConversationType = "group"
	if _, err := db.SaveDailyWeatherSettings(ctx, bad, day); err == nil {
		t.Fatal("subscribed group")
	}
	if _, err := db.DailyWeatherSettings(ctx, bad.Identity); err == nil {
		t.Fatal("read user subscription from group")
	}
	saved, err := db.SaveDailyWeatherSettings(ctx, settings, day.Add(10*time.Second).UTC())
	if err != nil || saved.Revision != 1 {
		t.Fatalf("save = %+v %v", saved, err)
	}
	if _, err := db.SaveDailyWeatherSettings(ctx, settings, day); !errors.Is(err, ErrNotificationSettingsChanged) {
		t.Fatalf("stale update: %v", err)
	}
	next := day.AddDate(0, 0, 1)
	for _, test := range []struct {
		at   time.Time
		want int
	}{
		{day.Add(time.Minute), 0}, {next.Add(-time.Nanosecond), 0},
		{next, 1}, {next.Add(15*time.Minute - time.Nanosecond), 1}, {next.Add(15 * time.Minute), 0},
	} {
		due, err := db.DueDailyWeather(ctx, test.at.UTC())
		if err != nil || len(due) != test.want {
			t.Fatalf("due at %v: %v %v", test.at, due, err)
		}
		if test.want == 1 && (due[0].DailyWeatherSettings != saved || !due[0].expires.Equal(next.Add(15*time.Minute))) {
			t.Fatalf("wrong subscription: %+v", due)
		}
	}
	repeated, err := db.SaveDailyWeatherSettings(ctx, saved, next.Add(time.Second))
	if err != nil || repeated != saved {
		t.Fatalf("repeated save: %v %v", repeated, err)
	}
	due, err := db.DueDailyWeather(ctx, next.Add(time.Minute))
	if err != nil || len(due) != 1 {
		t.Fatalf("repeating on must not defer an eligible reminder: %v %v", due, err)
	}
	saved.TimeOfDay = "23:59"
	if _, err := db.SaveDailyWeatherSettings(ctx, saved, next); err != nil {
		t.Fatal(err)
	}
	midnight := next.AddDate(0, 0, 1).Add(-7 * time.Hour)
	due, err = db.DueDailyWeather(ctx, midnight.Add(-time.Second))
	if err != nil || len(due) != 1 || !due[0].expires.Equal(midnight) {
		t.Fatalf("late push: %v %v", due, err)
	}
	if err := db.EnqueueDailyWeather(ctx, due[0], message.ContentPart{}, midnight); err != nil {
		t.Fatal(err)
	}
	if due, err = db.DueDailyWeather(ctx, midnight); err != nil || len(due) != 0 {
		t.Fatalf("yesterday's reminder crossed midnight: %v %v", due, err)
	}
}

func TestDailyWeatherAtomicQueueAndCancellation(t *testing.T) {
	db, binding, _ := campusFixture(t)
	ctx := t.Context()
	now := time.Date(2029, 12, 31, 7, 0, 0, 0, lifedata.ChinaLocation())
	saved, err := db.SaveDailyWeatherSettings(ctx, DailyWeatherSettings{Identity: binding.Identity, Enabled: true, TimeOfDay: "07:00"}, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	due, err := db.DueDailyWeather(ctx, now)
	if err != nil || len(due) != 1 {
		t.Fatalf("expected one forecast: %v %v", due, err)
	}
	part := message.ContentPart{Text: "https://example.invalid/catalog/weather"}
	queue := func(at time.Time) error { return db.EnqueueDailyWeather(ctx, due[0], part, at) }
	if err := queue(now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := queue(now.Add(15 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.EnqueueDailyWeather(ctx, due[0], message.ContentPart{}, now); err == nil {
		t.Fatal("accepted empty forecast")
	}
	if err := db.db.Exec("CREATE TRIGGER reject_weather BEFORE INSERT ON outgoing_messages BEGIN SELECT RAISE(ABORT, 'weather failed'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := queue(now); err == nil {
		t.Fatal("expected enqueue failure")
	}
	if err := db.db.Exec("DROP TRIGGER reject_weather").Error; err != nil {
		t.Fatal(err)
	}
	if pending, err := db.DueDailyWeather(ctx, now); err != nil || len(pending) != 1 {
		t.Fatalf("lost occurrence: %v %v", pending, err)
	}
	for range 2 {
		if err := queue(now); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := db.ClaimDue(ctx, now.Add(time.Second), 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("duplicate or missing forecast: %v %v", claimed, err)
	}
	saved.Enabled = false
	saved, err = db.SaveDailyWeatherSettings(ctx, saved, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var row outgoingMessageRow
	if err := db.db.First(&row, claimed[0].ID).Error; err != nil || row.Status != string(delivery.StatusExpired) {
		t.Fatalf("delivery not withdrawn: %v %v", row.Status, err)
	}
	saved.Enabled = true
	saved.TimeOfDay = "08:00"
	if _, err = db.SaveDailyWeatherSettings(ctx, saved, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if pending, err := db.DueDailyWeather(ctx, now.Add(time.Hour)); err != nil || len(pending) != 0 {
		t.Fatalf("re-armed on same day: %v %v", pending, err)
	}
	if pending, err := db.DueDailyWeather(ctx, now.Add(25*time.Hour)); err != nil || len(pending) != 1 {
		t.Fatalf("missing next day: %v %v", pending, err)
	}
}
