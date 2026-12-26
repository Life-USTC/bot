package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
)

type feedFixture struct {
	poll        *Poller
	id          store.Identity
	now         time.Time
	reads, maps atomic.Int32
	page        atomic.Pointer[life.WorkspaceNotificationPage]
	preference  atomic.Pointer[life.QQPreference]
	next        atomic.Pointer[time.Time]
	legacySince atomic.Value
}

func (f *feedFixture) feed(notices ...life.WorkspaceNotification) {
	f.page.Store(&life.WorkspaceNotificationPage{
		Data:       append([]life.WorkspaceNotification{}, notices...),
		Pagination: life.YoungEventPagination{Page: 1, PageSize: 100, Total: len(notices), TotalPages: 1},
	})
}

func newFeed(t *testing.T, changes bool) *feedFixture {
	t.Helper()
	return newFeedWithSettings(t, changes, nil)
}

func newFeedWithSettings(t *testing.T, changes bool, save http.HandlerFunc) *feedFixture {
	t.Helper()
	f := &feedFixture{
		now: time.Now().UTC().Truncate(time.Minute).Add(3 * time.Minute),
		id:  store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"},
	}
	f.feed()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspace/notifications/qq":
			if r.Method != http.MethodGet || r.URL.Query().Has("delivery") || r.Header.Get("Accept") != "application/vnd.life-ustc.qq-notifications+json" || r.Header.Get("Authorization") != "Bearer access" {
				t.Errorf("unexpected inbox request %s %s", r.Method, r.URL)
			}
			f.reads.Add(1)
			f.legacySince.Store(r.URL.Query().Get("legacyChangesSince"))
			page := f.page.Load()
			_ = json.NewEncoder(w).Encode(map[string]any{"preference": f.preference.Load(), "nextReminderAt": f.next.Load(), "data": page.Data, "pagination": page.Pagination})
		case "/api/workspace/notification-preferences":
			if save == nil {
				t.Errorf("unexpected settings call: %s", r.Method)
				http.NotFound(w, r)
				return
			}
			save(w, r)
		case "/api/catalog/rooms/3A204/map":
			f.maps.Add(1)
			_, _ = fmt.Fprint(w, `{"code":"3A204","status":"highlighted","imageUrl":"https://maps.example/3A204.png"}`)
		default:
			t.Errorf("unexpected receipt, legacy or unrelated read: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.SaveCredential(t.Context(), f.id, store.Credential{ClientID: "bot", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL, Scope: WorkspaceReadScope}); err != nil {
		t.Fatal(err)
	}
	if changes {
		s, err := db.NotificationSettings(t.Context(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		s.ChangesEnabled = true
		if err = db.SaveNotificationSettings(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	publisher, err := delivery.New(db)
	if err != nil {
		t.Fatal(err)
	}
	f.poll = &Poller{Store: db, Publisher: publisher, Life: life.NewClient(server.URL, server.Client()), Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db}, Now: func() time.Time { return f.now }}
	return f
}

func (f *feedFixture) accept(t *testing.T) []message.Outbound {
	t.Helper()
	var sent []message.Outbound
	for {
		records, err := f.poll.Store.ClaimDue(t.Context(), f.now, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(records) == 0 {
			return sent
		}
		if len(sent) > 20 {
			t.Fatal("delivery queue did not drain")
		}
		r := records[0]
		if r.Message.Target.Type != "private" || r.Message.Target.ID != "42" {
			t.Fatalf("unexpected target: %+v", r.Message.Target)
		}
		sent = append(sent, r.Message)
		if err := f.poll.Store.Complete(t.Context(), r.ID, delivery.Outcome{State: delivery.OutcomeAccepted}, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *feedFixture) countdown(kind, source string) life.WorkspaceNotification {
	start := f.now.Add(15 * time.Minute)
	end := start.Add(45 * time.Minute)
	return life.WorkspaceNotification{ID: "campus:" + source, Kind: kind, SourceID: source, Title: "数学分析", Body: "数学分析\n截止于 10:00",
		Location: "3A204", CreatedAt: f.now.Add(-time.Minute), StartsAt: &start, EndsAt: &end, ExpiresAt: &start}
}

func TestUnifiedPollUsesOnePrivateFeedForCardsAndLinks(t *testing.T) {
	f := newFeed(t, false)
	class := f.countdown("class_start", "section")
	class.RoomCode = "3A204"
	class.CoveredAt = &f.now // without opt-in, a covered countdown still matters
	change := life.WorkspaceNotification{ID: "campus:change", Kind: "schedule_changed", Title: "数学分析", Body: "调整到 3A204", CreatedAt: f.now}
	event := life.WorkspaceNotification{ID: "event", Kind: "signup_deadline", Title: "校园开放日", Href: "/catalog/young-events/open", YoungID: "open", Location: "报告厅", StartsAt: class.StartsAt, CreatedAt: f.now}
	org := life.WorkspaceNotification{ID: "organizer", Kind: "organizer_digest", Title: "合唱团", Href: "/catalog/young-events/organizers/club", Body: "2 个新活动 / new events: 春季、夏季", CreatedAt: f.now}
	f.feed(change, org, event, f.countdown("todo_due", "task"), f.countdown("homework_due", "work"), f.countdown("exam_start", "exam"), class)
	f.poll.tick(t.Context())
	f.poll.tick(t.Context())
	records := f.accept(t)
	want := []string{"notification.class", "notification.exam", "notification.homework", "notification.todo", "notification.young", "notification.young"}
	var kinds []string
	for i, r := range records {
		kinds = append(kinds, r.Kind)
		if r.InboxID == "" || i == 0 && r.InboxID != class.ID {
			t.Fatalf("receipt cannot find queued %s", r.Kind)
		}
		if i < 4 {
			if len(r.Content.Parts) != 1 {
				t.Fatalf("reminder split across %d parts", len(r.Content.Parts))
			}
			part := r.Content.Parts[0]
			if r.TextPolicy != message.TextPolicyImageOnly || part.Attachment == nil || len(part.Attachment.RenderPayload) == 0 || !r.ExpiresAt.Equal(*class.StartsAt) {
				t.Fatalf("missing durable reminder card or map: %s", r.Kind)
			}
			if i < 2 {
				img, err := responses.DecodeImageIntent(part.Attachment.RenderPayload)
				if err != nil || !slices.Equal(img.RoomCodes, []string{"3A204"}) {
					t.Fatalf("missing inline map for %s: %+v, %v", r.Kind, img, err)
				}
			}
		} else if r.TextPolicy != message.TextPolicyLink || !strings.Contains(r.Content.TextContent(), "/catalog/young-events/") {
			t.Fatalf("private link replaced by image: %s", r.Kind)
		}
	}
	if !slices.Equal(kinds, want) || f.reads.Load() != 2 || f.maps.Load() != 0 {
		t.Fatalf("got %v, reads=%d maps=%d", kinds, f.reads.Load(), f.maps.Load())
	}
	if got := records[4].Content.TextContent(); !strings.Contains(got, "报名截止") || !strings.Contains(got, "报告厅") {
		t.Fatalf("event text: %s", got)
	}
	if got := records[5].Content.TextContent(); !strings.Contains(got, "合唱团") || strings.Contains(got, "new events") {
		t.Fatalf("digest: %s", got)
	}
	f.poll.tick(t.Context())
	if got := f.accept(t); len(got) != 0 {
		t.Fatal("accepted notices were replayed")
	}
}

func TestChangeConsentAndRoomChangeAfterCountdown(t *testing.T) {
	f := newFeed(t, true)
	exam := f.countdown("exam_start", "exam")
	f.feed(exam)
	f.poll.tick(t.Context())
	if got := f.accept(t); len(got) != 1 || got[0].Kind != "notification.exam" {
		t.Fatal("missing first countdown")
	}
	change := life.WorkspaceNotification{ID: "campus:update", Kind: "exam_changed", Title: "数学分析", Body: "本班考场 3A204 → 3A205", Href: "/catalog/sections/123#exams", CreatedAt: f.now}
	exam.Location = "3A205"
	exam.CoveredAt = &f.now
	second := change
	second.ID, second.Body, second.CreatedAt = "campus:update2", "本班考场 3A205 → 3A206", f.now.Add(time.Second)
	f.now = f.now.Add(time.Second)
	previous := change
	previous.ID, previous.CreatedAt = "campus:old", f.now.Add(-time.Hour)
	class := f.countdown("class_start", "covered")
	covered := change.CreatedAt
	class.CoveredAt = &covered
	f.feed(second, change, previous, exam, class)
	f.poll.tick(t.Context())
	got := f.accept(t)
	if len(got) != 2 || !strings.Contains(got[0].Content.TextContent(), "3A204 → 3A205") || !strings.Contains(got[1].Content.TextContent(), "3A205 → 3A206") {
		t.Fatalf("expected two ordered changes, no old change and no covered card, got %d", len(got))
	}
	for _, out := range got {
		if out.Kind != "notification.changes" || out.TextPolicy != message.TextPolicyLink || !strings.Contains(out.Content.TextContent(), "/catalog/sections/123#exams") {
			t.Fatalf("change = %+v", out)
		}
	}
	class.CoveredAt = &previous.CreatedAt
	f.feed(second, change, previous, exam, class)
	f.poll.tick(t.Context())
	if got := f.accept(t); len(got) != 1 || got[0].Kind != "notification.class" {
		t.Fatal("old change suppressed a newly eligible countdown")
	}
}

func TestExamReminderTracksTheInboxOccurrence(t *testing.T) {
	f := newFeed(t, false)
	exam := f.countdown("exam_start", "81")
	exam.ID = "campus:first"
	f.feed(exam)
	f.poll.tick(t.Context())
	if got := f.accept(t); len(got) != 1 || got[0].InboxID != exam.ID {
		t.Fatalf("initial exam reminders = %+v", got)
	}
	// Same school exam and start time after a catalog row was recreated.
	// A different exam with the same start time still gets its own card.
	exam.SourceID = "98"
	other := f.countdown("exam_start", "99")
	f.feed(exam, other)
	f.poll.tick(t.Context())
	if got := f.accept(t); len(got) != 1 || got[0].InboxID != other.ID {
		t.Fatalf("expected only the other exam, got %+v", got)
	}
	// A reschedule creates a new reminder even if the row ID stays unchanged.
	exam.ID = "campus:rescheduled"
	start := exam.StartsAt.Add(5 * time.Minute)
	exam.StartsAt, exam.ExpiresAt = &start, &start
	f.feed(exam, other)
	f.poll.tick(t.Context())
	if got := f.accept(t); len(got) != 1 || got[0].InboxID != exam.ID {
		t.Fatalf("lost rescheduled exam, got %+v", got)
	}
}

func TestNotificationMigrationReusesAllLegacyKeys(t *testing.T) {
	f := newFeed(t, false)
	class := f.countdown("class_start", "101")
	class.RoomCode = "3A204"
	start := class.StartsAt.In(lifedata.ChinaLocation())
	exam := f.countdown("exam_start", "32")
	homework := f.countdown("homework_due", "hw")
	todo := f.countdown("todo_due", "task")
	event := life.WorkspaceNotification{ID: "legacy", Kind: "event_changed", CreatedAt: f.now}
	legacy := "101|" + start.Format("2006-01-02T15:04") + "|" + start.Format("15:04") + "|" + class.EndsAt.In(lifedata.ChinaLocation()).Format("15:04")
	for kind, key := range map[string]string{
		KindClass: notificationKey(KindClass, legacy), "class_map": notificationKey("class_map", legacy),
		KindExam:     notificationKey(KindExam, "32|"+start.UTC().Format(time.RFC3339)),
		KindHomework: notificationKey(KindHomework, "hw|"+start.UTC().Format(time.RFC3339)),
		KindTodo:     notificationKey(KindTodo, "task|"+start.UTC().Format(time.RFC3339)),
		KindYoung:    event.ID,
	} {
		if _, err := f.poll.enqueueNotification(t.Context(), f.id, kind, key, "previously accepted", nil, start); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.accept(t)) != 6 {
		t.Fatal("incomplete legacy fixture")
	}
	f.feed(class, exam, homework, todo, event)
	f.poll.tick(t.Context())
	if len(f.accept(t)) != 0 || f.maps.Load() != 0 {
		t.Fatal("switch to the unified feed replayed a card or map")
	}
	exam.SourceID = "132"
	end := class.EndsAt.Add(5 * time.Minute)
	class.EndsAt = &end
	f.feed(class, exam)
	f.poll.tick(t.Context())
	if got := f.accept(t); len(got) != 0 {
		t.Fatalf("legacy receipts were lost on a later source edit: %d repeated cards", len(got))
	}
}

func TestLegacyExamReceiptSurvivesSourceReplacement(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		f := newFeed(t, false)
		settings, err := f.poll.Store.NotificationSettings(t.Context(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		ctx := store.WithNotificationPoll(t.Context(), settings)
		current := f.countdown("exam_start", "98")
		current.ExamJwID = "123456789012345"
		old := workspaceDelivery{kind: KindExam, key: notificationKey(KindExam, "81|"+current.StartsAt.UTC().Format(time.RFC3339)), text: "old venue", expires: *current.StartsAt, legacyExamID: current.ExamJwID}
		if _, err := f.poll.enqueueNotice(ctx, f.id, old); err != nil {
			t.Fatal(err)
		}
		if accepted && len(f.accept(t)) != 1 {
			t.Fatal("missing legacy receipt")
		}
		other := current
		other.ID = "campus:another"
		other.ExamJwID = "123456789012346"
		other.SourceID = "99"
		f.feed(other, current)
		f.poll.tick(t.Context())
		got := f.accept(t)
		want := 2
		if accepted {
			want = 1
		}
		if len(got) != want || got[len(got)-1].InboxID != other.ID || (!accepted && got[0].InboxID != current.ID) {
			t.Fatalf("receipt migration accepted=%v: %+v", accepted, got)
		}
		f.poll.tick(t.Context())
		if len(f.accept(t)) != 0 {
			t.Fatal("replayed an exam")
		}
	}
}

func TestLegacyExamRetryKeepsItsPlaceWhenTheInboxTakesOver(t *testing.T) {
	f := newFeed(t, false)
	ctx := t.Context()
	exam := f.countdown("exam_start", "32")
	start := *exam.StartsAt
	oldKey := notificationKey(KindExam, "32|"+start.UTC().Format(time.RFC3339))
	if _, err := f.poll.enqueueNotification(ctx, f.id, KindExam, oldKey, "old venue", nil, start); err != nil {
		t.Fatal(err)
	}
	first, err := f.poll.Store.ClaimDue(ctx, f.now, 1)
	if err != nil || len(first) != 1 {
		t.Fatalf("initial claim = %+v, %v", first, err)
	}
	next := f.now.Add(time.Minute)
	if err := f.poll.Store.Complete(ctx, first[0].ID, delivery.Outcome{State: delivery.OutcomeRetryable}, next); err != nil {
		t.Fatal(err)
	}
	f.feed(exam)
	f.poll.tick(ctx)
	exam.SourceID, exam.Location = "41", "5201、5303"
	f.feed(exam)
	f.poll.tick(ctx)
	if early, err := f.poll.Store.ClaimDue(ctx, f.now, 1); err != nil || len(early) != 0 {
		t.Fatalf("retry deadline reset: %+v %v", early, err)
	}
	retry, err := f.poll.Store.ClaimDue(ctx, next, 2)
	if err != nil || len(retry) != 1 || retry[0].ID != first[0].ID || retry[0].Attempts != 2 {
		t.Fatalf("legacy retry not reused: %+v %v", retry, err)
	}
	msg := retry[0].Message
	if msg.InboxID != exam.ID || msg.DedupeKey != notificationDedupeKey(f.id, notificationKey(KindExam, exam.ID)) ||
		len(msg.Content.Parts) != 1 || msg.Content.Parts[0].Attachment == nil ||
		!strings.Contains(string(msg.Content.Parts[0].Attachment.RenderPayload), exam.Location) {
		t.Fatalf("retry did not adopt the unified card: %+v", msg)
	}
}

func TestPartialPollKeepsPendingUntilAuthoritativeWithdrawal(t *testing.T) {
	f := newFeed(t, false)
	todo := f.countdown("todo_due", "task")
	f.feed(todo)
	f.poll.tick(t.Context())
	claimed, err := f.poll.Store.ClaimDue(t.Context(), f.now, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim failed: %v", err)
	}
	f.page.Store(&life.WorkspaceNotificationPage{Data: []life.WorkspaceNotification{}, Pagination: life.YoungEventPagination{Page: 1, PageSize: 100, Total: 1, TotalPages: 1}})
	f.poll.tick(t.Context())
	if ok, err := f.poll.Store.CanDeliver(t.Context(), claimed[0].ID); err != nil || !ok {
		t.Fatal("partial page withdrew a current countdown")
	}
	f.now = f.now.Add(6 * time.Minute)
	f.feed()
	f.poll.tick(t.Context())
	if ok, err := f.poll.Store.CanDeliver(t.Context(), claimed[0].ID); err != nil || ok || f.reads.Load() != 3 {
		t.Fatal("withdrawn countdown was still eligible")
	}
}

func TestCountdownCannotOutliveTheServerDeadline(t *testing.T) {
	f := newFeed(t, false)
	n := f.countdown("exam_start", "exam")
	expiry := f.now.Add(5 * time.Minute)
	n.ExpiresAt = &expiry
	f.feed(n)
	f.poll.tick(t.Context())
	if sent := f.accept(t); len(sent) != 1 || !sent[0].ExpiresAt.Equal(expiry) {
		t.Fatalf("server expiry lost: %+v", sent)
	}
}

func TestReminderCardKeepsCrossYearTimeAndRoomQualification(t *testing.T) {
	now := time.Date(2026, 12, 31, 23, 45, 0, 0, lifedata.ChinaLocation())
	start := now.Add(10 * time.Minute)
	end := start.Add(time.Hour)
	if got := reminderTime(now, start, &end, true); got != "23:55–次日 00:55" {
		t.Error(got)
	}
	if got := reminderTime(now, end, nil, true); got != "2027-01-01 00:55" {
		t.Error(got)
	}
	card := examReminderImage(reminderTime(now, start, &end, false), "离散数学", "3101、3102", "考试提醒")
	for _, want := range []string{"12-31 23:55–次日 00:55", "3101、3102", "本班考场", "个人分配请以校方为准"} {
		if !strings.Contains(card.RichText, want) {
			t.Errorf("missing %q in %q", want, card.RichText)
		}
	}
}

func TestRefreshPendingAfterRestartAndDuringRetry(t *testing.T) {
	for _, reason := range []string{"restart", "retry", "offline"} {
		t.Run(reason, func(t *testing.T) {
			ctx := t.Context()
			f := newFeed(t, false)
			exam := f.countdown("exam_start", "early-exam")
			f.feed(exam)
			f.poll.tick(ctx)
			records, err := f.poll.Store.ClaimDue(ctx, f.now, 1)
			if err != nil || len(records) != 1 {
				t.Fatalf("claim: %v %v", records, err)
			}
			r := records[0]
			if err := f.poll.RefreshPending(ctx, r); err != nil || f.reads.Load() != 1 {
				t.Fatalf("first attempt reread the current page: %v", err)
			}
			p := f.poll
			switch reason {
			case "restart":
				p = &Poller{Store: p.Store, Life: p.Life, Publisher: p.Publisher, Auth: p.Auth, Now: p.Now}
			case "retry":
				r.Attempts++
			case "offline":
				f.now = f.now.Add(6 * time.Minute)
			}
			f.page.Store(&life.WorkspaceNotificationPage{Data: []life.WorkspaceNotification{}, Pagination: life.YoungEventPagination{Page: 1, PageSize: 100, Total: 1, TotalPages: 1}})
			if err := p.RefreshPending(ctx, r); err == nil {
				t.Fatal("incomplete snapshot allowed a delayed reminder")
			}
			if ok, err := p.Store.CanDeliver(ctx, r.ID); err != nil || !ok {
				t.Fatal("failed refresh permanently dropped a reminder")
			}
			f.feed() // A read on the Web, a cancellation, or a completed task.
			if err := p.RefreshPending(ctx, r); err != nil {
				t.Fatal(err)
			}
			if ok, err := p.Store.CanDeliver(ctx, r.ID); err != nil || ok || f.reads.Load() != 3 {
				t.Fatalf("withdrawn notice still eligible: %t %v, reads=%d", ok, err, f.reads.Load())
			}
		})
	}
}

func TestRefreshPendingReplacesOldExamRoomBeforeDispatch(t *testing.T) {
	f := newFeed(t, false)
	ctx := t.Context()
	n := f.countdown("exam_start", "exam")
	f.feed(n)
	f.poll.tick(ctx)
	records, err := f.poll.Store.ClaimDue(ctx, f.now, 1)
	if err != nil || len(records) != 1 {
		t.Fatalf("claim: %v %v", records, err)
	}
	original := records[0]
	n.SourceID = "recreated"
	n.Location = "3A301"
	f.feed(n)
	f.now = f.now.Add(6 * time.Minute)
	if err := f.poll.RefreshPending(ctx, original); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.poll.Store.CanDeliver(ctx, original.ID); ok || err != delivery.ErrPayloadChanged {
		t.Fatalf("old exam room remained eligible: %v, %v", ok, err)
	}
	if err := f.poll.Store.Complete(ctx, original.ID, delivery.Outcome{State: delivery.OutcomeRetryable, Code: "payload_changed"}, f.now); err != nil {
		t.Fatal(err)
	}
	again, err := f.poll.Store.ClaimDue(ctx, f.now, 1)
	if err != nil || len(again) != 1 || original.ID != again[0].ID || !strings.Contains(string(again[0].Message.Content.Parts[0].Attachment.RenderPayload), "3A301") {
		t.Fatalf("updated exam card lost: %+v %v", again, err)
	}
	if err := f.poll.RefreshPending(ctx, again[0]); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.poll.Store.CanDeliver(ctx, original.ID); !ok || err != nil {
		t.Fatalf("fresh retry is blocked: %t %v", ok, err)
	}
}

func TestGuildPrivateCountdownUsesOneLinkedNoticeWithoutMedia(t *testing.T) {
	f := newFeed(t, false)
	id := store.Identity{Platform: "qqbot", UserID: "author", ConversationType: "guild_private", ConversationID: "private-thread"}
	exam := f.countdown("exam_start", "exam")
	exam.Body = "09:00–11:00 · 5201、5303"
	exam.Location = "5201、5303"
	settings := store.NotificationSettings{Identity: id, ExamsEnabled: true}
	item, ok, err := f.poll.planNotification(settings, exam, f.now)
	if err != nil || !ok {
		t.Fatalf("plan=%+v err=%v", item, err)
	}
	if _, err = f.poll.enqueueNotice(t.Context(), id, item); err != nil {
		t.Fatal(err)
	}
	rows, err := f.poll.Store.ClaimDue(t.Context(), f.now, 2)
	if err != nil || len(rows) != 1 {
		t.Fatalf("got %d records, %v", len(rows), err)
	}
	got := rows[0].Message
	if got.Target.ID != "private-thread" || got.Target.Type != "guild_private" || got.TextPolicy != message.TextPolicyLink ||
		len(got.Content.Parts) != 1 || got.Content.Parts[0].Attachment != nil || !strings.Contains(got.Content.ExplicitTextContent(), exam.Body) ||
		!strings.Contains(got.Content.ExplicitTextContent(), "/workspace/notifications") {
		t.Fatalf("wrong private fallback: %+v", got)
	}
}

func (p *Poller) enqueueNotification(ctx context.Context, ident store.Identity, kind, key, text string, image *responses.Image, expiresAt time.Time) (bool, error) {
	return p.enqueueNotice(ctx, ident, workspaceDelivery{kind: kind, key: key, text: text, image: image, expires: expiresAt})
}

func TestActivityNoticesKeepSignupAndSessionTimesDistinct(t *testing.T) {
	client := life.NewClient("https://example.org", nil)
	start := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		kind  string
		hours int
		want  string
	}{
		{"event_start", 1, "活动时间  2026年12月26日 22:00–23:00"},
		{"event_start", 3, "22:00–次日 01:00"},
		{"event_start", 51, "22:00–29日 01:00"},
		{"event_start", 147, "22:00–2027年1月2日 01:00"},
		{"signup_deadline", 1, "报名截止  2026年12月26日 22:00"},
		{"signup_open", 1, "报名开始  2026年12月26日 22:00"},
		{"event_start", -1, "活动开始  2026年12月26日 22:00"},
	} {
		end := start.Add(time.Duration(tc.hours) * time.Hour)
		got := WorkspaceNoticeText(client, life.WorkspaceNotification{Kind: tc.kind, YoungID: "concert", Href: "/catalog/young-events/concert", StartsAt: &start, EndsAt: &end}, 500)
		if !strings.Contains(got, tc.want) || strings.Contains(got, "–") != strings.Contains(tc.want, "–") {
			t.Errorf("want %q, got %q", tc.want, got)
		}
	}
}
