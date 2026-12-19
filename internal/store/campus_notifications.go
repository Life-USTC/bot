package store

import (
	"context"
	"errors"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
	"gorm.io/gorm"
)

const enabledNotificationSQL = "(classes_enabled OR exams_enabled OR homework_enabled OR young_enabled OR todos_enabled OR changes_since IS NOT NULL)"

func (settings NotificationSettings) Enabled() bool {
	return settings.ClassesEnabled || settings.ExamsEnabled || settings.HomeworkEnabled ||
		settings.TodosEnabled || settings.YoungEnabled || settings.ChangesEnabled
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

var campusKinds = []string{"notification.class", "notification.class_map", "notification.exam", "notification.todo", "notification.homework", "notification.young", "notification.changes"}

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

// ReconcileNotifications is called only after a complete delivery read.
// Never touch public weather, recurring reminders or a terminal outbox row.
func (s *Store) ReconcileNotifications(ctx context.Context, settings NotificationSettings, active map[string]bool) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := settings.validBinding(tx); err != nil {
			return err
		}
		var rows []outgoingMessageRow
		if err := pendingCampusMessages(tx, settings.Identity).Select("id", "dedupe_key").Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if active[row.DedupeKey] {
				continue
			}
			if err := expireCampusMessages(tx, pendingCampusMessages(tx, settings.Identity).Where("id = ?", row.ID), nowUTC()); err != nil {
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
