package weather

import (
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
)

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
	if loc.Current.ObservationText != "" || loc.HourlyNote != "05:00 小雨 降水概率峰值 95% · 2.7 mm" {
		t.Fatalf("observation %q, peak %q", loc.Current.ObservationText, loc.HourlyNote)
	}
	text := strings.Join(report.lines(), "\n")
	for _, word := range []string{"模型估算", "最高", "最低", "实测"} {
		if strings.Contains(text, word) {
			t.Errorf("unexpected %s in %q", word, text)
		}
	}
	for _, want := range []string{"0°（-4°~3°）", "体感 -1°", "23:00 -3°", loc.HourlyNote, "05:00 -4°", "周四 -4°~3° 小雨"} {
		if !strings.Contains(text, want) || strings.Contains(text, "-0°") {
			t.Errorf("missing %q or negative zero in %q", want, text)
		}
	}
}
