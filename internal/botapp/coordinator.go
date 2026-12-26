package botapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Life-USTC/Bot/internal/activity"
	"github.com/Life-USTC/Bot/internal/agent"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/routing"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

const (
	defaultJobPollInterval     = 250 * time.Millisecond
	defaultJobRecoveryInterval = time.Second
	defaultJobBatchSize        = 4
)

type CommandHandler interface {
	ExecuteCapability(context.Context, commands.Input, commands.CapabilityID, []string) (commands.CapabilityOutcome, error)
	DescribeInvocation(context.Context, commands.Input, commands.CapabilityID, []string) (commands.CapabilityInvocationDescription, error)
}

type AgentHandler interface {
	Run(context.Context, agent.Input) agent.Result
	Acknowledge(context.Context, int64, int, string) error
}

type Recorder interface {
	RecordInteraction(context.Context, store.Identity, store.Interaction) error
}

type Processor interface {
	Enqueue(context.Context, message.Inbound) error
}

// JobRepository is the durable source of truth for conversation work. The
// coordinator deliberately depends on this small contract instead of the
// concrete SQLite store so job scheduling and execution can be tested apart.
type JobRepository interface {
	commands.CommandImageStore
	ConfirmationPreference(context.Context, store.Identity, *bool) (bool, error)
	SaveDirectUserDisplayName(context.Context, store.Identity, string, time.Time) error
	EnqueueConversationJob(context.Context, store.ConversationJobEnqueue) (store.ConversationJob, bool, error)
	ClaimConversationJobs(context.Context, time.Time, int) ([]store.ConversationJob, error)
	ClaimDirectConversationJobs(context.Context, time.Time, int) ([]store.ConversationJob, error)
	CompleteConversationJob(context.Context, int64, string) (bool, error)
	FailConversationJob(context.Context, int64, string, string) (bool, error)
	ResolveCapabilityConfirmation(context.Context, store.Identity, store.CapabilityConfirmationDecision, ...time.Time) (*store.CapabilityExecution, *store.ConversationJob, error)
	PrepareCapabilityExecution(context.Context, store.CapabilityExecutionPrepare) (store.CapabilityExecution, bool, error)
	PrepareCapabilityExecutions(context.Context, []store.CapabilityExecutionPrepare) ([]store.CapabilityExecution, bool, error)
	CapabilityExecutionsForJob(context.Context, int64) ([]store.CapabilityExecution, error)
	UnsentCapabilityExecutionsForJob(context.Context, int64) ([]store.CapabilityExecution, error)
	ClaimCapabilityExecutionForJob(context.Context, string, int64, string) (store.CapabilityExecution, bool, error)
	DeferCapabilityExecutionForAuth(context.Context, string, string) (store.CapabilityExecution, error)
	FinishCapabilityExecution(context.Context, string, string, string, error) (store.CapabilityExecution, error)
	FinishCapabilityExecutionUnknown(context.Context, string, string, string, string) (store.CapabilityExecution, error)
	MarkStaleCapabilityExecutionUnknown(context.Context, string, int64, string, string) (store.CapabilityExecution, bool, error)
	AppendConversationEvent(context.Context, store.ConversationEvent) (store.ConversationEvent, bool, error)
	CommitConversationJobOutput(context.Context, store.ConversationJobOutputCommit) ([]store.ConversationJobCommittedOutput, error)
	RetryConversationJob(context.Context, int64, string, string) (bool, error)
	RecoverConversationJobLeases(context.Context, time.Time, ...time.Duration) error
	RenewConversationJobLease(context.Context, int64, string, time.Time) (bool, error)
	ExpireConversationJobs(context.Context, time.Time) error
}

// OutputSink persists delivery intents. Platform delivery is performed later
// by delivery.Worker; a platform timeout therefore cannot rerun a capability.
type OutputSink interface {
	Enqueue(context.Context, message.Outbound) (delivery.Record, bool, error)
}

type ReplyContextResolver interface {
	ResolveBotReply(context.Context, message.Conversation, string) (*message.ResponseContext, *message.QuotedMessage, error)
}

type CoordinatorConfig struct {
	Jobs         JobRepository
	Commands     CommandHandler
	Agent        AgentHandler
	Outputs      OutputSink
	Replies      ReplyContextResolver
	Recorder     Recorder
	ResolveMedia func(context.Context, message.Inbound) message.Inbound
	Activity     *activity.Tracker
	PollInterval time.Duration
	BatchSize    int
	// MergeWindow folds a rapid follow-up agent message into the still-queued
	// job of the same actor lane instead of starting a second run, covering
	// bursts like one-by-one message forwarding. Zero disables merging and
	// every message starts its own run immediately.
	MergeWindow time.Duration
	Logger      *log.Logger
}

// Coordinator owns the one durable pipeline used by live messages and
// resumed jobs. It is the only component allowed to turn a capability result
// into user-visible output.
type Coordinator struct {
	jobs           JobRepository
	commands       CommandHandler
	agent          AgentHandler
	outputs        OutputSink
	replies        ReplyContextResolver
	recorder       Recorder
	resolveMedia   func(context.Context, message.Inbound) message.Inbound
	activity       *activity.Tracker
	pollInterval   time.Duration
	batchSize      int
	mergeWindow    time.Duration
	nextRecoveryAt time.Time
	logger         *log.Logger
	wake           chan struct{}
	active         atomic.Int32
	activeAgent    atomic.Int32
	workers        sync.WaitGroup
}

type conversationJobPayload struct {
	Inbound    message.Inbound    `json:"inbound"`
	Route      routing.Action     `json:"route"`
	Activation routing.Activation `json:"activation"`
	Guide      string             `json:"guide,omitempty"`
}

const (
	// Merged bursts stay bounded so a flood of forwarded messages cannot grow
	// one job without limit; beyond the cap a new job takes over.
	maxMergedConversationText     = 16 << 10
	maxMergedConversationMedia    = 20
	maxMergedConversationForwards = 8
)

// mergeConversationJobInputs combines two agent-route jobs of one actor lane
// into a single agent input. The base job keeps its identity, routing, and
// source reference; the follow-up contributes its text, media, and forwarded
// content. Anything that does not decode as an agent payload declines.
func mergeConversationJobInputs(existing, incoming store.ConversationJobInput) (store.ConversationJobInput, bool) {
	var existingPayload, incomingPayload conversationJobPayload
	if err := json.Unmarshal(existing.Data, &existingPayload); err != nil {
		return store.ConversationJobInput{}, false
	}
	if err := json.Unmarshal(incoming.Data, &incomingPayload); err != nil {
		return store.ConversationJobInput{}, false
	}
	if existingPayload.Route != routing.ActionAgent || incomingPayload.Route != routing.ActionAgent ||
		len(existingPayload.Inbound.DeferredMedia) != 0 || len(incomingPayload.Inbound.DeferredMedia) != 0 {
		return store.ConversationJobInput{}, false
	}
	if len(existing.Text)+len(incoming.Text) > maxMergedConversationText ||
		len(existingPayload.Inbound.Media)+len(incomingPayload.Inbound.Media) > maxMergedConversationMedia ||
		len(existingPayload.Inbound.Forwarded)+len(incomingPayload.Inbound.Forwarded) > maxMergedConversationForwards {
		return store.ConversationJobInput{}, false
	}
	mergedInbound := mergeInboundMessages(existingPayload.Inbound, incomingPayload.Inbound)
	payload, err := json.Marshal(conversationJobPayload{
		Inbound: mergedInbound, Route: existingPayload.Route, Activation: existingPayload.Activation,
	})
	if err != nil {
		return store.ConversationJobInput{}, false
	}
	return store.ConversationJobInput{Text: mergedInbound.Text, Data: payload}, true
}

func mergeInboundMessages(base, extra message.Inbound) message.Inbound {
	switch {
	case base.Text == "":
		base.Text = strings.TrimSpace(extra.Text)
	case strings.TrimSpace(extra.Text) != "":
		base.Text += "\n" + strings.TrimSpace(extra.Text)
	}
	base.Parts = append(base.Parts, extra.Parts...)
	base.Media = append(base.Media, extra.Media...)
	base.Forwarded = append(base.Forwarded, extra.Forwarded...)
	base.ImageURLs = appendUniqueStrings(base.ImageURLs, extra.ImageURLs)
	base.BotMentioned = base.BotMentioned || extra.BotMentioned
	if base.ReplyTo == nil {
		base.ReplyTo = extra.ReplyTo
		base.ReplyContext = extra.ReplyContext
	}
	if extra.ReceivedAt.After(base.ReceivedAt) {
		base.ReceivedAt = extra.ReceivedAt
	}
	return base
}

func appendUniqueStrings(base []string, extra []string) []string {
	for _, candidate := range extra {
		found := false
		for _, value := range base {
			if value == candidate {
				found = true
				break
			}
		}
		if !found {
			base = append(base, candidate)
		}
	}
	return base
}

// conversationPersistenceError distinguishes a durable state/output failure
// from a domain or tool failure. Persistence failures must leave the job
// retryable because capability state, transcript events, and the outbox are
// the source of truth for a later idempotent attempt.
type conversationPersistenceError struct {
	err error
}

func (e conversationPersistenceError) Error() string {
	return fmt.Sprintf("persist conversation state: %v", e.err)
}

func (e conversationPersistenceError) Unwrap() error {
	return e.err
}

// conversationJobPersistenceRetryLimit bounds how many times a job may be
// re-claimed after a persistence failure before it is failed outright.
const conversationJobPersistenceRetryLimit = 20

func markConversationPersistenceError(err error) error {
	if err == nil {
		return nil
	}
	return conversationPersistenceError{err: err}
}

func isConversationPersistenceError(err error) bool {
	var target conversationPersistenceError
	return errors.As(err, &target)
}

func NewCoordinator(config CoordinatorConfig) (*Coordinator, error) {
	if config.Jobs == nil {
		return nil, errors.New("conversation job repository is unavailable")
	}
	if config.Commands == nil {
		return nil, errors.New("command handler is unavailable")
	}
	if config.Outputs == nil {
		return nil, errors.New("durable output sink is unavailable")
	}
	interval := config.PollInterval
	if interval <= 0 {
		interval = defaultJobPollInterval
	}
	batchSize := config.BatchSize
	if batchSize <= 0 {
		batchSize = defaultJobBatchSize
	}
	return &Coordinator{
		jobs: config.Jobs, commands: config.Commands, agent: config.Agent, outputs: config.Outputs, replies: config.Replies,
		recorder: config.Recorder, resolveMedia: config.ResolveMedia, activity: config.Activity,
		pollInterval: interval, batchSize: batchSize, logger: config.Logger, wake: make(chan struct{}, 1),
		mergeWindow: config.MergeWindow,
	}, nil
}

// Enqueue returns after the event is either durably accepted or intentionally ignored.
func (c *Coordinator) Enqueue(ctx context.Context, inbound message.Inbound) error {
	at := inbound.ReceivedAt
	if at.IsZero() {
		at = time.Now()
	}
	platform, surface := inbound.Conversation.Platform, inbound.Conversation.Type
	c.activity.Record(at, platform, surface, "received", "")
	stage, feature := "admission_error", ""
	defer func() { c.activity.Record(at, platform, surface, stage, feature) }()
	if err := validateInbound(inbound); err != nil {
		return err
	}
	sourceEventID := inboundSourceEventID(inbound.Source)
	if sourceEventID == "" {
		return errors.New("inbound source event id is empty")
	}
	if ident := identityForInbound(inbound); store.IsDirectConversation(ident) {
		seenAt := inbound.SentAt
		if seenAt.IsZero() {
			seenAt = inbound.ReceivedAt
		}
		if err := c.jobs.SaveDirectUserDisplayName(ctx, ident, inbound.Actor.DisplayName, seenAt); err != nil {
			return fmt.Errorf("save direct user display name: %w", err)
		}
	}
	if decision, isDecision := userConfirmationDecision(inbound.Text); isDecision {
		decision.HasAttachments = inbound.HasAttachments()
		decision.SourceEventID = sourceEventID
		_, confirmed, err := c.jobs.ResolveCapabilityConfirmation(ctx, identityForInbound(inbound), decision)
		if err != nil {
			return fmt.Errorf("resolve capability confirmation: %w", err)
		}
		if confirmed != nil && decision.HasAttachments {
			stage = "admitted"
			return c.guideAttachedConfirmation(ctx, inbound, sourceEventID)
		}
		if confirmed != nil {
			stage = "confirmation"
			c.signal()
			return nil
		}
		// A confirmation word is mechanics only while an operation is actually
		// pending. Otherwise it remains an ordinary conversation turn.
	}
	var replyContext *message.ResponseContext
	if inbound.ReplyTo != nil && c.replies != nil {
		resolved, quoted, err := c.replies.ResolveBotReply(ctx, inbound.Conversation, inbound.ReplyTo.MessageID)
		if err != nil {
			return fmt.Errorf("resolve replied Bot message: %w", err)
		}
		replyContext = resolved
		inbound.ReplyContext = quoted
	}
	preferConversation := c.agentEnabled()
	if remote, ok := c.agent.(interface{ RemoteOnly() bool }); ok && remote.RemoteOnly() {
		preferConversation = false
	}
	routeDecision := routing.DecideWithAgent(inbound, replyContext, preferConversation)
	if routeDecision.Action == routing.ActionIgnore {
		stage = "ignored"
		return nil
	}
	feature = string(routeDecision.Action)
	if routeDecision.Invocation.Name != "" {
		feature = routeDecision.Invocation.Name
	}

	payload, err := json.Marshal(conversationJobPayload{
		Inbound: inbound, Route: routeDecision.Action, Activation: routeDecision.Activation, Guide: routeDecision.Guide,
	})
	if err != nil {
		return fmt.Errorf("encode conversation job: %w", err)
	}
	var invocation store.ConversationJobInvocation
	if routeDecision.Action == routing.ActionConfirmationSetting {
		invocation = store.ConversationJobInvocation{Name: "confirmation_setting", Command: "confirmation_setting"}
	}
	if routeDecision.Invocation.Capability != nil {
		invocation = store.ConversationJobInvocation{
			Name:    routeDecision.Invocation.Name,
			Command: routeDecision.Invocation.CanonicalCommand(),
			Args:    append([]string(nil), routeDecision.Invocation.Args...),
		}
	}
	enqueue := store.ConversationJobEnqueue{
		Identity:      identityForInbound(inbound),
		SourceEventID: sourceEventID,
		Input: store.ConversationJobInput{
			Text: strings.TrimSpace(inbound.Text),
			Data: payload,
		},
		Invocation: invocation,
	}
	if routeDecision.Action == routing.ActionAgent && c.mergeWindow > 0 && len(inbound.DeferredMedia) == 0 {
		enqueue.RetryAt = time.Now().UTC().Add(c.mergeWindow)
		enqueue.MergeWindow = c.mergeWindow
		enqueue.Merge = mergeConversationJobInputs
	}
	_, created, err := c.jobs.EnqueueConversationJob(ctx, enqueue)
	if err != nil {
		return err
	}
	stage = "admitted"
	if created {
		stage = "queued"
		c.signal()
	}
	return nil
}

// The pending operation blocks this actor's queue. Send the stateless
// correction through the durable outbox without releasing the operation.
func (c *Coordinator) guideAttachedConfirmation(ctx context.Context, in message.Inbound, event string) error {
	card, err := c.renderTextCard("confirmation", "带附件的消息不能确认或取消。\n请单独发送「确认」或「取消」。")
	if err != nil {
		return err
	}
	ref := in.Source
	ref.Sequence = 1
	_, _, err = c.outputs.Enqueue(ctx, message.Outbound{
		Kind: "help", Target: in.Conversation, ReplyTo: &ref, TextPolicy: message.TextPolicyImageOnly,
		DedupeKey: fmt.Sprintf("confirmation-guidance:%s:%s", in.Conversation.Platform, event),
		Content:   message.Content{Parts: []message.ContentPart{{Attachment: card}}},
	})
	return err
}

func (c *Coordinator) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func userConfirmationDecision(text string) (store.CapabilityConfirmationDecision, bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "ok", "确认", "确定", "是":
		return store.CapabilityConfirmationDecision{Approved: true}, true
	case "no", "取消", "拒绝", "否", "不":
		return store.CapabilityConfirmationDecision{Approved: false, Reason: "用户拒绝执行"}, true
	default:
		return store.CapabilityConfirmationDecision{}, false
	}
}

func inboundSourceEventID(source message.ReplyRef) string {
	for _, candidate := range []string{source.EventID, source.MessageID, source.TransportID} {
		if candidate = strings.TrimSpace(candidate); candidate != "" {
			return candidate
		}
	}
	return ""
}

func (c *Coordinator) Run(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer c.workers.Wait()
	c.tick(ctx)
	ticker := time.NewTicker(c.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			c.tick(ctx)
		case <-ticker.C:
			c.tick(ctx)
		}
	}
}

func (c *Coordinator) tick(ctx context.Context) {
	now := time.Now().UTC()
	if c.nextRecoveryAt.IsZero() || !now.Before(c.nextRecoveryAt) {
		c.nextRecoveryAt = now.Add(defaultJobRecoveryInterval)
		if err := c.jobs.RecoverConversationJobLeases(ctx, now); err != nil {
			c.logf("recover conversation jobs failed: %v", err)
		}
	}
	if err := c.jobs.ExpireConversationJobs(ctx, now); err != nil {
		c.logf("expire conversation jobs failed: %v", err)
		return
	}
	available := c.batchSize - int(c.active.Load())
	if available <= 0 {
		return
	}
	// Keep one slot for direct commands while agents are running. Each claim
	// still applies the same actor-lane ordering before selecting work.
	agentSlots := max(1, c.batchSize-1) - int(c.activeAgent.Load())
	jobs, err := c.jobs.ClaimConversationJobs(ctx, now, min(available, max(0, agentSlots)))
	if err != nil {
		c.logf("claim conversation jobs failed: %v", err)
		return
	}
	if spare := available - len(jobs); spare > 0 {
		commands, err := c.jobs.ClaimDirectConversationJobs(ctx, now, spare)
		if err != nil {
			c.logf("claim direct command jobs failed: %v", err)
		} else {
			jobs = append(jobs, commands...)
		}
	}
	for _, job := range jobs {
		c.active.Add(1)
		isAgent := job.Invocation.Name == ""
		if isAgent {
			c.activeAgent.Add(1)
		}
		c.workers.Add(1)
		go func() {
			defer c.workers.Done()
			defer func() {
				if isAgent {
					c.activeAgent.Add(-1)
				}
				c.active.Add(-1)
				c.signal()
			}()
			started := time.Now()
			feature := job.Invocation.Name
			if isAgent {
				feature = "agent"
			}
			c.activity.Record(started, job.Identity.Platform, job.Identity.ConversationType, "running", feature)
			c.execute(ctx, job)
			c.logf("conversation job timing: job_id=%d platform=%s command=%t age_at_claim_ms=%d execution_ms=%d",
				job.ID, job.Identity.Platform, job.Invocation.Name != "", started.Sub(job.CreatedAt).Milliseconds(), time.Since(started).Milliseconds())
		}()
	}
}

func (c *Coordinator) agentEnabled() bool {
	enabled, reportsAvailability := c.agent.(interface{ Enabled() bool })
	return c.agent != nil && (!reportsAvailability || enabled.Enabled())
}

func (c *Coordinator) execute(ctx context.Context, job store.ConversationJob) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ctx = store.WithConversationJobLease(ctx, job.ID, job.LeaseToken)
	renewed, err := c.jobs.RenewConversationJobLease(ctx, job.ID, job.LeaseToken, time.Now())
	if err != nil {
		c.fail(ctx, job, markConversationPersistenceError(err))
		return
	}
	if !renewed {
		return
	}
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(store.ConversationJobLease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				live, err := c.jobs.RenewConversationJobLease(ctx, job.ID, job.LeaseToken, now)
				if err != nil || !live {
					if err != nil {
						c.logf("conversation job %d heartbeat failed: %v", job.ID, err)
					}
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-heartbeatDone }()
	payload, err := decodeConversationJobPayload(job)
	if err != nil {
		c.fail(ctx, job, err)
		return
	}
	inbound := payload.Inbound
	if payload.Route == routing.ActionAgent {
		if len(inbound.DeferredMedia) > 0 && c.resolveMedia != nil {
			mediaCtx, cancelMedia := context.WithTimeout(ctx, 12*time.Second)
			inbound = c.resolveMedia(mediaCtx, inbound)
			cancelMedia()
		}
		inbound.DeferredMedia = nil
	}
	part := 0
	var outputMu sync.Mutex
	commit := func(ctx context.Context, response commands.Response, receiptIDs []string, transition store.ConversationJobTransition) error {
		outputMu.Lock()
		defer outputMu.Unlock()
		next, err := c.commitResponse(ctx, job, inbound, response, part, receiptIDs, transition)
		if err == nil {
			part = next
		}
		return err
	}
	switch payload.Route {
	case routing.ActionConfirmationSetting:
		setting, ok := routing.ConfirmationSetting(inbound.Text)
		if !ok || inbound.HasAttachments() || !store.IsDirectConversation(job.Identity) || job.Invocation.Name != "confirmation_setting" {
			c.fail(ctx, job, errors.New("invalid confirmation setting request"))
			return
		}
		enabled, err := c.jobs.ConfirmationPreference(ctx, job.Identity, setting)
		if err != nil {
			c.fail(ctx, job, markConversationPersistenceError(err))
			return
		}
		text := "操作确认已关闭。发「开启操作确认」可开启。"
		if enabled {
			text = "操作确认已开启。发「关闭操作确认」可关闭。"
		}
		c.finishCommandWithoutExecution(ctx, job, inbound, job.Invocation.Name, commands.SuccessOutcome(commands.Response{Kind: job.Invocation.Name, Text: text}), commit)
		return
	case routing.ActionGuide:
		// Shared chats only receive the fixed, non-personal correction
		// for a mixed message explicitly addressed to the bot.
		sharedGuide := (payload.Activation == routing.ActivationMention || payload.Activation == routing.ActivationReply) &&
			store.SurfaceForConversation(job.Identity) == store.ConversationSurfaceShared &&
			payload.Guide == routing.CommandGuide(inbound, commands.ParseCommand(inbound.Text).Invocation)
		if strings.TrimSpace(payload.Guide) == "" || job.Invocation.Name != "" || (!store.IsDirectConversation(job.Identity) && !sharedGuide) {
			c.fail(ctx, job, errors.New("invalid reply guidance"))
			return
		}
		c.finishCommandWithoutExecution(ctx, job, inbound, string(commands.CapabilityHelp), commands.InvalidInputOutcome(commands.Response{Kind: "help", Text: payload.Guide}), commit)
		return
	case routing.ActionCommand:
		if strings.TrimSpace(job.Invocation.Name) == "" || strings.TrimSpace(job.Invocation.Command) == "" || len(job.Invocation.Data) > 0 {
			c.fail(ctx, job, errors.New("persisted command route has an incomplete invocation"))
			return
		}
		invocation, restored := commands.RestoreInvocation(commands.CapabilityID(job.Invocation.Name), job.Invocation.Args)
		if !restored {
			c.fail(ctx, job, fmt.Errorf("restore routed capability %q", job.Invocation.Name))
			return
		}
		persisted := strings.TrimSpace(strings.TrimSpace(job.Invocation.Name) + " " + strings.Join(job.Invocation.Args, " "))
		if strings.TrimSpace(job.Invocation.Command) != persisted {
			c.fail(ctx, job, errors.New("persisted command route does not match its invocation"))
			return
		}
		c.executeCommandRoute(ctx, job, inbound, invocation, commit)
		return
	case routing.ActionAgent:
		if strings.TrimSpace(job.Invocation.Name) != "" || strings.TrimSpace(job.Invocation.Command) != "" || len(job.Invocation.Args) > 0 || len(job.Invocation.Data) > 0 {
			c.fail(ctx, job, errors.New("persisted Agent route unexpectedly contains a command invocation"))
			return
		}
	default:
		c.fail(ctx, job, fmt.Errorf("unsupported persisted route %q", payload.Route))
		return
	}
	if !c.agentEnabled() {
		if !store.IsDirectConversation(job.Identity) {
			c.recordIgnoredJob(ctx, job, inbound)
			c.complete(ctx, job)
			return
		}
		text := "AI 助手未启用。\n可直接发「课表」「校车」「待办」，\n或发「帮助」看更多用法。"
		if payload.Inbound.HasAttachments() {
			text = "AI 助手未启用，无法读取附件。\n请发文字命令，或发「帮助」查看用法。"
		}
		reply := commands.Response{Kind: "agent", Text: text}
		if err := commit(ctx, reply, nil, store.ConversationJobTransition{State: store.ConversationJobStateCompleted}); err != nil {
			c.fail(ctx, job, err)
			return
		}
		c.recordJob(ctx, job, inbound, reply, store.InteractionStatusHandled)
		return
	}
	var waitingAuth bool
	var hostResponses []commands.Response
	result := c.agent.Run(ctx, agent.Input{
		ActorDisplayName: inbound.Actor.DisplayName, SentAt: inbound.SentAt, ReceivedAt: inbound.ReceivedAt,
		Media: inbound.Media, Forwarded: inbound.Forwarded, HadAttachments: payload.Inbound.HasAttachments(),
		ReplyContext: inbound.ReplyContext, Text: inbound.Text, ImageURLs: append([]string(nil), inbound.ImageURLs...), Identity: job.Identity, JobID: job.ID,
		JobRevision: job.Revision, JobLeaseToken: job.LeaseToken,
		SendResponse: func(ctx context.Context, _ store.Identity, response commands.Response) error {
			_ = ctx
			outputMu.Lock()
			hostResponses = append(hostResponses, response)
			if response.Kind == commands.ResponseKindAuthWait {
				waitingAuth = true
			}
			outputMu.Unlock()
			return nil
		},
	})
	if result.State == agent.RunStateFailed || result.Err != nil {
		cause := result.Err
		if cause == nil {
			cause = errors.New("agent run failed before producing a durable result")
		}
		c.fail(ctx, job, markConversationPersistenceError(cause))
		return
	}
	if !result.Handled {
		c.recordIgnoredJob(ctx, job, inbound)
		if c.complete(ctx, job) {
			c.acknowledgeAgent(ctx, job)
		}
		return
	}
	if result.State == agent.RunStateWaitingAuth {
		outputMu.Lock()
		response := combineResponses(hostResponses...)
		outputMu.Unlock()
		if err := commit(ctx, response, nil, store.ConversationJobTransition{
			State: store.ConversationJobStateWaitingAuth, WaitReason: store.ConversationJobWaitReasonAuth,
		}); err != nil {
			c.fail(ctx, job, err)
			return
		}
		c.recordJob(ctx, job, inbound, response, store.InteractionStatusWaitingAuth)
		return
	}
	if result.State == agent.RunStateInterrupted {
		executions, err := c.jobs.CapabilityExecutionsForJob(ctx, job.ID)
		if err != nil {
			c.fail(ctx, job, markConversationPersistenceError(err))
			return
		}
		if !hasAwaitingConfirmation(executions) {
			if !allCapabilityExecutionsTerminal(executions) {
				c.fail(ctx, job, markConversationPersistenceError(errors.New("agent interrupted while a capability execution remained nonterminal")))
				return
			}
			receipts, err := c.unsentExecutionReceipts(ctx, job.ID, false)
			if err != nil {
				c.fail(ctx, job, err)
				return
			}
			reply := appendReceiptLines(commands.Response{
				Kind: "agent_error",
				Text: "没有可确认的待处理操作。\n如涉及修改，请先核对操作状态。",
			}, "", receipts)
			if err := commit(ctx, reply, receipts.IDs, store.ConversationJobTransition{State: store.ConversationJobStateCompleted}); err != nil {
				c.fail(ctx, job, err)
				return
			}
			c.acknowledgeAgent(ctx, job)
			c.recordJob(ctx, job, inbound, reply, store.InteractionStatusHandled)
			return
		}
		receipts, err := c.unsentExecutionReceipts(ctx, job.ID, true)
		if err != nil {
			c.fail(ctx, job, err)
			return
		}
		confirmation := appendReceiptLines(commands.Response{Kind: "agent_confirmation"}, confirmationPrompt, receipts)
		outputMu.Lock()
		confirmation = combineResponses(append(append([]commands.Response(nil), hostResponses...), confirmation)...)
		outputMu.Unlock()
		if err := commit(ctx, confirmation, receipts.IDs, store.ConversationJobTransition{
			State: store.ConversationJobStateWaitingConfirmation, WaitReason: store.ConversationJobWaitReasonConfirmation,
		}); err != nil {
			c.fail(ctx, job, err)
			return
		}
		c.recordJob(ctx, job, inbound, confirmation, store.InteractionStatusWaitingConfirmation)
		return
	}
	outputMu.Lock()
	reply := combineResponses(append(append([]commands.Response(nil), hostResponses...), result.Response)...)
	outputMu.Unlock()
	receipts, err := c.unsentExecutionReceipts(ctx, job.ID, false)
	if err != nil {
		c.fail(ctx, job, err)
		return
	}
	reply = appendReceiptLines(reply, "", receipts)
	outputMu.Lock()
	authRequired := waitingAuth || reply.Kind == commands.ResponseKindAuthWait
	outputMu.Unlock()
	if authRequired {
		if err := commit(ctx, reply, receipts.IDs, store.ConversationJobTransition{
			State: store.ConversationJobStateWaitingAuth, WaitReason: store.ConversationJobWaitReasonAuth,
		}); err != nil {
			c.fail(ctx, job, err)
			return
		}
		c.recordJob(ctx, job, inbound, reply, store.InteractionStatusWaitingAuth)
		return
	}
	if err := commit(ctx, reply, receipts.IDs, store.ConversationJobTransition{State: store.ConversationJobStateCompleted}); err != nil {
		c.fail(ctx, job, err)
		return
	}
	c.acknowledgeAgent(ctx, job)
	c.recordJob(ctx, job, inbound, reply, store.InteractionStatusHandled)
}

func hasAwaitingConfirmation(executions []store.CapabilityExecution) bool {
	for _, execution := range executions {
		if execution.State == store.CapabilityExecutionAwaitingConfirmation {
			return true
		}
	}
	return false
}

func allCapabilityExecutionsTerminal(executions []store.CapabilityExecution) bool {
	for _, execution := range executions {
		if !execution.State.IsTerminal() {
			return false
		}
	}
	return true
}

func decodeConversationJobPayload(job store.ConversationJob) (conversationJobPayload, error) {
	if len(job.Input.Data) == 0 {
		return conversationJobPayload{}, errors.New("conversation job payload is empty")
	}
	var payload conversationJobPayload
	if err := json.Unmarshal(job.Input.Data, &payload); err != nil {
		return conversationJobPayload{}, fmt.Errorf("decode conversation job: %w", err)
	}
	if err := validateInbound(payload.Inbound); err != nil {
		return conversationJobPayload{}, err
	}
	return payload, nil
}

func (c *Coordinator) complete(ctx context.Context, job store.ConversationJob) bool {
	ok, err := c.jobs.CompleteConversationJob(ctx, job.ID, job.LeaseToken)
	if err != nil {
		c.logf("complete conversation job %d failed: %v", job.ID, err)
	} else if !ok {
		c.logf("complete conversation job %d lost lease", job.ID)
	}
	return err == nil && ok
}

func (c *Coordinator) acknowledgeAgent(ctx context.Context, job store.ConversationJob) {
	if c.agent == nil {
		return
	}
	if err := c.agent.Acknowledge(ctx, job.ID, job.Revision, job.LeaseToken); err != nil {
		c.logf("acknowledge agent checkpoint for conversation job %d failed: %v", job.ID, err)
	}
}

func (c *Coordinator) fail(ctx context.Context, job store.ConversationJob, cause error) {
	// A persistence failure is retried because it is usually transient. A
	// permanently unacceptable row is not: without this bound the job returns to
	// retry_wait immediately, is re-claimed at once, and spins until the
	// conversation expires.
	if isConversationPersistenceError(cause) && job.Attempts < conversationJobPersistenceRetryLimit {
		ok, err := c.jobs.RetryConversationJob(ctx, job.ID, job.LeaseToken, cause.Error())
		if err != nil {
			c.logf("retry conversation job %d after persistence failure failed: %v", job.ID, err)
		} else if !ok {
			c.logf("retry conversation job %d after persistence failure lost lease", job.ID)
		} else {
			c.logf("conversation job %d persistence failed; moved to retry_wait: %v", job.ID, cause)
		}
		return
	}
	ok, err := c.jobs.FailConversationJob(ctx, job.ID, job.LeaseToken, cause.Error())
	if err != nil {
		c.logf("fail conversation job %d failed: %v", job.ID, err)
	} else if !ok {
		c.logf("fail conversation job %d lost lease", job.ID)
	} else {
		c.acknowledgeAgent(ctx, job)
	}
	c.logf("conversation job %d failed: %v", job.ID, cause)
}

func (c *Coordinator) commitResponse(
	ctx context.Context,
	job store.ConversationJob,
	inbound message.Inbound,
	response commands.Response,
	start int,
	receiptIDs []string,
	transition store.ConversationJobTransition,
) (int, error) {
	messages, next, err := c.responseOutbounds(ctx, job, inbound, response, start)
	if err != nil {
		return start, markConversationPersistenceError(err)
	}
	committed, err := c.jobs.CommitConversationJobOutput(ctx, store.ConversationJobOutputCommit{
		JobID: job.ID, LeaseToken: job.LeaseToken, Messages: messages,
		ReceiptIDs: receiptIDs, Transition: transition,
	})
	if err != nil {
		return start, markConversationPersistenceError(err)
	}
	for index, output := range committed {
		if output.Created && index < len(messages) {
			c.recordOutbound(ctx, job, messages[index])
		}
	}
	return next, nil
}

func (c *Coordinator) responseOutbounds(ctx context.Context, job store.ConversationJob, inbound message.Inbound, response commands.Response, start int) ([]message.Outbound, int, error) {
	var outbounds []message.Outbound
	var ordinary []commands.Response
	var groups []commands.Response
	flush := func() {
		if len(ordinary) > 0 {
			groups = append(groups, commands.Response{Kind: response.Kind, Parts: ordinary})
			ordinary = nil
		}
	}
	for _, part := range flattenResponseParts(response) {
		if part.Kind == "agent_confirmation" {
			flush()
			groups = append(groups, part)
		} else {
			ordinary = append(ordinary, part)
		}
	}
	flush()
	for _, group := range groups {
		// Agent turns may carry model-authored prose. Host actions and links
		// use the same delivery path independently of the model.
		allowLLMText := strings.TrimSpace(job.Invocation.Name) == ""
		status := briefCommandStatus(job.Invocation.Name, group)
		var content message.Content
		if status != "" {
			content.Parts = []message.ContentPart{{Text: status}}
		} else {
			var err error
			content, err = c.presentationContentFor(ctx, group, allowLLMText)
			if err != nil {
				return nil, start, err
			}
		}
		if !content.HasContent() {
			continue
		}
		kind := group.Kind
		if kind == "" {
			for _, part := range flattenResponseParts(group) {
				if part.Kind != "" {
					kind = part.Kind
					break
				}
			}
		}
		contents := []message.Content{content}
		if inbound.Conversation.Platform == "qqbot" {
			contents = content.SingleImageMessages()
		}
		responseContext := responseContextForJob(job, group)
		for _, item := range contents {
			index := start + len(outbounds)
			ref := inbound.Source
			ref.Sequence = index + 1
			textPolicy := message.TextPolicyImageOnly
			if status != "" {
				textPolicy = message.TextPolicyStatus
			} else if !allowLLMText && message.ContainsURL(item.ExplicitTextContent()) {
				textPolicy = message.TextPolicyLink
			} else if contentHasPlainText(item) {
				textPolicy = message.TextPolicyLLM
			}
			outbounds = append(outbounds, message.Outbound{
				Kind: kind, TextPolicy: textPolicy, Target: inbound.Conversation, ReplyTo: &ref, Content: item,
				Context: responseContext, DedupeKey: fmt.Sprintf("conversation-job:%d:revision:%d:part:%d", job.ID, job.Revision, index),
			})
		}
	}
	return outbounds, start + len(outbounds), nil
}

// Only a standalone command reply can be a status. Confirmation prompts,
// receipts, help, model turns and dedicated cards retain their presentation.
func briefCommandStatus(command string, group commands.Response) string {
	if command == "" || command == string(commands.CapabilityHelp) || len(group.Parts) != 1 {
		return ""
	}
	part := group.Parts[0]
	if part.Image != nil || part.TextOrigin != "" || (part.Kind != command && part.Kind != commands.ResponseKindAuthWait) {
		return ""
	}
	text := strings.TrimSpace(part.Text)
	// A short service failure is one message even when commandError puts
	// the recovery hint on its own line. Preserve lists and longer guidance.
	if strings.HasSuffix(text, "请稍后再试。") {
		text = strings.Replace(text, "。\n", "。", 1)
	}
	if !message.IsBriefStatus(text) {
		return ""
	}
	return text
}

func (c *Coordinator) recordOutbound(ctx context.Context, job store.ConversationJob, outbound message.Outbound) {
	if c.recorder == nil {
		return
	}
	if err := c.recorder.RecordInteraction(ctx, job.Identity, store.Interaction{
		Direction: store.InteractionDirectionOutbound,
		RawText:   commands.InteractionReply(outbound.Content.TextContent()),
		Command:   outbound.Kind,
		Handled:   true,
		Status:    store.InteractionStatusSent,
	}); err != nil {
		c.logf("record conversation job %d output failed: %v", job.ID, err)
	}
}

func responseContextForJob(job store.ConversationJob, response commands.Response) *message.ResponseContext {
	invocation, ok := commands.NewInvocation(commands.CapabilityID(job.Invocation.Name), job.Invocation.Args)
	if !ok {
		return nil
	}
	if invocation.Policy().DataScope == commands.DataScopeUserPrivate && invocation.Policy().Effect == commands.EffectRead && store.IsDirectConversation(job.Identity) {
		return privateResponseContext(job.Identity.UserID, invocation, response)
	}
	if invocation.Policy().DataScope != commands.DataScopePublic {
		return nil
	}
	return &message.ResponseContext{
		Capability: string(invocation.ID()),
		Arguments:  append([]string(nil), invocation.Args...),
	}
}

func (c *Coordinator) recordJob(ctx context.Context, job store.ConversationJob, inbound message.Inbound, response commands.Response, status string) {
	feature := job.Invocation.Name
	if feature == "" {
		feature = "agent"
	}
	c.activity.Record(time.Now(), job.Identity.Platform, job.Identity.ConversationType, status, feature)
	if c.recorder == nil {
		return
	}
	command := job.Invocation.Name
	if command == "" {
		command = "agent"
	}
	if err := c.recorder.RecordInteraction(ctx, job.Identity, store.Interaction{
		RawText: inbound.Text,
		Command: command,
		Handled: true,
		Reply:   commands.InteractionReply(response.Text),
		Status:  status,
	}); err != nil {
		c.logf("record conversation job %d failed: %v", job.ID, err)
	}
}

func (c *Coordinator) recordIgnoredJob(ctx context.Context, job store.ConversationJob, inbound message.Inbound) {
	if c.recorder == nil {
		return
	}
	if err := c.recorder.RecordInteraction(ctx, job.Identity, store.Interaction{
		RawText: inbound.Text, Handled: false, Status: store.InteractionStatusIgnored,
	}); err != nil {
		c.logf("record ignored conversation job %d failed: %v", job.ID, err)
	}
}

func (c *Coordinator) presentationContent(ctx context.Context, response commands.Response) (message.Content, error) {
	return c.presentationContentFor(ctx, response, false)
}

func (c *Coordinator) presentationContentFor(ctx context.Context, response commands.Response, allowLLMText bool) (message.Content, error) {
	parts := flattenResponseParts(response)
	content := message.Content{Parts: make([]message.ContentPart, 0, len(parts)*2)}
	for _, item := range parts {
		if text := strings.TrimSpace(item.Text); text != "" {
			switch {
			case allowLLMText && item.TextOrigin == commands.ResponseTextOriginLLM:
				content.Parts = append(content.Parts, message.ContentPart{Text: text})
			case item.Image == nil && (item.TextOrigin == commands.ResponseTextOriginHostAction || message.ContainsURL(text)):
				// Leave host links clickable and suggested commands copyable.
				content.Parts = append(content.Parts, message.ContentPart{Text: text})
			case item.Image == nil:
				attachment, err := c.renderTextCard(item.Kind, text)
				if err != nil {
					return message.Content{}, err
				}
				content.Parts = append(content.Parts, message.ContentPart{Attachment: attachment})
			}
		}
		if item.Image == nil {
			if strings.TrimSpace(item.Text) == "" && (item.Data != nil || strings.TrimSpace(item.Kind) != "") {
				attachment, err := c.renderTextCard(item.Kind, "没有可显示的结果。")
				if err != nil {
					return message.Content{}, err
				}
				content.Parts = append(content.Parts, message.ContentPart{Attachment: attachment})
			}
			continue
		}
		attachment, err := c.renderAttachment(item.Image)
		if err == nil {
			content.Parts = append(content.Parts, message.ContentPart{Attachment: attachment})
			continue
		}
		return message.Content{}, err
	}
	return content, nil
}

func contentHasPlainText(content message.Content) bool {
	for _, part := range content.Parts {
		if strings.TrimSpace(part.Text) != "" {
			return true
		}
	}
	return false
}

func (c *Coordinator) renderTextCard(kind, text string) (*message.Attachment, error) {
	image := responses.NewTextCardImage(kind, text)
	if image == nil {
		return nil, errors.New("host text is empty")
	}
	payload, err := responses.EncodeImageIntent(image)
	if err != nil {
		return nil, err
	}
	return &message.Attachment{MIMEType: "image/png", AltText: strings.TrimSpace(text), RenderPayload: payload}, nil
}

// flattenResponseParts keeps every user-visible field in its original order.
// A response with Parts may still carry leading text or an image, so those
// fields are emitted before its nested parts instead of being discarded.
func flattenResponseParts(response commands.Response) []commands.Response {
	parts := make([]commands.Response, 0, max(1, len(response.Parts)+1))
	if strings.TrimSpace(response.Text) != "" || response.Image != nil ||
		(len(response.Parts) == 0 && (response.Data != nil || strings.TrimSpace(response.Kind) != "")) {
		parts = append(parts, commands.Response{Text: response.Text, TextOrigin: response.TextOrigin, Data: response.Data, Image: response.Image, Kind: response.Kind})
	}
	for _, nested := range response.Parts {
		parts = append(parts, flattenResponseParts(nested)...)
	}
	if len(parts) == 0 && len(response.Parts) == 0 {
		return []commands.Response{response}
	}
	return parts
}

func (c *Coordinator) renderAttachment(image *responses.Image) (*message.Attachment, error) {
	if image == nil {
		return nil, errors.New("response image is nil")
	}
	if image.Kind == "composition" && len(image.PNG) > 0 {
		return &message.Attachment{MIMEType: "image/png", Data: image.PNG, AltText: image.AltText}, nil
	}
	if url := strings.TrimSpace(image.URL); url != "" {
		return &message.Attachment{MIMEType: "image/png", URL: url, AltText: image.AltText}, nil
	}
	payload, err := responses.EncodeImageIntent(image)
	if err != nil {
		return nil, err
	}
	return &message.Attachment{MIMEType: "image/png", AltText: image.AltText, RenderPayload: payload}, nil
}

func (c *Coordinator) logf(format string, args ...any) {
	if c != nil && c.logger != nil {
		c.logger.Print(textutil.SafeLogText(fmt.Sprintf(format, args...)))
	}
}

func identityForInbound(inbound message.Inbound) store.Identity {
	return store.Identity{
		Platform: inbound.Actor.Platform, UserID: inbound.Actor.UserID,
		ConversationType: inbound.Conversation.Type, ConversationID: inbound.Conversation.ID,
	}
}

func validateInbound(inbound message.Inbound) error {
	if strings.TrimSpace(inbound.Actor.Platform) == "" || strings.TrimSpace(inbound.Actor.UserID) == "" {
		return message.ErrIncompleteActor
	}
	if strings.TrimSpace(inbound.Conversation.Platform) == "" || strings.TrimSpace(inbound.Conversation.Type) == "" || strings.TrimSpace(inbound.Conversation.ID) == "" {
		return message.ErrIncompleteConversation
	}
	if !strings.EqualFold(strings.TrimSpace(inbound.Actor.Platform), strings.TrimSpace(inbound.Conversation.Platform)) {
		return message.ErrPlatformMismatch
	}
	return nil
}

var _ Processor = (*Coordinator)(nil)
