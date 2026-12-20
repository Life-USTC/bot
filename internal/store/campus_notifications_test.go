package store

import (
	"errors"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
)

func campusFixture(t *testing.T) (*Store, NotificationSettings, message.Outbound) {
	t.Helper()
	db, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	id := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := db.SaveCredential(t.Context(), id, Credential{ClientID: "app", AccessToken: "first", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	settings, err := db.NotificationSettings(t.Context(), id)
	if err != nil || settings.ChangesEnabled || !settings.ChangesSince.IsZero() {
		t.Fatalf("default settings = %+v, %v", settings, err)
	}
	outbound := message.Outbound{
		Kind: "notification.class", DedupeKey: "notification:napcat:private:42:class:campus:1",
		Target:    message.Conversation{Platform: id.Platform, Type: id.ConversationType, ID: id.ConversationID},
		Content:   message.Content{Parts: []message.ContentPart{{Text: "3A201"}}},
		ExpiresAt: time.Now().Add(time.Hour),
	}
	return db, settings, outbound
}

func TestCampusSettingsV12UpgradeRetainsPreferencesAndRequiresConsent(t *testing.T) {
	db, settings, _ := campusFixture(t)
	ctx := t.Context()
	settings.ClassesEnabled, settings.YoungEnabled, settings.ExamsEnabled = false, false, false
	if err := db.SaveNotificationSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if err := db.db.Exec("DROP TABLE daily_weather_settings; ALTER TABLE notification_settings DROP COLUMN preference_version; ALTER TABLE notification_settings DROP COLUMN recurring_enabled; ALTER TABLE notification_settings DROP COLUMN changes_since; PRAGMA user_version = 12").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.migrateSchema(); err == nil {
		t.Fatal("startup must not perform a silent upgrade")
	}
	assertSchemaVersion(t, db, 12)
	if err := db.PrepareSchemaForMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := db.NotificationSettings(ctx, settings.Identity)
	if err != nil || got.ChangesEnabled || !got.ChangesSince.IsZero() || got.ClassesEnabled || got.YoungEnabled || got.ExamsEnabled || !got.HomeworkEnabled || !got.TodosEnabled || got.ReauthRequired {
		t.Fatalf("preferences after maintenance = %+v, %v", got, err)
	}
	got.HomeworkEnabled, got.TodosEnabled, got.ChangesEnabled = false, false, true
	if err := db.SaveNotificationSettings(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := db.PrepareSchemaForMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	active, err := db.EnabledNotificationSettings(ctx)
	if err != nil || len(active) != 1 || !active[0].ChangesEnabled || active[0].ChangesSince.IsZero() {
		t.Fatalf("change-only poll = %+v, %v", active, err)
	}
}

func TestLegacyReminderCannotDisplaceAnExistingInboxReceipt(t *testing.T) {
	for _, retained := range []bool{false, true} {
		db, settings, card := campusFixture(t)
		ctx := WithNotificationPoll(t.Context(), settings)
		current, _, err := db.Enqueue(ctx, card)
		if err != nil {
			t.Fatal(err)
		}
		if claimed, err := db.ClaimDue(ctx, time.Now().Add(time.Second), 1); err != nil || len(claimed) != 1 {
			t.Fatalf("claim = %+v %v", claimed, err)
		}
		if err := db.Complete(ctx, current.ID, delivery.Outcome{State: delivery.OutcomeAccepted}, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if retained {
			if err := db.db.Model(&outgoingMessageRow{}).Where("id = ?", current.ID).
				UpdateColumn("updated_at", time.Now().Add(-2*OutgoingMessageRetention)).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.PruneOutgoingMessages(ctx, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		legacy := card
		legacy.DedupeKey = "notification:napcat:private:42:class:old"
		if _, created, err := db.Enqueue(ctx, legacy); err != nil || !created {
			t.Fatalf("legacy fixture created=%v err=%v", created, err)
		}
		if err := db.ReconcileNotifications(ctx, settings, map[string]NotificationAlias{card.DedupeKey: {Key: legacy.DedupeKey}}); err != nil {
			t.Fatal(err)
		}
		if got, err := db.ClaimDue(ctx, time.Now().Add(time.Minute), 2); err != nil || len(got) != 0 {
			t.Fatalf("accepted reminder was queued again (retained %t): %+v %v", retained, got, err)
		}
		got, created, err := db.Enqueue(ctx, card)
		if err != nil || created || got.ID != current.ID || got.Status != delivery.StatusAccepted {
			t.Fatalf("lost receipt (retained %t): %+v %v", retained, got, err)
		}
	}
}

func TestCampusQueuedContentRefreshPreservesAttemptsAndRechecksRenderer(t *testing.T) {
	db, settings, out := campusFixture(t)
	ctx := WithNotificationPoll(t.Context(), settings)
	first, created, err := db.Enqueue(ctx, out)
	if err != nil || !created {
		t.Fatalf("initial enqueue = %+v %v", first, err)
	}
	update := func(room string) delivery.Record {
		t.Helper()
		out.Content.Parts = []message.ContentPart{{Text: room}}
		record, created, err := db.Enqueue(ctx, out)
		if err != nil || created || record.ID != first.ID {
			t.Fatalf("update %s created=%v record=%+v, %v", room, created, record, err)
		}
		return record
	}
	now := time.Now().UTC().Add(time.Minute)
	claim := func(at time.Time, room string, attempt int) {
		t.Helper()
		records, err := db.ClaimDue(ctx, at, 1)
		if err != nil || len(records) != 1 || records[0].Message.Content.TextContent() != room || records[0].Attempts != attempt {
			t.Fatalf("claim for %s = %+v, %v", room, records, err)
		}
	}
	update("3A202")
	claim(now, "3A202", 1)
	update("3A202")
	if ok, err := db.CanDeliver(ctx, first.ID); err != nil || !ok {
		t.Fatalf("identical poll revoked a valid claim: %v, %v", ok, err)
	}
	update("3A203")
	if ok, err := db.CanDeliver(ctx, first.ID); ok || !errors.Is(err, delivery.ErrPayloadChanged) {
		t.Fatalf("superseded card still eligible: %v, %v", ok, err)
	}
	next := now.Add(time.Minute)
	if err := db.Complete(ctx, first.ID, delivery.Outcome{State: delivery.OutcomeRetryable, Code: "payload_changed"}, next); err != nil {
		t.Fatal(err)
	}
	record := update("3A204")
	if !record.NextAttemptAt.Equal(next) || record.Status != delivery.StatusRetryWait || record.Attempts != 1 {
		t.Fatalf("lost retry state = %+v", record)
	}
	claim(next, "3A204", 2)
	if err := db.Complete(ctx, first.ID, delivery.Outcome{State: delivery.OutcomeAccepted}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := update("3A205"); got.Status != delivery.StatusAccepted || got.Message.Content.TextContent() != "3A204" {
		t.Fatalf("rewrote a receipt = %+v", got)
	}
}

func TestCampusPollCancelledOnBindingChange(t *testing.T) {
	for _, change := range []string{"logout", "login", "target", "disable", "withdraw"} {
		t.Run(change, func(t *testing.T) {
			db, settings, out := campusFixture(t)
			ctx := t.Context()
			settings.ChangesEnabled = true
			if err := db.SaveNotificationSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			active, err := db.EnabledNotificationSettings(ctx)
			if err != nil || len(active) != 1 {
				t.Fatalf("enabled settings = %+v, %v", active, err)
			}
			settings = active[0]
			poll := WithNotificationPoll(ctx, settings)
			id := settings.Identity
			cred, err := db.Credential(ctx, id)
			if err != nil || cred == nil {
				t.Fatal("missing fixture credential")
			}
			next := *cred
			next.AccessToken = "refreshed"
			if err := db.ReplaceCredential(ctx, id, *cred, next); err != nil {
				t.Fatal(err)
			}
			fresh, err := db.NotificationSettings(ctx, id)
			if err != nil || !fresh.ChangesSince.Equal(settings.ChangesSince) {
				t.Fatal("refresh reset change notification consent")
			}
			first, created, err := db.Enqueue(poll, out)
			if err != nil || !created {
				t.Fatalf("credential refresh invalidated the poll: %v", err)
			}
			if records, err := db.ClaimDue(ctx, time.Now().Add(time.Minute), 1); err != nil || len(records) != 1 {
				t.Fatalf("claimed = %+v, %v", records, err)
			}
			switch change {
			case "logout":
				err = db.DeleteCredential(ctx, id)
			case "login":
				next.AccessToken = "another-login"
				err = db.SaveCredential(ctx, id, next)
			case "target":
				fresh.Identity.ConversationType, fresh.Identity.ConversationID = "guild_private", "guild-123"
				err = db.SaveNotificationSettings(ctx, fresh)
			case "disable":
				fresh.ClassesEnabled = false
				err = db.SaveNotificationSettings(ctx, fresh)
			case "withdraw":
				err = db.ReconcileNotifications(ctx, settings, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := db.CanDeliver(ctx, first.ID); ok || err != nil {
				t.Fatalf("stale card eligible: %v, %v", ok, err)
			}
			if err := db.Complete(ctx, first.ID, delivery.Outcome{State: delivery.OutcomeRejected, Code: "superseded"}, time.Time{}); err != nil {
				t.Fatal(err)
			}
			if change == "withdraw" {
				return
			}
			if err := db.ReconcileNotifications(poll, settings, nil); !errors.Is(err, ErrNotificationSettingsChanged) {
				t.Fatalf("stale poll reconciled a newer account: %v", err)
			}
			out.DedupeKey += "-delayed"
			if _, _, err := db.Enqueue(poll, out); !errors.Is(err, ErrNotificationSettingsChanged) {
				t.Fatalf("stale poll published after %s: %v", change, err)
			}
			current, err := db.NotificationSettings(ctx, id)
			if err != nil || current.ReauthRequired != (change == "logout") {
				t.Fatalf("unexpected login state: %+v, %v", current, err)
			}
			if (change == "target" || change == "login") && !current.ChangesSince.After(settings.ChangesSince) {
				t.Fatal("new binding reused the previous account's consent window")
			}
		})
	}
}

func TestConfirmedReadCancelsOnlyBoundNotificationAndMap(t *testing.T) {
	db, settings, out := campusFixture(t)
	ctx := WithNotificationPoll(t.Context(), settings)
	out.InboxID = "campus:1"
	first, _, err := db.Enqueue(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	out.Kind, out.DedupeKey = "notification.class_map", "map:1"
	if _, _, err := db.Enqueue(ctx, out); err != nil {
		t.Fatal(err)
	}
	out.InboxID, out.DedupeKey = "campus:10", "map:10"
	if _, _, err := db.Enqueue(ctx, out); err != nil {
		t.Fatal(err)
	}
	out.Kind, out.InboxID, out.DedupeKey = "notification.young", "", "notification:napcat:private:42:young1"
	if _, _, err := db.Enqueue(ctx, out); err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimDue(ctx, time.Now(), 4)
	if err != nil || len(claimed) != 1 || claimed[0].ID != first.ID {
		t.Fatalf("claim: %+v, %v", claimed, err)
	}
	other := settings.Identity
	other.UserID, other.ConversationID = "other", "other"
	if err := db.SaveCredential(ctx, other, Credential{ClientID: "client", AccessToken: "test", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithdrawReadNotification(ctx, other, "campus:1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.CanDeliver(ctx, first.ID); !ok || err != nil {
		t.Fatal("a different account suppressed this reminder")
	}
	for _, id := range []string{"campus:1", "young1"} {
		if err := db.WithdrawReadNotification(ctx, settings.Identity, id); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := db.CanDeliver(ctx, first.ID); ok || err != nil {
		t.Fatal("claimed notification was not canceled")
	}
	out.DedupeKey = "started-before-receipt"
	if _, _, err := db.Enqueue(ctx, out); !errors.Is(err, ErrNotificationSettingsChanged) {
		t.Fatal("stale poll could enqueue after a receipt")
	}
	var remaining []outgoingMessageRow
	if err := pendingCampusMessages(db.db, settings.Identity).Find(&remaining).Error; err != nil || len(remaining) != 1 || remaining[0].DedupeKey != "map:10" {
		t.Fatalf("unexpected remaining queue after read: %+v, %v", remaining, err)
	}
}

func TestUpgradeRetiresStandaloneMapsBeforeFirstPoll(t *testing.T) {
	db, _, out := campusFixture(t)
	ctx := t.Context()
	card, _, err := db.Enqueue(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []delivery.Status{delivery.StatusPending, delivery.StatusRetryWait, delivery.StatusDelivering, delivery.StatusAccepted} {
		out.Kind, out.DedupeKey = "notification.class_map", "legacy-map:"+string(status)
		record, _, err := db.Enqueue(ctx, out)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.db.Model(&outgoingMessageRow{}).Where("id = ?", record.ID).Update("status", string(status)).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.db.Exec("DROP TABLE daily_weather_settings; ALTER TABLE notification_settings DROP COLUMN preference_version; ALTER TABLE notification_settings DROP COLUMN recurring_enabled; ALTER TABLE notification_settings DROP COLUMN changes_since; PRAGMA user_version = 12").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.PrepareSchemaForMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	var rows []outgoingMessageRow
	if err := db.db.Order("id").Find(&rows).Error; err != nil || len(rows) != 5 {
		t.Fatalf("queue after maintenance = %d, %v", len(rows), err)
	}
	if rows[0].ID != card.ID || rows[0].Status != string(delivery.StatusPending) || rows[4].Status != string(delivery.StatusAccepted) {
		t.Fatal("migration changed the scheduled card or a delivery receipt")
	}
	for _, row := range rows[1:4] {
		if row.Status != string(delivery.StatusExpired) || row.ErrorCode != "superseded" {
			t.Fatalf("standalone map still deliverable: %v", row.Status)
		}
	}
}

func TestCampusLoginKeepsDirectConversationAndNeverSelectsGroup(t *testing.T) {
	db, _, _ := campusFixture(t)
	for _, test := range []struct{ kind, target, wantKind, wantTarget string }{
		{"guild_private", "dm-012", "guild_private", "dm-012"},
		{"private", "dm-123", "private", "dm-123"},
		{"group", "group-123", "private", "user-group"},
	} {
		id := Identity{Platform: "qqbot", UserID: "user-" + test.kind, ConversationType: test.kind, ConversationID: test.target}
		if err := db.SaveCredential(t.Context(), id, Credential{ClientID: "client", AccessToken: "secret", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		got, err := db.NotificationSettings(t.Context(), id)
		if err != nil || got.Identity.ConversationType != test.wantKind || got.Identity.ConversationID != test.wantTarget {
			t.Fatalf("default for %s = %+v, %v", test.kind, got.Identity, err)
		}
	}
}

func TestV13MaintenancePreservesQQConsentLocalRulesAndOutbox(t *testing.T) {
	db, s, card := campusFixture(t)
	ctx := t.Context()
	s.ChangesEnabled = true
	s.ExamsEnabled = false
	if err := db.SaveNotificationSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	before, err := db.NotificationSettings(ctx, s.Identity)
	if err != nil || before.ChangesSince.IsZero() {
		t.Fatalf("before %+v %v", before, err)
	}
	rule, err := db.SaveRecurringReminder(ctx, s.Identity, 0, RecurringReminderSpec{Text: "记录", Frequency: "daily", TimeOfDay: "20:00"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pending, created, err := db.Enqueue(WithNotificationPoll(ctx, before), card)
	if err != nil || !created {
		t.Fatalf("queue %v %v", created, err)
	}
	if err := db.db.Exec("DROP TABLE daily_weather_settings; ALTER TABLE notification_settings DROP COLUMN preference_version; ALTER TABLE notification_settings DROP COLUMN recurring_enabled; PRAGMA user_version=13").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.migrateSchema(); err == nil {
		t.Fatal("normal startup upgraded an existing database")
	}
	assertSchemaVersion(t, db, 13)
	for range 2 {
		if err := db.PrepareSchemaForMaintenance(ctx); err != nil {
			t.Fatal(err)
		}
		assertSchemaVersion(t, db, CurrentSchemaVersion)
	}
	after, err := db.NotificationSettings(ctx, s.Identity)
	if err != nil || !after.ChangesSince.Equal(before.ChangesSince) || !after.ChangesEnabled || after.ExamsEnabled || after.PreferenceVersion != 0 || after.RecurringEnabled || after.ReauthRequired {
		t.Fatalf("after %+v %v", after, err)
	}
	if credential, err := db.Credential(ctx, s.Identity); err != nil || credential == nil || credential.AccessToken != "first" {
		t.Fatal("credential missing after upgrade")
	}
	if got, err := db.RecurringReminder(ctx, s.Identity, rule.ID); err != nil || got.Revision != rule.Revision || got.Text != rule.Text || got.NextAt == nil || !got.NextAt.Equal(*rule.NextAt) {
		t.Fatalf("local rule %+v %v", got, err)
	}
	rows, err := db.ClaimDue(ctx, time.Now().Add(time.Second), 1)
	if err != nil || len(rows) != 1 || rows[0].ID != pending.ID || rows[0].Message.DedupeKey != card.DedupeKey {
		t.Fatalf("outbox %+v %v", rows, err)
	}
}
