package botapp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
)

type assistantEventFaultStore struct {
	*store.Store
	mu    sync.Mutex
	calls int
}

func (s *assistantEventFaultStore) AppendConversationEvent(ctx context.Context, event store.ConversationEvent) (store.ConversationEvent, bool, error) {
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.mu.Unlock()
	if call == 2 {
		return store.ConversationEvent{}, false, errors.New("injected assistant event persistence failure")
	}
	return s.Store.AppendConversationEvent(ctx, event)
}

func TestDirectCommandRecoversResponseDataAfterAssistantEventFailure(t *testing.T) {
	db := newCoordinatorStore(t)
	jobs := &assistantEventFaultStore{Store: db}
	handler := &fixedOutcomeCommand{outcome: commands.SuccessOutcome(commands.Response{
		Text: "退出完成", Kind: "account", Data: map[string]any{"cleared": true, "source": "remote"},
	})}
	coordinator, err := NewCoordinator(CoordinatorConfig{Jobs: jobs, Commands: handler, Outputs: db})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := coordinator.Enqueue(ctx, jobInbound("direct-event-recovery", "通知 作业 开")); err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, db)
	coordinator.execute(ctx, job)
	assertRetryableDirectJob(t, db, job.ID)

	coordinator.execute(ctx, claimOnlyConversationJob(t, db))
	assertCompletedDirectJob(t, db, job.ID)
	if handler.calls != 1 {
		t.Fatalf("direct command executed %d times, want once", handler.calls)
	}
	assertDirectCommandData(t, db, job.Identity, map[string]any{"cleared": true, "source": "remote"})
}

func TestDirectCommandRecoversResponseDataAfterOutboxFailure(t *testing.T) {
	db := newCoordinatorStore(t)
	jobs := &outputCommitFaultStore{Store: db, failures: 1}
	handler := &fixedOutcomeCommand{outcome: commands.SuccessOutcome(commands.Response{
		Text: "退出完成", Kind: "account", Data: map[string]any{"cleared": true, "source": "remote"},
	})}
	coordinator, err := NewCoordinator(CoordinatorConfig{Jobs: jobs, Commands: handler, Outputs: db})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := coordinator.Enqueue(ctx, jobInbound("direct-outbox-recovery", "通知 作业 开")); err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, db)
	coordinator.execute(ctx, job)
	assertRetryableDirectJob(t, db, job.ID)

	coordinator.execute(ctx, claimOnlyConversationJob(t, db))
	assertCompletedDirectJob(t, db, job.ID)
	if handler.calls != 1 {
		t.Fatalf("direct command executed %d times, want once", handler.calls)
	}
	assertDirectCommandData(t, db, job.Identity, map[string]any{"cleared": true, "source": "remote"})
}

func TestDirectCommandRecoversResponseImageAndPartsAfterOutboxFailure(t *testing.T) {
	db := newCoordinatorStore(t)
	jobs := &outputCommitFaultStore{Store: db, failures: 1}
	image := &responses.Image{Kind: "result", Title: "结果", AltText: "主结果", URL: "https://example.test/result.png"}
	partImage := &responses.Image{Kind: "part", Title: "分段", URL: "https://example.test/part.png"}
	handler := &fixedOutcomeCommand{outcome: commands.SuccessOutcome(commands.Response{
		Text: "主结果", Kind: "notify", Data: map[string]any{"updated": true}, Image: image,
		Parts: []commands.Response{{Text: "第一段", Kind: "part_text"}, {Kind: "part_image", Image: partImage}},
	})}
	coordinator, err := NewCoordinator(CoordinatorConfig{Jobs: jobs, Commands: handler, Outputs: db})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := coordinator.Enqueue(ctx, jobInbound("direct-image-parts-recovery", "通知 作业 开")); err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, db)
	coordinator.execute(ctx, job)
	assertRetryableDirectJob(t, db, job.ID)

	executions, err := db.CapabilityExecutionsForJob(ctx, job.ID)
	if err != nil || len(executions) != 1 {
		t.Fatalf("saved direct execution=%#v err=%v", executions, err)
	}
	restored, _, ok := capabilityExecutionResultResponse(executions[0])
	if !ok || restored.Image == nil || restored.Image.URL != image.URL || len(restored.Parts) != 2 ||
		restored.Parts[0].Text != "第一段" || restored.Parts[1].Image == nil || restored.Parts[1].Image.URL != partImage.URL {
		t.Fatalf("saved response image/parts=%#v snapshot=%v", restored, ok)
	}
	if len(restored.Images) != 2 {
		t.Fatalf("saved image IDs=%#v", restored.Images)
	}
	for i, ref := range restored.Images {
		saved, found, err := db.CommandImage(ctx, job.Identity, ref.ID)
		want := []*responses.Image{image, partImage}[i]
		if err != nil || !found || saved.URL != want.URL {
			t.Fatalf("saved image %s=%#v found=%v err=%v", ref.ID, saved, found, err)
		}
	}

	coordinator.execute(ctx, claimOnlyConversationJob(t, db))
	assertCompletedDirectJob(t, db, job.ID)
	if handler.calls != 1 {
		t.Fatalf("direct command executed %d times, want once", handler.calls)
	}
	records, err := db.ClaimDue(ctx, time.Now().UTC(), 10)
	if err != nil || len(records) != 1 {
		t.Fatalf("recovered response parts outbox=%#v err=%v", records, err)
	}
	if len(records[0].Message.Content.Parts) != 3 || records[0].Message.Content.TextContent() != "主结果\n\n第一段" || records[0].Message.Content.ExplicitTextContent() != "" || records[0].Message.Content.Parts[0].Attachment.URL != image.URL || records[0].Message.Content.Parts[2].Attachment.URL != partImage.URL {
		t.Fatalf("recovered response parts=%#v", records)
	}
	events, err := db.RecentConversationEvents(ctx, job.Identity, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Type != store.ConversationEventAssistant {
			continue
		}
		var result struct{ Images []struct{ ID string } }
		if err := json.Unmarshal([]byte(event.Content), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Images) != 2 || result.Images[0].ID != restored.Images[0].ID || result.Images[1].ID != restored.Images[1].ID {
			t.Fatalf("recovered model IDs=%s", event.Content)
		}
		found = true
	}
	if !found {
		t.Fatal("missing model result event")
	}
}

func TestDirectMutationBatchRecoversEveryResponseWithoutReexecution(t *testing.T) {
	db := newCoordinatorStore(t)
	jobs := &outputCommitFaultStore{Store: db, failures: 1}
	firstImage := &responses.Image{Kind: "first", Title: "第一项", URL: "https://example.test/first.png"}
	secondImage := &responses.Image{Kind: "second", Title: "第二项", URL: "https://example.test/second.png"}
	handler := &fixedOutcomeCommand{outcomes: []commands.CapabilityOutcome{
		commands.SuccessOutcome(commands.Response{
			Text: "第一项完成", Kind: "todo", Data: map[string]any{"item": "1"}, Image: firstImage,
		}),
		commands.SuccessOutcome(commands.Response{
			Kind: "todo", Data: map[string]any{"item": "2"},
			Parts: []commands.Response{{Text: "第二项完成", Kind: "part_text"}, {Kind: "part_image", Image: secondImage}},
		}),
	}}
	coordinator, err := NewCoordinator(CoordinatorConfig{Jobs: jobs, Commands: handler, Outputs: db})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := coordinator.Enqueue(ctx, jobInbound("direct-batch-recovery", "待办 完成 1,2")); err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, db)
	coordinator.execute(ctx, job)
	if handler.calls != 2 {
		t.Fatalf("batch calls after failed output commit=%d", handler.calls)
	}
	saved, err := db.GetConversationJob(ctx, job.ID)
	if err != nil || saved == nil || saved.State != store.ConversationJobStateRetryWait {
		t.Fatalf("batch job after output failure=%#v err=%v", saved, err)
	}
	executions, err := db.CapabilityExecutionsForJob(ctx, job.ID)
	if err != nil || len(executions) != 2 || executions[0].State != store.CapabilityExecutionSucceeded || executions[1].State != store.CapabilityExecutionSucceeded {
		t.Fatalf("batch executions after output failure=%#v err=%v", executions, err)
	}
	first, _, firstOK := capabilityExecutionResultResponse(executions[0])
	second, _, secondOK := capabilityExecutionResultResponse(executions[1])
	if !firstOK || first.Image == nil || first.Image.URL != firstImage.URL || len(first.Parts) != 0 ||
		!secondOK || second.Image != nil || len(second.Parts) != 2 || second.Parts[0].Text != "第二项完成" || second.Parts[1].Image == nil || second.Parts[1].Image.URL != secondImage.URL {
		t.Fatalf("batch response snapshots first=%#v/%v second=%#v/%v", first, firstOK, second, secondOK)
	}

	coordinator.execute(ctx, claimOnlyConversationJob(t, db))
	if handler.calls != 2 {
		t.Fatalf("batch re-executed during recovery: calls=%d", handler.calls)
	}
	saved, err = db.GetConversationJob(ctx, job.ID)
	if err != nil || saved == nil || saved.State != store.ConversationJobStateCompleted {
		t.Fatalf("batch job after recovery=%#v err=%v", saved, err)
	}
	records, err := db.ClaimDue(ctx, time.Now().UTC(), 10)
	if err != nil || len(records) != 1 {
		t.Fatalf("batch recovered outputs=%#v err=%v", records, err)
	}
	if len(records[0].Message.Content.Parts) != 3 || records[0].Message.Content.Parts[1].Attachment.AltText != "第二项完成" || records[0].Message.Content.ExplicitTextContent() != "" || records[0].Message.Content.Parts[0].Attachment.URL != firstImage.URL || records[0].Message.Content.Parts[2].Attachment.URL != secondImage.URL {
		t.Fatalf("batch recovered response order=%#v", records)
	}
}

func TestDirectMutationBatchAuthWaitDoesNotRepeatCompletedResponse(t *testing.T) {
	db := newCoordinatorStore(t)
	handler := &fixedOutcomeCommand{outcomes: []commands.CapabilityOutcome{
		commands.SuccessOutcome(commands.Response{Text: "第一项已完成", Kind: "todo", Data: map[string]any{"item": "1"}}),
		commands.AuthRequiredOutcome(commands.Response{Text: "请先登录", Kind: commands.ResponseKindAuthWait}),
		commands.SuccessOutcome(commands.Response{Text: "第二项已完成", Kind: "todo", Data: map[string]any{"item": "2"}}),
	}}
	coordinator, err := NewCoordinator(CoordinatorConfig{Jobs: db, Commands: handler, Outputs: db})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := coordinator.Enqueue(ctx, jobInbound("direct-batch-auth", "待办 完成 1,2")); err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, db)
	coordinator.execute(ctx, job)

	saved, err := db.GetConversationJob(ctx, job.ID)
	if err != nil || saved == nil || saved.State != store.ConversationJobStateWaitingAuth {
		t.Fatalf("batch auth wait job=%#v err=%v", saved, err)
	}
	executions, err := db.CapabilityExecutionsForJob(ctx, job.ID)
	if err != nil || len(executions) != 2 || executions[0].State != store.CapabilityExecutionSucceeded || executions[0].ReceiptState != store.CapabilityExecutionSucceeded || executions[1].State != store.CapabilityExecutionWaitingAuth {
		t.Fatalf("batch auth wait executions=%#v err=%v", executions, err)
	}
	records, err := db.ClaimDue(ctx, time.Now().UTC(), 10)
	if err != nil || len(records) != 1 || records[0].Message.Content.TextContent() != "第一项已完成\n\n请先登录" {
		t.Fatalf("batch auth wait output=%#v err=%v", records, err)
	}

	if err := db.Complete(ctx, records[0].ID, delivery.Outcome{State: delivery.OutcomeAccepted}, time.Time{}); err != nil {
		t.Fatal(err)
	}

	if err := db.UnblockConversationJobsAfterAuth(ctx, job.Identity); err != nil {
		t.Fatal(err)
	}
	coordinator.execute(ctx, claimOnlyConversationJob(t, db))
	if handler.calls != 3 {
		t.Fatalf("batch auth execution calls=%d want=3", handler.calls)
	}
	if saved, err := db.GetConversationJob(ctx, job.ID); err != nil || saved == nil || saved.State != store.ConversationJobStateCompleted {
		t.Fatalf("batch auth completed job=%#v err=%v", saved, err)
	}
	records, err = db.ClaimDue(ctx, time.Now().UTC(), 10)
	if err != nil || len(records) != 1 || records[0].Message.Content.TextContent() != "第二项已完成" || strings.Contains(records[0].Message.Content.TextContent(), "第一项已完成") {
		t.Fatalf("batch auth resumed output=%#v err=%v", records, err)
	}
}

func TestDeniedDirectCommandPersistsCommandResultWithoutConfirmationEvent(t *testing.T) {
	db := newCoordinatorStore(t)
	enableOperationConfirmation(t, db)
	coordinator, err := NewCoordinator(CoordinatorConfig{
		Jobs: db,
		Commands: &fixedOutcomeCommand{outcome: commands.SuccessOutcome(commands.Response{
			Text: "不应执行", Kind: "account", Data: map[string]any{"cleared": true},
		})},
		Outputs: db,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := coordinator.Enqueue(ctx, jobInbound("direct-denied-event", "账户 退出")); err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, db)
	coordinator.execute(ctx, job)
	records, err := db.ClaimDue(ctx, time.Now().UTC(), 10)
	if err != nil || len(records) != 1 || !strings.Contains(records[0].Message.Content.TextContent(), confirmationPrompt) {
		t.Fatalf("confirmation output=%#v err=%v", records, err)
	}
	acceptCoordinatorOutputs(t, db, records)
	if err := coordinator.Enqueue(ctx, jobInbound("direct-denied-confirmation", "拒绝")); err != nil {
		t.Fatal(err)
	}
	coordinator.execute(ctx, claimOnlyConversationJob(t, db))

	events, err := db.RecentConversationEvents(ctx, job.Identity, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("denied command events=%#v err=%v", events, err)
	}
	if events[0].Type != store.ConversationEventUser || events[1].Type != store.ConversationEventAssistant {
		t.Fatalf("denied command transcript=%#v", events)
	}
	var result struct {
		Source    string `json:"source"`
		Operation string `json:"operation"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal([]byte(events[1].Content), &result); err != nil {
		t.Fatalf("denied assistant event=%q err=%v", events[1].Content, err)
	}
	if result.Source != "bot" || result.Operation != "logout" || result.Status != "denied" {
		t.Fatalf("denied assistant result=%#v", result)
	}
}

func assertRetryableDirectJob(t *testing.T, db *store.Store, jobID int64) {
	t.Helper()
	saved, err := db.GetConversationJob(context.Background(), jobID)
	if err != nil || saved == nil || saved.State != store.ConversationJobStateRetryWait {
		t.Fatalf("direct job after injected failure=%#v err=%v", saved, err)
	}
	executions, err := db.CapabilityExecutionsForJob(context.Background(), jobID)
	if err != nil || len(executions) != 1 || executions[0].State != store.CapabilityExecutionSucceeded {
		t.Fatalf("direct execution after injected failure=%#v err=%v", executions, err)
	}
}

func assertCompletedDirectJob(t *testing.T, db *store.Store, jobID int64) {
	t.Helper()
	saved, err := db.GetConversationJob(context.Background(), jobID)
	if err != nil || saved == nil || saved.State != store.ConversationJobStateCompleted {
		t.Fatalf("direct job after recovery=%#v err=%v", saved, err)
	}
}

func assertDirectCommandData(t *testing.T, db *store.Store, ident store.Identity, want map[string]any) {
	t.Helper()
	events, err := db.RecentConversationEvents(context.Background(), ident, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("direct command events=%#v err=%v", events, err)
	}
	var result struct {
		Source     string         `json:"source"`
		Operation  string         `json:"operation"`
		Status     string         `json:"status"`
		ObservedAt time.Time      `json:"observed_at"`
		Data       map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(events[1].Content), &result); err != nil {
		t.Fatalf("assistant command event=%q err=%v", events[1].Content, err)
	}
	if result.Source != "bot" || result.Operation != "notify" || result.Status != "succeeded" || result.ObservedAt.IsZero() {
		t.Fatalf("assistant command envelope=%#v", result)
	}
	if len(result.Data) != len(want) {
		t.Fatalf("assistant command data=%#v want=%#v", result.Data, want)
	}
	for key, value := range want {
		if result.Data[key] != value {
			t.Fatalf("assistant command data[%q]=%#v want=%#v", key, result.Data[key], value)
		}
	}
}
