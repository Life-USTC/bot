package store

import (
	"context"
	"errors"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
	"gorm.io/gorm"
)

const enabledNotificationSQL = "(classes_enabled OR exams_enabled OR homework_enabled OR young_enabled OR todos_enabled OR changes_since IS NOT NULL OR recurring_enabled)"

func (settings NotificationSettings) Enabled() bool {
	return settings.ClassesEnabled || settings.ExamsEnabled || settings.HomeworkEnabled ||
		settings.TodosEnabled || settings.YoungEnabled || settings.ChangesEnabled || settings.RecurringEnabled
}

func (settings NotificationSettings) accepts(kind string) bool {
	switch kind {
	case "notification.class", "notification.class_map":
		return settings.ClassesEnabled
	case "notification.exam":
		return settings.ExamsEnabled
	case "notification.homework":
		return settings.HomeworkEnabled
	case "notification.todo":
		return settings.TodosEnabled
	case "notification.young":
		return settings.YoungEnabled
	case "notification.weather_daily", "notification.weather_rain":
		// These two switches live only on the platform. RefreshPending
		// checks the authoritative delivery page before each send.
		return true
	case "notification.personal":
		return settings.RecurringEnabled
	case "notification.changes":
		return settings.ChangesEnabled
	}
	return false
}

func notificationSettingsByID(tx *gorm.DB, userID int64) (notificationSettingRow, error) {
	var row notificationSettingRow
	err := tx.Where("user_id = ?", userID).Limit(1).Find(&row).Error
	return row, err
}

// A binding can change during the inbox request. Keep the poll's owner
// and revision local to this request. They never enter rendered payloads,
// the durable queue or platform requests.
type notificationPollKey struct{}

func WithNotificationPoll(ctx context.Context, settings NotificationSettings) context.Context {
	return context.WithValue(ctx, notificationPollKey{}, settings)
}

var ErrNotificationSettingsChanged = errors.New("notification settings changed while polling")

func (settings NotificationSettings) validBinding(tx *gorm.DB) error {
	id := settings.Identity
	if !IsDirectConversation(id) || settings.ReauthRequired {
		return ErrNotificationSettingsChanged
	}
	var row notificationSettingRow
	err := tx.Joins("JOIN credentials ON credentials.user_id = notification_settings.user_id").
		Where("notification_settings.platform = ? AND notification_settings.external_user_id = ? AND NOT notification_settings.reauth_required", id.Platform, id.UserID).
		Limit(1).Find(&row).Error
	if err != nil {
		return err
	}
	if row.UserID == 0 || !row.UpdatedAt.Equal(settings.updatedAt) || row.ConversationID != id.ConversationID || row.ConversationType != id.ConversationType {
		return ErrNotificationSettingsChanged
	}
	return nil
}

func (settings NotificationSettings) validateEnqueue(tx *gorm.DB, outbound message.Outbound) error {
	id := settings.Identity
	if outbound.Target.Platform != id.Platform || outbound.Target.Type != id.ConversationType || outbound.Target.ID != id.ConversationID || !settings.accepts(outbound.Kind) {
		return ErrNotificationSettingsChanged
	}
	return settings.validBinding(tx)
}

func expireBoundNotifications(tx *gorm.DB, userID int64, now time.Time) error {
	old, err := notificationSettingsByID(tx, userID)
	if err != nil {
		return err
	}
	return expireDisabledNotifications(tx, old, NotificationSettings{}, now)
}

var campusKinds = []string{"notification.class", "notification.class_map", "notification.exam", "notification.todo", "notification.homework", "notification.young", "notification.changes", "notification.personal", "notification.weather_daily", "notification.weather_rain"}

func expireDisabledNotifications(tx *gorm.DB, previous notificationSettingRow, next NotificationSettings, now time.Time) error {
	if previous.UserID == 0 {
		return nil
	}
	old := notificationSettingsFromRow(previous, Identity{})
	var disabled []string
	for _, kind := range campusKinds {
		if old.Identity != next.Identity || !next.accepts(kind) {
			disabled = append(disabled, kind)
		}
	}
	if len(disabled) == 0 {
		return nil
	}
	return expireCampusMessages(tx, pendingCampusMessages(tx, old.Identity).Where("kind IN ?", disabled), now)
}

// Runs before the delivery worker starts. Never send queued local reminders
// or old unsolicited OAuth prompts after switching to the platform inbox.
func (s *Store) expireRetiredNotifications() error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		pending := tx.Model(&outgoingMessageRow{}).Where("status IN ?", []delivery.Status{delivery.StatusPending, delivery.StatusRetryWait, delivery.StatusDelivering}).
			Where("(kind IN ? OR (kind LIKE 'notification.%' AND instr(dedupe_key, ':reauth-scope|')>0))", []string{"notification.recurring", "notification.rain", "notification.weather"})
		return expireCampusMessages(tx, pending, nowUTC())
	})
}

func pendingCampusMessages(tx *gorm.DB, ident Identity) *gorm.DB {
	return tx.Model(&outgoingMessageRow{}).
		Where("platform = ? AND conversation_type = ? AND conversation_id = ?", ident.Platform, ident.ConversationType, ident.ConversationID).
		Where("kind IN ? AND status IN ?", campusKinds, []string{string(delivery.StatusPending), string(delivery.StatusRetryWait), string(delivery.StatusDelivering)})
}

func expireCampusMessages(tx, rows *gorm.DB, now time.Time) error {
	return transitionOutbox(tx, rows, now, delivery.StatusExpired, map[string]any{
		"status": string(delivery.StatusExpired), "error_code": "superseded",
		"next_attempt_at": nil, "attempt_started_at": nil, "updated_at": now,
	}, 0)
}

// Keep the queue order, attempts and retry deadline when an occurrence's
// room, title or other content changes. A terminal delivery never reopens.
func refreshCampusMessage(tx *gorm.DB, previous *outgoingMessageRow, next outgoingMessageRow) error {
	switch delivery.Status(previous.Status) {
	case delivery.StatusPending, delivery.StatusRetryWait, delivery.StatusDelivering:
	default:
		return nil
	}
	if previous.Kind != next.Kind || previous.Platform != next.Platform || previous.ConversationType != next.ConversationType || previous.ConversationID != next.ConversationID {
		return ErrNotificationSettingsChanged
	}
	if previous.PayloadJSON == next.PayloadJSON {
		return nil
	}
	previous.PayloadJSON, previous.ExpiresAt, previous.UpdatedAt = next.PayloadJSON, next.ExpiresAt, next.UpdatedAt
	return tx.Model(previous).Updates(map[string]any{
		"payload_json": previous.PayloadJSON, "expires_at": previous.ExpiresAt, "updated_at": previous.UpdatedAt,
	}).Error
}

// An accepted legacy reminder must still suppress the same inbox occurrence
// after its old key (exam row ID or class end time) changes. Remember only the
// new key until the deadline. Keep the original receipt and payload untouched.
func retainReminderKey(tx *gorm.DB, id Identity, current, legacy string, now time.Time) error {
	return tx.Exec(`
		INSERT INTO retained_outbox_keys (dedupe_key, outbox_id, status, expires_at)
		SELECT ?, id, status, expires_at FROM outgoing_messages
		WHERE dedupe_key = ? AND platform = ? AND conversation_type = ? AND conversation_id = ?
		  AND kind IN ('notification.class', 'notification.exam')
		  AND status IN ? AND expires_at > ?
		UNION ALL
		SELECT ?, outbox_id, status, expires_at FROM retained_outbox_keys
		WHERE dedupe_key = ? AND expires_at > ?
		ON CONFLICT(dedupe_key) DO NOTHING`,
		current, legacy, id.Platform, id.ConversationType, id.ConversationID,
		[]delivery.Status{delivery.StatusAccepted, delivery.StatusRejected, delivery.StatusUnknown, delivery.StatusExpired}, now,
		current, legacy, now).Error
}

// Transfer an outstanding retry to its new key, unless that occurrence
// already has its own card or receipt. An empty key withdraws the reminder.
func reconcilePendingReminder(tx *gorm.DB, id Identity, rowID int64, current string, now time.Time) error {
	if current != "" {
		result := tx.Exec(`UPDATE outgoing_messages
			SET dedupe_key = ?, payload_json = json_set(payload_json, '$.DedupeKey', ?), updated_at = ?
			WHERE id = ?
			  AND NOT EXISTS (SELECT 1 FROM outgoing_messages WHERE dedupe_key = ?)
			  AND NOT EXISTS (SELECT 1 FROM retained_outbox_keys WHERE dedupe_key = ? AND expires_at > ?)`,
			current, current, now, rowID, current, current, now)
		if result.Error != nil || result.RowsAffected == 1 {
			return result.Error
		}
	}
	return expireCampusMessages(tx, pendingCampusMessages(tx, id).Where("id = ?", rowID), now)
}

// Match an earlier Bot's pending or completed receipt even when the import
// replaced the exam row between the old poll and the first server delivery.
func reconcileLegacyExam(tx *gorm.DB, id Identity, out message.Outbound, now time.Time) error {
	var prior outgoingMessageRow
	err := tx.Select("id", "dedupe_key", "status").
		Where("platform = ? AND conversation_type = ? AND conversation_id = ?", id.Platform, id.ConversationType, id.ConversationID).
		Where("kind = 'notification.exam' AND expires_at = ? AND json_extract(payload_json, '$.LegacyExamID') = ?",
			out.ExpiresAt.UTC(), out.LegacyExamID).
		Order("id").Limit(1).Find(&prior).Error
	if err != nil || prior.ID == 0 || prior.DedupeKey == out.DedupeKey {
		return err
	}
	switch delivery.Status(prior.Status) {
	case delivery.StatusPending, delivery.StatusRetryWait, delivery.StatusDelivering:
		return reconcilePendingReminder(tx, id, prior.ID, out.DedupeKey, now)
	default:
		return retainReminderKey(tx, id, out.DedupeKey, prior.DedupeKey, now)
	}
}

type NotificationAlias struct {
	Key       string
	ExamID    string
	ExpiresAt time.Time
}

// ReconcileNotifications runs after a complete delivery read. Each active key
// maps to its optional legacy key. Move pending reminders in the same transaction
// so a retry keeps its row ID, queue order, attempts and retry deadline.
func (s *Store) ReconcileNotifications(ctx context.Context, settings NotificationSettings, active map[string]NotificationAlias) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := settings.validBinding(tx); err != nil {
			return err
		}
		now := nowUTC()
		replacements := make(map[string]string)
		for current, alias := range active {
			legacy := alias.Key
			if alias.ExamID != "" {
				out := message.Outbound{DedupeKey: current, LegacyExamID: alias.ExamID, ExpiresAt: alias.ExpiresAt}
				if err := reconcileLegacyExam(tx, settings.Identity, out, now); err != nil {
					return err
				}
			}
			if legacy == "" || legacy == current {
				continue
			}
			if err := retainReminderKey(tx, settings.Identity, current, legacy, now); err != nil {
				return err
			}
			replacements[legacy] = current
		}
		var rows []outgoingMessageRow
		if err := pendingCampusMessages(tx, settings.Identity).Select("id", "dedupe_key").Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if _, ok := active[row.DedupeKey]; ok {
				continue
			}
			if err := reconcilePendingReminder(tx, settings.Identity, row.ID, replacements[row.DedupeKey], now); err != nil {
				return err
			}
		}
		return nil
	})
}

// WithdrawReadNotification handles a confirmed inbox receipt, including
// the old activity command. Advance the revision so a still-running GET
// cannot requeue the message after the receipt has been committed.
func (s *Store) WithdrawReadNotification(ctx context.Context, ident Identity, inboxID string) error {
	if inboxID == "" || !IsDirectConversation(ident) {
		return ErrNotificationSettingsChanged
	}
	userID, ok, err := s.userID(ctx, ident)
	if err != nil || !ok {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bound, err := notificationSettingsByID(tx, userID)
		if err != nil || bound.UserID == 0 {
			return err
		}
		target := notificationSettingsFromRow(bound, ident).Identity
		youngKey := "notification:" + target.Platform + ":" + target.ConversationType + ":" + target.ConversationID + ":" + inboxID
		rows := pendingCampusMessages(tx, target).Where(
			"json_extract(payload_json, '$.InboxID') = ? OR (kind = 'notification.young' AND dedupe_key = ?)", inboxID, youngKey)
		now := nowUTC()
		if err := expireCampusMessages(tx, rows, now); err != nil {
			return err
		}
		return tx.Model(&notificationSettingRow{}).Where("user_id = ?", userID).Update("updated_at", now).Error
	})
}

// Resolve delayed deliveries by their saved direct target. Do not assume
// that a private conversation ID is the user's platform ID.
func (s *Store) PendingNotificationSettings(ctx context.Context, out message.Outbound) (NotificationSettings, error) {
	var rows []notificationSettingRow
	t := out.Target
	err := s.db.WithContext(ctx).Where("platform = ? AND conversation_type = ? AND conversation_id = ? AND NOT reauth_required", t.Platform, t.Type, t.ID).
		Limit(2).Find(&rows).Error
	if err != nil {
		return NotificationSettings{}, err
	}
	if len(rows) != 1 {
		return NotificationSettings{}, ErrNotificationSettingsChanged
	}
	settings := notificationSettingsFromRow(rows[0], Identity{})
	if !IsDirectConversation(settings.Identity) || !settings.accepts(out.Kind) {
		return NotificationSettings{}, ErrNotificationSettingsChanged
	}
	return settings, nil
}

// ApplyQQPreference caches one confirmed server revision. A logout, another
// settings change or a different direct binding invalidates the response.
func (s *Store) ApplyQQPreference(ctx context.Context, previous, next NotificationSettings) (NotificationSettings, error) {
	if previous.Identity != next.Identity || next.PreferenceVersion <= 0 || next.PreferenceVersion < previous.PreferenceVersion ||
		next.ChangesEnabled == next.ChangesSince.IsZero() {
		return NotificationSettings{}, ErrNotificationSettingsChanged
	}
	var saved NotificationSettings
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := previous.validBinding(tx); err != nil {
			return err
		}
		if previous.PreferenceVersion == next.PreferenceVersion {
			saved = previous
			return nil
		}
		id := previous.Identity
		var row notificationSettingRow
		if err := tx.Where("platform = ? AND external_user_id = ?", id.Platform, id.UserID).Take(&row).Error; err != nil {
			return err
		}
		now := nowUTC()
		if err := expireDisabledNotifications(tx, row, next, now); err != nil {
			return err
		}
		var since *time.Time
		if next.ChangesEnabled {
			since = &next.ChangesSince
		}
		result := tx.Model(&notificationSettingRow{}).Where("user_id = ?", row.UserID).Updates(map[string]any{
			"classes_enabled": next.ClassesEnabled, "exams_enabled": next.ExamsEnabled,
			"homework_enabled": next.HomeworkEnabled, "todos_enabled": next.TodosEnabled,
			"young_enabled": next.YoungEnabled, "changes_since": since,
			"recurring_enabled": next.RecurringEnabled, "preference_version": next.PreferenceVersion, "updated_at": now,
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrNotificationSettingsChanged
		}
		next.updatedAt = now
		saved = next
		return nil
	})
	return saved, err
}

func (s *Store) CheckNotificationBinding(ctx context.Context, settings NotificationSettings) error {
	return settings.validBinding(s.db.WithContext(ctx))
}
