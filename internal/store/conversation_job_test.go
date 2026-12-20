package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/message"
)

func TestConversationJobOutputCommitRequiresLiveLeaseAndTerminalOperations(t *testing.T) {
	t.Run("nonterminal operation", func(t *testing.T) {
		s := openConversationJobTestStore(t)
		ctx := t.Context()
		ident := conversationJobTestIdentity()
		now := time.Now().UTC()
		job := enqueueConversationJobTest(t, s, ident, "output-terminal-barrier", ConversationJobEnqueue{ExpiresAt: now.Add(time.Hour)})
		claimed, err := s.ClaimConversationJob(ctx, ident, now)
		if err != nil || claimed == nil {
			t.Fatalf("claim=%#v err=%v", claimed, err)
		}
		if _, _, err := s.PrepareCapabilityExecution(ctx, CapabilityExecutionPrepare{
			Identity: ident, JobID: job.ID, LeaseToken: claimed.LeaseToken, DedupeKey: "output-terminal-read",
			Capability: "course", Effect: "read",
		}); err != nil {
			t.Fatal(err)
		}
		_, err = s.CommitConversationJobOutput(ctx, ConversationJobOutputCommit{
			JobID: job.ID, LeaseToken: claimed.LeaseToken,
			Messages: []message.Outbound{{
				Kind: "agent", Target: message.Conversation{Platform: ident.Platform, Type: ident.ConversationType, ID: ident.ConversationID},
				Content: message.Content{Parts: []message.ContentPart{{Text: "premature"}}}, DedupeKey: "output-terminal-final",
			}},
			Transition: ConversationJobTransition{State: ConversationJobStateCompleted},
		})
		if !errors.Is(err, ErrConversationJobHasNonterminalOperations) {
			t.Fatalf("output commit bypassed operation barrier: %v", err)
		}
		if got := mustGetConversationJob(t, s, job.ID); got.State != ConversationJobStateRunning {
			t.Fatalf("failed output transaction changed job=%#v", got)
		}
		var count int64
		if err := s.db.Model(&outgoingMessageRow{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("failed output transaction rows=%d err=%v", count, err)
		}
	})

	t.Run("expired lease", func(t *testing.T) {
		s := openConversationJobTestStore(t)
		ctx := t.Context()
		ident := conversationJobTestIdentity()
		claimAt := time.Now().UTC()
		job := enqueueConversationJobTest(t, s, ident, "output-expired-lease", ConversationJobEnqueue{ExpiresAt: claimAt.Add(time.Hour)})
		claimed, err := s.ClaimConversationJob(ctx, ident, claimAt)
		if err != nil || claimed == nil {
			t.Fatalf("claim=%#v err=%v", claimed, err)
		}
		if err := s.db.Model(&conversationJobRow{}).Where("id = ?", job.ID).Update("expires_at", claimAt.Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitConversationJobOutput(ctx, ConversationJobOutputCommit{
			JobID: job.ID, LeaseToken: claimed.LeaseToken,
			Transition: ConversationJobTransition{State: ConversationJobStateCompleted},
		}); err == nil {
			t.Fatal("expired job committed output before expiry poller")
		}
		if got := mustGetConversationJob(t, s, job.ID); got.State != ConversationJobStateRunning {
			t.Fatalf("expired output attempt changed job=%#v", got)
		}
	})
}

func TestConversationJobEnqueueIsIdempotentAndSequencesPerConversation(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	ident := conversationJobTestIdentity()
	expires := time.Now().UTC().Add(time.Hour)

	first, created, err := s.EnqueueConversationJob(ctx, ConversationJobEnqueue{
		Identity:      ident,
		SourceEventID: "event-1",
		Input:         ConversationJobInput{Text: "查课表"},
		Invocation:    ConversationJobInvocation{Name: "schedule", Args: []string{"today"}},
		ExpiresAt:     expires,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created || first.ID <= 0 || first.Sequence != 1 || first.Revision != 1 || first.State != ConversationJobStateQueued {
		t.Fatalf("first enqueue = %#v, created=%v", first, created)
	}
	if first.Input.Text != "查课表" || first.Invocation.Name != "schedule" || first.InputJSON == "" || first.InvocationJSON == "" {
		t.Fatalf("typed JSON fields were not persisted: %#v", first)
	}

	duplicate, created, err := s.EnqueueConversationJob(ctx, ConversationJobEnqueue{
		Identity:      ident,
		SourceEventID: " event-1 ",
		InputJSON:     `{"text":"different"}`,
		ExpiresAt:     expires,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created || duplicate.ID != first.ID || duplicate.Sequence != first.Sequence || duplicate.Input.Text != first.Input.Text {
		t.Fatalf("duplicate enqueue = %#v, created=%v", duplicate, created)
	}

	second, created, err := s.EnqueueConversationJob(ctx, ConversationJobEnqueue{
		Identity:      ident,
		SourceEventID: "event-2",
		InputJSON:     `{"text":"明天"}`,
		InvocationJSON: `{
			"command": "schedule"
		}`,
		ExpiresAt: expires,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created || second.Sequence != 2 {
		t.Fatalf("second enqueue = %#v, created=%v", second, created)
	}

	other := ident
	other.ConversationID = "other"
	third, created, err := s.EnqueueConversationJob(ctx, ConversationJobEnqueue{
		Identity:      other,
		SourceEventID: "event-3",
		ExpiresAt:     expires,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created || third.Sequence != 1 {
		t.Fatalf("other conversation sequence = %#v, created=%v", third, created)
	}
}

func TestLoginControlsWhileWaitingForAuthorization(t *testing.T) {
	for _, command := range []string{"login", "login status"} {
		t.Run(command, func(t *testing.T) {
			s := openConversationJobTestStore(t)
			ctx := t.Context()
			ident := conversationJobTestIdentity()
			now := time.Now().UTC()
			first := enqueueConversationJobTest(t, s, ident, "schedule", ConversationJobEnqueue{})
			control := enqueueConversationJobTest(t, s, ident, "check", ConversationJobEnqueue{Invocation: ConversationJobInvocation{Name: "login", Command: command}})
			next := enqueueConversationJobTest(t, s, ident, "later", ConversationJobEnqueue{})
			claim := func(want int64) ConversationJob {
				t.Helper()
				job, err := s.ClaimNextConversationJob(ctx, now)
				if err != nil || job == nil || job.ID != want {
					t.Fatalf("want job %d, got %#v err=%v", want, job, err)
				}
				return *job
			}
			busy := func() {
				t.Helper()
				if job, err := s.ClaimConversationJob(ctx, ident, now); err != nil || job != nil {
					t.Fatalf("concurrent job=%#v err=%v", job, err)
				}
			}
			complete := func(job ConversationJob) {
				t.Helper()
				if ok, err := s.CompleteConversationJob(ctx, job.ID, job.LeaseToken); err != nil || !ok {
					t.Fatalf("complete %d: %v %v", job.ID, ok, err)
				}
			}
			running := claim(first.ID)
			busy()
			if ok, err := s.TransitionConversationJob(ctx, first.ID, running.LeaseToken, ConversationJobTransition{State: ConversationJobStateWaitingAuth}); err != nil || !ok {
				t.Fatalf("wait for auth: %v %v", ok, err)
			}
			checks, err := s.ClaimDirectConversationJobs(ctx, now, 10)
			if err != nil || len(checks) != 1 || checks[0].ID != control.ID {
				t.Fatalf("login controls=%#v err=%v", checks, err)
			}
			// A poll may release the earlier job while the manual check is in flight.
			if err := s.UnblockConversationJobsAfterAuth(ctx, ident, now); err != nil {
				t.Fatal(err)
			}
			busy()
			complete(checks[0])
			complete(claim(first.ID))
			complete(claim(next.ID))
		})
	}
}

func TestConversationJobFIFOAndLeaseCAS(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	ident := conversationJobTestIdentity()
	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(time.Hour)

	first := enqueueConversationJobTest(t, s, ident, "fifo-1", ConversationJobEnqueue{ExpiresAt: expires})
	second := enqueueConversationJobTest(t, s, ident, "fifo-2", ConversationJobEnqueue{ExpiresAt: expires})

	claimed, err := s.ClaimConversationJob(ctx, ident, now)
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil || claimed.ID != first.ID || claimed.Sequence != 1 || claimed.Attempts != 1 || claimed.LeaseToken == "" {
		t.Fatalf("first claim = %#v", claimed)
	}
	if next, err := s.ClaimConversationJob(ctx, ident, now); err != nil {
		t.Fatal(err)
	} else if next != nil {
		t.Fatalf("later FIFO job bypassed running predecessor: %#v", next)
	}

	if ok, err := s.TransitionConversationJob(ctx, first.ID, "stale-token", ConversationJobTransition{
		State: ConversationJobStateWaitingAuth,
	}); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("stale lease token changed the job")
	}
	if ok, err := s.TransitionConversationJob(ctx, first.ID, claimed.LeaseToken, ConversationJobTransition{
		State: ConversationJobStateWaitingAuth,
	}); err != nil {
		t.Fatal(err)
	} else if !ok {
		t.Fatal("valid lease token did not transition the job")
	}
	if got := mustGetConversationJob(t, s, first.ID); got.State != ConversationJobStateWaitingAuth || got.WaitReason != ConversationJobWaitReasonAuth || got.LeaseToken != "" {
		t.Fatalf("waiting auth job = %#v", got)
	}
	if next, err := s.ClaimConversationJob(ctx, ident, now); err != nil {
		t.Fatal(err)
	} else if next != nil {
		t.Fatalf("job after waiting predecessor was claimed: %#v", next)
	}
	if err := s.UnblockConversationJobsAfterAuth(ctx, ident, now); err != nil {
		t.Fatal(err)
	}
	claimed, err = s.ClaimConversationJob(ctx, ident, now)
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil || claimed.ID != first.ID || claimed.Revision != 2 || claimed.Attempts != 2 {
		t.Fatalf("unblocked first claim = %#v", claimed)
	}
	if ok, err := s.CompleteConversationJob(ctx, first.ID, claimed.LeaseToken); err != nil {
		t.Fatal(err)
	} else if !ok {
		t.Fatal("valid completion CAS failed")
	}
	if ok, err := s.CompleteConversationJob(ctx, first.ID, claimed.LeaseToken); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("terminal job was completed twice")
	}

	claimed, err = s.ClaimConversationJob(ctx, ident, now)
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil || claimed.ID != second.ID || claimed.Sequence != 2 {
		t.Fatalf("second FIFO claim = %#v", claimed)
	}
}

func TestConversationJobConcurrentClaimsAreExclusive(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	ident := conversationJobTestIdentity()
	job := enqueueConversationJobTest(t, s, ident, "claim-once", ConversationJobEnqueue{ExpiresAt: time.Now().UTC().Add(time.Hour)})
	now := time.Now().UTC()

	const workers = 12
	var wg sync.WaitGroup
	claims := make(chan *ConversationJob, workers)
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := s.ClaimConversationJob(ctx, ident, now)
			if err != nil {
				errs <- err
				return
			}
			if claimed != nil {
				claims <- claimed
			}
		}()
	}
	wg.Wait()
	close(claims)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var claimed []*ConversationJob
	for job := range claims {
		claimed = append(claimed, job)
	}
	if len(claimed) != 1 || claimed[0].ID != job.ID {
		t.Fatalf("concurrent claims = %#v", claimed)
	}
}

func TestCapabilityConfirmationAndAuthReleaseAreOnceOnly(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	ident := conversationJobTestIdentity()
	now := time.Now().UTC()
	expires := now.Add(time.Hour)
	confirmation := enqueueConversationJobTest(t, s, ident, "confirm", ConversationJobEnqueue{
		ExpiresAt: expires,
	})
	claimedConfirmation, err := s.ClaimConversationJob(ctx, ident, now)
	if err != nil || claimedConfirmation == nil {
		t.Fatalf("claim confirmation job=%#v err=%v", claimedConfirmation, err)
	}
	operation, created, err := s.PrepareCapabilityExecution(ctx, CapabilityExecutionPrepare{
		Identity: ident, JobID: confirmation.ID, LeaseToken: claimedConfirmation.LeaseToken, DedupeKey: "confirm-once", Capability: "logout",
		Effect: "destructive", RequiresConfirmation: true,
	})
	if err != nil || !created {
		t.Fatalf("prepare confirmation: created=%v err=%v", created, err)
	}
	outboxID := commitTestConfirmationReceipt(t, s, ctx, *claimedConfirmation, operation.ID, "confirm-once-output")
	acceptTestConfirmationReceipt(t, s, ctx, outboxID)

	const consumers = 10
	var wg sync.WaitGroup
	consumed := make(chan *ConversationJob, consumers)
	resolved := make(chan *CapabilityExecution, consumers)
	errs := make(chan error, consumers)
	for index := range consumers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			execution, job, err := s.ResolveCapabilityConfirmation(ctx, ident, CapabilityConfirmationDecision{Approved: true, SourceEventID: fmt.Sprintf("confirmation-%d", index)}, now)
			if err != nil {
				errs <- err
				return
			}
			if job != nil {
				consumed <- job
			}
			if execution != nil {
				resolved <- execution
			}
		}()
	}
	wg.Wait()
	close(consumed)
	close(resolved)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var confirmations []*ConversationJob
	for job := range consumed {
		confirmations = append(confirmations, job)
	}
	if len(confirmations) != 1 || confirmations[0].ID != confirmation.ID || confirmations[0].Revision != 2 || confirmations[0].State != ConversationJobStateQueued {
		t.Fatalf("confirmation consumes = %#v", confirmations)
	}
	var operations []*CapabilityExecution
	for execution := range resolved {
		operations = append(operations, execution)
	}
	if len(operations) != 1 || operations[0].ID != operation.ID || operations[0].State != CapabilityExecutionApproved {
		t.Fatalf("confirmation resolutions = %#v", operations)
	}
	if got := mustGetConversationJob(t, s, confirmation.ID); got.WaitReason != ConversationJobWaitReasonNone {
		t.Fatalf("consumed confirmation wait reason = %q", got.WaitReason)
	}

	auth := enqueueConversationJobTest(t, s, ident, "auth", ConversationJobEnqueue{
		State:     ConversationJobStateWaitingAuth,
		ExpiresAt: expires,
	})
	if err := s.UnblockConversationJobsAfterAuth(ctx, ident, now); err != nil {
		t.Fatal(err)
	}
	if got := mustGetConversationJob(t, s, auth.ID); got.State != ConversationJobStateQueued || got.Revision != 2 || got.WaitReason != ConversationJobWaitReasonNone {
		t.Fatalf("auth release = %#v", got)
	}
	if err := s.UnblockConversationJobsAfterAuth(ctx, ident, now); err != nil {
		t.Fatal(err)
	}
}

func TestConversationJobOutputCommitMakesConfirmationVisibleAtomically(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	ident := conversationJobTestIdentity()
	now := time.Now().UTC()
	job := enqueueConversationJobTest(t, s, ident, "atomic-confirmation", ConversationJobEnqueue{ExpiresAt: now.Add(time.Hour)})
	claimed, err := s.ClaimConversationJob(ctx, ident, now)
	if err != nil || claimed == nil || claimed.ID != job.ID {
		t.Fatalf("claim job=%#v err=%v", claimed, err)
	}
	execution, created, err := s.PrepareCapabilityExecution(ctx, CapabilityExecutionPrepare{
		Identity: ident, JobID: job.ID, DedupeKey: "atomic-confirmation-op", Capability: "subscription",
		Effect: "mutation", RequiresConfirmation: true,
		Receipt: CapabilityReceipt{Action: "待确认订阅", Resource: "课程", Subject: "数学分析（程艺，2026年秋季学期）"},
	})
	if err != nil || !created {
		t.Fatalf("prepare execution=%#v created=%v err=%v", execution, created, err)
	}
	outbound := message.Outbound{
		Kind: "confirmation", Target: message.Conversation{Platform: ident.Platform, Type: ident.ConversationType, ID: ident.ConversationID},
		Content: message.Content{Parts: []message.ContentPart{{Text: "请确认\n#待确认订阅课程{数学分析（程艺，2026年秋季学期）}"}}}, DedupeKey: "atomic-confirmation-output",
	}
	outputs, err := s.CommitConversationJobOutput(ctx, ConversationJobOutputCommit{
		JobID: job.ID, LeaseToken: claimed.LeaseToken, Messages: []message.Outbound{outbound}, ReceiptIDs: []string{execution.ID},
		Transition: ConversationJobTransition{State: ConversationJobStateWaitingConfirmation},
	})
	if err != nil || len(outputs) != 1 || !outputs[0].Created {
		t.Fatalf("commit outputs=%#v err=%v", outputs, err)
	}
	acceptTestConfirmationReceipt(t, s, ctx, outputs[0].Record.ID)
	if got := mustGetConversationJob(t, s, job.ID); got.State != ConversationJobStateWaitingConfirmation || got.LeaseToken != "" {
		t.Fatalf("committed job=%#v", got)
	}
	gotExecution, found, err := s.CapabilityExecution(ctx, execution.ID)
	if err != nil || !found || gotExecution.ReceiptState != CapabilityExecutionAwaitingConfirmation || gotExecution.ReceiptSentAt == nil {
		t.Fatalf("committed execution=%#v found=%v err=%v", gotExecution, found, err)
	}
	resolved, released, err := s.ResolveCapabilityConfirmation(ctx, ident, CapabilityConfirmationDecision{Approved: true, SourceEventID: "conversation_job_test-confirmation-2"}, now.Add(time.Second))
	if err != nil || resolved == nil || released == nil || resolved.ID != execution.ID || released.ID != job.ID {
		t.Fatalf("immediate confirmation resolved=%#v released=%#v err=%v", resolved, released, err)
	}
}

func TestConversationJobOutputCommitRollsBackJobReceiptAndOutboxTogether(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	ident := conversationJobTestIdentity()
	now := time.Now().UTC()
	job := enqueueConversationJobTest(t, s, ident, "atomic-rollback", ConversationJobEnqueue{ExpiresAt: now.Add(time.Hour)})
	claimed, err := s.ClaimConversationJob(ctx, ident, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim job=%#v err=%v", claimed, err)
	}
	execution, created, err := s.PrepareCapabilityExecution(ctx, CapabilityExecutionPrepare{
		Identity: ident, JobID: job.ID, DedupeKey: "atomic-rollback-op", Capability: "subscription",
		Effect: "mutation", RequiresConfirmation: true,
	})
	if err != nil || !created {
		t.Fatalf("prepare execution=%#v created=%v err=%v", execution, created, err)
	}
	_, err = s.CommitConversationJobOutput(ctx, ConversationJobOutputCommit{
		JobID: job.ID, LeaseToken: claimed.LeaseToken,
		Messages: []message.Outbound{{DedupeKey: "atomic-invalid-output"}}, ReceiptIDs: []string{execution.ID},
		Transition: ConversationJobTransition{State: ConversationJobStateWaitingConfirmation},
	})
	if err == nil {
		t.Fatal("invalid outbound unexpectedly committed")
	}
	if got := mustGetConversationJob(t, s, job.ID); got.State != ConversationJobStateRunning || got.LeaseToken != claimed.LeaseToken {
		t.Fatalf("rolled-back job=%#v", got)
	}
	gotExecution, found, err := s.CapabilityExecution(ctx, execution.ID)
	if err != nil || !found || gotExecution.ReceiptState != "" || gotExecution.ReceiptSentAt != nil {
		t.Fatalf("rolled-back execution=%#v found=%v err=%v", gotExecution, found, err)
	}
	var outgoing int64
	if err := s.db.WithContext(ctx).Model(&outgoingMessageRow{}).Count(&outgoing).Error; err != nil {
		t.Fatal(err)
	}
	if outgoing != 0 {
		t.Fatalf("rolled-back outgoing messages=%d", outgoing)
	}
}

func TestGroupConversationWaitsAreScopedToActor(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	expires := now.Add(time.Hour)
	first := Identity{Platform: "napcat", UserID: "41", ConversationType: "group", ConversationID: "100"}
	second := first
	second.UserID = "42"

	waiting := enqueueConversationJobTest(t, s, first, "actor-one-confirm", ConversationJobEnqueue{ExpiresAt: expires})
	firstClaim, err := s.ClaimConversationJob(ctx, first, now)
	if err != nil || firstClaim == nil {
		t.Fatalf("claim first actor job=%#v err=%v", firstClaim, err)
	}
	firstExecution, created, err := s.PrepareCapabilityExecution(ctx, CapabilityExecutionPrepare{
		Identity: first, JobID: waiting.ID, LeaseToken: firstClaim.LeaseToken, DedupeKey: "actor-one-confirm", Capability: "logout",
		Effect: "destructive", RequiresConfirmation: true,
	})
	if err != nil || !created {
		t.Fatalf("prepare actor confirmation: created=%v err=%v", created, err)
	}
	outboxID := commitTestConfirmationReceipt(t, s, ctx, *firstClaim, firstExecution.ID, "actor-one-confirm-output")
	acceptTestConfirmationReceipt(t, s, ctx, outboxID)
	queued := enqueueConversationJobTest(t, s, second, "actor-two-command", ConversationJobEnqueue{ExpiresAt: expires})

	claimed, err := s.ClaimNextConversationJob(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil || claimed.ID != queued.ID {
		t.Fatalf("second actor was blocked by first actor: %#v", claimed)
	}
	if ok, err := s.CompleteConversationJob(ctx, claimed.ID, claimed.LeaseToken); err != nil || !ok {
		t.Fatalf("complete second actor job: ok=%v err=%v", ok, err)
	}

	_, consumed, err := s.ResolveCapabilityConfirmation(ctx, second, CapabilityConfirmationDecision{Approved: true, SourceEventID: "conversation_job_test-confirmation-3"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if consumed != nil {
		t.Fatalf("second actor consumed first actor confirmation: %#v", consumed)
	}
	_, consumed, err = s.ResolveCapabilityConfirmation(ctx, first, CapabilityConfirmationDecision{Approved: true, SourceEventID: "conversation_job_test-confirmation-4"}, now)
	if err != nil || consumed == nil || consumed.ID != waiting.ID {
		t.Fatalf("first actor confirmation = %#v err=%v", consumed, err)
	}

	auth := enqueueConversationJobTest(t, s, first, "actor-one-auth", ConversationJobEnqueue{
		State: ConversationJobStateWaitingAuth, ExpiresAt: expires,
	})
	if err := s.UnblockConversationJobsAfterAuth(ctx, second, now); err != nil {
		t.Fatal(err)
	}
	if got := mustGetConversationJob(t, s, auth.ID); got.State != ConversationJobStateWaitingAuth {
		t.Fatalf("second actor released first actor auth wait: %#v", got)
	}
}

func TestConversationJobHeartbeatsKeepLongRunningWorkAlive(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := t.Context()
	ident := conversationJobTestIdentity()
	now := time.Now().UTC()
	job := enqueueConversationJobTest(t, s, ident, "long-running", ConversationJobEnqueue{ExpiresAt: now.Add(ConversationJobTTL)})
	claim, err := s.ClaimConversationJob(ctx, ident, now)
	if err != nil || claim == nil {
		t.Fatalf("claim: %v", err)
	}
	// Simulate an hour of healthy work, beyond both old execution limits and
	// the original task TTL. Recovery must not reclaim a live worker.
	for minute := 1; minute <= 60; minute++ {
		at := now.Add(time.Duration(minute) * time.Minute)
		ok, err := s.RenewConversationJobLease(ctx, job.ID, claim.LeaseToken, at)
		if err != nil || !ok {
			t.Fatalf("heartbeat %d: %v", minute, err)
		}
		if err := s.RecoverConversationJobLeases(ctx, at); err != nil {
			t.Fatal(err)
		}
		if err := s.ExpireConversationJobs(ctx, at); err != nil {
			t.Fatal(err)
		}
		if got := mustGetConversationJob(t, s, job.ID); got.State != ConversationJobStateRunning {
			t.Fatalf("live worker was interrupted: %s", got.State)
		}
	}
	if ok, err := s.RenewConversationJobLease(ctx, job.ID, "stale-worker", now.Add(time.Hour)); err != nil || ok {
		t.Fatal("stale worker renewed the job")
	}
	if err := s.RecoverConversationJobLeases(ctx, now.Add(time.Hour+ConversationJobLease+time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := mustGetConversationJob(t, s, job.ID); got.State != ConversationJobStateRetryWait {
		t.Fatal("lost worker was not recovered")
	}
	if ok, err := s.RenewConversationJobLease(ctx, job.ID, claim.LeaseToken, now.Add(time.Hour+ConversationJobLease+time.Second)); err != nil || ok {
		t.Fatal("recovered claim was revived by old worker")
	}
}

func TestConversationJobLeaseRecoveryExpiryAndTerminalProtection(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	ident := conversationJobTestIdentity()
	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(time.Hour)

	running := enqueueConversationJobTest(t, s, ident, "recover", ConversationJobEnqueue{ExpiresAt: expires})
	claimed, err := s.ClaimConversationJob(ctx, ident, now)
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil || claimed.ID != running.ID {
		t.Fatalf("recoverable job claim = %#v", claimed)
	}
	runningExecution, created, err := s.PrepareCapabilityExecution(ctx, CapabilityExecutionPrepare{
		Identity: ident, JobID: running.ID, DedupeKey: "recover-running-operation",
		Capability: "subscription", Effect: "mutation",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created || runningExecution.State != CapabilityExecutionApproved {
		t.Fatalf("prepare running execution=%#v created=%v err=%v", runningExecution, created, err)
	}
	claimedExecution, execute, err := s.ClaimCapabilityExecutionForJob(ctx, runningExecution.ID, running.ID, claimed.LeaseToken)
	if err != nil || !execute || claimedExecution.State != CapabilityExecutionRunning {
		t.Fatalf("claim running execution=%#v execute=%v err=%v", claimedExecution, execute, err)
	}
	recoveryAt := now.Add(3 * time.Minute)
	if err := s.RecoverConversationJobLeases(ctx, recoveryAt, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := mustGetConversationJob(t, s, running.ID); got.State != ConversationJobStateRetryWait || got.Revision != 1 || got.LeaseToken != "" || got.LastError == "" {
		t.Fatalf("recovered job = %#v", got)
	}
	gotExecution, found, err := s.CapabilityExecution(ctx, runningExecution.ID)
	if err != nil || !found || gotExecution.State != CapabilityExecutionUnknown || gotExecution.FinishedAt == nil || gotExecution.Error == "" {
		t.Fatalf("recovered execution=%#v found=%v err=%v", gotExecution, found, err)
	}
	claimed, err = s.ClaimConversationJob(ctx, ident, recoveryAt)
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil || claimed.ID != running.ID || claimed.Revision != 1 || claimed.Attempts != 2 {
		t.Fatalf("reclaimed job = %#v", claimed)
	}
	if ok, err := s.CompleteConversationJob(ctx, claimed.ID, claimed.LeaseToken); err != nil {
		t.Fatal(err)
	} else if !ok {
		t.Fatal("reclaimed job completion failed")
	}
	if err := s.ExpireConversationJobs(ctx, recoveryAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := mustGetConversationJob(t, s, running.ID); got.State != ConversationJobStateCompleted {
		t.Fatalf("terminal job changed during expiry = %#v", got)
	}

	expiring := enqueueConversationJobTest(t, s, ident, "expire", ConversationJobEnqueue{ExpiresAt: now.Add(time.Second)})
	if err := s.ExpireConversationJobs(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := mustGetConversationJob(t, s, expiring.ID); got.State != ConversationJobStateExpired || got.LeaseToken != "" {
		t.Fatalf("expired job = %#v", got)
	}
	if claimed, err := s.ClaimConversationJob(ctx, ident, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	} else if claimed != nil {
		t.Fatalf("expired job was claimable = %#v", claimed)
	}
}

func openConversationJobTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func conversationJobTestIdentity() Identity {
	return Identity{Platform: "napcat", UserID: "user-1", ConversationType: "private", ConversationID: "conversation-1"}
}

func enqueueConversationJobTest(t *testing.T, s *Store, ident Identity, source string, input ConversationJobEnqueue) ConversationJob {
	t.Helper()
	input.Identity = ident
	input.SourceEventID = source
	if input.ExpiresAt.IsZero() {
		input.ExpiresAt = time.Now().UTC().Add(time.Hour)
	}
	job, created, err := s.EnqueueConversationJob(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatalf("test enqueue %q was deduplicated", source)
	}
	return job
}

func mustGetConversationJob(t *testing.T, s *Store, id int64) *ConversationJob {
	t.Helper()
	job, err := s.GetConversationJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if job == nil {
		t.Fatalf("conversation job %d is missing", id)
	}
	return job
}

func TestConversationJobMergeWindowFoldsRapidFollowUps(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := t.Context()
	ident := conversationJobTestIdentity()
	window := 3 * time.Second
	merge := func(existing, incoming ConversationJobInput) (ConversationJobInput, bool) {
		return ConversationJobInput{Text: existing.Text + "\n" + incoming.Text}, true
	}
	enqueue := func(source, text string) ConversationJobEnqueue {
		return ConversationJobEnqueue{
			Input: ConversationJobInput{Text: text}, RetryAt: time.Now().UTC().Add(window),
			ExpiresAt: time.Now().UTC().Add(time.Hour), MergeWindow: window, Merge: merge,
		}
	}

	first := enqueueConversationJobTest(t, s, ident, "merge-1", enqueue("merge-1", "first"))
	if first.RetryAt.IsZero() {
		t.Fatal("first job is claimable inside the merge window")
	}
	if claimed, err := s.ClaimConversationJob(ctx, ident); err != nil || claimed != nil {
		t.Fatalf("claimed inside the merge window: %#v err=%v", claimed, err)
	}

	mergedJob, created, err := s.EnqueueConversationJob(ctx, func() ConversationJobEnqueue {
		input := enqueue("merge-2", "second")
		input.Identity = ident
		input.SourceEventID = "merge-2"
		return input
	}())
	if err != nil || created || mergedJob.ID != first.ID {
		t.Fatalf("merge created=%v job=%#v err=%v", created, mergedJob, err)
	}
	if mergedJob.Input.Text != "first\nsecond" {
		t.Fatalf("merged input=%q", mergedJob.Input.Text)
	}
	if got := mustGetConversationJob(t, s, first.ID); got.Revision != 2 {
		t.Fatalf("merged job revision=%d", got.Revision)
	}

	if !mergedJob.RetryAt.Equal(first.RetryAt) {
		t.Fatalf("merge advanced the initial deadline: %v -> %v", first.RetryAt, mergedJob.RetryAt)
	}
	replay := enqueue("merge-2", "second")
	replay.Identity = ident
	replay.SourceEventID = "merge-2"
	got, created, err := s.EnqueueConversationJob(ctx, replay)
	if err != nil || created || got.ID != first.ID || got.Input.Text != "first\nsecond" || got.Revision != mergedJob.Revision {
		t.Fatalf("replayed merged input: job=%#v created=%v err=%v", got, created, err)
	}

	// A different actor in the same conversation is a different lane.
	other := ident
	other.UserID = "user-2"
	otherJob, created, err := s.EnqueueConversationJob(ctx, func() ConversationJobEnqueue {
		input := enqueue("merge-other", "other actor")
		input.Identity = other
		input.SourceEventID = "merge-other"
		return input
	}())
	if err != nil || !created || otherJob.ID == first.ID {
		t.Fatalf("other lane merged: created=%v job=%#v err=%v", created, otherJob, err)
	}

	// Jobs carrying a command invocation are never merge targets.
	commandJob, created, err := s.EnqueueConversationJob(ctx, ConversationJobEnqueue{
		Identity: ident, SourceEventID: "merge-command", Input: ConversationJobInput{Text: "/weather"},
		Invocation: ConversationJobInvocation{Name: "weather", Command: "/weather"},
		ExpiresAt:  time.Now().UTC().Add(time.Hour),
	})
	if err != nil || !created {
		t.Fatalf("command enqueue created=%v err=%v", created, err)
	}
	if _, created, err := s.EnqueueConversationJob(ctx, func() ConversationJobEnqueue {
		input := enqueue("merge-3", "third")
		input.Identity = ident
		input.SourceEventID = "merge-3"
		return input
	}()); err != nil || !created {
		t.Fatalf("merged into command job: created=%v err=%v", created, err)
	}
	_ = commandJob

	// After the window the merged job is claimable and carries both texts.
	claimed, err := s.ClaimConversationJob(ctx, ident, time.Now().UTC().Add(2*window))
	if err != nil || claimed == nil || claimed.ID != first.ID {
		t.Fatalf("claim after window=%#v err=%v", claimed, err)
	}
	if claimed.Input.Text != "first\nsecond" {
		t.Fatalf("claimed input=%q", claimed.Input.Text)
	}
}

func TestConversationJobDoesNotMergeAfterDeadlineWhileQueued(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := t.Context()
	ident := conversationJobTestIdentity()
	const window = time.Minute
	first := enqueueConversationJobTest(t, s, ident, "from-earlier-burst", ConversationJobEnqueue{
		Input: ConversationJobInput{Text: "first"}, RetryAt: time.Now().Add(-time.Second),
	})
	second, created, err := s.EnqueueConversationJob(ctx, ConversationJobEnqueue{
		Identity: ident, SourceEventID: "from-next-burst",
		Input: ConversationJobInput{Text: "second"}, MergeWindow: window, RetryAt: time.Now().Add(window),
		Merge: func(_, _ ConversationJobInput) (ConversationJobInput, bool) {
			t.Fatal("an expired merge window should not call the merger")
			return ConversationJobInput{}, false
		},
	})
	if err != nil || !created || second.ID == first.ID {
		t.Fatalf("late input: job=%#v created=%v err=%v", second, created, err)
	}
}

func TestConversationJobEnqueueRetryAtStateRules(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := t.Context()
	ident := conversationJobTestIdentity()
	// Queued jobs may carry an earliest claim time.
	if _, _, err := s.EnqueueConversationJob(ctx, ConversationJobEnqueue{
		Identity: ident, SourceEventID: "retryat-queued", Input: ConversationJobInput{Text: "hi"},
		ExpiresAt: time.Now().UTC().Add(time.Hour), RetryAt: time.Now().UTC().Add(time.Minute),
	}); err != nil {
		t.Fatalf("queued job with retry_at rejected: %v", err)
	}
	// Other wait states must not.
	if _, _, err := s.EnqueueConversationJob(ctx, ConversationJobEnqueue{
		Identity: ident, SourceEventID: "retryat-auth", Input: ConversationJobInput{Text: "hi"},
		State: ConversationJobStateWaitingAuth, WaitReason: ConversationJobWaitReasonAuth,
		ExpiresAt: time.Now().UTC().Add(time.Hour), RetryAt: time.Now().UTC().Add(time.Minute),
	}); err == nil {
		t.Fatal("waiting_auth job with retry_at accepted")
	}
}
