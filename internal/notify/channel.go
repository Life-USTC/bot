package notify

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

const (
	PreferencesReadScope  = "workspace.notification-preference:read"
	PreferencesWriteScope = "workspace.notification-preference:write"
	ReminderReadScope     = "workspace.reminder:read"
	ReminderWriteScope    = "workspace.reminder:write"
)

func granted(grant, scope string) bool { return slices.Contains(strings.Fields(grant), scope) }
func CanReadPreferences(grant string) bool {
	return granted(grant, PreferencesReadScope) || CanWritePreferences(grant)
}
func CanWritePreferences(grant string) bool { return granted(grant, PreferencesWriteScope) }
func CanReadReminders(grant string) bool {
	return granted(grant, ReminderReadScope) || CanWriteReminders(grant)
}
func CanWriteReminders(grant string) bool { return granted(grant, ReminderWriteScope) }

func categoryEnabled(s store.NotificationSettings, kind string) bool {
	switch kind {
	case KindClass:
		return s.ClassesEnabled
	case KindExam:
		return s.ExamsEnabled
	case KindHomework:
		return s.HomeworkEnabled
	case KindYoung:
		return s.YoungEnabled
	case KindTodo:
		return s.TodosEnabled
	case KindChanges:
		return s.ChangesEnabled
	case KindPersonal:
		return s.RecurringEnabled
	}
	return false
}

func categories(s store.NotificationSettings) []string {
	kinds := make([]string, 0, 7)
	for _, kind := range []string{KindClass, KindExam, KindHomework, KindTodo, KindYoung, KindChanges, KindPersonal} {
		if categoryEnabled(s, kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

func channelSettings(prev store.NotificationSettings, p life.QQPreference) store.NotificationSettings {
	has := func(kind string) bool { return slices.Contains(p.Categories, kind) }
	next := prev
	next.PreferenceVersion = p.Version
	next.ClassesEnabled = has(KindClass)
	next.ExamsEnabled = has(KindExam)
	next.HomeworkEnabled = has(KindHomework)
	next.TodosEnabled = has(KindTodo)
	next.YoungEnabled = has(KindYoung)
	next.ChangesEnabled = has(KindChanges)
	next.RecurringEnabled = has(KindPersonal)
	next.ChangesSince = time.Time{}
	if p.ChangesSince != nil {
		next.ChangesSince = p.ChangesSince.UTC()
	}
	return next
}

// ReadQQSettings never imports on a read-only command. Version zero retains
// local choices until a write-capable poll or an explicit settings update.
func ReadQQSettings(ctx context.Context, m *auth.Manager, c *life.Client, settings store.NotificationSettings, token string) (store.NotificationSettings, string, error) {
	p, token, err := auth.WithRefreshToken(ctx, m, settings.Identity, token, func(access string) (life.QQPreference, error) {
		return c.QQPreference(ctx, access)
	})
	if err != nil {
		return settings, token, err
	}
	if p.Version == 0 {
		if settings.PreferenceVersion != 0 {
			return settings, token, store.ErrNotificationSettingsChanged
		}
		return settings, token, nil
	}
	saved, err := m.Store.ApplyQQPreference(ctx, settings, channelSettings(settings, p))
	return saved, token, err
}

// WriteQQSettings imports an old opt-in only for the same binding's first
// save. Later re-enables always start a new consent window on the server.
func WriteQQSettings(ctx context.Context, m *auth.Manager, c *life.Client, before, next store.NotificationSettings, token string, activity life.RequestActivity) (store.NotificationSettings, error) {
	var legacy *time.Time
	if before.PreferenceVersion == 0 && before.ChangesEnabled && next.ChangesEnabled && !before.ChangesSince.IsZero() {
		legacy = &before.ChangesSince
	}
	p, err := auth.WithRefresh(ctx, m, before.Identity, token, func(access string) (life.QQPreference, error) {
		if err := m.Store.CheckNotificationBinding(ctx, before); err != nil {
			return life.QQPreference{}, err
		}
		return c.SaveQQPreference(ctx, access, before.PreferenceVersion, categories(next), legacy, activity)
	})
	if err != nil {
		return before, err
	}
	return m.Store.ApplyQQPreference(ctx, before, channelSettings(before, p))
}
