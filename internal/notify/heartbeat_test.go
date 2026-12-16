package notify

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestHeartbeatScheduleAndDelivery(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(filepath.Join(t.TempDir(), "heartbeat.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	adapter := &recurringDeliveryAdapter{}
	service, err := delivery.New(s, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetRenderer(&recurringDeliveryRenderer{}); err != nil {
		t.Fatal(err)
	}

	// Feed UTC like the production container, crossing midnight and New Year in Beijing.
	slot := time.Date(time.Now().Year()+1, 12, 31, 0, 0, 0, 0, lifedata.ChinaLocation())
	now := slot.Add(-time.Second).UTC()
	poller := RecurringPoller{Store: s, HeartbeatAdmins: []string{"12345"}, Now: func() time.Time { return now }}
	poller.tick(ctx)
	if rows, err := s.ClaimDue(ctx, now, 10); err != nil || len(rows) != 0 {
		t.Fatalf("unexpected early heartbeat: %v, %v", rows, err)
	}
	for range 5 {
		now = slot.UTC().Add(19 * time.Second)
		poller.tick(ctx)
		poller.tick(ctx)
		rows, err := s.ClaimDue(ctx, now, 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("slot %v yielded %d rows: %v", slot, len(rows), err)
		}
		row := rows[0]
		out := row.Message
		if out.Kind != "admin.heartbeat" || out.Target != (message.Conversation{Platform: "napcat", Type: "private", ID: "12345"}) ||
			out.TextPolicy != message.TextPolicyImageOnly || out.ReplyTo != nil || !out.ExpiresAt.Equal(slot.Add(10*time.Minute)) {
			t.Fatalf("unexpected heartbeat: %#v", out)
		}
		text := out.Content.TextContent()
		if !strings.Contains(text, "北京时间") || !strings.Contains(text, "本次心跳 "+slot.Format("2006-01-02 15:04")) ||
			!strings.Contains(text, "下次心跳 "+slot.Add(6*time.Hour).Format("2006-01-02 15:04")) {
			t.Fatalf("incorrect schedule: %q", text)
		}
		result := service.DeliverRecord(ctx, row)
		if result.State != delivery.OutcomeAccepted {
			t.Fatalf("delivery failed: %#v", result)
		}
		if err := s.Complete(ctx, row.ID, result, time.Time{}); err != nil {
			t.Fatal(err)
		}
		slot = slot.Add(6 * time.Hour)
	}
	if len(adapter.got) != 5 {
		t.Fatalf("delivered %d messages", len(adapter.got))
	}
}

func TestHeartbeatRestartAndExpiry(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "restart.db")
	slot := time.Date(time.Now().Year()+1, 6, 1, 6, 0, 0, 0, lifedata.ChinaLocation())
	now := slot
	start := func(admins ...string) *store.Store {
		t.Helper()
		s, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		p := RecurringPoller{Store: s, HeartbeatAdmins: admins, Now: func() time.Time { return now }}
		p.tick(ctx)
		return s
	}
	if err := start("12345").Close(); err != nil {
		t.Fatal(err)
	}
	now = slot.Add(9 * time.Minute)
	s := start("12345", "23456")
	rows, err := s.ClaimDue(ctx, now, 10)
	if err != nil || len(rows) != 2 || rows[0].Message.Target.ID == rows[1].Message.Target.ID {
		t.Fatalf("after restart: %#v, %v", rows, err)
	}
	for _, row := range rows {
		if err := s.Complete(ctx, row.ID, delivery.Outcome{State: delivery.OutcomeAccepted}, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	now = slot.Add(9*time.Minute + time.Second)
	s = start("12345", "23456")
	t.Cleanup(func() { _ = s.Close() })
	if rows, err := s.ClaimDue(ctx, now, 10); err != nil || len(rows) != 0 {
		t.Fatalf("replayed after restart: %#v, %v", rows, err)
	}
	p := RecurringPoller{Store: s, HeartbeatAdmins: []string{"12345"}, Now: func() time.Time { return now }}
	now = slot.Add(6*time.Hour + 10*time.Minute)
	p.tick(ctx)
	if !p.lastHeartbeat.IsZero() {
		t.Fatal("stale slot was scheduled")
	}
	now = slot.Add(12 * time.Hour)
	p.tick(ctx)
	now = now.Add(10 * time.Minute)
	if err := s.ExpireDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.ClaimDue(ctx, now, 10); err != nil || len(rows) != 0 {
		t.Fatalf("stale delivery: %#v, %v", rows, err)
	}
}

func TestHeartbeatRetriesEnqueueWithinSlot(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Date(time.Now().Year()+1, 7, 1, 12, 0, 0, 0, lifedata.ChinaLocation())
	p := RecurringPoller{Store: s, Now: func() time.Time { return now }}
	p.tick(t.Context())
	p.HeartbeatAdmins = []string{"12345"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p.tick(ctx)
	if !p.lastHeartbeat.IsZero() {
		t.Fatal("disabled or failed heartbeat suppressed the next attempt")
	}
	now = now.Add(30 * time.Second)
	p.tick(t.Context())
	if rows, err := s.ClaimDue(t.Context(), now, 10); err != nil || len(rows) != 1 {
		t.Fatalf("retry produced %d rows: %v", len(rows), err)
	}
}
