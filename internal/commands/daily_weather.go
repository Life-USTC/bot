package commands

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/notify"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
	"github.com/Life-USTC/Bot/internal/weather"
	"github.com/Life-USTC/client-core/server/openapi"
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

func (c dailyWeatherChange) apply(settings *life.WeatherReminders) {
	if c.hasCampus {
		campus := c.campus
		if campus == weather.Both {
			campus = "both"
		}
		settings.DailyCampus = openapi.WeatherReminderSchemaDailyCampus(campus)
	}
	if c.clock != "" {
		settings.DailyTime = c.clock
	}
}

func dailyCampus(settings life.WeatherReminders) string {
	if settings.DailyCampus == "both" {
		return weather.Name(weather.Both)
	}
	return weather.Name(string(settings.DailyCampus))
}

func weatherChannel(enabled, qq bool) string {
	switch {
	case !enabled:
		return "关"
	case qq:
		return "站内和 QQ"
	default:
		return "仅站内"
	}
}

func formatDailyWeather(settings life.WeatherReminders) string {
	return fmt.Sprintf("每日天气：%s（%s %s）", weatherChannel(settings.DailyEnabled, settings.DailyQQ), dailyCampus(settings), settings.DailyTime)
}

func formatRainSettings(settings life.WeatherReminders) string {
	return fmt.Sprintf("降雨提醒：%s（%s，按高德实况）", weatherChannel(settings.RainEnabled, settings.RainQQ), weather.Name(string(settings.RainCampus)))
}

var errWeatherGrant = errors.New("请发「登录」授权管理平台提醒。")

type weatherBinding struct {
	settings life.WeatherReminders
	user     reminderBinding
	token    string
}

func (h Handler) readWeather(ctx context.Context, id store.Identity, write, mirror bool) (weatherBinding, error) {
	var out weatherBinding
	if h.Store == nil || h.Auth == nil || h.Life == nil || !store.IsDirectConversation(id) {
		return out, errWeatherGrant
	}
	cred, err := h.Store.Credential(ctx, id)
	if err != nil {
		return out, err
	}
	if cred == nil || cred.ClientID == "" || !notify.CanReadPreferences(cred.Scope) || (write && !notify.CanWritePreferences(cred.Scope)) || (mirror && !notify.HasWorkspaceNotifications(cred.Scope)) {
		return out, errWeatherGrant
	}
	out.user = reminderBinding{id: id, clientID: cred.ClientID}
	token, err := h.accessToken(ctx, id)
	if err != nil {
		return out, err
	}
	out.settings, out.token, err = auth.WithRefreshToken(ctx, h.Auth, id, token, func(access string) (life.WeatherReminders, error) {
		return h.Life.WeatherReminders(ctx, access)
	})
	if err != nil {
		return out, err
	}
	return out, out.user.check(ctx, h.Store)
}

func (h Handler) writeWeather(ctx context.Context, b weatherBinding, next life.WeatherReminders) (life.WeatherReminders, error) {
	if h.execution != nil && h.execution.preparedReceipt != nil {
		receipt := h.execution.preparedReceipt
		if receipt.WeatherClientID != b.user.clientID || receipt.WeatherVersion != b.settings.Version {
			return life.WeatherReminders{}, store.ErrNotificationSettingsChanged
		}
	}
	if next == b.settings {
		return next, nil
	}
	return auth.WithRefresh(ctx, h.Auth, b.user.id, b.token, func(access string) (life.WeatherReminders, error) {
		if err := b.user.check(ctx, h.Store); err != nil {
			return life.WeatherReminders{}, err
		}
		return h.Life.SaveWeatherReminders(ctx, access, next)
	})
}

func (h Handler) weatherReply(ctx context.Context, ident store.Identity, args []string) string {
	if !notifyArgsAcceptable(args) {
		return h.invalidInput("请检查时间和校区，例如「开高新天气提醒 7:30」。")
	}
	write := len(args) > 1 && firstArgIn(args[1:], "on", "off")
	enable := write && args[1] == "on"
	bound, err := h.readWeather(ctx, ident, write, enable)
	if err != nil {
		return h.channelError(err)
	}
	next := bound.settings
	daily := args[0] == "weather"
	op := "rain_settings"
	if daily {
		op = "daily_weather_settings"
		if write {
			change, _ := parseDailyWeather(args)
			change.apply(&next)
			next.DailyEnabled, next.DailyQQ = enable, enable
		}
	} else if write {
		if len(args) == 3 && enable {
			key, _ := weatherLocationFilter(args[2:])
			next.RainCampus = openapi.WeatherReminderSchemaRainCampus(key)
		}
		next.RainEnabled, next.RainQQ = enable, enable
	}
	if write {
		next, err = h.writeWeather(ctx, bound, next)
		if err != nil {
			return h.channelError(err)
		}
	}
	h.markData(map[string]any{"operation": op, "source": "platform", "settings": next})
	if !write {
		if !daily {
			status := weatherChannel(next.RainEnabled, next.RainQQ)
			action := "开降雨提醒"
			if next.RainQQ {
				action = "关降雨提醒"
			}
			return fmt.Sprintf("%s降雨提醒：%s。发「%s」。", weather.Name(string(next.RainCampus)), status, action)
		}
		action := "开天气提醒"
		if next.DailyQQ {
			action = "关天气提醒"
		}
		return fmt.Sprintf("%s %s 天气：%s。发「%s」。", dailyCampus(next), next.DailyTime, weatherChannel(next.DailyEnabled, next.DailyQQ), action)
	}
	if daily {
		if !enable {
			return "已关闭每日天气，站内和 QQ 都不再提醒。"
		}
		return fmt.Sprintf("已开启每日天气，%s 发%s预报到站内和 QQ。", next.DailyTime, dailyCampus(next))
	}
	if !enable {
		return "已关闭降雨提醒，站内和 QQ 都不再提醒。"
	}
	return "已开启" + weather.Name(string(next.RainCampus)) + "降雨提醒，雨起雨停时发到站内和 QQ。"
}
