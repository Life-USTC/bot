package delivery

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
)

type testAdapter struct {
	platform string
	calls    int
	got      message.Outbound
	outcome  Outcome
}

type testRenderer struct {
	beforeReturn func()
	data         []byte
	err          error
	calls        int
}

func (r *testRenderer) RenderPNGContext(_ context.Context, _ *responses.Image) ([]byte, int, int, error) {
	r.calls++
	if r.beforeReturn != nil {
		r.beforeReturn()
	}
	return append([]byte(nil), r.data...), 1, 1, r.err
}

func (a *testAdapter) Platform() string { return a.platform }

func (a *testAdapter) Deliver(_ context.Context, outbound message.Outbound) Outcome {
	a.calls++
	a.got = outbound
	return a.outcome
}

func TestServiceRoutesOnlyToExactPlatform(t *testing.T) {
	qq := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	napcat := &testAdapter{platform: "napcat", outcome: Outcome{State: OutcomeAccepted}}
	service, err := New(nil, qq, napcat)
	if err != nil {
		t.Fatal(err)
	}
	outbound := message.Outbound{
		TextPolicy: message.TextPolicyLLM,
		Target:     message.Conversation{Platform: " QQBOT ", Type: "private", ID: "42"},
		Content:    message.Content{Parts: []message.ContentPart{{Text: "hello"}}},
	}
	if outcome := service.DeliverNow(context.Background(), outbound); outcome.State != OutcomeAccepted {
		t.Fatalf("outcome = %#v", outcome)
	}
	if qq.got.Content.TextContent() != "hello" || napcat.got.Content.HasContent() {
		t.Fatalf("qq = %#v napcat = %#v", qq.got, napcat.got)
	}
}

func TestServiceDoesNotGuessSinglePlatform(t *testing.T) {
	qq := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	service, err := New(nil, qq)
	if err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverNow(context.Background(), message.Outbound{
		TextPolicy: message.TextPolicyLLM,
		Target:     message.Conversation{Platform: "napcat", Type: "private", ID: "42"},
		Content:    message.Content{Parts: []message.ContentPart{{Text: "hello"}}},
	})
	if outcome.State != OutcomeRejected || outcome.Code != "unsupported_platform" {
		t.Fatalf("outcome = %#v", outcome)
	}
	if qq.got.Content.HasContent() {
		t.Fatalf("message was sent to the wrong adapter: %#v", qq.got)
	}
}

func TestServiceRejectsDuplicateAdapters(t *testing.T) {
	_, err := New(nil, &testAdapter{platform: "qqbot"}, &testAdapter{platform: " QQBOT "})
	if err == nil {
		t.Fatal("expected duplicate adapter error")
	}
}

func TestServiceRegistersAdapterDuringComposition(t *testing.T) {
	service, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	adapter := &testAdapter{platform: "napcat", outcome: Outcome{State: OutcomeAccepted}}
	if err := service.Register(adapter); err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverNow(context.Background(), message.Outbound{
		TextPolicy: message.TextPolicyLLM,
		Target:     message.Conversation{Platform: "napcat", Type: "private", ID: "42"},
		Content:    message.Content{Parts: []message.ContentPart{{Text: "hello"}}},
	})
	if outcome.State != OutcomeAccepted {
		t.Fatalf("outcome = %#v", outcome)
	}
}

func TestServiceNormalizesInvalidAdapterOutcome(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{Err: errors.New("broken")}}
	service, err := New(nil, adapter)
	if err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverNow(context.Background(), message.Outbound{
		TextPolicy: message.TextPolicyLLM,
		Target:     message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content:    message.Content{Parts: []message.ContentPart{{Text: "hello"}}},
	})
	if outcome.State != OutcomeUnknown || outcome.Code != "invalid_adapter_outcome" {
		t.Fatalf("outcome = %#v", outcome)
	}
}

func TestServiceRendersHostTextAtDeliveryBoundary(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	renderer := &testRenderer{data: []byte("png")}
	service, err := New(nil, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverNow(context.Background(), message.Outbound{
		Kind: "error", Target: message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "失败详情"}}},
	})
	if outcome.State != OutcomeAccepted {
		t.Fatalf("outcome = %#v", outcome)
	}
	if renderer.calls != 1 {
		t.Fatalf("renderer calls = %d, want 1", renderer.calls)
	}
	if adapter.got.Content.TextContent() != "失败详情" {
		t.Fatalf("adapter content text = %q", adapter.got.Content.TextContent())
	}
	if len(adapter.got.Content.Parts) != 1 || adapter.got.Content.Parts[0].Attachment == nil || len(adapter.got.Content.Parts[0].Attachment.Data) == 0 {
		t.Fatalf("adapter content = %#v", adapter.got.Content)
	}
	if adapter.got.Content.Parts[0].Text != "" {
		t.Fatalf("host text reached adapter: %#v", adapter.got.Content.Parts[0])
	}
}

func TestServiceRenderFailureIsRetryableWithoutAdapterCall(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	renderer := &testRenderer{err: errors.New("render down")}
	service, err := New(nil, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverNow(context.Background(), message.Outbound{
		Target:  message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "稍后重试"}}},
	})
	if outcome.State != OutcomeRetryable || outcome.Code != "render_failed" {
		t.Fatalf("outcome = %#v", outcome)
	}
	if adapter.got.Content.HasContent() {
		t.Fatalf("adapter received output after render failure: %#v", adapter.got)
	}
}

func TestServicePreservesExplicitLLMText(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	service, err := New(nil, adapter)
	if err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverNow(context.Background(), message.Outbound{
		TextPolicy: message.TextPolicyLLM,
		Target:     message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content:    message.Content{Parts: []message.ContentPart{{Text: "模型回答"}}},
	})
	if outcome.State != OutcomeAccepted || adapter.got.Content.TextContent() != "模型回答" {
		t.Fatalf("outcome = %#v adapter = %#v", outcome, adapter.got)
	}
}

func TestServiceRendersPersistedStructuredImageIntent(t *testing.T) {
	image := responses.NewRichTextImage("notification", "# 通知\n\n提醒内容", "提醒内容")
	payload, err := responses.EncodeImageIntent(image)
	if err != nil {
		t.Fatal(err)
	}
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	renderer := &testRenderer{data: []byte("png")}
	service, err := New(nil, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverNow(context.Background(), message.Outbound{
		Target: message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{{Attachment: &message.Attachment{
			MIMEType: "image/png", AltText: image.AltText, RenderPayload: payload,
		}}}},
	})
	if outcome.State != OutcomeAccepted || renderer.calls != 1 {
		t.Fatalf("outcome = %#v renderer calls = %d", outcome, renderer.calls)
	}
	attachment := adapter.got.Content.Parts[0].Attachment
	if attachment == nil || string(attachment.Data) != "png" || len(attachment.RenderPayload) != 0 || attachment.AltText != image.AltText {
		t.Fatalf("rendered attachment = %#v", attachment)
	}
}

func TestServiceRejectsReminderThatExpiredAfterClaim(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	service, err := New(nil, adapter)
	if err != nil {
		t.Fatal(err)
	}
	renderer := &testRenderer{data: []byte("png")}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverNow(t.Context(), message.Outbound{
		Kind: "notification.todo", TextPolicy: message.TextPolicyImageOnly,
		Target:    message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content:   message.Content{Parts: []message.ContentPart{{Text: "待办提醒"}}},
		ExpiresAt: time.Now().Add(-time.Second),
	})
	if outcome.State != OutcomeExpired || outcome.Code != "expired" || adapter.got.Content.HasContent() || renderer.calls != 0 {
		t.Fatalf("outcome=%#v adapter=%#v renderer calls=%d", outcome, adapter.got, renderer.calls)
	}
}

// refRecordingRenderer keeps the request number each render saw, so a test can
// check what the card would print rather than the bytes it returned.
type refRecordingRenderer struct {
	refs []string
}

func (r *refRecordingRenderer) RenderPNGContext(_ context.Context, img *responses.Image) ([]byte, int, int, error) {
	r.refs = append(r.refs, img.Ref)
	return []byte("png"), 1, 1, nil
}

func TestDeliverRecordStampsTheRecordIDOnEveryCard(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	renderer := &refRecordingRenderer{}
	service, err := New(&workerRepository{}, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	payload, err := responses.EncodeImageIntent(responses.NewRichTextImage("todo", "# 待办\n\n写完文献综述初稿", "待办"))
	if err != nil {
		t.Fatal(err)
	}
	record := Record{ID: 4471, Message: message.Outbound{
		Kind: "notification.todo", TextPolicy: message.TextPolicyImageOnly,
		Target: message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{
			{Text: "宿主文本"},
			{Attachment: &message.Attachment{MIMEType: "image/png", AltText: "待办", RenderPayload: payload}},
		}},
	}}
	if outcome := service.DeliverRecord(context.Background(), record); outcome.State != OutcomeAccepted {
		t.Fatalf("outcome = %#v", outcome)
	}
	// Both the host text card and the structured card carry the same number:
	// it names the outbound record, not the individual attachment.
	if want := []string{"4471", "4471"}; !slices.Equal(renderer.refs, want) {
		t.Fatalf("rendered refs = %#v, want %#v", renderer.refs, want)
	}
}

// A retry renders the same record again and must not renumber the card.
func TestDeliverRecordRepeatsTheSameNumberOnRetry(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	renderer := &refRecordingRenderer{}
	service, err := New(&workerRepository{}, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	record := Record{ID: 7, Attempts: 3, Message: message.Outbound{
		Kind: "error", TextPolicy: message.TextPolicyImageOnly,
		Target:  message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "失败详情"}}},
	}}
	service.DeliverRecord(context.Background(), record)
	service.DeliverRecord(context.Background(), record)
	if want := []string{"7", "7"}; !slices.Equal(renderer.refs, want) {
		t.Fatalf("rendered refs = %#v, want %#v", renderer.refs, want)
	}
}

// DeliverNow has no outbox row to name, so its cards print no number rather
// than an invented one.
func TestDeliverNowRendersWithoutARequestNumber(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	renderer := &refRecordingRenderer{}
	service, err := New(&workerRepository{}, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	service.DeliverNow(context.Background(), message.Outbound{
		Kind: "error", TextPolicy: message.TextPolicyImageOnly,
		Target:  message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "失败详情"}}},
	})
	if want := []string{""}; !slices.Equal(renderer.refs, want) {
		t.Fatalf("rendered refs = %#v, want %#v", renderer.refs, want)
	}
}

func TestDeliverRecordRejectsSupersededReminderAfterRendering(t *testing.T) {
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	repository := &workerRepository{}
	service, err := New(repository, adapter)
	if err != nil {
		t.Fatal(err)
	}
	renderer := &testRenderer{data: []byte("png"), beforeReturn: func() { repository.blocked = true }}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	outcome := service.DeliverRecord(t.Context(), Record{ID: 1, Message: message.Outbound{
		Kind: "notification.rain", TextPolicy: message.TextPolicyImageOnly,
		Target:  message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "开始下雨"}}},
	}})
	if outcome.State != OutcomeRejected || outcome.Code != "superseded" || adapter.got.Content.HasContent() {
		t.Fatalf("outcome=%+v adapter=%+v", outcome, adapter.got)
	}
}

func TestDeliverRecordKeepsClickableLinksAndRechecksClaim(t *testing.T) {
	adapter := &testAdapter{platform: "napcat", outcome: Outcome{State: OutcomeAccepted}}
	repository := &workerRepository{}
	service, err := New(repository, adapter)
	if err != nil {
		t.Fatal(err)
	}
	const text = "考场已调整\nhttps://campus.test/catalog/sections/42#exams"
	record := Record{ID: 9, Message: message.Outbound{
		Kind: "notification.changes", TextPolicy: message.TextPolicyLink,
		Target:  message.Conversation{Platform: "napcat", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{{Text: text}}},
	}}
	if result := service.DeliverRecord(t.Context(), record); result.State != OutcomeAccepted || adapter.got.Content.ExplicitTextContent() != text {
		t.Fatalf("linked notice was not sent as text: %+v", result)
	}
	adapter.got = message.Outbound{}
	record.Message.Content.Parts[0].Text = "plain text"
	if result := service.DeliverRecord(t.Context(), record); result.Code != "invalid_message" || adapter.got.Content.HasContent() {
		t.Fatalf("link policy accepted unlinked text: %+v", result)
	}
	record.Message.TextPolicy = message.TextPolicyImageOnly
	renderer := &testRenderer{data: []byte("png"), beforeReturn: func() { repository.deliveryError = ErrPayloadChanged }}
	if err := service.SetRenderer(renderer); err != nil {
		t.Fatal(err)
	}
	if result := service.DeliverRecord(t.Context(), record); result.State != OutcomeRetryable || result.Code != "payload_changed" || adapter.got.Content.HasContent() {
		t.Fatalf("stale card reached delivery: %+v", result)
	}
}

func TestVenueChangeSendsOneLinkedMessageEvenIfDiagramFails(t *testing.T) {
	const text = "考场 5201 → 5303\nhttps://campus.test/catalog/sections/42#exams"
	img := responses.NewReminderCardImage(responses.ChangeMapKind, "变更后的考场示意图", []string{"本班考场"}, []string{"5303"}, "新考场")
	img.RoomCodes = []string{"5303"}
	payload, err := responses.EncodeImageIntent(img)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		err   error
		parts int
	}{
		{"map", nil, 2},
		{"text only", errors.New("diagram unavailable"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &testAdapter{platform: "napcat", outcome: Outcome{State: OutcomeAccepted}}
			service, err := New(&workerRepository{}, adapter)
			if err != nil {
				t.Fatal(err)
			}
			renderer := &testRenderer{data: []byte("png"), err: tc.err}
			if err := service.SetRenderer(renderer); err != nil {
				t.Fatal(err)
			}
			record := Record{ID: 9, Message: message.Outbound{
				Kind: "notification.changes", TextPolicy: message.TextPolicyLink,
				Target: message.Conversation{Platform: "napcat", Type: "private", ID: "42"},
				Content: message.Content{Parts: []message.ContentPart{{Text: text, Attachment: &message.Attachment{
					MIMEType: "image/png", RenderPayload: payload,
				}}}},
			}}
			result := service.DeliverRecord(t.Context(), record)
			parts := adapter.got.Content.Parts
			if result.State != OutcomeAccepted || adapter.calls != 1 || renderer.calls != 1 || len(parts) != tc.parts || adapter.got.Content.ExplicitTextContent() != text {
				t.Fatalf("delivery = %+v, calls=%d parts=%+v", result, adapter.calls, parts)
			}
			if tc.err == nil && (parts[1].Attachment == nil || string(parts[1].Attachment.Data) != "png" || len(parts[1].Attachment.RenderPayload) > 0) {
				t.Error("missing inline diagram")
			}
		})
	}
}

func TestServiceDeliversStatusWithoutRendering(t *testing.T) {
	for _, platform := range []string{"napcat", "qqbot"} {
		t.Run(platform, func(t *testing.T) {
			adapter := &testAdapter{platform: platform, outcome: Outcome{State: OutcomeAccepted}}
			service, err := New(nil, adapter)
			if err != nil {
				t.Fatal(err)
			}
			status := message.Outbound{
				Kind: "login_result", TextPolicy: message.TextPolicyStatus,
				Target:  message.Conversation{Platform: platform, Type: "private", ID: "42"},
				Content: message.Content{Parts: []message.ContentPart{{Text: "登录完成。"}}},
			}
			outcome := service.DeliverNow(t.Context(), status)
			if outcome.State != OutcomeAccepted || adapter.calls != 1 || adapter.got.Content.ExplicitTextContent() != "登录完成。" || adapter.got.Content.Parts[0].Attachment != nil {
				t.Fatalf("text status=%+v outcome=%+v", adapter.got, outcome)
			}
			for _, parts := range [][]message.ContentPart{
				{{Text: "https://example.test"}},
				{{Text: "第一行\n第二行"}},
				{{Text: "已完成。"}, {Text: "第二段"}},
				{{Text: "已完成。", Attachment: &message.Attachment{Data: []byte("png")}}},
			} {
				status.Content.Parts = parts
				if rejected := service.DeliverNow(t.Context(), status); rejected.State != OutcomeRejected || adapter.calls != 1 {
					t.Fatalf("invalid status: %+v", rejected)
				}
			}
		})
	}
}
