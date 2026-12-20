package commands

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

func weatherTestSnapshot(t *testing.T, locationKey, locationName string, temperature float64) string {
	t.Helper()
	now := time.Now()
	china := lifedata.ChinaLocation()
	hour1 := now.Add(time.Hour).Format(time.RFC3339)
	hour2 := now.Add(2 * time.Hour).Format(time.RFC3339)
	today := now.In(china).Format("2006-01-02")
	tomorrow := now.In(china).Add(24 * time.Hour).Format("2006-01-02")
	return fmt.Sprintf(`{
		"location":{"key":%q,"name":%q,"adcode":"340104"},
		"fetchedAt":%q,
		"providers":["amap","open-meteo"],
		"current":{"temperature":%v,"feelsLike":%v,"humidity":78,"windDirection":"东北","windSpeed":3,"condition":{"text":"阴","icon":"cloudy"}},
		"hourly":[
			{"at":%q,"temperature":%v,"condition":{"text":"晴","icon":"sun"},"precipitationProbability":60},
			{"at":%q,"temperature":%v,"condition":{"text":"多云","icon":"cloud-sun"}}
		],
		"daily":[
			{"date":%q,"temperatureHigh":27,"temperatureLow":20,"condition":{"text":"阴","icon":"cloudy"}},
			{"date":%q,"temperatureHigh":28,"temperatureLow":21,"condition":{"text":"晴","icon":"sun"}}
		],
		"alerts":[]
	}`, locationKey, locationName, now.Format(time.RFC3339),
		temperature, temperature,
		hour1, temperature+1,
		hour2, temperature+2,
		today, tomorrow)
}

func weatherTestHandler(t *testing.T, requested *[]string) Handler {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/weather" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		locationKey := r.URL.Query().Get("locationKey")
		if requested != nil {
			*requested = append(*requested, locationKey)
		}
		switch locationKey {
		case "ustc-main":
			_, _ = w.Write([]byte(weatherTestSnapshot(t, locationKey, "本部", 24.4)))
		case "ustc-gaoxin":
			_, _ = w.Write([]byte(weatherTestSnapshot(t, locationKey, "高新校区", 25.2)))
		default:
			t.Fatalf("unexpected locationKey %q", locationKey)
		}
	}))
	t.Cleanup(server.Close)
	return Handler{Life: life.NewClient(server.URL, server.Client())}
}

func TestWeatherReportsBothCampusesInGroup(t *testing.T) {
	requested := []string{}
	handler := weatherTestHandler(t, &requested)
	input := Input{
		Text: "天气",
		Identity: store.Identity{
			Platform:         "napcat",
			UserID:           "42",
			ConversationType: "group",
			ConversationID:   "100",
		},
	}
	response, ok := handler.HandleResponse(context.Background(), input)
	if !ok {
		t.Fatal("group weather message was not handled")
	}
	reply := response.Text
	plain := textutil.PlainMonospace(reply)
	for _, want := range []string{
		"天气：", "本部：", "高新校区：", "24° 阴", "25° 阴",
		"湿度 78%", "东北风 3 级", "（27° / 20°）",
		"逐小时：", "降水60%", "每日：", "今天 20°~27° 阴",
		"更新于 ", "高德天气、Open-Meteo",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("reply missing %q: %q", want, plain)
		}
	}
	if len(requested) != 2 {
		t.Fatalf("requested locations = %v, want both campuses", requested)
	}
	data, ok := response.Data.(map[string]any)
	if !ok || data["operation"] != "weather" {
		t.Fatalf("weather Data = %#v", response.Data)
	}
	if _, ok := data["unavailableLocations"]; ok {
		t.Fatal("complete weather results must keep their original shape")
	}
	locations, ok := data["locations"].(map[string]any)
	if !ok || len(locations) != 2 || locations["ustc-main"] == nil || locations["ustc-gaoxin"] == nil {
		t.Fatalf("weather locations Data = %#v", data["locations"])
	}
}

func TestWeatherCampusAliasesUseOneCanonicalLocation(t *testing.T) {
	for _, alias := range []string{"高新", "高新校区", "高新区", "高新园区", "gaoxin", "gx"} {
		filter, ok := weatherLocationFilter([]string{alias})
		if !ok || filter != "ustc-gaoxin" {
			t.Errorf("weather alias %q = %q, %v; want ustc-gaoxin", alias, filter, ok)
		}
		result := ParseCommand("天气 " + alias)
		if !result.Valid() || result.Invocation.ID() != CapabilityWeather || strings.Join(result.Invocation.Args, " ") != alias {
			t.Errorf("ParseCommand weather alias %q = %#v", alias, result)
		}
	}
}

func TestWeatherFiltersSingleCampus(t *testing.T) {
	requested := []string{}
	handler := weatherTestHandler(t, &requested)
	reply := handler.weather(context.Background(), []string{"高新"})
	plain := textutil.PlainMonospace(reply)
	if !strings.Contains(plain, "高新校区：") || strings.Contains(plain, "本部：") {
		t.Fatalf("filtered reply = %q", plain)
	}
	if len(requested) != 1 || requested[0] != "ustc-gaoxin" {
		t.Fatalf("requested locations = %v, want only ustc-gaoxin", requested)
	}
}

func TestWeatherRejectsUnknownCampus(t *testing.T) {
	handler := weatherTestHandler(t, nil)
	reply := handler.weather(context.Background(), []string{"火星"})
	if !strings.Contains(reply, "想查哪个校区") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestWeatherImageResponse(t *testing.T) {
	handler := weatherTestHandler(t, nil)
	outcome := weatherExecutor(handler, context.Background(), store.Identity{}, Invocation{Name: string(CapabilityWeather)})
	if outcome.Status != CapabilityOutcomeSuccess {
		t.Fatalf("outcome status = %v, text = %q", outcome.Status, outcome.Response.Text)
	}
	image := outcome.Response.Image
	if image == nil {
		t.Fatal("weather image is nil")
	}
	if image.Kind != "weather" || image.Title != "天气" {
		t.Fatalf("image kind/title = %q/%q", image.Kind, image.Title)
	}
	if image.Weather == nil {
		t.Fatal("weather card is nil")
	}
	if len(image.Weather.Locations) != 2 {
		t.Fatalf("card locations = %d, want 2", len(image.Weather.Locations))
	}
	for i, want := range []string{"本部", "高新校区"} {
		location := image.Weather.Locations[i]
		if location.Name != want {
			t.Fatalf("location %d name = %q, want %q", i, location.Name, want)
		}
		if len(location.Hourly) == 0 || len(location.Daily) == 0 {
			t.Fatalf("location %q missing hourly/daily points", location.Name)
		}
	}
	if !strings.Contains(image.Weather.Meta, "高德天气") {
		t.Fatalf("card meta = %q", image.Weather.Meta)
	}
	if err := responses.ValidateImage(image); err != nil {
		t.Fatalf("weather card is not renderable: %v", err)
	}
}

func TestWeatherMissingTemperatureAndRealZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("locationKey") {
		case "ustc-main":
			_, _ = w.Write([]byte(`{"current":{"temperature":null,"condition":{"text":"未知","icon":"unknown"}},
				"alerts":[{"title":"寒潮预警","level":"蓝色"}]}`))
		case "ustc-gaoxin":
			_, _ = w.Write([]byte(`{"current":{"temperature":0,"condition":{"text":"晴","icon":"wmo-0"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	for _, query := range []string{"天气 本部", "天气 高新", "天气"} {
		t.Run(query, func(t *testing.T) {
			reply, ok := handler.HandleResponse(t.Context(), Input{Text: query})
			if !ok || reply.Image == nil {
				t.Fatalf("expected a weather reply, got %#v", reply)
			}
			image := reply.Image
			if err := responses.ValidateImage(image); err != nil {
				t.Fatal(err)
			}
			plain := textutil.PlainMonospace(reply.Text)
			if query == "天气 高新" {
				if image.Weather == nil || len(image.Weather.Locations) != 1 {
					t.Fatalf("expected a regular card for zero: %#v", image)
				}
				if current := image.Weather.Locations[0].Current; current.Temperature == nil || *current.Temperature != 0 || current.Icon != "sun" || !strings.Contains(plain, "0° 晴") {
					t.Fatalf("zero reading = %#v, text = %q", current, plain)
				}
				return
			}
			if image.Weather == nil || len(image.Weather.Locations) == 0 || image.Weather.Locations[0].Current.Temperature != nil || len(image.Weather.Locations[0].Alerts) != 1 {
				t.Fatalf("missing reading should preserve alert without inventing zero: %#v", image)
			}
			for _, text := range []string{plain, image.AltText} {
				if !strings.Contains(text, "气温暂无数据") || !strings.Contains(text, "寒潮预警（蓝色）") ||
					strings.Contains(text, "0° 晴") != (query == "天气") || strings.Contains(text, "0° 未知") {
					t.Errorf("weather fallback = %q", text)
				}
			}
		})
	}
}

func TestWeatherKeepsAvailableCampus(t *testing.T) {
	for _, tc := range []struct {
		missing, retry, available, temperature, display string
	}{
		{"ustc-main", "本部天气", "ustc-gaoxin", "null", "气温暂无数据"},
		{"ustc-gaoxin", "高新天气", "ustc-main", "0", "0° 晴"},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.URL.Query().Get("locationKey")
				calls = append(calls, key)
				if key == tc.missing {
					http.Error(w, "private provider error", http.StatusServiceUnavailable)
					return
				}
				_, _ = fmt.Fprintf(w, `{"current":{"temperature":%s,"condition":{"text":"晴"}},
					"daily":[{"date":%q,"temperatureHigh":6,"temperatureLow":-2}],
					"alerts":[{"title":"寒潮预警","level":"蓝色"}]}`, tc.temperature, time.Now().In(lifedata.ChinaLocation()).Format("2006-01-02"))
			}))
			defer server.Close()
			h := Handler{Life: life.NewClient(server.URL, server.Client())}
			out, ok := h.HandleOutcome(t.Context(), Input{Text: "天气"})
			reply := out.Response
			if !ok || out.Status != CapabilityOutcomeSuccess || reply.Image == nil || reply.Image.Weather == nil {
				t.Fatalf("expected a partial weather card, got %#v", out)
			}
			if !slices.Equal(calls, []string{"ustc-main", "ustc-gaoxin"}) {
				t.Fatalf("weather calls = %v", calls)
			}
			card := reply.Image.Weather
			if len(card.Locations) != 1 || len(card.Locations[0].Daily) != 1 || !strings.Contains(card.Notice, tc.retry) || strings.Contains(card.Notice, "private provider error") {
				t.Fatalf("partial weather card = %#v", card)
			}
			for _, text := range []string{textutil.PlainMonospace(reply.Text), reply.Image.AltText} {
				for _, want := range []string{tc.retry, tc.display, "-2°~6°", "寒潮预警（蓝色）"} {
					if !strings.Contains(text, want) {
						t.Errorf("missing %q in %q", want, text)
					}
				}
				if strings.Contains(text, "private provider error") || strings.Index(text, tc.retry) < strings.Index(text, "寒潮预警") {
					t.Errorf("expected the alert before a safe retry hint, got %q", text)
				}
			}
			data, _ := reply.Data.(map[string]any)
			locations, _ := data["locations"].(map[string]any)
			missing, _ := data["unavailableLocations"].([]string)
			if len(locations) != 1 || locations[tc.available] == nil || !slices.Equal(missing, []string{tc.missing}) {
				t.Fatalf("partial weather data = %#v", data)
			}
		})
	}
}

func TestWeatherLookupFailures(t *testing.T) {
	for _, tc := range []struct {
		name, input         string
		cancelAt, wantCalls int32
	}{
		{"both unavailable", "天气", -1, 2},
		{"filtered unavailable", "天气 高新", -1, 1},
		{"already cancelled", "天气", 0, 0},
		{"cancel at main", "天气", 1, 1},
		{"cancel at Gaoxin", "天气", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n == tc.cancelAt {
					cancel()
					return
				}
				if n < tc.cancelAt {
					_, _ = w.Write([]byte(`{"current":{"temperature":4}}`))
					return
				}
				http.Error(w, "private provider error", http.StatusServiceUnavailable)
			}))
			defer server.Close()
			if tc.cancelAt == 0 {
				cancel()
			}
			h := Handler{Life: life.NewClient(server.URL, server.Client())}
			out, ok := h.HandleOutcome(ctx, Input{Text: tc.input})
			if !ok || out.Status != CapabilityOutcomeFailed || out.Response.Data != nil || calls.Load() != tc.wantCalls ||
				strings.Contains(out.Response.Text, "private provider error") {
				t.Fatalf("calls = %d, outcome = %#v", calls.Load(), out)
			}
		})
	}
}

func TestWeatherDailyRangeUsesShanghaiToday(t *testing.T) {
	now := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	yesterday := map[string]any{"date": "2026-12-31", "temperatureLow": -8.0, "temperatureHigh": -3.0}
	today := map[string]any{"date": "2027-01-01", "temperatureLow": -1.0, "temperatureHigh": 5.0}
	snapshot := map[string]any{
		"fetchedAt": "2026-12-31T16:00:00Z",
		"current":   map[string]any{"temperature": 0.0, "observedAt": "2026-12-31T15:59:59Z"},
		"daily":     []any{yesterday, today},
	}
	location := summarizeWeather("本部", snapshot, now).location
	if location.Name != "本部 · 2026-12-31" || len(location.Daily) != 1 || location.Daily[0].Label != "今天" {
		t.Fatalf("cross-midnight observation = %#v", location)
	}
	if current := location.Current; !current.HasRange || current.Low != -1 || current.High != 5 {
		t.Fatalf("wrong current range: %#v", current)
	}
	snapshot["daily"] = []any{yesterday}
	if summarizeWeather("本部", snapshot, now).location.Current.HasRange {
		t.Fatal("yesterday's range shown as today's forecast")
	}
}

func TestWeatherConditionIcons(t *testing.T) {
	for _, tc := range []struct{ code, text, icon string }{
		{"wmo-0", "多云", "sun"}, {"wmo-2", "", "cloud-sun"}, {"wmo-3", "", "cloudy"},
		{"wmo-45", "", "cloud-fog"}, {"wmo-57", "", "cloud-drizzle"}, {"wmo-82", "", "cloud-rain"},
		{"wmo-86", "", "cloud-snow"}, {"wmo-95", "", "cloud-lightning"},
		{"100", "晴", "sun"}, {"", "晴转多云", "cloud-sun"}, {"wmo-100", "雷雨伴冰雹", "cloud-lightning"},
		{"", "阵雨", "cloud-drizzle"}, {"", "雾霾", "cloud-fog"}, {"cloud-snow", "", "cloud-snow"},
		{"unknown", "未知", "cloud"},
	} {
		if got := weatherIcon(tc.code, tc.text); got != tc.icon {
			t.Errorf("weatherIcon(%q, %q) = %q, want %q", tc.code, tc.text, got, tc.icon)
		}
	}
}

func TestWeatherForecastMatchesPageAndKeepsPeakBeyondPreview(t *testing.T) {
	now := time.Date(2026, 12, 20, 22, 20, 0, 0, lifedata.ChinaLocation())
	var daily, hourly []any
	for i := -1; i <= 7; i++ {
		daily = append(daily, map[string]any{
			"date":            now.AddDate(0, 0, i).Format("2006-01-02"),
			"temperatureLow":  -4.5,
			"temperatureHigh": 2.5,
			"condition":       map[string]any{"text": "小雨", "icon": "wmo-61"},
		})
	}
	for i := -1; i < 26; i++ {
		if i == 3 {
			continue
		}
		hour := map[string]any{
			"at":          now.Truncate(time.Hour).Add(time.Duration(i+1) * time.Hour).Format(time.RFC3339),
			"temperature": -3.5,
		}
		switch i {
		case 0:
			hour["precipitationProbability"] = 0.0
		case 6:
			hour["temperature"] = -4.5
			hour["precipitationProbability"] = 95.0
			hour["precipitationAmount"] = 2.7
			hour["condition"] = map[string]any{"text": "小雨"}
		case 12:
			hour["precipitationProbability"] = 30.0
		}
		hourly = append(hourly, hour)
	}
	report := summarizeWeather("高新校区", map[string]any{
		"current": map[string]any{"source": "open-meteo", "temperature": -0.5, "feelsLike": -1.5},
		"hourly":  hourly,
		"daily":   daily,
	}, now)
	loc := report.location
	if len(loc.Daily) != 7 || loc.Daily[0].Label != "今天" || loc.Daily[6].Label != "周六" || loc.Daily[4].Icon != "cloud-rain" {
		t.Fatalf("daily forecast = %+v", loc.Daily)
	}
	if len(loc.Hourly) != 23 || loc.Hourly[3].Offset != 4 || loc.Hourly[22].Label != "22:00" ||
		loc.Hourly[0].PrecipitationProbability == nil || *loc.Hourly[0].PrecipitationProbability != 0 || loc.Hourly[1].PrecipitationProbability != nil {
		t.Fatalf("hourly forecast = %+v", loc.Hourly)
	}
	if loc.Current.ObservationText != "模型估算" || loc.HourlyNote != "05:00 小雨 降水概率最高 95% · 2.7 mm" {
		t.Fatalf("observation %q, peak %q", loc.Current.ObservationText, loc.HourlyNote)
	}
	text := strings.Join(report.lines(), "\n")
	for _, want := range []string{"0°（3° / -4°）", "体感 -1°", "23:00 -3°", loc.HourlyNote, "最低 05:00 -4°", "周四 -4°~3° 小雨"} {
		if !strings.Contains(text, want) || strings.Contains(text, "-0°") {
			t.Errorf("missing %q or negative zero in %q", want, text)
		}
	}
}

func TestWeatherPartialForecastRetainsSourceAlertAndGenuineZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("locationKey") == "ustc-main" {
			_, _ = fmt.Fprintf(w, `{"current":{"temperature":null},"fetchedAt":"2026-10-20T01:20:00Z","providers":["open-meteo"],
				"hourly":[{"at":%q,"temperature":0,"precipitationProbability":75,"precipitationAmount":1.2}],
				"alerts":[{"title":"测试提醒","level":"蓝色","content":"预警正文"}]}`, time.Now().Add(time.Hour).Format(time.RFC3339))
			return
		}
		_, _ = fmt.Fprint(w, `{"current":{"temperature":0,"source":"amap","observedAt":"2026-10-20T01:10:00Z","feelsLike":0},"providers":["amap"],"fetchedAt":"2026-10-20T01:25:00Z"}`)
	}))
	defer server.Close()
	h := Handler{Life: life.NewClient(server.URL, server.Client())}
	reply, ok := h.HandleResponse(t.Context(), Input{Text: "天气"})
	if !ok || reply.Image == nil || reply.Image.Weather == nil || len(reply.Image.Weather.Locations) != 2 {
		t.Fatalf("both campuses should survive: %#v", reply.Image)
	}
	card := reply.Image.Weather
	main, high := card.Locations[0], card.Locations[1]
	if card.Meta != "" || !strings.Contains(main.Meta, "09:20 · Open-Meteo") || !strings.Contains(high.Meta, "09:25 · 高德天气") {
		t.Fatalf("shared %q, main %q, high %q", card.Meta, main.Meta, high.Meta)
	}
	if main.Current.Temperature != nil || main.Current.Icon != "" || len(main.Hourly) != 1 ||
		!strings.Contains(main.HourlyNote, "0° 降水75% · 1.2 mm") || len(main.Alerts) != 1 || main.Alerts[0] != "测试提醒（蓝色）\n预警正文" {
		t.Errorf("missing observation: %+v", main)
	}
	if high.Current.Temperature == nil || *high.Current.Temperature != 0 || high.Current.ObservationText != "09:10 实测" || high.Current.FeelsLikeText != "体感 0°" {
		t.Errorf("actual observation: %+v", high.Current)
	}
	if !strings.Contains(reply.Image.AltText, "预警正文") || strings.Count(reply.Image.AltText, "75%") != 1 {
		t.Errorf("weather summary: %q", reply.Image.AltText)
	}
}
