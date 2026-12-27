package life

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/Life-USTC/client-core/server/openapi"
)

// A version of zero identifies an untouched server default. Only an explicitly
// granted client receives these fields on the delivery endpoint.
type QQPreference struct {
	Channel      string     `json:"channel"`
	Categories   []string   `json:"categories"`
	Version      int32      `json:"version"`
	ChangesSince *time.Time `json:"changesSince"`
}

func (p QQPreference) valid() bool {
	if p.Channel != "qq" || p.Categories == nil || p.Version < 0 || (p.ChangesSince != nil) != slices.Contains(p.Categories, "changes") {
		return false
	}
	if p.ChangesSince != nil && (p.Version == 0 || p.ChangesSince.IsZero()) {
		return false
	}
	for i, kind := range p.Categories {
		if !openapi.NotificationCategory(kind).Valid() || slices.Contains(p.Categories[:i], kind) {
			return false
		}
	}
	return p.Version != 0 || !slices.Contains(p.Categories, "recurring")
}

var errChannelPreference = errors.New("invalid notification preference")

func validateQQMetadata(body []byte) error {
	var meta struct {
		Preference json.RawMessage `json:"preference"`
		Next       json.RawMessage `json:"nextReminderAt"`
	}
	if json.Unmarshal(body, &meta) != nil || meta.Preference == nil || meta.Next == nil {
		return errChannelPreference
	}
	if string(meta.Preference) != "null" {
		var fields struct {
			Version *int32 `json:"version"`
		}
		var p QQPreference
		if json.Unmarshal(meta.Preference, &fields) != nil || fields.Version == nil || json.Unmarshal(meta.Preference, &p) != nil || !p.valid() {
			return errChannelPreference
		}
	}
	return nil
}

func (c *Client) QQPreference(ctx context.Context, token string) (QQPreference, error) {
	resp, err := c.Typed(ctx, token).GetNotificationPreferences(ctx)
	var result struct {
		Channels []QQPreference `json:"channels"`
	}
	requireVersion := func(body []byte) error {
		var raw struct {
			Channels []struct {
				Channel string `json:"channel"`
				Version *int32 `json:"version"`
			} `json:"channels"`
		}
		if json.Unmarshal(body, &raw) != nil {
			return errChannelPreference
		}
		count := 0
		for _, entry := range raw.Channels {
			if entry.Channel == "qq" && entry.Version != nil {
				count++
			}
		}
		if count != 1 {
			return errChannelPreference
		}
		return nil
	}
	if _, err = typedJSONWithStage[openapi.NotificationPreferencesSchema](resp, err, "GetNotificationPreferences", &result, requireVersion); err != nil {
		return QQPreference{}, err
	}
	for _, p := range result.Channels {
		if p.Channel == "qq" && p.valid() {
			return p, nil
		}
	}
	return QQPreference{}, errChannelPreference
}

// RequestActivity controls usage attribution for the request.
type RequestActivity uint8

const (
	InteractiveActivity RequestActivity = iota
	BackgroundActivity
)

// SaveQQPreference replaces just the QQ channel at the version just read.
// The old consent time is accepted only on the first import.
func (c *Client) SaveQQPreference(ctx context.Context, token string, version int32, categories []string, legacySince *time.Time, activity RequestActivity) (QQPreference, error) {
	input := openapi.NotificationPreferenceInput{Channel: openapi.Qq, Categories: make([]openapi.NotificationCategory, len(categories)), Version: version, LegacyChangesSince: legacySince}
	for i, kind := range categories {
		input.Categories[i] = openapi.NotificationCategory(kind)
	}
	resp, err := c.Typed(ctx, token).SetNotificationPreference(ctx, input, func(_ context.Context, r *http.Request) error {
		if activity == BackgroundActivity {
			r.Header.Set("X-Life-Activity", "background")
		}
		return nil
	})
	var result QQPreference
	if err = typedJSON[openapi.NotificationPreferenceSchema](resp, err, "SetNotificationPreference", &result); err != nil {
		return QQPreference{}, err
	}
	if !result.valid() || result.Version != version+1 || len(result.Categories) != len(categories) {
		return QQPreference{}, errChannelPreference
	}
	for _, category := range result.Categories {
		if !slices.Contains(categories, category) {
			return QQPreference{}, errChannelPreference
		}
	}
	return result, nil
}
