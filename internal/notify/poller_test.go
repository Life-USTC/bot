package notify

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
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

type fakePublisher struct {
	messages  []message.Outbound
	dedupe    map[string]struct{}
	failCount int
	failKind  string
}

func (p *fakePublisher) Enqueue(_ context.Context, outbound message.Outbound) (delivery.Record, bool, error) {
	if p.failCount > 0 && (p.failKind == "" || p.failKind == outbound.Kind) {
		p.failCount--
		return delivery.Record{}, false, fmt.Errorf("enqueue failed")
	}
	if p.dedupe == nil {
		p.dedupe = make(map[string]struct{})
	}
	if _, exists := p.dedupe[outbound.DedupeKey]; exists {
		return delivery.Record{}, false, nil
	}
	p.dedupe[outbound.DedupeKey] = struct{}{}
	p.messages = append(p.messages, outbound)
	return delivery.Record{Message: outbound}, true, nil
}

func TestFormatHomeworkIncludesDetails(t *testing.T) {
	homework := map[string]any{
		"title":           "Problem Set 1",
		"submissionDueAt": "2026-06-08T10:00:00+08:00",
		"section": map[string]any{
			"course": map[string]any{"namePrimary": "数据库系统"},
		},
	}
	got := formatHomework(homework)
	for _, want := range []string{"截止 𝟶𝟼-𝟶𝟾 𝟷𝟶:𝟶𝟶", "数据库系统", "Problem Set 𝟷"} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatHomework missing %q: %q", want, got)
		}
	}
}

func TestFormatHomeworkDisplaysNoCompletion(t *testing.T) {
	got := formatHomework(map[string]any{
		"title":              "助教作业",
		"submissionDueAt":    "2020-01-01T10:00:00+08:00",
		"completionRequired": false,
		"isCompleted":        true,
		"section": map[string]any{
			"course": map[string]any{"namePrimary": "数据库系统"},
		},
	})
	if !strings.Contains(got, "无需完成") || !strings.Contains(got, "截止 𝟶𝟷-𝟶𝟷 𝟷𝟶:𝟶𝟶") || !strings.Contains(got, "数据库系统") {
		t.Fatalf("formatHomework = %q", got)
	}
}

func TestPollerRemindsForFutureHomeworkWithoutCompletionRequirement(t *testing.T) {
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	publisher := &fakePublisher{}
	poller := &Poller{Publisher: publisher}
	if err := poller.notifyHomeworks(context.Background(), store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}, []map[string]any{{
		"id":                 "hw-ta",
		"title":              "助教作业",
		"submissionDueAt":    "2026-06-07T15:00:00+08:00",
		"completionRequired": false,
	}}, now); err != nil {
		t.Fatal(err)
	}
	if len(publisher.messages) != 1 || !strings.Contains(publisher.messages[0].Content.TextContent(), "无需完成") {
		t.Fatalf("messages = %#v, want a labelled reminder", publisher.messages)
	}
}

func TestFormatHomeworkFallsBackToID(t *testing.T) {
	got := formatHomework(map[string]any{"id": "hw-1"})
	if got != "hw-𝟷" {
		t.Fatalf("formatHomework fallback = %q", got)
	}
}

func TestFormatScheduleFallsBackToID(t *testing.T) {
	got := formatSchedule(map[string]any{
		"section": map[string]any{"id": "101"},
	})
	if got != "𝟷𝟶𝟷" {
		t.Fatalf("formatSchedule fallback = %q", got)
	}
}

func TestPollerSendsClassAndHomeworkOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: " PRIVATE ", ConversationID: "42"}
	scheduleRequests, homeworkRequests := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspace/schedules":
			scheduleRequests++
			_, _ = w.Write([]byte(`{"schedules":[{"date":"2026-06-07T08:00:00+08:00","startTime":"14:20","endTime":"15:55","section":{"id":101,"course":{"namePrimary":"数据库系统"}},"room":{"namePrimary":"西区 3A204"}}]}`))
		case "/api/workspace/homeworks":
			homeworkRequests++
			_, _ = w.Write([]byte(`{"pagination":{"page":1,"totalPages":1},"data":[{"id":"hw-1","title":"Problem Set 1","submissionDueAt":"2026-06-08T10:00:00+08:00","section":{"course":{"namePrimary":"数据库系统"}},"completion":null}]}`))
		case "/api/catalog/rooms/3A204/map":
			_, _ = w.Write([]byte(`{"code":"3A204","status":"unavailable"}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID:    "client",
		AccessToken: "access",
		TokenType:   "Bearer",
		ExpiresAt:   time.Now().Add(time.Hour),
		Resource:    server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{
		Identity:        ident,
		ClassesEnabled:  true,
		HomeworkEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	publisher := &fakePublisher{}
	poller := &Poller{
		Life:      life.NewClient(server.URL, server.Client()),
		Auth:      &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
		Store:     db,
		Publisher: publisher,
		Now:       func() time.Time { return now },
	}
	poller.tick(ctx)
	poller.tick(ctx)
	if scheduleRequests != 2 || homeworkRequests != 2 {
		t.Fatalf("requests: schedules=%d homeworks=%d, want two each", scheduleRequests, homeworkRequests)
	}

	if len(publisher.messages) != 2 {
		t.Fatalf("messages = %#v", publisher.messages)
	}
	joined := publisher.messages[0].Content.TextContent() + "\n" + publisher.messages[1].Content.TextContent()
	for _, want := range []string{"课前提醒：", "作业提醒：", "数据库系统", "Problem Set 𝟷"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("messages missing %q: %#v", want, publisher.messages)
		}
	}
	for _, outbound := range publisher.messages {
		if outbound.TextPolicy != message.TextPolicyImageOnly || len(outbound.Content.Parts) != 1 || outbound.Content.Parts[0].Attachment == nil || outbound.Content.Parts[0].Attachment.MIMEType != "image/png" || len(outbound.Content.Parts[0].Attachment.RenderPayload) == 0 || len(outbound.Content.Parts[0].Attachment.Data) != 0 {
			t.Fatalf("attachment = %#v", outbound.Content.Parts)
		}
	}
	if !publisher.messages[0].ExpiresAt.Equal(now.Add(20*time.Minute)) || !publisher.messages[1].ExpiresAt.Equal(time.Date(2026, 6, 8, 10, 0, 0, 0, lifedata.ChinaLocation())) {
		t.Fatalf("expiry = %v, %v", publisher.messages[0].ExpiresAt, publisher.messages[1].ExpiresAt)
	}
}

func TestClassReminderAddsAvailableRoomMap(t *testing.T) {
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	schedule := map[string]any{
		"date": "2026-06-07T08:00:00+08:00", "startTime": "14:20", "endTime": "15:55",
		"section": map[string]any{"id": "101", "course": map[string]any{"namePrimary": "数据库系统"}},
		"room":    map[string]any{"namePrimary": "西区 3A204"},
	}
	if got := scheduleRoomCode(schedule); got != "3A204" {
		t.Fatalf("schedule room code = %q", got)
	}
	for _, tc := range []struct {
		name       string
		status     string
		imageURL   string
		sourceURL  string
		wantURL    string
		wantCount  int
		failLookup bool
	}{
		{"highlighted", "highlighted", "https://maps.example/room.png", "https://maps.example/floor.png", "https://maps.example/room.png", 2, false},
		{"overview", "overview", "", "https://maps.example/floor.png", "https://maps.example/floor.png", 2, false},
		{"unavailable", "unavailable", "", "", "", 1, false},
		{"lookup failure", "", "", "", "", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/catalog/rooms/3A204/map" {
					t.Errorf("unexpected map lookup: %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if tc.failLookup {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				_, _ = fmt.Fprintf(w, `{"code":"3A204","status":%q,"imageUrl":%q,"sourceImageUrl":%q}`, tc.status, tc.imageURL, tc.sourceURL)
			}))
			defer server.Close()
			if !tc.failLookup {
				room, err := life.NewClient(server.URL, server.Client()).RoomMap(context.Background(), "3A204")
				if err != nil || room.Status != tc.status || room.ImageURL != tc.imageURL || room.SourceImageURL != tc.sourceURL {
					t.Fatalf("room map = %#v, err=%v", room, err)
				}
			}
			publisher := &fakePublisher{}
			var logs bytes.Buffer
			poller := &Poller{Life: life.NewClient(server.URL, server.Client()), Publisher: publisher, Logger: log.New(&logs, "", 0)}
			for range 2 {
				if err := poller.notifyClasses(context.Background(), ident, []map[string]any{schedule}, now); err != nil {
					t.Fatal(err)
				}
			}
			if len(publisher.messages) != tc.wantCount {
				t.Fatalf("messages = %#v, want %d, logs=%s", publisher.messages, tc.wantCount, logs.String())
			}
			classImage, err := responses.DecodeImageIntent(publisher.messages[0].Content.Parts[0].Attachment.RenderPayload)
			if err != nil || !strings.Contains(classImage.RichText, "西区 3A204") {
				t.Fatalf("class location missing: %#v, err=%v", publisher.messages[0], err)
			}
			if tc.wantURL != "" {
				mapMessage := publisher.messages[1]
				if mapMessage.Kind != "notification.class_map" || mapMessage.Target.Type != "private" || mapMessage.DedupeKey == publisher.messages[0].DedupeKey {
					t.Fatalf("map notification = %#v", mapMessage)
				}
				image, err := responses.DecodeImageIntent(mapMessage.Content.Parts[0].Attachment.RenderPayload)
				if err != nil || image.URL != tc.wantURL {
					t.Fatalf("map image = %#v, err=%v", image, err)
				}
			}
		})
	}
}

func TestClassReminderSkipsMapForNamedVenue(t *testing.T) {
	now := time.Date(2026, 9, 23, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", ConversationType: "private", ConversationID: "42"}
	for _, venue := range []string{
		"西区电三楼计院机房516 519",
		"西区实验中心 3A204",
	} {
		t.Run(venue, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("named venue triggered a map request for %s", r.URL.Path)
				_, _ = fmt.Fprint(w, `{"code":"3A204","status":"highlighted","imageUrl":"https://maps.example/room.png"}`)
			}))
			defer server.Close()
			publisher := &fakePublisher{}
			poller := &Poller{Life: life.NewClient(server.URL, server.Client()), Publisher: publisher}
			schedule := map[string]any{
				"date": "2026-09-23T08:00:00+08:00", "startTime": "14:20", "endTime": "15:55",
				"customPlace": nil,
				"room":        map[string]any{"code": venue, "namePrimary": venue},
			}
			for range 2 {
				if err := poller.notifyClasses(t.Context(), ident, []map[string]any{schedule}, now); err != nil {
					t.Fatal(err)
				}
			}
			if len(publisher.messages) != 1 || publisher.messages[0].Kind != "notification.class" {
				t.Fatalf("notifications = %#v, want one class card", publisher.messages)
			}
			parts := publisher.messages[0].Content.Parts
			if len(parts) != 1 || parts[0].Attachment == nil {
				t.Fatalf("class card attachment = %#v", parts)
			}
			image, err := responses.DecodeImageIntent(parts[0].Attachment.RenderPayload)
			if err != nil || !strings.Contains(image.RichText, venue) {
				t.Fatalf("class card should contain %q: image=%#v, err=%v", venue, image, err)
			}
		})
	}
}

func TestScheduleRoomCodeUsesPublishedCode(t *testing.T) {
	for _, tc := range []struct {
		code string
		want string
	}{
		{code: " ３ａ２０４ ", want: "3A204"},
		{code: "西区实验中心", want: ""},
		{code: " \t", want: "3A219"},
	} {
		schedule := map[string]any{"room": map[string]any{"code": tc.code, "namePrimary": "西区 3A219"}}
		if got := scheduleRoomCode(schedule); got != tc.want {
			t.Errorf("scheduleRoomCode with %q = %q, want %q", tc.code, got, tc.want)
		}
	}
}

func TestClassMapPollReusesDurableEnqueueAcrossRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	schedule := map[string]any{
		"date": "2026-06-07T08:00:00+08:00", "startTime": "14:30",
		"room": map[string]any{"namePrimary": "西区 3A204"},
	}
	lookups := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups++
		if lookups == 1 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, `{"code":"3A204","status":"highlighted","imageUrl":"https://maps.example/room.png"}`)
	}))
	defer server.Close()
	path := t.TempDir() + "/bot.db"
	for i := range 7 {
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		poller := &Poller{Store: db, Life: life.NewClient(server.URL, server.Client()), Publisher: db}
		err = poller.notifyClasses(ctx, ident, []map[string]any{schedule}, now.Add(time.Duration(i)*5*time.Minute))
		if closeErr := db.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if lookups != 2 {
		t.Fatalf("room map lookups = %d, want one failure and one successful retry", lookups)
	}
}

func TestClassMapDeliveryRetryDoesNotRepeatClassCard(t *testing.T) {
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	schedule := map[string]any{
		"date": "2026-06-07T08:00:00+08:00", "startTime": "14:20",
		"room": map[string]any{"namePrimary": "西区 3A204"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":"3A204","status":"highlighted","imageUrl":"https://maps.example/room.png"}`))
	}))
	defer server.Close()
	publisher := &fakePublisher{failKind: "notification.class_map", failCount: 1}
	poller := &Poller{Life: life.NewClient(server.URL, server.Client()), Publisher: publisher}
	if err := poller.notifyClasses(context.Background(), ident, []map[string]any{schedule}, now); err == nil || len(publisher.messages) != 1 {
		t.Fatalf("first enqueue: err=%v messages=%#v", err, publisher.messages)
	}
	if err := poller.notifyClasses(context.Background(), ident, []map[string]any{schedule}, now); err != nil || len(publisher.messages) != 2 {
		t.Fatalf("retry: err=%v messages=%#v", err, publisher.messages)
	}
}

func TestClassReminderSkipsMapForCustomPlaceOrGroup(t *testing.T) {
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	schedule := map[string]any{
		"date": "2026-06-07T08:00:00+08:00", "startTime": "14:20",
		"room": map[string]any{"namePrimary": "西区 3A204"}, "customPlace": "线上",
	}
	publisher := &fakePublisher{}
	poller := &Poller{Publisher: publisher}
	private := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := poller.notifyClasses(context.Background(), private, []map[string]any{schedule}, now); err != nil || len(publisher.messages) != 1 {
		t.Fatalf("custom place: err=%v messages=%#v", err, publisher.messages)
	}
	group := private
	group.ConversationType = "group"
	group.ConversationID = "group-1"
	if err := poller.notifyClasses(context.Background(), group, []map[string]any{schedule}, now); err != nil || len(publisher.messages) != 1 {
		t.Fatalf("group: err=%v messages=%#v", err, publisher.messages)
	}
}

func TestPollerRetriesFailedNotificationSend(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/homeworks" {
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"pagination":{"page":1,"totalPages":1},"data":[{"id":"hw-1","title":"Problem Set 1","submissionDueAt":"2026-06-08T10:00:00+08:00","section":{"course":{"namePrimary":"数据库系统"}},"completion":null}]}`))
	}))
	defer server.Close()

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID:    "client",
		AccessToken: "access",
		TokenType:   "Bearer",
		ExpiresAt:   time.Now().Add(time.Hour),
		Resource:    server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{
		Identity:        ident,
		HomeworkEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	publisher := &fakePublisher{failCount: 1}
	poller := &Poller{
		Life:      life.NewClient(server.URL, server.Client()),
		Auth:      &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
		Store:     db,
		Publisher: publisher,
		Now:       func() time.Time { return now },
	}
	poller.tick(ctx)
	if len(publisher.messages) != 0 {
		t.Fatalf("messages after failed enqueue = %#v", publisher.messages)
	}
	now = now.Add(pollFailureBaseDelay)
	poller.tick(ctx)
	if len(publisher.messages) != 1 || !strings.Contains(publisher.messages[0].Content.TextContent(), "作业提醒：") {
		t.Fatalf("messages after retry = %#v", publisher.messages)
	}
	if publisher.messages[0].TextPolicy != message.TextPolicyImageOnly || len(publisher.messages[0].Content.Parts) != 1 || publisher.messages[0].Content.Parts[0].Attachment == nil || len(publisher.messages[0].Content.Parts[0].Attachment.RenderPayload) == 0 {
		t.Fatalf("notification image intent = %#v", publisher.messages[0].Content.Parts)
	}
	poller.tick(ctx)
	if len(publisher.messages) != 1 {
		t.Fatalf("notification was enqueued again: %#v", publisher.messages)
	}
}

func TestPollerBacksOffAfterNotificationAuthFailure(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 10, 9, 0, 0, 0, lifedata.ChinaLocation())
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "expired", RefreshToken: "refresh", ExpiresAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: ident, HomeworkEnabled: true}); err != nil {
		t.Fatal(err)
	}
	poller := &Poller{
		Life: life.NewClient(server.URL, server.Client()), Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
		Store: db, Publisher: &fakePublisher{}, Now: func() time.Time { return now },
	}

	poller.tick(ctx)
	requestsAfterFailure := requests
	if requestsAfterFailure == 0 {
		t.Fatal("notification failure made no requests")
	}
	poller.tick(ctx)
	if requests != requestsAfterFailure {
		t.Fatalf("requests during backoff = %d, want %d", requests, requestsAfterFailure)
	}
	now = now.Add(pollFailureBaseDelay)
	poller.tick(ctx)
	if requests <= requestsAfterFailure {
		t.Fatalf("requests after backoff = %d, want more than %d", requests, requestsAfterFailure)
	}
}

func TestPollerPausesWithoutCredentialAndResumesAfterLogin(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 10, 9, 0, 0, 0, lifedata.ChinaLocation())
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/api/workspace/homeworks" {
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"pagination":{"page":1,"totalPages":1},"data":[]}`))
	}))
	defer server.Close()

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "sensitive-user", ConversationType: "private", ConversationID: "private-target"}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: ident, HomeworkEnabled: true}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	poller := &Poller{
		Life: life.NewClient(server.URL, server.Client()), Auth: &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
		Store: db, Publisher: &fakePublisher{}, Now: func() time.Time { return now }, Logger: log.New(&logs, "", 0),
	}

	poller.tick(ctx)
	poller.tick(ctx)
	if requests != 0 {
		t.Fatalf("requests while reauthentication required = %d", requests)
	}
	if strings.Contains(logs.String(), ident.UserID) || strings.Contains(logs.String(), "token unavailable") {
		t.Fatalf("logs exposed identity or repeated credential warning: %q", logs.String())
	}

	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	poller.tick(ctx)
	if requests != 1 {
		t.Fatalf("requests after credential restoration = %d", requests)
	}
}

func TestPollerLeavesDeliveryRetriesToOutbox(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"pagination":{"page":1,"totalPages":1},"data":[{"id":"hw-1","title":"Problem Set 1","submissionDueAt":"2026-06-08T10:00:00+08:00","section":{"course":{"namePrimary":"数据库系统"}},"completion":null}]}`))
	}))
	defer server.Close()

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "access", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{Identity: ident, HomeworkEnabled: true}); err != nil {
		t.Fatal(err)
	}
	publisher := &fakePublisher{}
	poller := &Poller{
		Life:  life.NewClient(server.URL, server.Client()),
		Auth:  &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db},
		Store: db, Publisher: publisher, Now: func() time.Time { return now },
	}
	for i := 0; i < 5; i++ {
		poller.tick(ctx)
	}
	if len(publisher.messages) != 1 {
		t.Fatalf("outbox messages = %#v", publisher.messages)
	}
}

func TestPollerUsesRefreshedTokenForSchedules(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}

	var serverURL string
	scheduleRequests := 0
	homeworkRequests := 0
	refreshRequests := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"token_endpoint":"` + serverURL + `/token"}`))
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshRequests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-access","refresh_token":"refresh","expires_in":3600}`))
	})
	mux.HandleFunc("/api/workspace/schedules", func(w http.ResponseWriter, r *http.Request) {
		scheduleRequests++
		dateFrom, dateTo := lifedata.DayRFC3339Range(now)
		if r.URL.Query().Get("dateFrom") != dateFrom || r.URL.Query().Get("dateTo") != dateTo || r.URL.Query().Get("limit") != "300" {
			t.Fatalf("schedule query = %q", r.URL.RawQuery)
		}
		switch r.Header.Get("Authorization") {
		case "Bearer old-access":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "Bearer new-access":
			_, _ = w.Write([]byte(`{"schedules":[{"date":"2026-06-07T08:00:00+08:00","startTime":"14:20","endTime":"15:55","section":{"id":101,"course":{"namePrimary":"数据库系统"}},"room":{"namePrimary":"西区 3A204"}}]}`))
		default:
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
	})
	mux.HandleFunc("/api/workspace/homeworks", func(w http.ResponseWriter, r *http.Request) {
		homeworkRequests++
		if r.Header.Get("Authorization") != "Bearer new-access" {
			t.Errorf("homework reused stale token")
		}
		_, _ = w.Write([]byte(`{"data":[],"pagination":{"page":1,"totalPages":1}}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    now.Add(time.Hour),
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{
		Identity:        ident,
		ClassesEnabled:  true,
		HomeworkEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	publisher := &fakePublisher{}
	poller := &Poller{
		Life:      life.NewClient(server.URL, server.Client()),
		Auth:      &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db, Now: func() time.Time { return now }},
		Store:     db,
		Publisher: publisher,
		Now:       func() time.Time { return now },
	}
	poller.tick(ctx)

	if refreshRequests != 1 || scheduleRequests != 2 || homeworkRequests != 1 {
		t.Fatalf("refreshRequests = %d, scheduleRequests = %d", refreshRequests, scheduleRequests)
	}
	if len(publisher.messages) != 1 || !strings.Contains(publisher.messages[0].Content.TextContent(), "课前提醒：") {
		t.Fatalf("messages = %#v", publisher.messages)
	}
}

func TestPollerUsesRefreshedTokenForHomeworks(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 7, 14, 0, 0, 0, lifedata.ChinaLocation())
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}

	var serverURL string
	homeworkRequests := 0
	refreshRequests := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"token_endpoint":"` + serverURL + `/token"}`))
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshRequests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-access","refresh_token":"refresh","expires_in":3600}`))
	})
	mux.HandleFunc("/api/workspace/homeworks", func(w http.ResponseWriter, r *http.Request) {
		homeworkRequests++
		switch r.Header.Get("Authorization") {
		case "Bearer old-access":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "Bearer new-access":
			_, _ = w.Write([]byte(`{"pagination":{"page":1,"totalPages":1},"data":[{"id":"hw-1","title":"Problem Set 1","submissionDueAt":"2026-06-08T10:00:00+08:00","section":{"course":{"namePrimary":"数据库系统"}},"completion":null}]}`))
		default:
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    now.Add(time.Hour),
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNotificationSettings(ctx, store.NotificationSettings{
		Identity:        ident,
		HomeworkEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	publisher := &fakePublisher{}
	poller := &Poller{
		Life:      life.NewClient(server.URL, server.Client()),
		Auth:      &auth.Manager{Server: server.URL, HTTPClient: server.Client(), Store: db, Now: func() time.Time { return now }},
		Store:     db,
		Publisher: publisher,
		Now:       func() time.Time { return now },
	}
	poller.tick(ctx)

	if refreshRequests != 1 || homeworkRequests != 2 {
		t.Fatalf("refreshRequests = %d, homeworkRequests = %d", refreshRequests, homeworkRequests)
	}
	if len(publisher.messages) != 1 || !strings.Contains(publisher.messages[0].Content.TextContent(), "作业提醒：") {
		t.Fatalf("messages = %#v", publisher.messages)
	}
}

func TestPollerSkipsAuthWithoutStore(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	publisher := &fakePublisher{}
	poller := &Poller{
		Life:      life.NewClient("https://life.example", nil),
		Auth:      &auth.Manager{},
		Store:     db,
		Publisher: publisher,
	}
	poller.tick(context.Background())
	if len(publisher.messages) != 0 {
		t.Fatalf("messages = %#v", publisher.messages)
	}
}

func TestClassReminderQueryMinutes(t *testing.T) {
	for _, tc := range []struct{ clock, from, to string }{
		{"00:00:00", "0", "30"},
		{"09:00:00", "540", "570"},
		{"09:00:00.001", "541", "570"},
		{"23:29:59", "1410", "1439"},
		{"23:30:00", "", ""},
	} {
		now, err := time.ParseInLocation(time.DateTime, "2026-12-31 "+tc.clock, lifedata.ChinaLocation())
		if err != nil {
			t.Fatal(err)
		}
		q := classReminderQuery(now)
		if q.Get("startMinuteFrom") != tc.from || q.Get("startMinuteTo") != tc.to {
			t.Errorf("clock %s: bounds %v", tc.clock, q)
		}
		until := "2026-12-31T15:59:59Z"
		if tc.from == "" {
			until = "2027-01-01T15:59:59Z"
		}
		if q.Get("dateFrom") != "2026-12-30T16:00:00Z" || q.Get("dateTo") != until || q.Get("limit") != "300" {
			t.Errorf("clock %s: date range or row limit changed: %v", tc.clock, q)
		}
		// The typed client translates the query before issuing the request.
		// Assert what reaches the schedule endpoint, including minute zero.
		requested := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requested = true
			if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/schedules" || r.URL.Query().Encode() != q.Encode() {
				t.Errorf("clock %s: got %s %s, want subscribed schedules with %s", tc.clock, r.Method, r.URL, q.Encode())
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"schedules":[]}`))
		}))
		client := life.NewClient(server.URL, server.Client())
		_, err = client.SubscribedSchedules(t.Context(), "fixture", q)
		server.Close()
		if err != nil || !requested {
			t.Fatalf("clock %s: requested=%t, error=%v", tc.clock, requested, err)
		}
	}
}
