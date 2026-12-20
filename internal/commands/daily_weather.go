package commands

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
	"github.com/Life-USTC/Bot/internal/weather"
)

var (
	dailyWeatherSwitch = regexp.MustCompile(`^(开|开启|打开|关|关闭|取消)(?:每日|每天)?(本部|高新|高新校区|双校区)?天气(?:提醒|通知)$`)
	dailyWeatherPhrase = regexp.MustCompile(`^(?:每天|每日)(?:早上)?\s*` + reminderClockPattern + `\s*(?:给我发|发给我|发|提醒我看?|(?:给我)?推送)\s*(?:(本部|高新|高新校区|双校区)的?)?天气(?:预报)?$`)
	dailyWeatherClock  = regexp.MustCompile("^" + reminderClockPattern + "$")
)

// Match the entire instruction. In particular, do not turn an arbitrary
// recurring reminder containing the word 天气 into a forecast subscription.
func dailyWeatherShortcut(raw string, fields []string) []string {
	if len(fields) == 0 {
		return nil
	}
	switch fields[0] {
	case "天气提醒", "每日天气", "每日天气提醒":
		return append([]string{"weather"}, fields[1:]...)
	}
	if m := dailyWeatherSwitch.FindStringSubmatch(fields[0]); m != nil {
		if m[1] == "取消" {
			m[1] = "关"
		}
		args := []string{"weather", m[1]}
		if m[2] != "" {
			args = append(args, m[2])
		}
		return append(args, fields[1:]...)
	}
	if m := dailyWeatherPhrase.FindStringSubmatch(textutil.PlainDigits(raw)); m != nil {
		args := []string{"weather", "on", reminderClock(m[1], m[2], m[3])}
		if m[4] != "" {
			args = append(args, m[4])
		}
		return args
	}
	return nil
}

type dailyWeatherChange struct {
	campus    string
	hasCampus bool
	clock     string
}

func parseDailyWeather(args []string) (dailyWeatherChange, bool) {
	var change dailyWeatherChange
	if len(args) == 1 || len(args) == 2 && firstArgIn(args[1:], "status", "off") {
		return change, true
	}
	if len(args) < 2 || len(args) > 4 || args[1] != "on" {
		return change, false
	}
	for _, v := range args[2:] {
		if m := dailyWeatherClock.FindStringSubmatch(textutil.PlainDigits(v)); m != nil {
			if change.clock != "" {
				return change, false
			}
			change.clock = reminderClock(m[1], m[2], m[3])
			if _, err := time.Parse("15:04", change.clock); err != nil {
				return change, false
			}
			continue
		}
		if change.hasCampus {
			return change, false
		}
		if normToken(v) == "both" || v == "双校区" {
			change.campus = weather.Both
		} else {
			key, ok := weatherLocationFilter([]string{v})
			if !ok {
				return change, false
			}
			change.campus = key
		}
		change.hasCampus = true
	}
	return change, true
}

func (c dailyWeatherChange) apply(settings *store.DailyWeatherSettings) {
	if c.hasCampus {
		settings.Campus = c.campus
	}
	if c.clock != "" {
		settings.TimeOfDay = c.clock
	}
}

func formatDailyWeather(settings store.DailyWeatherSettings) string {
	if !settings.Enabled {
		return fmt.Sprintf("每日天气：关（%s %s），发「开天气提醒」开启。", weather.Name(settings.Campus), settings.TimeOfDay)
	}
	return "每日天气：" + weather.Name(settings.Campus) + " " + settings.TimeOfDay + "，发「关天气提醒」关闭。"
}

func (h Handler) dailyWeatherReply(ctx context.Context, ident store.Identity, args []string) string {
	change, valid := parseDailyWeather(args)
	if !valid {
		return h.invalidInput("时间或校区有误，试试「开高新天气提醒 7:30」。")
	}
	settings, err := h.Store.DailyWeatherSettings(ctx, ident)
	if err != nil {
		return h.commandError("每日天气设置查不到。", err)
	}
	if len(args) > 1 && firstArgIn(args[1:], "on", "off") {
		settings.Identity = ident
		settings.Enabled = args[1] == "on"
		change.apply(&settings)
		settings, err = h.Store.SaveDailyWeatherSettings(ctx, settings, time.Now())
		if err != nil {
			return h.commandError("每日天气设置保存失败。", err)
		}
	}
	h.markData(map[string]any{"operation": "daily_weather_settings", "settings": settings})
	if len(args) == 1 || args[1] == "status" {
		return formatDailyWeather(settings)
	}
	if !settings.Enabled {
		return "已关闭每日天气提醒。"
	}
	return fmt.Sprintf("已开启每日天气，每天 %s 发送%s天气。", settings.TimeOfDay, weather.Name(settings.Campus))
}
