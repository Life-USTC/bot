package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/specification"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/weather"
)

func (f *feedFixture) authorize(t *testing.T, grant string) {
	t.Helper()
	if err := f.poll.Store.SaveCredential(t.Context(), f.id, store.Credential{ClientID: "bot", AccessToken: "access", Resource: f.poll.Auth.Server, Scope: grant, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

func (f *feedFixture) weatherNotice(kind, id, body string) life.WorkspaceNotification {
	end := f.now.Add(5 * time.Minute)
	n := life.WorkspaceNotification{ID: "campus:" + id, SourceID: weather.Main, Kind: kind, Title: "降雨提醒", Body: body, CreatedAt: f.now, ExpiresAt: &end, Href: "/catalog/weather"}
	if kind == "weather_daily" {
		n.Title = "每日天气"
		n.SourceID = "both"
		n.Weather = []map[string]any{{
			"location":  map[string]any{"key": weather.Main, "name": "本部", "adcode": "340100"},
			"fetchedAt": f.now.Format(time.RFC3339), "providers": []any{"open-meteo"},
			"current": map[string]any{"source": "open-meteo", "temperature": -4.5, "condition": map[string]any{"text": "晴", "icon": "wmo-0"}},
			"daily":   []any{map[string]any{"date": f.now.In(lifedata.ChinaLocation()).Format(time.DateOnly), "temperatureLow": -5.0, "temperatureHigh": 8.0}},
			"hourly":  []any{}, "alerts": []any{}, "extensions": map[string]any{},
		}}
	}
	return n
}

func received(rows []message.Outbound) specification.NotificationDelivery {
	got := specification.NotificationDelivery{Kinds: []string{}, InboxIDs: []string{}}
	for _, r := range rows {
		got.Kinds = append(got.Kinds, r.Kind)
		got.InboxIDs = append(got.InboxIDs, r.InboxID)
		if len(r.Content.Parts) != 1 {
			continue
		}
		part := r.Content.Parts[0]
		if r.TextPolicy == message.TextPolicyImageOnly && part.Attachment != nil && len(part.Attachment.RenderPayload) > 0 && part.Text == "" {
			got.ImageOnly++
		}
		if r.TextPolicy == message.TextPolicyLink && part.Attachment == nil && message.ContainsURL(part.Text) {
			got.Links++
		}
	}
	return got
}

func TestSpecWeatherDeliveries(t *testing.T) {
	t.Run("bot.weather-deliveries", func(t *testing.T) {
		contract := specification.Begin(t)
		f := newFeed(t, false)
		ctx := t.Context()
		f.authorize(t, WorkspaceReadScope+" "+PreferencesWriteScope)
		f.preference.Store(&life.QQPreference{Channel: "qq", Version: 1, Categories: []string{}})
		daily := f.weatherNotice("weather_daily", "daily", "本部晴")
		f.feed(daily)
		f.poll.tick(ctx)
		got := f.accept(t)
		contract.Check("forecast", received(got))
		if len(got) != 1 || len(got[0].Content.Parts) != 1 || got[0].Content.Parts[0].Attachment == nil {
			t.Fatalf("expected one forecast: %v", got)
		}
		img, err := responses.DecodeImageIntent(got[0].Content.Parts[0].Attachment.RenderPayload)
		if err != nil || img.Weather == nil || len(img.Weather.Locations) != 1 || !strings.Contains(img.AltText, "-4°") || !strings.Contains(img.Weather.Notice, "高新") {
			t.Fatalf("missing frozen or partial data: %+v %v", img, err)
		}
		f.poll.tick(ctx)
		contract.Check("replay", received(f.accept(t)))
		start := f.weatherNotice("weather_rain_start", "start", "本部开始下雨，出门请带伞。")
		f.feed(start)
		f.poll.tick(ctx)
		got = f.accept(t)
		contract.Check("rain-start", received(got))
		if len(got) != 1 || strings.Count(got[0].Content.TextContent(), "降雨提醒") != 1 || !strings.Contains(got[0].Content.TextContent(), start.Body) {
			t.Fatal("rain content changed")
		}
		// The earlier transition is claimed before the new observation arrives.
		old := f.weatherNotice("weather_rain_start", "old", "开始下雨")
		f.feed(old)
		f.poll.tick(ctx)
		claimed, err := f.poll.Store.ClaimDue(ctx, f.now, 1)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claim: %v %v", claimed, err)
		}
		stop := f.weatherNotice("weather_rain_stop", "stop", "本部雨停了，可以收伞。")
		f.feed(stop)
		if err = f.poll.RefreshPending(ctx, claimed[0]); err != nil {
			t.Fatal(err)
		}
		if ok, err := f.poll.Store.CanDeliver(ctx, claimed[0].ID); ok || err != nil {
			t.Fatalf("superseded transition: %v %v", ok, err)
		}
		contract.Check("rain-stop", received(f.accept(t)))
		daily.ID = "campus:withdrawn"
		f.feed(daily)
		f.poll.tick(ctx)
		f.feed()
		f.poll.tick(ctx)
		contract.Check("withdrawn", received(f.accept(t)))
		daily.ID = "campus:expired"
		daily.ExpiresAt = &f.now
		f.feed(daily)
		f.poll.tick(ctx)
		contract.Check("expired", received(f.accept(t)))
	})
}

func TestSpecRecurringReminders(t *testing.T) {
	t.Run("bot.recurring-reminders", func(t *testing.T) {
		contract := specification.Begin(t)
		f := newFeed(t, false)
		ctx := t.Context()
		f.authorize(t, WorkspaceReadScope+" "+ReminderReadScope+" "+PreferencesWriteScope)
		f.preference.Store(&life.QQPreference{Channel: "qq", Version: 1, Categories: []string{"recurring"}})
		expires := f.now.Add(5 * time.Minute)
		n := life.WorkspaceNotification{ID: "reminder:one", Title: "整理实验记录", Kind: "recurring", CreatedAt: f.now, ExpiresAt: &expires}
		f.feed(n)
		f.poll.tick(ctx)
		got := f.accept(t)
		contract.Check("occurrence", received(got))
		if len(got) != 1 || !strings.Contains(got[0].Content.TextContent(), n.Title) || !strings.Contains(got[0].Content.TextContent(), f.now.In(lifedata.ChinaLocation()).Format("15:04")) {
			t.Fatal("missing scheduled time or title")
		}
		f.poll.tick(ctx)
		contract.Check("replay", received(f.accept(t)))
		n.ID = "reminder:expired"
		n.ExpiresAt = &f.now
		f.feed(n)
		f.poll.tick(ctx)
		contract.Check("expired", received(f.accept(t)))
		n.ID = "reminder:disabled"
		n.ExpiresAt = &expires
		f.feed(n)
		f.poll.tick(ctx)
		f.preference.Store(&life.QQPreference{Channel: "qq", Version: 2, Categories: []string{}})
		f.feed()
		f.poll.tick(ctx)
		contract.Check("disabled", received(f.accept(t)))
		f.authorize(t, "workspace.exam:read")
		f.preference.Store(nil)
		if err := f.poll.Store.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: f.id, RecurringEnabled: true, ExamsEnabled: true}); err != nil {
			t.Fatal(err)
		}
		n.ID = "reminder:private"
		f.feed(n, f.weatherNotice("weather_daily", "private", "私人订阅"))
		f.poll.tick(ctx)
		contract.Check("legacy-grant", received(f.accept(t)))
	})
}

func TestPlatformWeatherRetryAndWithdrawalAtSend(t *testing.T) {
	f := newFeed(t, false)
	ctx := t.Context()
	f.authorize(t, WorkspaceReadScope+" "+PreferencesWriteScope)
	pref := &life.QQPreference{Channel: "qq", Version: 1, Categories: []string{}}
	f.preference.Store(pref)
	due := f.now.Add(time.Minute)
	f.next.Store(&due)
	f.poll.tick(ctx)
	f.now = due
	f.next.Store(nil)
	f.preference.Store(nil)
	f.poll.pollSettings(ctx, true)
	f.preference.Store(pref)
	n := f.weatherNotice("weather_daily", "retry", "本部晴")
	f.feed(n)
	f.now = f.now.Add(29 * time.Second)
	f.poll.tick(ctx)
	if f.reads.Load() != 2 {
		t.Fatal("backoff bypassed")
	}
	f.now = f.now.Add(time.Second)
	f.poll.pollSettings(ctx, true)
	rows, err := f.poll.Store.ClaimDue(ctx, f.now, 1)
	if err != nil || len(rows) != 1 || rows[0].Message.InboxID != n.ID {
		t.Fatalf("lost scheduled retry: %v %v", rows, err)
	}
	// Marking it read in the web inbox removes it from the next unread page.
	f.feed()
	if err = f.poll.RefreshPending(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.poll.Store.CanDeliver(ctx, rows[0].ID); ok || err != nil {
		t.Fatalf("withdrawn weather still deliverable %v %v", ok, err)
	}
}

func TestPlatformForecastTextFallback(t *testing.T) {
	for _, guild := range []bool{false, true} {
		f := newFeed(t, false)
		id := f.id
		n := f.weatherNotice("weather_daily", "text", "本部晴")
		want := "本部"
		if guild {
			id = store.Identity{Platform: "qqbot", UserID: "author", ConversationType: "guild_private", ConversationID: "private-thread"}
		} else {
			n.Weather = nil
			want = n.Body
		}
		item, ok, err := f.poll.planNotification(store.NotificationSettings{Identity: id}, n, f.now)
		if err != nil || !ok {
			t.Fatalf("plan: %+v %v", item, err)
		}
		if _, err = f.poll.enqueueNotice(t.Context(), id, item); err != nil {
			t.Fatal(err)
		}
		rows, err := f.poll.Store.ClaimDue(t.Context(), f.now, 2)
		if err != nil || len(rows) != 1 {
			t.Fatalf("expected one record %v %v", rows, err)
		}
		r := rows[0].Message
		if r.Target.ID != id.ConversationID || received([]message.Outbound{r}).Links != 1 || !strings.Contains(r.Content.TextContent(), want) || !strings.Contains(r.Content.TextContent(), "/catalog/weather") {
			t.Fatalf("fallback: %+v", r)
		}
	}
}
