package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

type weatherLocationSpec struct {
	key  string
	name string
}

var weatherLocations = []weatherLocationSpec{
	{key: "ustc-main", name: "本部"},
	{key: "ustc-gaoxin", name: "高新校区"},
}

func weatherLocationFilter(args []string) (string, bool) {
	if len(args) != 1 {
		return "", len(args) == 0
	}
	switch normToken(args[0]) {
	case "本部", "主校区", "main":
		return "ustc-main", true
	case "高新", "高新校区", "高新区", "高新园区", "gaoxin", "gx":
		return "ustc-gaoxin", true
	}
	return "", false
}

func weatherInput(args []string) bool {
	if !hasArgs(args) || firstArgIsHelp(args) {
		return true
	}
	_, ok := weatherLocationFilter(args)
	return ok
}

func (h Handler) weather(ctx context.Context, args []string) string {
	text, _ := h.weatherReport(ctx, args)
	return text
}

func weatherExecutor(h Handler, ctx context.Context, _ store.Identity, inv Invocation) CapabilityOutcome {
	if h.execution == nil {
		h.execution = &capabilityExecutionState{}
	}
	text, card := h.weatherReport(ctx, inv.Args)
	outcome := outcomeFromResponse(h, Response{Text: text, Kind: inv.Name})
	if outcome.Status == CapabilityOutcomeSuccess {
		if card != nil {
			outcome.Response.Image = responses.NewWeatherCardImage(card, textutil.PlainMonospace(text))
		} else {
			outcome.Response.Image = richTextImage("weather", "天气", text)
		}
	}
	return outcome
}

func (h Handler) weatherReport(ctx context.Context, args []string) (string, *responses.WeatherCard) {
	filter, ok := weatherLocationFilter(args)
	if !ok {
		return h.invalidInput("想查哪个校区？例如：天气 高新"), nil
	}
	lines := []string{"天气："}
	now := time.Now().In(lifedata.ChinaLocation())
	allTemperaturesKnown := true
	card := &responses.WeatherCard{}
	latestFetched := ""
	providers := []string{}
	data := make(map[string]any)
	var unavailable []weatherLocationSpec
	var firstErr error
	for _, location := range weatherLocations {
		if filter != "" && location.key != filter {
			continue
		}
		if err := ctx.Err(); err != nil {
			return h.commandError("天气查不到：", err), nil
		}
		snapshot, err := h.Life.Weather(ctx, location.key)
		if err != nil {
			if filter != "" || requiresAuthorization(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return h.commandError("天气查不到：", err), nil
			}
			if firstErr == nil {
				firstErr = err
			}
			unavailable = append(unavailable, location)
			continue
		}
		// The generated API type gives missing timestamps a zero value. Drop
		// them from both the display and the model's local snapshot.
		clearZeroWeatherTime(snapshot, "fetchedAt")
		clearZeroWeatherTime(weatherMap(snapshot, "current"), "observedAt")
		report := summarizeWeather(location.name, snapshot, now)
		if !report.hasData() {
			unavailable = append(unavailable, location)
			continue
		}
		data[location.key] = snapshot
		lines = append(lines, "")
		allTemperaturesKnown = allTemperaturesKnown && report.hasTemperature
		lines = append(lines, report.lines()...)
		card.Locations = append(card.Locations, report.location)
		if fetched := lifedata.FirstString(snapshot, "fetchedAt"); fetched != "" {
			if latestFetched == "" {
				latestFetched = fetched
			} else if next, nextOK := lifedata.ParseAPITime(fetched); nextOK {
				if current, currentOK := lifedata.ParseAPITime(latestFetched); !currentOK || next.After(current) {
					latestFetched = fetched
				}
			}
		}
		for _, provider := range weatherProviders(snapshot) {
			if !containsString(providers, provider) {
				providers = append(providers, provider)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return h.commandError("天气查不到：", err), nil
	}
	if len(data) == 0 {
		if firstErr == nil {
			return h.failed("暂无可用天气数据。请稍后再查。"), nil
		}
		return h.commandError("天气查不到：", firstErr), nil
	}
	meta := []string{}
	if parsed, ok := lifedata.ParseAPITime(latestFetched); ok {
		layout := "15:04"
		if !sameCalendarDate(parsed, now) {
			layout = "2006-01-02 15:04"
		}
		meta = append(meta, "更新于 "+parsed.In(lifedata.ChinaLocation()).Format(layout))
	}
	if len(providers) > 0 {
		meta = append(meta, "数据来源："+strings.Join(providers, "、"))
	}
	if len(meta) > 0 {
		lines = append(lines, "", strings.Join(meta, " · "))
		card.Meta = strings.Join(meta, " · ")
	}
	result := map[string]any{
		"operation": "weather",
		"locations": data,
		"filter":    filter,
	}
	if len(unavailable) > 0 {
		// Lead with the available forecast and alerts. Keep failed lookups
		// separate from snapshots with a missing current temperature.
		keys := make([]string, 0, len(unavailable))
		for _, location := range unavailable {
			keys = append(keys, location.key)
			lines = append(lines, "", location.name+"：", "暂时查不到天气", "稍后可发「天气 "+location.name+"」重试")
		}
		result["unavailableLocations"] = keys
	}
	h.markData(result)
	if !allTemperaturesKnown || len(unavailable) > 0 {
		card = nil
	}
	return textutil.MonospaceDigits(strings.Join(lines, "\n")), card
}

func weatherFloat(m map[string]any, key string) (float64, bool) {
	value, ok := m[key].(float64)
	return value, ok
}

// Read the snapshot once for the card and its text equivalent. The renderer
// needs a number for every current temperature, including a real zero.
type campusWeather struct {
	location       responses.WeatherCardLocation
	hasTemperature bool
	hourlyText     []string
}

func clearZeroWeatherTime(record map[string]any, key string) {
	if stamp, ok := lifedata.ParseAPITime(lifedata.FirstString(record, key)); ok && stamp.IsZero() {
		delete(record, key)
	}
}

// A zero temperature is a measurement. A forecast or alert can also be
// useful without a current temperature. Empty provider metadata is not.
func (report campusWeather) hasData() bool {
	loc := report.location
	c := loc.Current
	return report.hasTemperature || (c.ConditionText != "" && c.ConditionText != "未知") ||
		c.HumidityText != "" || c.WindText != "" ||
		len(loc.Hourly)+len(loc.Daily)+len(loc.Alerts) > 0
}

func summarizeWeather(name string, snapshot map[string]any, now time.Time) campusWeather {
	var report campusWeather
	location := &report.location
	location.Name = name
	current := weatherMap(snapshot, "current")
	observed, ok := lifedata.ParseAPITime(lifedata.FirstString(current, "observedAt"))
	if !ok {
		observed, ok = lifedata.ParseAPITime(lifedata.FirstString(snapshot, "fetchedAt"))
	}
	if ok && !sameCalendarDate(observed, now) {
		location.Name += " · " + observed.In(lifedata.ChinaLocation()).Format("2006-01-02")
	}
	location.Current.Temperature, report.hasTemperature = weatherFloat(current, "temperature")
	location.Current.ConditionText = lifedata.NestedString(current, "condition", "text")
	location.Current.Icon = weatherIcon(lifedata.NestedString(current, "condition", "icon"), location.Current.ConditionText)
	if humidity := lifedata.FirstString(current, "humidity"); humidity != "" {
		location.Current.HumidityText = humidity + "%"
	}
	windDirection := lifedata.FirstString(current, "windDirection")
	windSpeed := lifedata.FirstString(current, "windSpeed")
	if windDirection != "" && windSpeed != "" {
		location.Current.WindText = windDirection + "风 " + windSpeed + " 级"
	}

	for _, hour := range weatherList(snapshot, "hourly") {
		at, ok := lifedata.ParseAPITime(lifedata.FirstString(hour, "at"))
		if !ok || at.Before(now) {
			continue
		}
		temperature, ok := weatherFloat(hour, "temperature")
		if !ok {
			continue
		}
		probability, _ := weatherFloat(hour, "precipitationProbability")
		label := at.In(lifedata.ChinaLocation()).Format("15:04")
		location.Hourly = append(location.Hourly, responses.WeatherCardHourPoint{
			Label:                    label,
			Temperature:              temperature,
			PrecipitationProbability: probability,
		})
		if len(report.hourlyText) < 4 {
			part := textutil.JoinNonEmpty(" ", label, lifedata.NestedString(hour, "condition", "text"), fmt.Sprintf("%.0f°", temperature))
			if probability > 0 {
				part += fmt.Sprintf(" 降水%.0f%%", probability)
			}
			report.hourlyText = append(report.hourlyText, part)
		}
		if len(location.Hourly) >= 24 {
			break
		}
	}

	for _, day := range weatherList(snapshot, "daily") {
		date, ok := lifedata.ParseAPITime(lifedata.FirstString(day, "date"))
		low, lowOK := weatherFloat(day, "temperatureLow")
		high, highOK := weatherFloat(day, "temperatureHigh")
		if !ok || !lowOK || !highOK {
			continue
		}
		date = date.In(lifedata.ChinaLocation())
		label := chineseWeekday(date)
		switch {
		case sameCalendarDate(date, now):
			label = "今天"
			location.Current.Low, location.Current.High = low, high
			location.Current.HasRange = true
		case sameCalendarDate(date, now.In(lifedata.ChinaLocation()).AddDate(0, 0, -1)):
			label = "昨天"
		}
		location.Daily = append(location.Daily, responses.WeatherCardDayPoint{
			Label:         label,
			Low:           low,
			High:          high,
			ConditionText: lifedata.NestedString(day, "condition", "text"),
		})
		if len(location.Daily) >= 4 {
			break
		}
	}
	location.Alerts = weatherAlerts(snapshot)
	return report
}

func (report campusWeather) lines() []string {
	location := report.location
	current := location.Current
	temperature := "气温暂无数据"
	condition := current.ConditionText
	if report.hasTemperature {
		temperature = fmt.Sprintf("%.0f°", current.Temperature)
	} else if condition == "未知" {
		condition = ""
	}
	line := textutil.JoinNonEmpty(" ", temperature, condition)
	if report.hasTemperature && current.HasRange {
		line += fmt.Sprintf("（%.0f° / %.0f°）", current.High, current.Low)
	}
	lines := []string{location.Name + "：", line}
	details := []string{}
	if current.HumidityText != "" {
		details = append(details, "湿度 "+current.HumidityText)
	}
	if current.WindText != "" {
		details = append(details, current.WindText)
	}
	if len(details) > 0 {
		lines = append(lines, strings.Join(details, " · "))
	}
	if len(report.hourlyText) > 0 {
		lines = append(lines, "逐小时："+strings.Join(report.hourlyText, "、"))
	}
	var daily []string
	for _, day := range location.Daily {
		daily = append(daily, textutil.JoinNonEmpty(" ", day.Label, fmt.Sprintf("%.0f°~%.0f°", day.Low, day.High), day.ConditionText))
	}
	if len(daily) > 0 {
		lines = append(lines, "每日："+strings.Join(daily, "、"))
	}
	for _, alert := range location.Alerts {
		lines = append(lines, "预警："+alert)
	}
	return lines
}

func weatherMap(m map[string]any, key string) map[string]any {
	child, _ := m[key].(map[string]any)
	return child
}

func weatherList(m map[string]any, key string) []map[string]any {
	items, _ := m[key].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if entry, ok := item.(map[string]any); ok {
			out = append(out, entry)
		}
	}
	return out
}

func weatherAlerts(snapshot map[string]any) []string {
	alerts := []string{}
	for _, alert := range weatherList(snapshot, "alerts") {
		title := lifedata.FirstString(alert, "title")
		if title == "" {
			continue
		}
		if level := lifedata.FirstString(alert, "level"); level != "" {
			title += "（" + level + "）"
		}
		alerts = append(alerts, title)
	}
	return alerts
}

func weatherProviders(snapshot map[string]any) []string {
	items, _ := snapshot["providers"].([]any)
	providers := make([]string, 0, len(items))
	for _, item := range items {
		if provider, ok := item.(string); ok && strings.TrimSpace(provider) != "" {
			providers = append(providers, strings.TrimSpace(provider))
		}
	}
	return providers
}

func chineseWeekday(t time.Time) string {
	names := [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	return names[t.Weekday()]
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
