// Package activity records message handling counts without storing message
// contents, platform event IDs, or user addresses.
package activity

import (
	"context"
	"sync"
	"time"
)

type Bucket struct {
	Hour     time.Time `json:"hour"`
	Platform string    `json:"platform"`
	Surface  string    `json:"surface"`
	Stage    string    `json:"stage"`
	Feature  string    `json:"feature,omitempty"`
}

type Counter struct {
	Bucket
	Count int64 `json:"count"`
}

type Sink interface {
	SaveMessageActivity(context.Context, []Counter) error
}

type Tracker struct {
	mu     sync.Mutex
	counts map[Bucket]int64
}

func (t *Tracker) Record(at time.Time, platform, surface, stage, feature string) {
	if t == nil {
		return
	}
	key := Bucket{Hour: at.UTC().Truncate(time.Hour), Platform: platform, Surface: surface, Stage: stage, Feature: feature}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.counts == nil {
		t.counts = make(map[Bucket]int64)
	}
	t.counts[key]++
}

func (t *Tracker) Flush(ctx context.Context, sink Sink) error {
	t.mu.Lock()
	counts := t.counts
	t.counts = nil
	t.mu.Unlock()
	if len(counts) == 0 {
		return nil
	}
	batch := make([]Counter, 0, len(counts))
	for key, count := range counts {
		batch = append(batch, Counter{Bucket: key, Count: count})
	}
	if err := sink.SaveMessageActivity(ctx, batch); err != nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.counts == nil {
			t.counts = counts
		} else {
			for key, count := range counts {
				t.counts[key] += count
			}
		}
		return err
	}
	return nil
}
