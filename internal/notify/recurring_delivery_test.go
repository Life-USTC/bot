package notify

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
)

type recurringDeliveryAdapter struct {
	got []message.Outbound
}

func (a *recurringDeliveryAdapter) Platform() string { return "napcat" }
func (a *recurringDeliveryAdapter) Deliver(_ context.Context, outbound message.Outbound) delivery.Outcome {
	a.got = append(a.got, outbound)
	return delivery.Outcome{State: delivery.OutcomeAccepted}
}

type recurringDeliveryRenderer struct {
	err          error
	beforeReturn func()
}

func (r *recurringDeliveryRenderer) RenderPNGContext(_ context.Context, _ *responses.Image) ([]byte, int, int, error) {
	if r.beforeReturn != nil {
		r.beforeReturn()
	}
	return []byte("rendered-png"), 10, 10, r.err
}

func TestRecurringReminderDeliveryRendersAndCancelsAtBoundary(t *testing.T) {
	for _, mode := range []string{"image", "render-failure", "pause-while-rendering"} {
		t.Run(mode, func(t *testing.T) {
			f := newFeed(t, false)
			f.authorize(t, WorkspaceReadScope+" "+ReminderReadScope+" "+PreferencesWriteScope)
			f.preference.Store(&life.QQPreference{Channel: "qq", Version: 1, Categories: []string{"recurring"}})
			end := f.now.Add(5 * time.Minute)
			f.feed(life.WorkspaceNotification{ID: "reminder:drink", Title: "喝水", Kind: "recurring", CreatedAt: f.now, ExpiresAt: &end})
			f.poll.tick(t.Context())
			s, now := f.poll.Store, f.now
			records, err := s.ClaimDue(t.Context(), now, 10)
			if err != nil || len(records) != 1 || records[0].Message.TextPolicy != message.TextPolicyImageOnly {
				t.Fatalf("records=%#v err=%v", records, err)
			}
			adapter := &recurringDeliveryAdapter{}
			service, err := delivery.New(s, adapter)
			if err != nil {
				t.Fatal(err)
			}
			renderer := &recurringDeliveryRenderer{}
			if mode == "render-failure" {
				renderer.err = errors.New("renderer unavailable")
			}
			if mode == "pause-while-rendering" {
				renderer.beforeReturn = func() {
					f.feed()
					f.poll.tick(t.Context())
				}
			}
			if err := service.SetRenderer(renderer); err != nil {
				t.Fatal(err)
			}
			outcome := service.DeliverRecord(t.Context(), records[0])
			switch mode {
			case "image":
				if outcome.State != delivery.OutcomeAccepted || len(adapter.got) != 1 {
					t.Fatalf("outcome=%#v sent=%#v", outcome, adapter.got)
				}
				if content := adapter.got[0].Content; content.ExplicitTextContent() != "" || len(content.Parts) != 1 || content.Parts[0].Attachment == nil || content.Parts[0].Attachment.MIMEType != "image/png" || len(content.Parts[0].Attachment.Data) == 0 {
					t.Fatalf("delivery was not image-only: %#v", content)
				}
			case "render-failure":
				if outcome.State != delivery.OutcomeRetryable || outcome.Code != "render_failed" || len(adapter.got) != 0 {
					t.Fatalf("renderer failure fell back to text: %#v sent=%#v", outcome, adapter.got)
				}
			case "pause-while-rendering":
				if outcome.State != delivery.OutcomeRejected || outcome.Code != "superseded" || len(adapter.got) != 0 {
					t.Fatalf("cancelled reminder sent: %#v sent=%#v", outcome, adapter.got)
				}
			}
		})
	}
}
