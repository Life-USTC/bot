package commands

import (
	"context"
	"errors"
	"fmt"
	"math"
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
		outcome.Response.Image = responses.NewWeatherCardImage(card, textutil.PlainMonospace(text))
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
	card := &responses.WeatherCard{}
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
		lines = append(lines, report.lines()...)
		card.Locations = append(card.Locations, report.location)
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
	// Share the footer only if it describes every campus on the card.
	if len(card.Locations) == 1 || (len(card.Locations) == 2 && card.Locations[0].Meta == card.Locations[1].Meta) {
		card.Meta = card.Locations[0].Meta
		for i := range card.Locations {
			card.Locations[i].Meta = ""
		}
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
			retry := location.name + "暂时查不到天气，稍后可发「" + strings.TrimSuffix(location.name, "校区") + "天气」重试"
			lines = append(lines, "", retry)
			card.Notice = textutil.JoinNonEmpty("\n", card.Notice, retry)
		}
		result["unavailableLocations"] = keys
	}
	h.markData(result)
	return textutil.MonospaceDigits(strings.Join(lines, "\n")), card
}

func weatherFloat(m map[string]any, key string) (float64, bool) {
	value, ok := m[key].(float64)
	return value, ok
}

// Match Math.round on the weather page, including ties below zero.
func weatherTemperature(value float64) string {
	return fmt.Sprintf("%d°", int(math.Floor(value+0.5)))
}

type campusWeather struct {
	location   responses.WeatherCardLocation
	hourlyText []string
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
	return c.Temperature != nil || c.FeelsLikeText != "" || (c.ConditionText != "" && c.ConditionText != "未知") ||
		c.HumidityText != "" || c.WindText != "" ||
		len(loc.Hourly)+len(loc.Daily)+len(loc.Alerts) > 0
}

func summarizeWeather(name string, snapshot map[string]any, now time.Time) campusWeather {
	var report campusWeather
	location := &report.location
	location.Name = name
	current := weatherMap(snapshot, "current")
	location.Meta = weatherMeta(snapshot, now)
	observed, observedOK := lifedata.ParseAPITime(lifedata.FirstString(current, "observedAt"))
	switch lifedata.FirstString(current, "source") {
	case "open-meteo":
		location.Current.ObservationText = "模型估算"
	case "amap":
		location.Current.ObservationText = "实测"
		if observedOK {
			location.Current.ObservationText = observed.In(lifedata.ChinaLocation()).Format("15:04") + " 实测"
		}
	}
	if !observedOK {
		observed, observedOK = lifedata.ParseAPITime(lifedata.FirstString(snapshot, "fetchedAt"))
	}
	if observedOK && !observed.IsZero() && !sameCalendarDate(observed, now) {
		location.Name += " · " + observed.In(lifedata.ChinaLocation()).Format("2006-01-02")
	}
	if temp, ok := weatherFloat(current, "temperature"); ok {
		location.Current.Temperature = &temp
	}
	if feels, ok := weatherFloat(current, "feelsLike"); ok {
		location.Current.FeelsLikeText = "体感 " + weatherTemperature(feels)
	}
	location.Current.ConditionText, location.Current.Icon = weatherCondition(current)
	if humidity := lifedata.FirstString(current, "humidity"); humidity != "" {
		location.Current.HumidityText = humidity + "%"
	}
	windDirection := lifedata.FirstString(current, "windDirection")
	windSpeed := lifedata.FirstString(current, "windSpeed")
	if windDirection != "" && windSpeed != "" {
		location.Current.WindText = windDirection + "风 " + windSpeed + " 级"
	}

	report.addHourly(weatherList(snapshot, "hourly"), now)
	today := dateAtMidnight(now)
	for _, day := range weatherList(snapshot, "daily") {
		date, ok := lifedata.ParseAPITime(lifedata.FirstString(day, "date"))
		low, lowOK := weatherFloat(day, "temperatureLow")
		high, highOK := weatherFloat(day, "temperatureHigh")
		if !ok || date.Before(today) || !lowOK || !highOK || high < low {
			continue
		}
		date = date.In(lifedata.ChinaLocation())
		label := chineseWeekday(date)
		if sameCalendarDate(date, now) {
			label = "今天"
			location.Current.Low, location.Current.High = low, high
			location.Current.HasRange = true
		}
		condition, icon := weatherCondition(day)
		location.Daily = append(location.Daily, responses.WeatherCardDayPoint{
			Label: label, Low: low, High: high, ConditionText: condition, Icon: icon,
		})
		if len(location.Daily) == 7 {
			break
		}
	}
	location.Alerts = weatherAlerts(snapshot)
	return report
}

func weatherCondition(record map[string]any) (text, icon string) {
	text = lifedata.NestedString(record, "condition", "text")
	icon = lifedata.NestedString(record, "condition", "icon")
	if (icon == "" || icon == "unknown") && (text == "" || text == "未知") {
		return text, ""
	}
	return text, weatherIcon(icon, text)
}

func (report *campusWeather) addHourly(hours []map[string]any, now time.Time) {
	loc := &report.location
	var start time.Time
	var peak float64
	peakIndex := -1
	for _, hour := range hours {
		at, ok := lifedata.ParseAPITime(lifedata.FirstString(hour, "at"))
		temp, known := weatherFloat(hour, "temperature")
		if !ok || !known || at.Before(now) || at.After(now.Add(24*time.Hour)) {
			continue
		}
		if start.IsZero() {
			start = at
		}
		offset := int(at.Sub(start).Round(time.Hour) / time.Hour)
		if n := len(loc.Hourly); offset >= 24 || n > 0 && offset <= loc.Hourly[n-1].Offset {
			continue
		}
		label := at.In(lifedata.ChinaLocation()).Format("15:04")
		condition := lifedata.NestedString(hour, "condition", "text")
		point := responses.WeatherCardHourPoint{Label: label, Offset: offset, Temperature: temp}
		part := textutil.JoinNonEmpty(" ", label, condition, weatherTemperature(temp))
		if probability, ok := weatherFloat(hour, "precipitationProbability"); ok && probability >= 0 && probability <= 100 {
			point.PrecipitationProbability = &probability
			if probability > 0 {
				amountText := ""
				if amount, ok := weatherFloat(hour, "precipitationAmount"); ok && amount > 0 {
					amountText = fmt.Sprintf(" · %g mm", amount)
				}
				part += fmt.Sprintf(" 降水%g%%", probability) + amountText
				if probability > peak {
					peak, peakIndex = probability, len(loc.Hourly)
					loc.HourlyNote = textutil.JoinNonEmpty(" ", label, condition, fmt.Sprintf("降水概率最高 %g%%", peak)) + amountText
				}
			}
		}
		loc.Hourly = append(loc.Hourly, point)
		if len(report.hourlyText) < 4 {
			report.hourlyText = append(report.hourlyText, part)
		}
	}
	if len(loc.Hourly) == 1 {
		// One reading is more useful as a row than as an isolated dot.
		if chance := loc.Hourly[0].PrecipitationProbability; chance != nil && *chance == 0 {
			report.hourlyText[0] += " 降水0%"
		}
		loc.HourlyNote = report.hourlyText[0]
	} else if peakIndex >= len(report.hourlyText) {
		report.hourlyText = append(report.hourlyText, loc.HourlyNote)
	}
}

func (report campusWeather) lines() []string {
	location := report.location
	current := location.Current
	temperature := "气温暂无数据"
	condition := current.ConditionText
	if current.Temperature != nil {
		temperature = weatherTemperature(*current.Temperature)
	} else if condition == "未知" {
		condition = ""
	}
	line := textutil.JoinNonEmpty(" ", temperature, condition)
	if current.HasRange {
		line += fmt.Sprintf("（%s / %s）", weatherTemperature(current.High), weatherTemperature(current.Low))
	}
	lines := []string{location.Name + "：", line}
	for _, alert := range location.Alerts {
		lines = append(lines, "预警："+alert)
	}
	details := []string{}
	if current.FeelsLikeText != "" {
		details = append(details, current.FeelsLikeText)
	}
	if current.HumidityText != "" {
		details = append(details, "湿度 "+current.HumidityText)
	}
	if current.WindText != "" {
		details = append(details, current.WindText)
	}
	if current.ObservationText != "" {
		details = append(details, current.ObservationText)
	}
	if len(details) > 0 {
		lines = append(lines, strings.Join(details, " · "))
	}
	if len(report.hourlyText) > 0 {
		lines = append(lines, "逐小时："+strings.Join(report.hourlyText, "、"))
	}
	if len(location.Hourly) > 4 {
		low, high := location.Hourly[0], location.Hourly[0]
		for _, point := range location.Hourly[1:] {
			if point.Temperature < low.Temperature {
				low = point
			}
			if point.Temperature > high.Temperature {
				high = point
			}
		}
		if weatherTemperature(low.Temperature) != weatherTemperature(high.Temperature) {
			lines = append(lines, fmt.Sprintf("逐小时最低 %s %s · 最高 %s %s",
				low.Label, weatherTemperature(low.Temperature), high.Label, weatherTemperature(high.Temperature)))
		}
	}
	var daily []string
	for _, day := range location.Daily {
		daily = append(daily, textutil.JoinNonEmpty(" ", day.Label, weatherTemperature(day.Low)+"~"+weatherTemperature(day.High), day.ConditionText))
	}
	if len(daily) > 0 {
		lines = append(lines, "每日："+strings.Join(daily, "、"))
	}
	if location.Meta != "" {
		lines = append(lines, location.Meta)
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
		alerts = append(alerts, textutil.JoinNonEmpty("\n", title, lifedata.FirstString(alert, "content")))
	}
	return alerts
}

func weatherMeta(snapshot map[string]any, now time.Time) string {
	var meta []string
	if fetched, ok := lifedata.ParseAPITime(lifedata.FirstString(snapshot, "fetchedAt")); ok && !fetched.IsZero() {
		layout := "15:04"
		if !sameCalendarDate(fetched, now) {
			layout = "2006-01-02 15:04"
		}
		meta = append(meta, "更新于 "+fetched.In(lifedata.ChinaLocation()).Format(layout))
	}
	items, _ := snapshot["providers"].([]any)
	var providers []string
	for _, item := range items {
		switch item {
		case "amap":
			providers = append(providers, "高德天气")
		case "open-meteo":
			providers = append(providers, "Open-Meteo")
		}
	}
	if len(providers) > 0 {
		meta = append(meta, strings.Join(providers, "、"))
	}
	return strings.Join(meta, " · ")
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
