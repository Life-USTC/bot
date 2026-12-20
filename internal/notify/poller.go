package notify

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
	"golang.org/x/sync/singleflight"
)

// Notification source kinds. Exported so the 通知 command can mark sources the
// stored OAuth grant cannot poll.
const (
	KindClass           = "class"
	KindHomework        = "homework"
	KindExam            = "exam"
	KindTodo            = "todo"
	KindYoung           = "young"
	KindChanges         = "changes"
	KindPersonal        = "recurring"
	WorkspaceReadScope  = "workspace.notification:read"
	WorkspaceWriteScope = "workspace.notification:write"
)

const (
	pollFailureBaseDelay = 5 * time.Minute
	pollFailureMaxDelay  = time.Hour
)

// Older credentials may cover only selected sources. Server enforces the
// projection. This map is for displaying grants and renewal prompts only.
var sourceScopes = map[string]string{
	KindClass:    "workspace.schedule:read",
	KindHomework: "workspace.homework:read",
	KindExam:     "workspace.exam:read",
	KindTodo:     "workspace.todo:read",
	KindYoung:    "workspace.young-notification:read",
	KindChanges:  WorkspaceReadScope,
}

var sourceLabels = map[string]string{
	KindClass:    "课前提醒",
	KindHomework: "作业提醒",
	KindExam:     "考试提醒",
	KindTodo:     "待办提醒",
	KindYoung:    "第二课堂提醒",
	KindChanges:  "教务变更",
}

// grantIncludesScope reports whether the space-separated OAuth grant includes
// scope. An empty grant is treated as unknown and passes: legacy credential
// rows predate the scope column, and failing open keeps their reminders
// running — a real gap then surfaces as a 401 under the usual backoff.
func grantIncludesScope(grant, scope string) bool {
	if strings.TrimSpace(grant) == "" {
		return true
	}
	if granted(grant, scope) {
		return true
	}
	feature, read := strings.CutSuffix(scope, ":read")
	return read && granted(grant, feature+":write")
}

// Unknown legacy grants can ask for the scoped delivery view. They never
// grant access to the full inbox, preferences or private reminder management.
func HasWorkspaceNotifications(grant string) bool {
	return granted(grant, WorkspaceReadScope) || CanMarkWorkspaceNotificationRead(grant)
}

func CanMarkWorkspaceNotificationRead(grant string) bool {
	return granted(grant, WorkspaceWriteScope)
}

// MissingSourceScopes lists the notification sources whose required OAuth
// scope is absent from grant, in display order.
func MissingSourceScopes(grant string) []string {
	if HasWorkspaceNotifications(grant) {
		return nil
	}
	var kinds []string
	for _, kind := range []string{KindClass, KindExam, KindHomework, KindYoung, KindTodo} {
		if !grantIncludesScope(grant, sourceScopes[kind]) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

var roomCodeToken = regexp.MustCompile(`^[A-Z0-9]+(?:-[A-Z0-9]+)*$`)

type Publisher interface {
	Enqueue(context.Context, message.Outbound) (delivery.Record, bool, error)
}

type pollFailure struct {
	count  int
	nextAt time.Time
}

type notificationPollResult uint8

const (
	pollSucceeded notificationPollResult = iota
	pollTransientFailure
	pollReauthRequired
)

type Poller struct {
	Life      *life.Client
	Auth      *auth.Manager
	Store     *store.Store
	Publisher Publisher
	Interval  time.Duration
	Now       func() time.Time
	Logger    *log.Logger

	refreshes   singleflight.Group
	verified    sync.Map // direct target -> time of successful reconciliation
	nextCheck   sync.Map // binding -> next server-provided personal reminder check
	rainSession string
	failureMu   sync.Mutex
	failures    map[string]pollFailure
}

func (p *Poller) interval() time.Duration {
	if p.Interval > 0 {
		return p.Interval
	}
	return 5 * time.Minute
}

func (p *Poller) Run(ctx context.Context) {
	p.tick(ctx)
	ticker := time.NewTicker(p.interval())
	defer ticker.Stop()
	// Wake for daily forecasts and personal occurrences without polling every campus
	// account more often, or changing the independent rain cadence.
	wake := time.NewTicker(15 * time.Second)
	defer wake.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.tick(ctx)
		case <-wake.C:
			p.pollDailyWeather(ctx, weatherBatch{})
			due := false
			p.nextCheck.Range(func(_, value any) bool {
				due = !p.now().Before(value.(time.Time))
				return !due
			})
			if due {
				p.pollSettings(ctx, true)
			}
		}
	}
}

func (p *Poller) tick(ctx context.Context) {
	p.verified.Clear()
	p.nextCheck.Clear()
	batch := weatherBatch{}
	p.pollRain(ctx, batch)
	p.pollDailyWeather(ctx, batch)
	p.pollSettings(ctx, false)
}

func (p *Poller) pollSettings(ctx context.Context, onlyDue bool) {
	if p.Life == nil || p.Auth == nil || p.Auth.Store == nil || p.Store == nil || p.Publisher == nil {
		return
	}
	settings, err := p.Store.PollableNotificationSettings(ctx)
	if err != nil {
		p.logf("list notification settings failed: %v", err)
		return
	}
	const pollConcurrency = 4
	slots := make(chan struct{}, pollConcurrency)
	var workers sync.WaitGroup
	defer workers.Wait()
	for _, setting := range settings {
		if onlyDue {
			key := notificationIdentityKey(setting.Identity)
			at, ok := p.nextCheck.Load(key)
			if !ok || p.now().Before(at.(time.Time)) {
				continue
			}
			p.nextCheck.Delete(key)
		}
		if !store.IsDirectConversation(setting.Identity) || !p.shouldPoll(setting) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		workers.Go(func() {
			defer func() { <-slots }()
			p.pollUser(ctx, setting)
		})
	}
}

func (p *Poller) pollUser(ctx context.Context, setting store.NotificationSettings) {
	switch p.notifyUser(ctx, setting) {
	case pollSucceeded:
		p.clearPollFailure(setting.Identity)
	case pollReauthRequired:
		if err := p.Store.PauseNotificationsForReauth(ctx, setting.Identity); err != nil {
			p.logf("pause notification reminders failed: %v", err)
			p.notePollFailure(setting)
			return
		}
		p.clearPollFailure(setting.Identity)
	case pollTransientFailure:
		p.notePollFailure(setting)
	}
}

func (p *Poller) notifyUser(ctx context.Context, settings store.NotificationSettings) notificationPollResult {
	id := settings.Identity
	if !store.IsDirectConversation(id) || settings.ReauthRequired {
		return pollSucceeded
	}
	cred, err := p.Store.Credential(ctx, id)
	if err != nil {
		return pollTransientFailure
	}
	if cred == nil {
		return pollReauthRequired
	}
	if !settings.Enabled() && !CanReadPreferences(cred.Scope) {
		return pollSucceeded
	}
	// Do not turn a missing legacy scope into a failed token refresh.
	scopes := MissingSourceScopes(cred.Scope)
	if !HasWorkspaceNotifications(cred.Scope) && len(scopes) == 5 {
		if err := p.publishWorkspace(store.WithNotificationPoll(ctx, settings), settings, nil, cred.Scope, p.now()); err != nil {
			return pollTransientFailure
		}
		return pollSucceeded
	}
	token, err := p.Auth.AccessToken(ctx, id)
	if err != nil {
		return p.resultForAuthError(ctx, id, err)
	}
	err = p.refreshWorkspace(ctx, settings, token)
	if err == nil {
		return pollSucceeded
	}
	if errors.Is(err, store.ErrNotificationSettingsChanged) {
		return pollSucceeded
	}
	p.logf("poll QQ deliveries failed: %v", err)
	return p.resultForAuthError(ctx, id, err)
}

func (p *Poller) resultForAuthError(ctx context.Context, ident store.Identity, err error) notificationPollResult {
	if errors.Is(err, auth.ErrNotLoggedIn) || errors.Is(err, auth.ErrReauthorizationRequired) {
		return pollReauthRequired
	}
	credential, credentialErr := p.Store.Credential(ctx, ident)
	if credentialErr != nil {
		p.logf("check notification credential state failed: %v", credentialErr)
		return pollTransientFailure
	}
	if credential == nil {
		return pollReauthRequired
	}
	return pollTransientFailure
}

// Keep renewal prompts active while the grant is missing. Reconciliation
// must not retire an unsent warning just because it is absent from the feed.
func scopeWarnings(s store.NotificationSettings, grant string, now time.Time) []workspaceDelivery {
	if HasWorkspaceNotifications(grant) {
		return nil
	}
	var out []workspaceDelivery
	for _, kind := range append(MissingSourceScopes(grant), KindChanges) {
		if categoryEnabled(s, kind) {
			out = append(out, workspaceDelivery{kind: kind, key: "reauth-scope|" + sourceScopes[kind], text: sourceLabels[kind] + "已暂停：当前登录缺少新版本需要的权限。发送“登录”重新授权后自动恢复，其他提醒不受影响。", expires: now.Add(7 * 24 * time.Hour)})
		}
	}
	return out
}

func (p *Poller) shouldPoll(setting store.NotificationSettings) bool {
	key := notificationIdentityKey(setting.Identity)
	p.failureMu.Lock()
	defer p.failureMu.Unlock()
	failure, ok := p.failures[key]
	if !ok || !p.now().Before(failure.nextAt) {
		return true
	}
	// A full campus sweep may land just before a personal retry.
	if setting.RecurringEnabled {
		p.nextCheck.Store(key, failure.nextAt)
	}
	return false
}

func (p *Poller) notePollFailure(setting store.NotificationSettings) {
	key := notificationIdentityKey(setting.Identity)
	p.failureMu.Lock()
	defer p.failureMu.Unlock()
	if p.failures == nil {
		p.failures = make(map[string]pollFailure)
	}
	failure := p.failures[key]
	failure.count++
	base := pollFailureBaseDelay
	// Leave time for transient failures inside the five-minute delivery window.
	if setting.RecurringEnabled {
		base = 30 * time.Second
	}
	delay := base << min(failure.count-1, 7)
	if delay > pollFailureMaxDelay {
		delay = pollFailureMaxDelay
	}
	failure.nextAt = p.now().Add(delay)
	p.failures[key] = failure
	if setting.RecurringEnabled {
		p.nextCheck.Store(key, failure.nextAt)
	}
}

func (p *Poller) clearPollFailure(ident store.Identity) {
	key := notificationIdentityKey(ident)
	p.failureMu.Lock()
	defer p.failureMu.Unlock()
	delete(p.failures, key)
}

func notificationIdentityKey(ident store.Identity) string {
	return ident.Platform + "|" + ident.UserID
}

func publishedRoomCode(value string) string {
	code := life.NormalizeRoomCode(value)
	if len(code) >= 3 && len(code) <= 12 && strings.ContainsAny(code, "0123456789") && roomCodeToken.MatchString(code) {
		return code
	}
	return ""
}

func (p *Poller) enqueueNotice(ctx context.Context, ident store.Identity, item workspaceDelivery) (bool, error) {
	kind, text, image := item.kind, item.text, item.image
	if !store.IsDirectConversation(ident) {
		return false, nil
	}
	content := message.Content{}
	policy := message.TextPolicyImageOnly
	if linked, plain := GuildNoticeText(p.Life, ident, text); plain {
		text, image, policy = linked, nil, message.TextPolicyLink
	} else if (kind == KindChanges || kind == KindYoung) && message.ContainsURL(text) {
		policy = message.TextPolicyLink
	}
	if image != nil {
		payload, err := responses.EncodeImageIntent(image)
		if err != nil {
			return false, fmt.Errorf("encode %s notification image: %w", kind, err)
		}
		part := message.ContentPart{Attachment: &message.Attachment{
			MIMEType: "image/png", AltText: image.AltText, RenderPayload: payload,
		}}
		if policy == message.TextPolicyLink {
			part.Text = text
		}
		content.Parts = []message.ContentPart{part}
	} else {
		content.Parts = []message.ContentPart{{Text: text}}
	}
	target := message.Conversation{
		Platform: ident.Platform,
		Type:     ident.ConversationType,
		ID:       ident.ConversationID,
	}
	// "notification.recurring" is reserved for guest-local rules and must
	// never be withdrawn by a campus logout or a server refresh.
	if kind == KindPersonal {
		kind = "personal"
	}
	_, _, err := p.Publisher.Enqueue(ctx, message.Outbound{
		Kind: "notification." + kind, TextPolicy: policy,
		Target: target, Content: content,
		DedupeKey: notificationDedupeKey(ident, item.key),
		ExpiresAt: item.expires, InboxID: item.inboxID, LegacyExamID: item.legacyExamID,
	})
	if err != nil {
		p.logf("enqueue %s notification failed: %v", kind, err)
	}
	return err == nil, err
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Poller) logf(format string, args ...any) {
	if p.Logger != nil {
		p.Logger.Printf(format, args...)
	}
}

func notificationDedupeKey(ident store.Identity, key string) string {
	return strings.Join([]string{"notification", ident.Platform, ident.ConversationType, ident.ConversationID, key}, ":")
}

func notificationKey(kind, item string) string {
	return kind + ":" + item
}
