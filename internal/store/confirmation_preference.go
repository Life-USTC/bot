package store

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

// Reserved state key, distinct from the log of raw command invocations.
// Only an enabled preference needs a row, shared by this platform/user pair.
const confirmationKey = "preference:confirm_changes"

func confirmationRows(tx *gorm.DB, id Identity) *gorm.DB {
	return tx.Model(&conversationStateRow{}).Where("platform = ? AND user_id = ? AND last_command = ?", id.Platform, id.UserID, confirmationKey)
}

func confirmationEnabled(tx *gorm.DB, id Identity) (bool, error) {
	var count int64
	err := confirmationRows(tx, id).Count(&count).Error
	return count > 0, err
}

// ConfirmationPreference reads the current setting when enabled is nil.
// A setter is idempotent across job retries and never resolves queued work.
func (s *Store) ConfirmationPreference(ctx context.Context, id Identity, enabled *bool) (bool, error) {
	id = normalizeIdentity(id)
	if !IsDirectConversation(id) || !HasConversationIdentity(id) {
		return false, errors.New("confirmation preference requires a private conversation")
	}
	if enabled == nil {
		return confirmationEnabled(s.db.WithContext(ctx), id)
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := confirmationRows(tx, id).Delete(&conversationStateRow{}).Error; err != nil {
			return err
		}
		if !*enabled {
			return nil
		}
		return tx.Create(&conversationStateRow{Platform: id.Platform, UserID: id.UserID, ConversationType: id.ConversationType, ConversationID: id.ConversationID, LastCommand: confirmationKey, State: "on", CreatedAt: nowUTC()}).Error
	})
	return *enabled, err
}
