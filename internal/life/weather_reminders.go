package life

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Life-USTC/client-core/server/openapi"
)

type WeatherReminders = openapi.WeatherReminderSchema

// Booleans default to false in generated models. An incomplete response must
// not silently switch off the other rule on the next read-modify-write.
func weatherReminderFields(body []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	for _, key := range []string{"version", "dailyEnabled", "dailyTime", "dailyCampus", "dailyQQ", "rainEnabled", "rainCampus", "rainQQ"} {
		if v := fields[key]; len(v) == 0 || string(v) == "null" {
			return errors.New("incomplete weather reminder preferences")
		}
	}
	return nil
}

func validWeatherReminders(r WeatherReminders) bool {
	t, err := time.Parse("15:04", r.DailyTime)
	return err == nil && t.Format("15:04") == r.DailyTime && r.Version >= 0 &&
		r.DailyCampus.Valid() && r.RainCampus.Valid() && (r.DailyEnabled || !r.DailyQQ) && (r.RainEnabled || !r.RainQQ)
}

func (c *Client) WeatherReminders(ctx context.Context, token string) (WeatherReminders, error) {
	resp, err := c.Typed(ctx, token).GetWeatherReminders(ctx)
	var result WeatherReminders
	if _, err = typedJSONWithStage[openapi.WeatherReminderSchema](resp, err, "GetWeatherReminders", &result, weatherReminderFields); err != nil {
		return WeatherReminders{}, err
	}
	if !validWeatherReminders(result) {
		return WeatherReminders{}, errors.New("invalid weather reminder preferences")
	}
	return result, nil
}

func (c *Client) SaveWeatherReminders(ctx context.Context, token string, input WeatherReminders) (WeatherReminders, error) {
	if !validWeatherReminders(input) {
		return WeatherReminders{}, errors.New("invalid weather reminder settings")
	}
	resp, err := c.Typed(ctx, token).SetWeatherReminders(ctx, input)
	var result WeatherReminders
	if _, err = typedJSONWithStage[openapi.WeatherReminderSchema](resp, err, "SetWeatherReminders", &result, weatherReminderFields); err != nil {
		return WeatherReminders{}, err
	}
	input.Version++
	if result != input {
		return WeatherReminders{}, errors.New("unconfirmed weather reminder change")
	}
	return result, nil
}
