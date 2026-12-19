package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

// The server owns eligibility, time windows, and the description of each
// change. The private channel owns consent, presentation and delivery state.
type workspaceDelivery struct {
	kind, key, text, inboxID string
	image                    *responses.Image
	expires                  time.Time
}

var noticeLabels = map[string]string{
	"section_changed":  "开课状态变更",
	"teachers_changed": "任课教师变更",
	"schedule_changed": "课表变更",
	"exam_changed":     "考试安排变更",
	"homework_changed": "作业变更",
	"event_changed":    "活动信息更新",
	"event_start":      "活动即将开始",
	"signup_open":      "报名已开始",
	"signup_deadline":  "报名即将截止",
	"organizer_digest": "收藏主办方的新活动",
	"class_start":      "课前提醒",
	"exam_start":       "考试提醒",
	"homework_due":     "作业提醒",
	"todo_due":         "待办提醒",
}

func NoticeLabel(kind string) string {
	return textutil.FirstNonEmpty(noticeLabels[kind], "校园通知")
}

func optedIn(s store.NotificationSettings, at time.Time) bool {
	return s.ChangesEnabled && !s.ChangesSince.IsZero() && at.After(s.ChangesSince)
}

func deliveryKind(s store.NotificationSettings, n life.WorkspaceNotification) (string, bool) {
	switch n.Kind {
	case "section_changed", "teachers_changed", "schedule_changed", "exam_changed", "homework_changed":
		return KindChanges, optedIn(s, n.CreatedAt)
	case "event_changed", "event_start", "signup_open", "signup_deadline", "organizer_digest":
		return KindYoung, s.YoungEnabled
	}
	if n.CoveredAt != nil && optedIn(s, *n.CoveredAt) {
		return "", false
	}
	switch n.Kind {
	case "class_start":
		return KindClass, s.ClassesEnabled
	case "exam_start":
		return KindExam, s.ExamsEnabled
	case "homework_due":
		return KindHomework, s.HomeworkEnabled
	case "todo_due":
		return KindTodo, s.TodosEnabled
	}
	return "", false
}

// RefreshPending closes the gap between a restart or reconnect and the next
// scheduled poll. Retries also need a fresh view. The normal delivery path
// checks the claimed row again after rendering for cancellation or replacement.
func (p *Poller) RefreshPending(ctx context.Context, record delivery.Record) error {
	if record.Message.InboxID == "" {
		return nil
	}
	target := record.Message.Target
	if at, ok := p.verified.Load(target); ok && record.Attempts <= 1 && p.now().Sub(at.(time.Time)) < p.interval() {
		return nil
	}
	settings, err := p.Store.PendingNotificationSettings(ctx, record.Message)
	if err != nil {
		return err
	}
	token, err := p.Auth.AccessToken(ctx, settings.Identity)
	if err != nil {
		return err
	}
	return p.refreshWorkspace(store.WithNotificationPoll(ctx, settings), settings, token)
}

func (p *Poller) refreshWorkspace(ctx context.Context, settings store.NotificationSettings, token string) error {
	id := settings.Identity
	_, err, _ := p.refreshes.Do(notificationIdentityKey(id), func() (any, error) {
		notices, err := auth.WithRefresh(ctx, p.Auth, id, token, func(current string) ([]life.WorkspaceNotification, error) {
			return p.Life.DeliveryNotifications(ctx, current)
		})
		if err != nil {
			return nil, err
		}
		now := p.now()
		if err := p.publishWorkspace(ctx, settings, notices, now); err != nil {
			return nil, err
		}
		target := message.Conversation{Platform: id.Platform, Type: id.ConversationType, ID: id.ConversationID}
		p.verified.Store(target, now)
		return nil, nil
	})
	return err
}

func (p *Poller) publishWorkspace(ctx context.Context, settings store.NotificationSettings, notices []life.WorkspaceNotification, now time.Time) error {
	if !store.IsDirectConversation(settings.Identity) {
		return nil
	}
	active := make(map[string]bool)
	var messages []workspaceDelivery
	// The API is newest-first. If an event changed twice between polls, show
	// its updates in chronological order so the last one is the current state.
	for _, n := range slices.Backward(notices) {
		item, ok, err := p.planNotification(ctx, settings, n, now)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		messages = append(messages, item)
		active[notificationDedupeKey(settings.Identity, item.key)] = true
	}
	if err := p.Store.ReconcileNotifications(ctx, settings, active); err != nil {
		return err
	}
	var failures []error
	for _, item := range messages {
		if _, err := p.enqueueNotice(ctx, settings.Identity, item); err != nil {
			if errors.Is(err, store.ErrNotificationSettingsChanged) {
				return err
			}
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (p *Poller) planNotification(ctx context.Context, settings store.NotificationSettings, n life.WorkspaceNotification, now time.Time) (workspaceDelivery, bool, error) {
	var item workspaceDelivery
	kind, enabled := deliveryKind(settings, n)
	if !enabled || n.ID == "" || n.ReadAt != nil || n.CreatedAt.IsZero() {
		return item, false, nil
	}
	expires := n.CreatedAt.Add(24 * time.Hour)
	if n.ExpiresAt != nil {
		expires = *n.ExpiresAt
	}
	if !expires.After(now) {
		return item, false, nil
	}
	item = workspaceDelivery{kind: kind, key: n.ID, inboxID: n.ID, expires: expires}
	if kind == KindYoung || kind == KindChanges {
		item.text = WorkspaceNoticeText(p.Life, n, 700)
		item.image = changedVenueMap(n, now)
		return item, true, nil
	}
	if n.SourceID == "" || n.StartsAt == nil || !n.StartsAt.After(now) || n.ExpiresAt == nil {
		return workspaceDelivery{}, false, errors.New("incomplete campus countdown")
	}
	start := n.StartsAt.In(lifedata.ChinaLocation())
	if start.Before(item.expires) {
		item.expires = start
	}
	item.key = notificationKey(kind, n.SourceID+"|"+start.UTC().Format(time.RFC3339))
	title := NoticeLabel(n.Kind)
	item.text = title + "\n" + n.Title + "\n" + n.Body
	at := reminderTime(now, start, n.EndsAt, kind == KindClass)
	switch kind {
	case KindClass:
		clock, end := start.Format("15:04"), ""
		if n.EndsAt != nil {
			end = n.EndsAt.In(lifedata.ChinaLocation()).Format("15:04")
		}
		// Old class keys include the end time. Keep an existing outbox row on
		// rollout, then use the server ID so an end-only edit never replays it.
		legacy := textutil.JoinNonEmpty("|", n.SourceID, start.Format("2006-01-02T15:04"), clock, end)
		key, err := p.classKey(ctx, settings.Identity, n.ID, legacy)
		if err != nil {
			return item, false, err
		}
		item.key = key
		item.image = responses.NewReminderCardImage("class_reminder", title, []string{"地点", "时间", "课程"}, []string{textutil.FirstNonEmpty(n.Location, "地点待定"), at, n.Title}, item.text)
		if code := publishedRoomCode(n.RoomCode); code != "" {
			item.image.RoomCodes = []string{code}
		}
	case KindExam:
		item.image = examReminderImage(at, n.Title, n.Location, item.text)
	case KindHomework:
		course, _, found := strings.Cut(n.Body, "\n")
		if !found {
			course = ""
		}
		item.image = responses.NewReminderCardImage("homework_reminder", title, []string{"截止", "课程", "作业"}, []string{at, course, n.Title}, item.text)
	case KindTodo:
		item.image = responses.NewReminderCardImage("todo_reminder", title, []string{"截止", "待办"}, []string{at, n.Title}, item.text)
	}
	return item, true, nil
}

// Keep today's class compact. At the day and year boundaries the date is
// part of the reminder, even when the next class is only minutes away.
func reminderTime(now, start time.Time, end *time.Time, class bool) string {
	loc := lifedata.ChinaLocation()
	now, start = now.In(loc), start.In(loc)
	format := "01-02 15:04"
	if start.Year() != now.Year() {
		format = "2006-01-02 15:04"
	} else if class && start.YearDay() == now.YearDay() {
		format = "15:04"
	}
	label := start.Format(format)
	if end == nil || !end.After(start) {
		return label
	}
	until := end.In(loc)
	if until.Year() != start.Year() || until.YearDay() != start.YearDay() {
		return label + "–次日 " + until.Format("15:04")
	}
	return label + "–" + until.Format("15:04")
}

func examReminderImage(at, course, rooms, text string) *responses.Image {
	card := responses.NewExamReminderCardImage(at, textutil.FirstNonEmpty(course, "课程待定"), textutil.FirstNonEmpty(rooms, "考场待定"), text)
	card.RoomCodes = examRoomCodes(rooms)
	return card
}

// Attach only the new published locations. Never scrape either language's
// before/after text, including when a withdrawn exam still lists old rooms.
func changedVenueMap(n life.WorkspaceNotification, now time.Time) *responses.Image {
	if n.StartsAt == nil || !n.StartsAt.After(now) || n.Location == "" {
		return nil
	}
	var codes []string
	var title, column string
	switch n.Kind {
	case "exam_changed":
		title, column = "变更后的考场示意图", "本班考场"
		codes = examRoomCodes(n.Location)
	case "schedule_changed":
		title, column = "变更后的教室示意图", "上课地点"
		if code := publishedRoomCode(n.RoomCode); code != "" {
			codes = []string{code}
		}
	}
	if len(codes) == 0 {
		return nil
	}
	at := reminderTime(now, *n.StartsAt, n.EndsAt, false)
	img := responses.NewReminderCardImage(responses.ChangeMapKind, title,
		[]string{"时间", column}, []string{at, n.Location}, title+" · "+at+" · "+n.Location)
	img.RoomCodes = codes
	return img
}

func examRoomCodes(rooms string) []string {
	var codes []string
	// Both the canonical feed and the legacy exam adapter join whole room
	// labels with 、. A free-form venue is never reduced to a guessed number.
	for room := range strings.SplitSeq(rooms, "、") {
		if code := publishedRoomCode(room); code != "" && !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	return codes
}

func (p *Poller) classKey(ctx context.Context, id store.Identity, current, legacy string) (string, error) {
	old := notificationKey(KindClass, legacy)
	found, err := p.Store.HasOutgoingMessage(ctx, notificationDedupeKey(id, old))
	if err != nil {
		return "", err
	}
	if found {
		return old, nil
	}
	return notificationKey(KindClass, current), nil
}

// GuildNoticeText keeps QQ guild direct messages on the original private
// thread. That adapter supports text there but has no rich media endpoint.
// Use the complete notice and a clickable destination, never a second send.
func GuildNoticeText(client *life.Client, ident store.Identity, text string) (string, bool) {
	if client == nil || ident.Platform != "qqbot" || ident.ConversationType != "guild_private" {
		return text, false
	}
	if !message.ContainsURL(text) {
		text += "\n" + client.NotificationURL("")
	}
	return text, true
}

// WorkspaceNoticeText presents the same linked change in a private push and
// in a manually opened inbox. Leave space for the untruncated destination.
func WorkspaceNoticeText(client *life.Client, n life.WorkspaceNotification, limit int) string {
	title := NoticeLabel(n.Kind)
	body := strings.TrimSpace(n.Body)
	switch n.Kind {
	case "event_changed":
		body, _, _ = strings.Cut(body, "\n\n")
		body, _, _ = strings.Cut(body, " / Source unavailable")
	case "event_start", "signup_open", "signup_deadline":
		body = ""
	case "organizer_digest":
		if n.YoungID != "" {
			body = "主办方  " + body
		} else {
			body = strings.Replace(body, " 个新活动 / new events: ", " 个新活动\n", 1)
		}
	}
	if n.YoungID != "" {
		var when string
		if n.StartsAt != nil {
			label := "活动开始"
			switch n.Kind {
			case "signup_deadline":
				label = "报名截止"
			case "signup_open":
				label = "报名开始"
			}
			when = label + "  " + n.StartsAt.In(lifedata.ChinaLocation()).Format("2006-01-02 15:04")
		}
		body = textutil.JoinNonEmpty("\n", body, textutil.JoinNonEmpty(" · ", when, n.Location))
	}
	content := textutil.JoinNonEmpty("\n", title, n.Title, body)
	if chars := []rune(content); limit > 80 && len(chars) > limit {
		// Keep the new arrangements as well as the first lines of a long change.
		keep := (limit - 32) / 2
		content = string(chars[:keep]) + "\n… 更多安排见消息中心 …\n" + string(chars[len(chars)-keep:])
	}
	return content + "\n" + client.NotificationURL(n.Href)
}
