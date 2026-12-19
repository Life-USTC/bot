package delivery

import (
	"context"
	"log"
	"time"
)

const (
	defaultPollInterval = time.Second
	defaultBatchSize    = 4
	defaultMaxAttempts  = 5
	staleAttemptAge     = 5 * time.Minute
	staleRecoveryPeriod = 30 * time.Second
	attemptTimeout      = staleAttemptAge - time.Minute
	// Retained payloads are the database's dominant cost, but nothing depends
	// on pruning promptly. Once an hour is enough to keep growth bounded.
	prunePeriod = time.Hour
)

type Worker struct {
	Service *Service
	// A producer can refresh delayed messages from its source before rendering.
	BeforeDeliver  func(context.Context, Record) error
	Interval       time.Duration
	BatchSize      int
	MaxAttempts    int
	Now            func() time.Time
	Logger         *log.Logger
	nextRecoveryAt time.Time
	nextPruneAt    time.Time
}

func (w *Worker) Run(ctx context.Context) {
	if w == nil || w.Service == nil || w.Service.repository == nil {
		return
	}
	interval := w.Interval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	batchSize := w.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	completed := make(chan struct{}, batchSize)
	active := 0
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		for _, record := range w.poll(ctx, batchSize-active) {
			active++
			go func() {
				defer func() { completed <- struct{}{} }()
				w.deliver(ctx, record)
			}()
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-completed:
			active--
		}
	}
	for range active {
		<-completed
	}
}

func (w *Worker) poll(ctx context.Context, available int) []Record {
	now := w.now()
	if w.nextRecoveryAt.IsZero() || !now.Before(w.nextRecoveryAt) {
		w.nextRecoveryAt = now.Add(staleRecoveryPeriod)
		if err := w.Service.repository.RecoverStale(ctx, now.Add(-staleAttemptAge)); err != nil {
			w.logf("recover stale deliveries failed: %v", err)
		}
	}
	if w.nextPruneAt.IsZero() || !now.Before(w.nextPruneAt) {
		w.nextPruneAt = now.Add(prunePeriod)
		if err := w.Service.repository.PruneOutgoingMessages(ctx, now); err != nil {
			w.logf("prune delivered messages failed: %v", err)
		}
	}
	if available <= 0 {
		return nil
	}
	if err := w.Service.repository.ExpireDue(ctx, now); err != nil {
		w.logf("expire deliveries failed: %v", err)
		return nil
	}
	records, err := w.Service.repository.ClaimDue(ctx, now, available, w.Service.UnavailablePlatforms()...)
	if err != nil {
		w.logf("claim deliveries failed: %v", err)
		return nil
	}
	return records
}

func (w *Worker) deliver(ctx context.Context, record Record) {
	attempt, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	var outcome Outcome
	if w.BeforeDeliver != nil {
		if err := w.BeforeDeliver(attempt, record); err != nil {
			outcome = Outcome{State: OutcomeRetryable, Code: "refresh_failed", Err: err}
		}
	}
	if outcome.State == "" {
		outcome = w.Service.DeliverRecord(attempt, record)
	}
	maxAttempts := w.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	if outcome.State == OutcomeRetryable && record.Attempts >= maxAttempts {
		outcome.State = OutcomeRejected
		outcome.Code = "attempts_exhausted"
	}
	nextAttempt := time.Time{}
	if outcome.State == OutcomeRetryable {
		nextAttempt = w.now().Add(retryDelay(record.Attempts))
	}
	complete, cancelComplete := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelComplete()
	if err := w.Service.repository.Complete(complete, record.ID, outcome, nextAttempt); err != nil {
		w.logf("complete delivery %d failed: %v", record.ID, err)
	}
	w.logf("delivery timing: outbox_id=%d platform=%s kind=%s attempt=%d state=%s code=%s age_at_claim_ms=%d render_ms=%d send_ms=%d",
		record.ID, record.Message.Target.Platform, record.Message.Kind, record.Attempts, outcome.State, outcome.Code,
		record.AttemptStartedAt.Sub(record.CreatedAt).Milliseconds(), outcome.renderDuration.Milliseconds(), outcome.sendDuration.Milliseconds())
}

func retryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := 5 * time.Second
	for range attempt - 1 {
		if delay >= 10*time.Minute {
			return 10 * time.Minute
		}
		delay *= 2
	}
	if delay > 10*time.Minute {
		return 10 * time.Minute
	}
	return delay
}

func (w *Worker) now() time.Time {
	if w != nil && w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

func (w *Worker) logf(format string, args ...any) {
	if w != nil && w.Logger != nil {
		w.Logger.Printf(format, args...)
	}
}
