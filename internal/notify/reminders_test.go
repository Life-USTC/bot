package notify

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestGrantIncludesScope(t *testing.T) {
	cases := []struct {
		grant, scope string
		want         bool
	}{
		{"", "workspace.young-notification:read", true},
		{"  ", "workspace.young-notification:read", true},
		{"openid workspace.young-notification:read", "workspace.young-notification:read", true},
		{"openid workspace.young-notification:write", "workspace.young-notification:read", true},
		{"workspace.young-notification:readx", "workspace.young-notification:read", false},
	}
	for _, c := range cases {
		if got := grantIncludesScope(c.grant, c.scope); got != c.want {
			t.Errorf("grantIncludesScope(%q, %q) = %v, want %v", c.grant, c.scope, got, c.want)
		}
	}
}

func TestMissingSourceScopes(t *testing.T) {
	if got := MissingSourceScopes(""); got != nil {
		t.Errorf("unknown grant missing = %v, want none", got)
	}
	grant := "openid workspace.schedule:read workspace.exam:read workspace.homework:read workspace.todo:read"
	got := MissingSourceScopes(grant)
	if len(got) != 1 || got[0] != KindYoung {
		t.Errorf("missing = %v, want [%s]", got, KindYoung)
	}
}

func TestLegacyGrantUsesOnlyTheQQFeed(t *testing.T) {
	f := newFeed(t, false)
	ctx := t.Context()
	if err := f.poll.Store.SaveCredential(ctx, f.id, store.Credential{ClientID: "bot", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: f.poll.Auth.Server, Scope: "workspace.exam:read"}); err != nil {
		t.Fatal(err)
	}
	if err := f.poll.Store.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: f.id, ExamsEnabled: true}); err != nil {
		t.Fatal(err)
	}
	exam := f.countdown("exam_start", "21")
	f.feed(exam)
	f.poll.tick(ctx)
	f.poll.tick(ctx)
	if got := f.accept(t); len(got) != 1 || got[0].InboxID != exam.ID || f.reads.Load() != 2 {
		t.Fatalf("legacy grant deliveries: %+v, reads %d", got, f.reads.Load())
	}
}

func TestWebPreferenceWakesAMutedBindingAndWithdrawsPendingPersonalText(t *testing.T) {
	f := newFeed(t, false)
	ctx := t.Context()
	if err := f.poll.Store.SaveCredential(ctx, f.id, store.Credential{ClientID: "bot", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: f.poll.Auth.Server, Scope: strings.Join([]string{WorkspaceReadScope, ReminderReadScope, PreferencesWriteScope}, " ")}); err != nil {
		t.Fatal(err)
	}
	f.preference.Store(&life.QQPreference{Channel: "qq", Version: 1, Categories: []string{}})
	f.poll.tick(ctx)
	if settings, err := f.poll.Store.NotificationSettings(ctx, f.id); err != nil || settings.Enabled() || settings.PreferenceVersion != 1 {
		t.Fatalf("muting failed: %+v %v", settings, err)
	}
	f.preference.Store(&life.QQPreference{Channel: "qq", Version: 2, Categories: []string{"recurring"}})
	due := f.now.Add(time.Minute)
	f.next.Store(&due)
	f.poll.tick(ctx)
	f.poll.pollSettings(ctx, true)
	if f.reads.Load() != 2 {
		t.Fatal("unexpected read before server due time")
	}
	f.now = due
	f.next.Store(nil)
	expires := f.now.Add(5 * time.Minute)
	n := life.WorkspaceNotification{ID: "reminder:first", Title: "整理实验记录", Kind: "recurring", CreatedAt: f.now, ExpiresAt: &expires}
	f.feed(n)
	f.poll.pollSettings(ctx, true)
	rows, err := f.poll.Store.ClaimDue(ctx, f.now, 1)
	if err != nil || len(rows) != 1 || rows[0].Message.Kind != "notification.personal" || rows[0].Message.InboxID != n.ID || !strings.Contains(rows[0].Message.Content.TextContent(), n.Title) {
		t.Fatalf("personal reminder: %+v, %v", rows, err)
	}
	f.preference.Store(&life.QQPreference{Channel: "qq", Version: 3, Categories: []string{}})
	f.feed()
	if err = f.poll.RefreshPending(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.poll.Store.CanDeliver(ctx, rows[0].ID); err != nil || ok {
		t.Fatalf("a web opt-out left private content queued: %v %v", ok, err)
	}
}

func TestExpiredOrWithdrawnActivityAndRetry(t *testing.T) {
	f := newFeed(t, false)
	upcoming := f.now.Add(time.Hour)
	past := f.now.Add(-time.Minute)
	n := life.WorkspaceNotification{ID: "young", Kind: "event_start", CreatedAt: f.now, Title: "报名", ExpiresAt: &upcoming}
	expired := n
	expired.ID = "ended"
	expired.ExpiresAt = &past
	f.feed(n, expired)
	pub := &fakePublisher{failCount: 1}
	f.poll.Publisher = pub
	f.poll.tick(t.Context())
	if len(pub.messages) != 0 {
		t.Fatal("failed enqueue accepted")
	}
	f.now = f.now.Add(pollFailureBaseDelay)
	f.poll.tick(t.Context())
	f.poll.tick(t.Context())
	if len(pub.messages) != 1 || pub.messages[0].InboxID != n.ID {
		t.Fatalf("activity delivery: %+v", pub.messages)
	}
}

func TestRenewalWarningSurvivesAPollWhileQueued(t *testing.T) {
	f := newFeed(t, false)
	ctx := t.Context()
	if err := f.poll.Store.SaveCredential(ctx, f.id, store.Credential{ClientID: "legacy", AccessToken: "access", Resource: f.poll.Auth.Server, Scope: "workspace.exam:write", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := f.poll.Store.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: f.id, ExamsEnabled: true, ClassesEnabled: true}); err != nil {
		t.Fatal(err)
	}
	f.poll.tick(ctx)
	f.poll.tick(ctx)
	if rows := f.accept(t); len(rows) != 1 || rows[0].Kind != "notification.class" || !strings.Contains(rows[0].Content.TextContent(), "重新授权") {
		t.Fatalf("queued renewal %+v", rows)
	}
	f.poll.tick(ctx)
	if rows := f.accept(t); len(rows) > 0 {
		t.Fatalf("duplicate warning %+v", rows)
	}
}

func TestPersonalFeedRetriesBeforeExpiryEvenAcrossFullSweep(t *testing.T) {
	f := newFeed(t, false)
	ctx := t.Context()
	if err := f.poll.Store.SaveCredential(ctx, f.id, store.Credential{ClientID: "test", AccessToken: "access", Resource: f.poll.Auth.Server, Scope: WorkspaceReadScope + " " + ReminderReadScope + " " + PreferencesReadScope, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	pref := &life.QQPreference{Channel: "qq", Categories: []string{"recurring"}, Version: 1}
	f.preference.Store(pref)
	f.poll.tick(ctx)
	f.preference.Store(nil) // incomplete response must not withdraw or deliver
	f.poll.tick(ctx)
	f.preference.Store(pref)
	deadline := f.now.Add(5 * time.Minute)
	f.feed(life.WorkspaceNotification{Kind: "recurring", ID: "reminder:late", Title: "出发", CreatedAt: f.now, ExpiresAt: &deadline})
	f.now = f.now.Add(28 * time.Second)
	f.poll.tick(ctx)
	if n := f.reads.Load(); n != 2 {
		t.Fatalf("backoff made %d requests", n)
	}
	f.now = f.now.Add(2 * time.Second)
	f.poll.pollSettings(ctx, true)
	if rows := f.accept(t); len(rows) != 1 || rows[0].Kind != "notification.personal" {
		t.Fatalf("missing retry %+v", rows)
	}
}

func TestImportLegacyQQSwitchesOnlyOnceAndKeepConsentCutoff(t *testing.T) {
	ctx := t.Context()
	var writes atomic.Int32
	var consent time.Time
	var f *feedFixture
	f = newFeedWithSettings(t, false, func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		var in struct {
			Channel    string     `json:"channel"`
			Version    *int       `json:"version"`
			Categories []string   `json:"categories"`
			Since      *time.Time `json:"legacyChangesSince"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.Method != "PUT" || r.Header.Get("Authorization") != "Bearer access" || in.Channel != "qq" || in.Version == nil || *in.Version != 0 || !slices.Equal(in.Categories, []string{"exam", "changes"}) || in.Since == nil || !in.Since.Equal(consent) {
			t.Errorf("import %+v %v", in, err)
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		pref := &life.QQPreference{Channel: "qq", Categories: in.Categories, Version: 1, ChangesSince: in.Since}
		f.preference.Store(pref)
		_ = json.NewEncoder(w).Encode(pref)
	})
	db := f.poll.Store
	if err := db.SaveCredential(ctx, f.id, store.Credential{ClientID: "old", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Scope: WorkspaceReadScope + " " + PreferencesWriteScope, Resource: f.poll.Auth.Server}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: f.id, ChangesEnabled: true, ExamsEnabled: true}); err != nil {
		t.Fatal(err)
	}
	old, err := db.NotificationSettings(ctx, f.id)
	if err != nil || old.PreferenceVersion != 0 || old.ChangesSince.IsZero() {
		t.Fatalf("old settings %+v %v", old, err)
	}
	consent = old.ChangesSince
	f.preference.Store(&life.QQPreference{Channel: "qq", Categories: []string{"class", "exam", "homework", "todo", "young"}})
	f.feed(f.countdown("class_start", "1"), f.countdown("exam_start", "2"),
		life.WorkspaceNotification{ID: "old", Kind: "exam_changed", CreatedAt: consent.Add(-time.Second), Title: "too old"},
		life.WorkspaceNotification{ID: "new", Kind: "exam_changed", CreatedAt: consent.Add(time.Second), Title: "recent"})
	f.poll.tick(ctx)
	value, _ := f.legacySince.Load().(string)
	since, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || !since.Truncate(time.Second).Equal(consent.Truncate(time.Second)) {
		t.Fatalf("missing legacy cutoff %s %v", value, err)
	}
	if rows := f.accept(t); len(rows) != 2 || rows[0].InboxID != "new" || rows[1].Kind != "notification.exam" {
		t.Fatalf("wrong first deliveries %+v", rows)
	}
	f.poll.tick(ctx)
	got, err := db.NotificationSettings(ctx, f.id)
	if err != nil || got.PreferenceVersion != 1 || !got.ChangesSince.Equal(consent) || got.ClassesEnabled || got.RecurringEnabled || writes.Load() != 1 || f.legacySince.Load() != "" || len(f.accept(t)) != 0 {
		t.Fatalf("imported settings %+v %v", got, err)
	}
	// A new login must not inherit the previous account's cached choices.
	if err := db.SaveCredential(ctx, f.id, store.Credential{ClientID: "replacement", AccessToken: "next", Scope: WorkspaceReadScope, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	replaced, err := db.NotificationSettings(ctx, f.id)
	if err != nil || !replaced.ClassesEnabled || replaced.ChangesEnabled || replaced.RecurringEnabled || replaced.PreferenceVersion != 0 {
		t.Fatalf("cross-account state %+v %v", replaced, err)
	}
	if err := db.CheckNotificationBinding(ctx, got); err == nil {
		t.Fatal("stale preference write allowed")
	}
}
