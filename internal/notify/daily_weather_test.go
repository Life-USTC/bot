package notify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/weather"
)

func forecastSubscriber(t *testing.T, db *store.Store, user, campus string, now time.Time) store.DailyWeatherSettings {
	t.Helper()
	id := store.Identity{Platform: "napcat", UserID: user, ConversationType: "private", ConversationID: user}
	if user == "guild" {
		id.Platform = "qqbot"
		id.ConversationType = "guild_private"
	}
	when := now.In(lifedata.ChinaLocation()).Format("15:04")
	sub, err := db.SaveDailyWeatherSettings(t.Context(), store.DailyWeatherSettings{Identity: id, Enabled: true, Campus: campus, TimeOfDay: when}, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func forecastSnapshot(now time.Time, key string) map[string]any {
	snap := rainSnapshot(now, "晴")
	snap["location"].(map[string]any)["key"] = key
	snap["location"].(map[string]any)["name"] = weather.Name(key)
	snap["providers"] = []any{"open-meteo"}
	snap["current"] = map[string]any{"source": "open-meteo", "temperature": -4.5, "condition": map[string]any{"text": "晴", "icon": "wmo-0"}}
	snap["daily"] = []any{map[string]any{"date": now.In(lifedata.ChinaLocation()).Format(time.DateOnly), "temperatureLow": -5.0, "temperatureHigh": 8.0}}
	return snap
}

func TestDailyWeatherSharesFetchAndSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/bot.db"
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	scheduled := time.Date(2029, 12, 20, 7, 0, 0, 0, lifedata.ChinaLocation())
	both := forecastSubscriber(t, db, "both", weather.Both, scheduled)
	forecastSubscriber(t, db, "gx", weather.Gaoxin, scheduled)
	forecastSubscriber(t, db, "guild", weather.Main, scheduled)
	if err := db.SaveRainSettings(ctx, store.RainSettings{Identity: both.Identity, Campus: weather.Main, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var mainCalls, gxCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/weather" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected weather request %s", r.URL)
		}
		key := r.URL.Query().Get("locationKey")
		switch key {
		case weather.Main:
			mainCalls.Add(1)
		case weather.Gaoxin:
			gxCalls.Add(1)
		default:
			t.Errorf("unexpected key %q", key)
		}
		_ = json.NewEncoder(w).Encode(forecastSnapshot(scheduled, key))
	}))
	t.Cleanup(server.Close)
	now := scheduled.Add(-time.Second)
	p := Poller{Store: db, Life: life.NewClient(server.URL, server.Client()), Now: func() time.Time { return now.UTC() }}
	p.pollDailyWeather(ctx, weatherBatch{})
	if mainCalls.Load()+gxCalls.Load() != 0 {
		t.Fatal("weather requested before it was due")
	}
	now = scheduled.Add(5 * time.Second)
	p.tick(ctx)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db = reopened
	p.Store = db
	p.pollDailyWeather(ctx, weatherBatch{})
	if mainCalls.Load() != 1 || gxCalls.Load() != 1 {
		t.Fatalf("expected 1 request per campus including rain: %d, %d", mainCalls.Load(), gxCalls.Load())
	}
	records, err := db.ClaimDue(ctx, now.Add(time.Second), 10)
	if err != nil || len(records) != 3 {
		t.Fatalf("got %d records, %v", len(records), err)
	}
	for _, record := range records {
		out := record.Message
		if out.Kind != "notification.weather" || len(out.Content.Parts) != 1 || !out.ExpiresAt.Equal(scheduled.Add(15*time.Minute)) {
			t.Fatalf("unexpected push %q parts=%d expires=%v", out.Kind, len(out.Content.Parts), out.ExpiresAt)
		}
		if err := p.RefreshPending(ctx, record); err != nil {
			t.Fatal(err)
		}
		part := out.Content.Parts[0]
		if out.Target.ID == "guild" {
			if part.Attachment != nil || out.TextPolicy != message.TextPolicyLink || part.Text != "本部：-4° 晴（-5°~8°）\n"+server.URL+"/catalog/weather" {
				t.Fatalf("guild DM = %q", part.Text)
			}
			continue
		}
		if part.Attachment == nil || part.Text != "" || out.TextPolicy != message.TextPolicyImageOnly {
			t.Fatalf("missing image-only %s", out.Target.ID)
		}
		img, err := responses.DecodeImageIntent(part.Attachment.RenderPayload)
		if err != nil || img.Weather == nil || img.AltText != part.Attachment.AltText {
			t.Fatalf("bad intent: %v", err)
		}
		for _, label := range []string{"最低", "最高", "模型估算"} {
			if strings.Contains(img.AltText, label) {
				t.Fatalf("label %q in %s", label, img.AltText)
			}
		}
		places := img.Weather.Locations
		if out.Target.ID == "gx" && (len(places) != 1 || places[0].Name != "高新校区") || out.Target.ID == "both" && (len(places) != 2 || places[0].Name != "本部" || places[1].Name != "高新校区") {
			t.Fatalf("wrong locations %s: %+v", out.Target.ID, places)
		}
		if !strings.Contains(img.AltText, "-4°") || !strings.Contains(img.AltText, "-5°~8°") {
			t.Fatalf("summary lost temperatures: %s", img.AltText)
		}
	}
}

func TestDailyWeatherWaitsForFreshDataAndRechecksEligibility(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2029, 1, 1, 7, 0, 0, 0, lifedata.ChinaLocation())
	sub := forecastSubscriber(t, db, "a", weather.Main, now)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	p := Poller{Store: db, Life: life.NewClient(server.URL, server.Client()), Now: func() time.Time { return now }}
	p.pollDailyWeather(ctx, weatherBatch{})
	for _, data := range []map[string]any{
		forecastSnapshot(now.Add(-15*time.Minute), weather.Main),
		forecastSnapshot(now.Add(time.Minute), weather.Main),
		forecastSnapshot(now, weather.Gaoxin),
		{"location": map[string]any{"key": weather.Main}, "fetchedAt": now.Format(time.RFC3339)},
	} {
		p.pollDailyWeather(ctx, weatherBatch{weather.Main: data})
	}
	if due, err := db.DueDailyWeather(ctx, now); err != nil || len(due) != 1 {
		t.Fatalf("invalid data consumed today's send: %v %v", due, err)
	}
	now = now.Add(14 * time.Minute)
	p.pollDailyWeather(ctx, weatherBatch{weather.Main: forecastSnapshot(now, weather.Main)})
	if records, err := db.ClaimDue(ctx, now, 10); err != nil || len(records) != 1 {
		t.Fatalf("fresh retry got %d records, %v", len(records), err)
	}
	now = now.Add(24*time.Hour + time.Minute)
	p.pollDailyWeather(ctx, weatherBatch{})
	if calls.Load() != 1 {
		t.Fatal("requested a stale occurrence")
	}
	now = now.Add(24*time.Hour - 15*time.Minute)
	// An opt-out between the indexed lookup and the response must win.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub.Enabled = false
		if _, err := db.SaveDailyWeatherSettings(r.Context(), sub, now); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(forecastSnapshot(now, weather.Main))
	}))
	t.Cleanup(srv.Close)
	p.Life = life.NewClient(srv.URL, srv.Client())
	p.pollDailyWeather(ctx, weatherBatch{})
	if records, err := db.ClaimDue(ctx, now, 10); err != nil || len(records) != 0 {
		t.Fatalf("stale forecast sent: %d %v", len(records), err)
	}
	if status, err := db.DailyWeatherSettings(ctx, sub.Identity); err != nil || status.Enabled {
		t.Fatalf("cancel not applied: %+v %v", status, err)
	}
}

func TestDailyWeatherDeliveryWithPartialDataAndCancellation(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		ctx := t.Context()
		db, err := store.Open(t.TempDir() + "/bot.db")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		// DeliverRecord also checks the wall clock, so use a future occurrence.
		now := time.Now().In(lifedata.ChinaLocation()).AddDate(0, 0, 1).Truncate(time.Minute)
		sub := forecastSubscriber(t, db, "b", weather.Both, now)
		p := Poller{Store: db, Life: life.NewClient("https://example.invalid", nil), Now: func() time.Time { return now }}
		p.pollDailyWeather(ctx, weatherBatch{weather.Main: nil, weather.Gaoxin: forecastSnapshot(now, weather.Gaoxin)})
		records, err := db.ClaimDue(ctx, now, 10)
		if err != nil || len(records) != 1 {
			t.Fatalf("partial forecast: %d %v", len(records), err)
		}
		if text := records[0].Message.Content.TextContent(); !strings.Contains(text, "高新校区") || !strings.Contains(text, "本部暂时查不到天气") {
			t.Fatal(text)
		}
		adapter := &recurringDeliveryAdapter{}
		service, err := delivery.New(db, adapter)
		if err != nil {
			t.Fatal(err)
		}
		renderer := &recurringDeliveryRenderer{}
		if cancel {
			renderer.beforeReturn = func() {
				sub.Enabled = false
				if _, err := db.SaveDailyWeatherSettings(ctx, sub, now); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := service.SetRenderer(renderer); err != nil {
			t.Fatal(err)
		}
		result := service.DeliverRecord(ctx, records[0])
		if cancel {
			if result.Code != "superseded" || len(adapter.got) != 0 {
				t.Fatalf("sent after opt-out: %v %d", result, len(adapter.got))
			}
		} else if result.State != delivery.OutcomeAccepted || len(adapter.got) != 1 || adapter.got[0].Content.ExplicitTextContent() != "" || len(adapter.got[0].Content.Parts[0].Attachment.Data) == 0 {
			t.Fatalf("did not deliver one PNG: %v %d", result, len(adapter.got))
		}
	}
}
