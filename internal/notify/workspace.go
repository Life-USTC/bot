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
	"github.com/Life-USTC/Bot/internal/weather"
)

// The server owns eligibility, time windows, and the description of each
// change. The private channel checks the grant and owns rendering and delivery receipts.
type workspaceDelivery struct {
	kind, key, legacyKey, text, inboxID string
	legacyExamID                        string
	image                               *responses.Image
	expires                             time.Time
}

var noticeLabels = map[string]string{
	"weather_daily":      "每日天气",
	"weather_rain_start": "降雨提醒",
	"weather_rain_stop":  "降雨提醒",
	"section_changed":    "开课状态变更",
	"teachers_changed":   "任课教师变更",
	"schedule_changed":   "课表变更",
	"exam_changed":       "考试安排变更",
	"homework_changed":   "作业变更",
	"event_changed":      "活动信息更新",
	"event_start":        "活动即将开始",
	"signup_open":        "报名已开始",
	"signup_deadline":    "报名即将截止",
	"organizer_digest":   "收藏的主办方发布了新活动",
	"class_start":        "课前提醒",
	"exam_start":         "考试提醒",
	"homework_due":       "作业提醒",
	"todo_due":           "待办提醒",
	"recurring":          "周期提醒",
}

func NoticeLabel(kind string) string {
	return textutil.FirstNonEmpty(noticeLabels[kind], "校园通知")
}

func optedIn(s store.NotificationSettings, at time.Time) bool {
	return s.ChangesEnabled && !s.ChangesSince.IsZero() && at.After(s.ChangesSince)
}

func deliveryKind(s store.NotificationSettings, n life.WorkspaceNotification) (string, bool) {
	switch n.Kind {
	case "weather_daily":
		return KindForecast, true
	case "weather_rain_start", "weather_rain_stop":
		return KindRain, true
	case "recurring":
		return KindPersonal, s.RecurringEnabled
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
	if record.Message.InboxID == "" && !strings.HasPrefix(record.Message.Kind, "notification.") {
		return nil
	}
	// Pre-inbox retries and mutable personal or weather notices always need
	// a fresh platform record, even if they were just claimed.
	alwaysRefresh := record.Message.InboxID == "" || record.Message.Kind == "notification.personal" || strings.HasPrefix(record.Message.Kind, "notification.weather_")
	target := record.Message.Target
	if at, ok := p.verified.Load(target); ok && !alwaysRefresh && record.Attempts <= 1 && p.now().Sub(at.(time.Time)) < min(2*time.Second, p.interval()) {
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
	return p.refreshWorkspace(ctx, settings, token)
}

func (p *Poller) refreshWorkspace(ctx context.Context, settings store.NotificationSettings, token string) error {
	id := settings.Identity
	_, err, _ := p.refreshes.Do(notificationIdentityKey(id), func() (any, error) {
		cred, err := p.Store.Credential(ctx, id)
		if err != nil {
			return nil, err
		}
		if cred == nil {
			return nil, auth.ErrNotLoggedIn
		}
		since := time.Time{}
		if settings.ChangesEnabled && settings.PreferenceVersion == 0 {
			since = settings.ChangesSince
		}
		feed, token, err := auth.WithRefreshToken(ctx, p.Auth, id, token, func(current string) (life.QQDeliveries, error) {
			return p.Life.DeliveryNotifications(ctx, current, since)
		})
		if err != nil {
			return nil, err
		}
		if pref := feed.Preference; pref != nil {
			switch {
			case pref.Version > 0:
				settings, err = p.Store.ApplyQQPreference(ctx, settings, channelSettings(settings, *pref))
			case settings.PreferenceVersion != 0:
				return nil, store.ErrNotificationSettingsChanged
			case CanWritePreferences(cred.Scope) && !slices.Equal(categories(settings), pref.Categories):
				// A first import races safely with a web save via version zero.
				settings, err = WriteQQSettings(ctx, p.Auth, p.Life, settings, settings, token, life.BackgroundActivity)
			}
			if err != nil {
				return nil, err
			}
		} else if CanReadPreferences(cred.Scope) {
			return nil, errors.New("missing QQ preference on authorized delivery feed")
		}
		now := p.now()
		if err := p.publishWorkspace(store.WithNotificationPoll(ctx, settings), settings, feed.Data, cred.Scope, now); err != nil {
			return nil, err
		}
		if HasWorkspaceNotifications(cred.Scope) {
			// A new web rule may appear after this page. Recheck within the
			// five-minute recovery window even if there were no active rules.
			next := now.Add(4 * time.Minute)
			if settings.RecurringEnabled && CanReadReminders(cred.Scope) {
				next = now.Add(time.Minute)
			}
			if feed.NextReminderAt != nil && feed.NextReminderAt.Before(next) {
				next = *feed.NextReminderAt
			}
			p.nextCheck.Store(notificationIdentityKey(id), next)
		}
		target := message.Conversation{Platform: id.Platform, Type: id.ConversationType, ID: id.ConversationID}
		p.verified.Store(target, now)
		return nil, nil
	})
	return err
}

func (p *Poller) publishWorkspace(ctx context.Context, settings store.NotificationSettings, notices []life.WorkspaceNotification, grant string, now time.Time) error {
	if !store.IsDirectConversation(settings.Identity) {
		return nil
	}
	active := make(map[string]store.NotificationAlias)
	var messages []workspaceDelivery
	// The API is newest-first. If an event changed twice between polls, show
	// its updates in chronological order so the last one is the current state.
	for _, n := range slices.Backward(notices) {
		if (n.Kind == "recurring" && (!HasWorkspaceNotifications(grant) || !CanReadReminders(grant))) ||
			(strings.HasPrefix(n.Kind, "weather_") && !HasWorkspaceNotifications(grant)) {
			continue
		}
		item, ok, err := p.planNotification(settings, n, now)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		messages = append(messages, item)
		legacy := ""
		if item.legacyKey != "" {
			legacy = notificationDedupeKey(settings.Identity, item.legacyKey)
		}
		active[notificationDedupeKey(settings.Identity, item.key)] = store.NotificationAlias{Key: legacy, ExamID: item.legacyExamID, ExpiresAt: item.expires}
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

func (p *Poller) planNotification(settings store.NotificationSettings, n life.WorkspaceNotification, now time.Time) (workspaceDelivery, bool, error) {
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
	if kind == KindForecast || kind == KindRain {
		if !strings.HasPrefix(n.ID, "campus:") || n.ExpiresAt == nil || strings.TrimSpace(n.Body) == "" {
			return workspaceDelivery{}, false, errors.New("incomplete platform weather notification")
		}
		item.text = WorkspaceNoticeText(p.Life, n, 700)
		if kind == KindForecast {
			// The chart uses the exact snapshots issued for this notification. A
			// partial response can still deliver the platform summary without a refetch.
			campus := n.SourceID
			if campus == "both" {
				campus = weather.Both
			}
			snapshots := make(map[string]map[string]any, len(n.Weather))
			for _, snapshot := range n.Weather {
				key := lifedata.NestedString(snapshot, "location", "key")
				snapshots[key] = snapshot
			}
			if forecast := weather.Build(campus, snapshots, n.CreatedAt); forecast.Image != nil {
				item.image = forecast.Image
				item.text = weather.Brief(forecast.Image.Weather) + "\n" + p.Life.NotificationURL(n.Href)
			}
		}
		return item, true, nil
	}
	if kind == KindPersonal {
		if !strings.HasPrefix(n.ID, "reminder:") || n.ExpiresAt == nil || strings.TrimSpace(n.Title) == "" {
			return workspaceDelivery{}, false, errors.New("incomplete personal reminder")
		}
		item.text = NoticeLabel(n.Kind) + "\n" + n.Title + "\n\n" + n.CreatedAt.In(lifedata.ChinaLocation()).Format("2006-01-02 15:04") + " · 北京时间"
		item.image = responses.NewTextCardImage("reminder", item.text)
		return item, true, nil
	}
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
		// Legacy keys include the end time. The inbox ID survives end-only edits.
		legacy := textutil.JoinNonEmpty("|", n.SourceID, start.Format("2006-01-02T15:04"), clock, end)
		item.legacyKey, item.key = notificationKey(kind, legacy), notificationKey(kind, n.ID)
		item.image = responses.NewReminderCardImage("class_reminder", title, []string{"地点", "时间", "课程"}, []string{textutil.FirstNonEmpty(n.Location, "地点待定"), at, n.Title}, item.text)
		if code := publishedRoomCode(n.RoomCode); code != "" {
			item.image.RoomCodes = []string{code}
		}
	case KindExam:
		// Rebuilding an exam can replace its local row ID. Only a different
		// school exam or start time creates a new inbox occurrence.
		item.legacyKey, item.key = item.key, notificationKey(kind, n.ID)
		item.legacyExamID = n.ExamJwID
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
			start := n.StartsAt.In(lifedata.ChinaLocation())
			when = label + "  " + start.Format("2006年1月2日 15:04")
			// Signup notices describe a single milestone, even when the payload
			// also carries an end time for the associated activity.
			if n.Kind == "event_start" && n.EndsAt != nil && n.EndsAt.After(start) {
				end := n.EndsAt.In(start.Location())
				when = "活动时间  " + start.Format("2006年1月2日 15:04") + "–" + activityEndLabel(start, end)
			}
		}
		body = textutil.JoinNonEmpty("\n", body, textutil.JoinNonEmpty(" · ", when, n.Location))
	}
	if n.Title == title {
		n.Title = ""
	}
	content := textutil.JoinNonEmpty("\n", title, n.Title, body)
	if chars := []rune(content); limit > 80 && len(chars) > limit {
		// Keep the new arrangements as well as the first lines of a long change.
		keep := (limit - 32) / 2
		content = string(chars[:keep]) + "\n… 更多安排见消息中心 …\n" + string(chars[len(chars)-keep:])
	}
	return content + "\n" + client.NotificationURL(n.Href)
}

func activityEndLabel(start, end time.Time) string {
	switch {
	case start.Year() != end.Year():
		return end.Format("2006年1月2日 15:04")
	case start.YearDay() == end.YearDay():
		return end.Format("15:04")
	case end.YearDay() == start.YearDay()+1 && end.Sub(start) < 24*time.Hour:
		return "次日 " + end.Format("15:04")
	case start.Month() == end.Month():
		return end.Format("2日 15:04")
	default:
		return end.Format("1月2日 15:04")
	}
}
