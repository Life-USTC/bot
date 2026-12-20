package responses

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRemoteRendererWeatherPayload(t *testing.T) {
	var got remoteRenderRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Image-Width", "8")
		w.Header().Set("X-Image-Height", "6")
		_, _ = w.Write(testRemotePNG(t))
	}))
	defer server.Close()

	card := &WeatherCard{
		Meta: "更新于 15:04 · 数据来源：和风天气",
		Locations: []WeatherCardLocation{{
			Name: "本部",
			Current: WeatherCardCurrent{
				Temperature:   new(24.4),
				ConditionText: "阴",
				Icon:          "cloudy",
				High:          27,
				Low:           20,
				HasRange:      true,
				HumidityText:  "78%",
				WindText:      "东北风 3 级",
			},
			Hourly: []WeatherCardHourPoint{{Label: "16:00", Temperature: 25, PrecipitationProbability: new(60.0)}},
			Daily:  []WeatherCardDayPoint{{Label: "今天", Low: 20, High: 27, ConditionText: "阴"}},
			Alerts: []string{"高温黄色预警"},
		}},
	}
	renderer := RemoteRenderer{
		Endpoint: server.URL + "/render",
		Now: func() time.Time {
			return time.Date(2026, 9, 2, 15, 4, 0, 0, time.FixedZone("CST", 8*60*60))
		},
	}
	img := NewWeatherCardImage(card, "本部：24° 阴")
	if img == nil {
		t.Fatal("weather image is nil")
	}
	// Weather parity uses the fixed legacy title even for a manually assembled
	// image whose title does not come from NewWeatherCardImage.
	img.Title = "自定义标题"
	_, width, height, err := renderer.RenderPNG(img)
	if err != nil {
		t.Fatalf("RenderPNG: %v", err)
	}
	if width != 8 || height != 6 {
		t.Fatalf("dimensions = %dx%d, want 8x6", width, height)
	}
	if got.Kind != "weather" {
		t.Fatalf("request kind = %q, want weather", got.Kind)
	}
	var payload remoteWeatherPayload
	if err := json.Unmarshal(got.Payload, &payload); err != nil {
		t.Fatalf("decode weather payload: %v", err)
	}
	if payload.Title != "天气" || payload.Meta != card.Meta {
		t.Fatalf("title/meta = %q/%q", payload.Title, payload.Meta)
	}
	if len(payload.Footer) != 2 || payload.Footer[0] != "2026-09-02（周三）15:04" ||
		payload.Footer[1] != "Life @ USTC" {
		t.Fatalf("footer = %#v", payload.Footer)
	}
	if len(payload.Locations) != 1 {
		t.Fatalf("locations = %#v", payload.Locations)
	}
	location := payload.Locations[0]
	if len(location.Hourly) != 1 || location.Hourly[0].PrecipitationProbability == nil || *location.Hourly[0].PrecipitationProbability != 60 {
		t.Fatalf("hourly = %#v", location.Hourly)
	}
	if len(location.Daily) != 1 || location.Daily[0].High != 27 {
		t.Fatalf("daily = %#v", location.Daily)
	}
}

func TestRemoteRendererWeatherPayloadOmitsLegacyGeometry(t *testing.T) {
	card := &WeatherCard{Locations: []WeatherCardLocation{{
		Name:    "本部",
		Current: WeatherCardCurrent{Temperature: new(24.0), ConditionText: "晴"},
	}}}
	renderer := RemoteRenderer{Now: func() time.Time {
		return time.Date(2026, 9, 2, 15, 4, 0, 0, time.FixedZone("CST", 8*60*60))
	}}
	payload, err := renderer.buildWeatherRequest(NewWeatherCardImage(card, "天气"))
	if err != nil {
		t.Fatalf("buildWeatherRequest: %v", err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode payload object: %v", err)
	}
	for _, obsolete := range []string{"canvas_width", "height"} {
		if _, ok := fields[obsolete]; ok {
			t.Fatalf("payload contains obsolete %q field: %s", obsolete, encoded)
		}
	}
}

func TestRemoteRendererRejectsEmptyWeatherCard(t *testing.T) {
	renderer := RemoteRenderer{Endpoint: "http://127.0.0.1:1/render"}
	img := &Image{Kind: "weather", AltText: "天气", Weather: &WeatherCard{}}
	_, _, _, err := renderer.RenderPNG(img)
	if err == nil || !strings.Contains(err.Error(), "no locations") {
		t.Fatalf("err = %v, want no-locations validation error", err)
	}
}

func TestSavedWeatherIntentCompatibility(t *testing.T) {
	// This is the original wire format, before nullable readings and offsets.
	old := []byte(`{"Kind":"weather","Title":"天气","AltText":"本部 0°","Weather":{"locations":[{"name":"本部","current":{"temperature":0},"hourly":[{"label":"23:00","temperature":1,"precipitationProbability":0},{"label":"00:00","temperature":2,"precipitationProbability":85}]}]}}`)
	img, err := DecodeImageIntent(old)
	if err != nil {
		t.Fatal(err)
	}
	p, err := (RemoteRenderer{}).buildWeatherRequest(img)
	if err != nil {
		t.Fatal(err)
	}
	loc := p.Locations[0]
	if loc.Current.Temperature == nil || *loc.Current.Temperature != 0 || loc.Hourly[0].PrecipitationProbability == nil || *loc.Hourly[0].PrecipitationProbability != 0 {
		t.Fatalf("legacy zero lost: %+v", loc)
	}
	img.Weather.Notice = "高新校区暂时查不到天气"
	loc.Current.Temperature = nil
	loc.Hourly[0].PrecipitationProbability = nil
	loc.Hourly[1].Offset = 3
	loc.HourlyNote = "02:00 降水概率最高 85%"
	loc.Hourly[1].Label = "02:00"
	img.Weather.Locations[0] = loc
	intent, err := EncodeImageIntent(img)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := DecodeImageIntent(intent)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := (RemoteRenderer{}).buildWeatherRequest(saved)
	if err != nil {
		t.Fatal(err)
	}
	got := replayed.Locations[0]
	if replayed.Notice != img.Weather.Notice || got.Current.Temperature != nil || got.Hourly[0].PrecipitationProbability != nil || got.Hourly[1].Offset != 3 || got.HourlyNote != loc.HourlyNote {
		t.Fatalf("unexpected replay: %+v", replayed)
	}
}
