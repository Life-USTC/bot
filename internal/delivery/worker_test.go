package delivery

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/message"
)

type workerRepository struct {
	blocked       bool
	deliveryError error
	mu            sync.Mutex

	records      []Record
	completed    []Outcome
	nextAttempts []time.Time
	recoveredAt  time.Time
	prunedAt     time.Time
	expiredAt    time.Time
}

func (r *workerRepository) CanDeliver(context.Context, int64) (bool, error) {
	return !r.blocked, r.deliveryError
}

func (r *workerRepository) Enqueue(context.Context, message.Outbound) (Record, bool, error) {
	return Record{}, false, nil
}

func (r *workerRepository) ClaimDue(context.Context, time.Time, int, ...string) ([]Record, error) {
	records := r.records
	r.records = nil
	return records, nil
}

func (r *workerRepository) Complete(_ context.Context, _ int64, outcome Outcome, next time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.completed = append(r.completed, outcome)
	r.nextAttempts = append(r.nextAttempts, next)
	return nil
}

func (r *workerRepository) ExpireDue(_ context.Context, now time.Time) error {
	r.expiredAt = now
	return nil
}

func (r *workerRepository) RecoverStale(_ context.Context, before time.Time) error {
	r.recoveredAt = before
	return nil
}

func (r *workerRepository) PruneOutgoingMessages(_ context.Context, now time.Time) error {
	r.prunedAt = now
	return nil
}

func runWorkerPoll(ctx context.Context, worker *Worker) {
	for _, record := range worker.poll(ctx, defaultBatchSize) {
		worker.deliver(ctx, record)
	}
}

func TestWorkerPersistsRetrySchedule(t *testing.T) {
	now := time.Date(2026, 8, 10, 1, 0, 0, 0, time.UTC)
	repository := &workerRepository{records: []Record{{
		ID:       1,
		Attempts: 2,
		Message: message.Outbound{
			Target:  message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
			Content: message.Content{Parts: []message.ContentPart{{Text: "hello"}}},
		},
	}}}
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeRetryable, Code: "offline"}}
	service, err := New(repository, adapter)
	if err != nil {
		t.Fatal(err)
	}
	worker := Worker{Service: service, Now: func() time.Time { return now }}
	runWorkerPoll(context.Background(), &worker)
	if len(repository.completed) != 1 || repository.completed[0].State != OutcomeRetryable {
		t.Fatalf("completed = %#v", repository.completed)
	}
	if want := now.Add(10 * time.Second); !repository.nextAttempts[0].Equal(want) {
		t.Fatalf("next attempt = %v, want %v", repository.nextAttempts[0], want)
	}
}

func TestWorkerRecoversStaleDeliveriesDuringLongLivedRun(t *testing.T) {
	now := time.Date(2026, 8, 10, 1, 0, 0, 0, time.UTC)
	repository := &workerRepository{}
	service, err := New(repository, &testAdapter{platform: "qqbot"})
	if err != nil {
		t.Fatal(err)
	}
	worker := Worker{Service: service, Now: func() time.Time { return now }}
	runWorkerPoll(t.Context(), &worker)
	first := repository.recoveredAt
	if want := now.Add(-staleAttemptAge); !first.Equal(want) {
		t.Fatalf("first recovery=%v want=%v", first, want)
	}
	now = now.Add(staleRecoveryPeriod / 2)
	runWorkerPoll(t.Context(), &worker)
	if !repository.recoveredAt.Equal(first) {
		t.Fatalf("recovery ran before cadence: first=%v got=%v", first, repository.recoveredAt)
	}
	now = now.Add(staleRecoveryPeriod)
	runWorkerPoll(t.Context(), &worker)
	if want := now.Add(-staleAttemptAge); !repository.recoveredAt.Equal(want) {
		t.Fatalf("periodic recovery=%v want=%v", repository.recoveredAt, want)
	}
}

func TestWorkerPrunesOnStartupAndAtHourlyCadence(t *testing.T) {
	now := time.Date(2026, 8, 10, 1, 0, 0, 0, time.UTC)
	repository := &workerRepository{}
	service, err := New(repository, &testAdapter{platform: "qqbot"})
	if err != nil {
		t.Fatal(err)
	}
	worker := Worker{Service: service, Now: func() time.Time { return now }}
	runWorkerPoll(t.Context(), &worker)
	first := repository.prunedAt
	if !first.Equal(now) {
		t.Fatalf("startup prune=%v want=%v", first, now)
	}
	now = now.Add(prunePeriod / 2)
	runWorkerPoll(t.Context(), &worker)
	if !repository.prunedAt.Equal(first) {
		t.Fatalf("prune ran before cadence: first=%v got=%v", first, repository.prunedAt)
	}
	now = now.Add(prunePeriod / 2)
	runWorkerPoll(t.Context(), &worker)
	if !repository.prunedAt.Equal(now) {
		t.Fatalf("periodic prune=%v want=%v", repository.prunedAt, now)
	}
}

func TestWorkerStopsRetryingAfterAttemptBudget(t *testing.T) {
	repository := &workerRepository{records: []Record{{
		ID:       1,
		Attempts: defaultMaxAttempts,
		Message: message.Outbound{
			Target:  message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
			Content: message.Content{Parts: []message.ContentPart{{Text: "hello"}}},
		},
	}}}
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeRetryable}}
	service, err := New(repository, adapter)
	if err != nil {
		t.Fatal(err)
	}
	runWorkerPoll(context.Background(), &Worker{Service: service})
	if got := repository.completed[0]; got.State != OutcomeRejected || got.Code != "attempts_exhausted" {
		t.Fatalf("outcome = %#v", got)
	}
	if !repository.nextAttempts[0].IsZero() {
		t.Fatalf("unexpected retry = %v", repository.nextAttempts[0])
	}
}

func TestWorkerBackoffStartsAfterSlowDelivery(t *testing.T) {
	started := time.Date(2026, 9, 16, 1, 0, 0, 0, time.UTC)
	finished := started.Add(time.Minute)
	repository := &workerRepository{records: []Record{{ID: 1, Attempts: 1, Message: message.Outbound{
		TextPolicy: message.TextPolicyLLM,
		Target:     message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content:    message.Content{Parts: []message.ContentPart{{Text: "reminder"}}},
	}}}}
	service, err := New(repository, &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeRetryable, Code: "offline"}})
	if err != nil {
		t.Fatal(err)
	}
	clockReads := 0
	worker := Worker{Service: service, Now: func() time.Time {
		clockReads++
		if clockReads == 1 {
			return started
		}
		return finished
	}}
	runWorkerPoll(t.Context(), &worker)
	if len(repository.nextAttempts) != 1 || !repository.nextAttempts[0].Equal(finished.Add(5*time.Second)) {
		t.Fatalf("retry times = %v", repository.nextAttempts)
	}
}

type parallelTestAdapter struct {
	started chan string
	release chan struct{}
}

func (a parallelTestAdapter) Platform() string { return "qqbot" }

func (a parallelTestAdapter) Deliver(ctx context.Context, outbound message.Outbound) Outcome {
	a.started <- outbound.Target.ID
	if outbound.Target.ID == "slow" {
		select {
		case <-a.release:
		case <-ctx.Done():
		}
	}
	return Outcome{State: OutcomeAccepted}
}

func TestWorkerDeliversIndependentConversationsConcurrently(t *testing.T) {
	repository := &workerRepository{}
	for i, target := range []string{"slow", "fast"} {
		repository.records = append(repository.records, Record{ID: int64(i + 1), Message: message.Outbound{
			Target:     message.Conversation{Platform: "qqbot", Type: "private", ID: target},
			TextPolicy: message.TextPolicyLLM,
			Content:    message.Content{Parts: []message.ContentPart{{Text: "message"}}},
		}})
	}
	adapter := parallelTestAdapter{started: make(chan string, 2), release: make(chan struct{})}
	service, err := New(repository, adapter)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	worker := Worker{Service: service}
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()
	t.Cleanup(func() {
		close(adapter.release)
		cancel()
		<-done
	})
	for range 2 {
		select {
		case <-adapter.started:
		case <-time.After(time.Second):
			t.Fatal("independent deliveries should start before the slow send is released")
		}
	}
}

func TestWorkerRetriesFailedRefreshBeforeDelivery(t *testing.T) {
	record := Record{ID: 7, Attempts: 1, Message: message.Outbound{
		Target:     message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
		Content:    message.Content{Parts: []message.ContentPart{{Text: "https://campus.test/workspace/notifications"}}},
		TextPolicy: message.TextPolicyLink, InboxID: "campus:7",
	}}
	repository := &workerRepository{records: []Record{record}}
	adapter := &testAdapter{platform: "qqbot", outcome: Outcome{State: OutcomeAccepted}}
	service, err := New(repository, adapter)
	if err != nil {
		t.Fatal(err)
	}
	worker := &Worker{Service: service, BeforeDeliver: func(_ context.Context, r Record) error {
		if r.ID != record.ID {
			t.Fatal("unexpected claim")
		}
		return context.DeadlineExceeded
	}}
	runWorkerPoll(t.Context(), worker)
	if got := repository.completed[0]; got.State != OutcomeRetryable || got.Code != "refresh_failed" || adapter.got.Content.HasContent() {
		t.Fatalf("sent an unverified message: %+v", got)
	}
}
