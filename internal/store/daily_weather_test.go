package store

import (
	"reflect"
	"testing"
)

func seedLegacyRain(t *testing.T, db *Store, id Identity) {
	t.Helper()
	uid, err := db.EnsureUser(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.db.Create(&rainSettingRow{UserID: uid, Platform: id.Platform, ExternalUserID: id.UserID, ConversationType: id.ConversationType, ConversationID: id.ConversationID, Enabled: true, Campus: "ustc-gaoxin", Revision: 1}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestSchemaMaintenanceV14AddsOnlyEmptyWeatherSettings(t *testing.T) {
	db, settings, out := campusFixture(t)
	ctx := t.Context()
	seedLegacyRain(t, db, settings.Identity)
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
	var count int64
	if err := db.db.Model(&dailyWeatherRow{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("unexpected daily subscription after upgrade: %d %v", count, err)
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
