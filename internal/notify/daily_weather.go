package notify

import (
	"context"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/weather"
)

// Cache misses as well as successes within one tick. The rain and forecast
// subscriptions use the same public request but different eligibility rules.
type weatherBatch map[string]map[string]any

func freshWeatherSnapshot(snapshot map[string]any, key string, now time.Time) (time.Time, bool) {
	fetched, err := time.Parse(time.RFC3339, lifedata.FirstString(snapshot, "fetchedAt"))
	return fetched, err == nil && !fetched.After(now) && now.Sub(fetched) < 15*time.Minute &&
		lifedata.NestedString(snapshot, "location", "key") == key
}

func (p *Poller) weatherSnapshot(ctx context.Context, batch weatherBatch, key string) map[string]any {
	if snapshot, ok := batch[key]; ok {
		return snapshot
	}
	snapshot, err := p.Life.Weather(ctx, key)
	if err != nil {
		p.logf("poll campus weather failed: %v", err)
		snapshot = nil
	}
	batch[key] = snapshot
	return snapshot
}

func (p *Poller) pollDailyWeather(ctx context.Context, batch weatherBatch) {
	if p.Store == nil || p.Life == nil {
		return
	}
	due, err := p.Store.DueDailyWeather(ctx, p.now())
	if err != nil {
		p.logf("list due daily weather failed: %v", err)
		return
	}
	if len(due) == 0 {
		return
	}
	for _, sub := range due {
		for _, key := range weather.Keys(sub.Campus) {
			p.weatherSnapshot(ctx, batch, key)
		}
	}
	// A stale cache entry or a response for the wrong campus is not today's
	// weather. Wait for a fresh read if no requested campus has usable data.
	now := p.now()
	for key, snapshot := range batch {
		if _, ok := freshWeatherSnapshot(snapshot, key, now); !ok {
			batch[key] = nil
		}
	}
	type forecastMessage struct {
		card  *message.Attachment
		brief string
	}
	cards := make(map[string]forecastMessage)
	for _, sub := range due {
		if ctx.Err() != nil {
			return
		}
		msg, built := cards[sub.Campus]
		if !built {
			forecast := weather.Build(sub.Campus, batch, now)
			if image := forecast.Image; image != nil {
				msg.brief = weather.Brief(image.Weather)
				payload, err := responses.EncodeImageIntent(image)
				if err != nil {
					p.logf("encode daily weather failed: %v", err)
				} else {
					msg.card = &message.Attachment{MIMEType: "image/png", AltText: image.AltText, RenderPayload: payload}
				}
			}
			cards[sub.Campus] = msg
		}
		if msg.card == nil {
			continue
		}
		part := message.ContentPart{Attachment: msg.card}
		// QQ guild DMs cannot upload rich media. Keep their link on the weather page.
		if sub.Identity.Platform == "qqbot" && sub.Identity.ConversationType == "guild_private" {
			part = message.ContentPart{Text: msg.brief + "\n" + p.Life.WebURL("/catalog/weather")}
		}
		if err := p.Store.EnqueueDailyWeather(ctx, sub, part, p.now()); err != nil {
			p.logf("enqueue daily weather failed: %v", err)
		}
	}
}
