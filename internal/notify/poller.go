package notify

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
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
	WorkspaceReadScope  = "workspace.notification:read"
	WorkspaceWriteScope = "workspace.notification:write"
)

const (
	pollFailureBaseDelay = 5 * time.Minute
	pollFailureMaxDelay  = time.Hour
)

// sourceScopes maps each notification source to the OAuth scope its poll reads
// with. A grant issued before a scope existed stays valid for every other
// source, so the poller skips just the missing source instead of pausing the
// user's notifications or burning requests on guaranteed 401s.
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
	for _, granted := range strings.Fields(grant) {
		if granted == scope {
			return true
		}
	}
	return false
}

// Workspace access is always explicit. Unknown legacy grants keep the old
// source reads but cannot claim permission to list the unified inbox.
func HasWorkspaceNotifications(grant string) bool {
	return strings.TrimSpace(grant) != "" && grantIncludesScope(grant, WorkspaceReadScope)
}

func CanMarkWorkspaceNotificationRead(grant string) bool {
	return strings.TrimSpace(grant) != "" && grantIncludesScope(grant, WorkspaceWriteScope)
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
	verified    sync.Map // message.Conversation -> time of successful reconciliation, cleared each tick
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
	interval := p.interval()
	p.tick(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.tick(ctx)
		}
	}
}

func (p *Poller) tick(ctx context.Context) {
	p.verified.Clear()
	p.pollRain(ctx)
	if p.Life == nil || p.Auth == nil || p.Auth.Store == nil || p.Store == nil || p.Publisher == nil {
		return
	}
	settings, err := p.Store.EnabledNotificationSettings(ctx)
	if err != nil {
		p.logf("list notification settings failed: %v", err)
		return
	}
	const pollConcurrency = 4
	slots := make(chan struct{}, pollConcurrency)
	var workers sync.WaitGroup
	defer workers.Wait()
	for _, setting := range settings {
		if !store.IsDirectConversation(setting.Identity) || !p.shouldPoll(setting.Identity) {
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
			p.notePollFailure(setting.Identity)
			return
		}
		p.clearPollFailure(setting.Identity)
		for _, kind := range []string{KindClass, KindExam, KindHomework, KindTodo, KindYoung} {
			p.clearPollFailureKey(notificationIdentityKey(setting.Identity) + "|" + kind)
		}
	case pollTransientFailure:
		p.notePollFailure(setting.Identity)
	}
}

// classReminderQuery keeps the full two-day read when the reminder window crosses midnight.
func classReminderQuery(now time.Time) url.Values {
	end := now.Add(30 * time.Minute)
	fromDate, _ := lifedata.DayRFC3339Range(now)
	_, toDate := lifedata.DayRFC3339Range(end)
	query := life.SubscribedScheduleQuery(fromDate, toDate)
	if now.YearDay() != end.YearDay() {
		return query
	}
	first := now.Hour()*60 + now.Minute()
	if now.Second() != 0 || now.Nanosecond() != 0 {
		first++
	}
	query.Set("startMinuteFrom", strconv.Itoa(first))
	query.Set("startMinuteTo", strconv.Itoa(end.Hour()*60+end.Minute()))
	return query
}

func (p *Poller) notifyUser(ctx context.Context, settings store.NotificationSettings) notificationPollResult {
	if !store.IsDirectConversation(settings.Identity) || settings.ReauthRequired || !settings.Enabled() {
		return pollSucceeded
	}
	token, err := p.Auth.AccessToken(ctx, settings.Identity)
	if err != nil {
		return p.resultForAuthError(ctx, settings.Identity, err)
	}
	ctx = store.WithNotificationPoll(ctx, settings)
	credential, err := p.Store.Credential(ctx, settings.Identity)
	if err != nil {
		p.logf("load notification credential scopes failed: %v", err)
		return pollTransientFailure
	}
	if credential == nil {
		return pollReauthRequired
	}
	grant := credential.Scope
	if HasWorkspaceNotifications(grant) {
		// Do not fall back on a transient error. Both paths share durable keys
		// and only the unified feed knows which reminders have been covered.
		err = p.refreshWorkspace(ctx, settings, token)
		if err == nil || errors.Is(err, store.ErrNotificationSettingsChanged) {
			return pollSucceeded
		}
		p.logf("poll workspace notifications failed: %v", err)
		return p.resultForAuthError(ctx, settings.Identity, err)
	}
	if settings.ChangesEnabled {
		p.noteMissingScope(ctx, settings.Identity, KindChanges)
	}
	now := p.now().In(lifedata.ChinaLocation())
	polls := []struct {
		kind    string
		enabled bool
		run     func(string) error
	}{
		{KindClass, settings.ClassesEnabled, func(token string) error {
			schedules, err := p.Life.SubscribedSchedules(ctx, token, classReminderQuery(now))
			if err != nil {
				return err
			}
			return p.notifyClasses(ctx, settings.Identity, schedules, now)
		}},
		{KindExam, settings.ExamsEnabled, func(token string) error {
			exams, err := p.Life.SubscribedExamsForDates(ctx, token, now.Format(time.DateOnly), now.Add(24*time.Hour).Format(time.DateOnly))
			if err != nil {
				return err
			}
			return p.notifyExams(ctx, settings.Identity, exams, now)
		}},
		{KindHomework, settings.HomeworkEnabled, func(token string) error {
			homeworks, err := p.Life.SubscribedHomeworksDueBetween(ctx, token, now, now.Add(24*time.Hour))
			if err != nil {
				return err
			}
			return p.notifyHomeworks(ctx, settings.Identity, homeworks, now)
		}},
		{KindTodo, settings.TodosEnabled, func(token string) error {
			todos, err := p.Life.TodosDueBetween(ctx, token, now, now.Add(24*time.Hour))
			if err != nil {
				return err
			}
			return p.notifyTodos(ctx, settings.Identity, todos, now)
		}},
		{KindYoung, settings.YoungEnabled, func(token string) error {
			unread := true
			notifications, err := p.Life.ListAllYoungNotifications(ctx, token, &unread)
			if err != nil {
				return err
			}
			return p.notifyYoungNotifications(ctx, settings.Identity, notifications, now)
		}},
	}
	for _, poll := range polls {
		if !poll.enabled {
			continue
		}
		// A grant issued before this source's scope existed can never poll it;
		// skip the request and tell the user once instead of 401-ing forever.
		// The other sources keep running on the same credential.
		if !grantIncludesScope(grant, sourceScopes[poll.kind]) {
			p.noteMissingScope(ctx, settings.Identity, poll.kind)
			continue
		}
		// Back off each source independently: an unavailable activity API must
		// not suppress an imminent class or deadline reminder.
		key := notificationIdentityKey(settings.Identity) + "|" + poll.kind
		if !p.shouldPollKey(key) {
			continue
		}
		err := auth.WithRefreshVoid(ctx, p.Auth, settings.Identity, token, func(current string) error {
			token = current
			return poll.run(current)
		})
		if err == nil {
			p.clearPollFailureKey(key)
			continue
		}
		p.logf("poll %s notifications failed: %v", poll.kind, err)
		if result := p.resultForAuthError(ctx, settings.Identity, err); result == pollReauthRequired {
			return result
		}
		p.notePollFailureKey(key)
	}
	return pollSucceeded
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

func (p *Poller) shouldPoll(ident store.Identity) bool {
	return p.shouldPollKey(notificationIdentityKey(ident))
}

// noteMissingScope tells the user, once, that one reminder source is paused
// until they reauthorize. The outbox dedupe key is durable, so later ticks and
// restarts never repeat the card. The toggle stays on and the source resumes
// as soon as a re-login stores a grant that includes the scope.
func (p *Poller) noteMissingScope(ctx context.Context, ident store.Identity, kind string) {
	text := sourceLabels[kind] + "已暂停：当前登录缺少新版本需要的权限。发送“登录”重新授权后自动恢复，其他提醒不受影响。"
	_, _ = p.enqueueNotification(ctx, ident, kind, "reauth-scope|"+sourceScopes[kind], text, nil, p.now().Add(7*24*time.Hour))
}

func (p *Poller) shouldPollKey(key string) bool {
	p.failureMu.Lock()
	defer p.failureMu.Unlock()
	failure, ok := p.failures[key]
	return !ok || !p.now().Before(failure.nextAt)
}

func (p *Poller) notePollFailure(ident store.Identity) {
	p.notePollFailureKey(notificationIdentityKey(ident))
}

func (p *Poller) notePollFailureKey(key string) {
	p.failureMu.Lock()
	defer p.failureMu.Unlock()
	if p.failures == nil {
		p.failures = make(map[string]pollFailure)
	}
	failure := p.failures[key]
	failure.count++
	delay := pollFailureBaseDelay << min(failure.count-1, 4)
	if delay > pollFailureMaxDelay {
		delay = pollFailureMaxDelay
	}
	failure.nextAt = p.now().Add(delay)
	p.failures[key] = failure
}

func (p *Poller) clearPollFailure(ident store.Identity) {
	p.clearPollFailureKey(notificationIdentityKey(ident))
}

func (p *Poller) clearPollFailureKey(key string) {
	p.failureMu.Lock()
	defer p.failureMu.Unlock()
	delete(p.failures, key)
}

func notificationIdentityKey(ident store.Identity) string {
	return ident.Platform + "|" + ident.UserID
}

func (p *Poller) notifyClasses(ctx context.Context, ident store.Identity, schedules []map[string]any, now time.Time) error {
	if !store.IsDirectConversation(ident) {
		return nil
	}
	var errs []error
	lifedata.SortSchedulesByStart(schedules)
	for _, schedule := range schedules {
		day, ok := lifedata.ParseAPITime(lifedata.FirstString(schedule, "date"))
		if !ok {
			continue
		}
		start := lifedata.ScheduleStartTime(schedule, day.In(lifedata.ChinaLocation()), nil)
		if start.IsZero() || start.Before(now) || start.After(now.Add(30*time.Minute)) {
			continue
		}
		key := notificationKey(KindClass, scheduleKey(schedule, start))
		message := "课前提醒：\n" + formatSchedule(schedule)
		image := classReminderImage(schedule, message)
		if _, err := p.enqueueNotification(ctx, ident, KindClass, key, message, image, start); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func scheduleRoomCode(schedule map[string]any) string {
	if lifedata.FirstString(schedule, "customPlace") != "" {
		return ""
	}
	var candidates []string
	if code := lifedata.NestedString(schedule, "room", "code"); code != "" {
		// A published code is one value. A named venue can end with a room number.
		return publishedRoomCode(code)
	} else {
		label := lifedata.NestedString(schedule, "room", "namePrimary", "nameCn", "name")
		candidates = strings.Fields(life.NormalizeRoomCode(label))
	}
	for i := len(candidates) - 1; i >= 0; i-- {
		if code := publishedRoomCode(candidates[i]); code != "" {
			return code
		}
	}
	return ""
}

func publishedRoomCode(value string) string {
	code := life.NormalizeRoomCode(value)
	if len(code) >= 3 && len(code) <= 12 && strings.ContainsAny(code, "0123456789") && roomCodeToken.MatchString(code) {
		return code
	}
	return ""
}

func (p *Poller) notifyExams(ctx context.Context, ident store.Identity, exams []map[string]any, now time.Time) error {
	if !store.IsDirectConversation(ident) {
		return nil
	}
	var errs []error
	for _, exam := range exams {
		id := lifedata.FirstString(exam, "id")
		start, ok := lifedata.ExamTime(exam, lifedata.FirstString(exam, "startTime"))
		if id == "" || !ok || !start.After(now) || start.After(now.Add(24*time.Hour)) {
			continue
		}
		section, _ := exam["section"].(map[string]any)
		course := lifedata.CourseLabel(lifedata.NestedString(section, "course", "namePrimary", "nameCn", "name", "code"), section)
		var rooms []string
		for _, room := range lifedata.MapSlice(exam["examRooms"]) {
			rooms = append(rooms, lifedata.FirstString(room, "room", "namePrimary", "nameCn", "name"))
		}
		var end *time.Time
		if finish, valid := lifedata.ExamTime(exam, lifedata.FirstString(exam, "endTime")); valid {
			if finish.Before(start) {
				finish = finish.AddDate(0, 0, 1)
			}
			end = &finish
		}
		at := reminderTime(now, start, end, false)
		places := textutil.FirstNonEmpty(textutil.JoinNonEmpty("、", rooms...), "考场待定")
		text := "考试提醒\n" + textutil.JoinNonEmpty(" · ", at, course, places) + "\n以上为本班考场，个人分配请以校方为准。"
		image := examReminderImage(at, course, places, text)
		key := notificationKey(KindExam, id+"|"+start.UTC().Format(time.RFC3339))
		item := workspaceDelivery{kind: KindExam, key: key, text: text, image: image, expires: start}
		// The legacy JSON projection uses floating-point numbers. Never collapse
		// unrelated exams under a rounded, missing or zero identifier.
		if schoolID, err := strconv.ParseUint(lifedata.FirstString(exam, "jwId"), 10, 53); err == nil && schoolID > 0 {
			item.legacyExamID = strconv.FormatUint(schoolID, 10)
		}
		if _, err := p.enqueueNotice(ctx, ident, item); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Poller) notifyHomeworks(ctx context.Context, ident store.Identity, homeworks []map[string]any, now time.Time) error {
	var errs []error
	lifedata.SortHomeworksByDue(homeworks)
	for _, homework := range homeworks {
		if lifedata.HomeworkCompleted(homework) {
			continue
		}
		due, ok := lifedata.ParseAPITime(lifedata.FirstString(homework, "submissionDueAt"))
		if !ok || !due.After(now) || due.After(now.Add(24*time.Hour)) {
			continue
		}
		key := notificationKey(KindHomework, textutil.JoinNonEmpty("|", textutil.FirstNonEmpty(lifedata.FirstString(homework, "id"), lifedata.FirstString(homework, "title")), due.UTC().Format(time.RFC3339)))
		message := "作业提醒：\n" + formatHomework(homework)
		image := homeworkReminderImage(homework, message)
		if _, err := p.enqueueNotification(ctx, ident, KindHomework, key, message, image, due); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Poller) notifyYoungNotifications(ctx context.Context, ident store.Identity, notifications []life.YoungNotification, now time.Time) error {
	for _, notification := range notifications {
		if strings.TrimSpace(notification.ID) == "" {
			continue
		}
		expiresAt, ok := lifedata.ParseAPITime(notification.ExpiresAt)
		if !ok {
			createdAt, valid := lifedata.ParseAPITime(notification.CreatedAt)
			if !valid {
				continue
			}
			expiresAt = createdAt.Add(24 * time.Hour)
		}
		if !expiresAt.After(now) {
			continue
		}
		parts := []string{strings.TrimSpace(notification.Title)}
		if body := strings.TrimSpace(notification.Body); body != "" {
			parts = append(parts, body)
		}
		if notification.YoungID != "" {
			if link := p.Life.YoungEventURL(notification.YoungID); link != "" {
				parts = append(parts, "活动链接："+link)
			}
		}
		if notification.OrganizerID != "" {
			if link := p.Life.YoungOrganizerURL(notification.OrganizerID); link != "" {
				parts = append(parts, "主办方链接："+link)
			}
		}
		text := "第二课堂提醒：\n" + strings.Join(textutil.NonEmpty(parts...), "\n")
		_, err := p.enqueueNotification(ctx, ident, KindYoung, notification.ID, text, nil, expiresAt)
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *Poller) enqueueNotification(ctx context.Context, ident store.Identity, kind, key, text string, image *responses.Image, expiresAt time.Time) (bool, error) {
	return p.enqueueNotice(ctx, ident, workspaceDelivery{kind: kind, key: key, text: text, image: image, expires: expiresAt})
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

func scheduleKey(schedule map[string]any, start time.Time) string {
	sectionID := lifedata.NestedString(schedule, "section", "id")
	return textutil.JoinNonEmpty("|", sectionID, start.Format("2006-01-02T15:04"), lifedata.FirstString(schedule, "startTime"), lifedata.FirstString(schedule, "endTime"))
}

func formatSchedule(schedule map[string]any) string {
	timeRange := lifedata.ScheduleTimeRange(schedule)
	course := lifedata.ScheduleCourseLabel(schedule)
	place := lifedata.SchedulePlaceLabel(schedule)
	parts := textutil.NonEmpty(place, timeRange, course)
	if len(parts) == 0 {
		return textutil.MonospaceDigits(lifedata.ScheduleFallbackLabel(schedule))
	}
	return textutil.MonospaceDigits(strings.Join(parts, "\t"))
}

func formatHomework(homework map[string]any) string {
	return textutil.MonospaceDigits(lifedata.HomeworkLabel(homework))
}

func classReminderImage(schedule map[string]any, altText string) *responses.Image {
	card := responses.NewReminderCardImage("class_reminder", "课前提醒",
		[]string{"地点", "时间", "课程"},
		[]string{
			lifedata.SchedulePlaceLabel(schedule),
			lifedata.ScheduleTimeRange(schedule),
			lifedata.ScheduleCourseLabel(schedule),
		}, altText)
	if code := scheduleRoomCode(schedule); code != "" {
		card.RoomCodes = []string{code}
	}
	return card
}

func homeworkReminderImage(homework map[string]any, altText string) *responses.Image {
	title := lifedata.FirstString(homework, "title")
	if title == "" {
		title = lifedata.FirstString(homework, "id")
	}
	return responses.NewReminderCardImage("homework_reminder", "作业提醒",
		[]string{"截止", "课程", "作业"},
		[]string{
			lifedata.FormatAPITime(lifedata.FirstString(homework, "submissionDueAt")),
			lifedata.HomeworkCourseLabel(homework),
			title,
		}, altText)
}
