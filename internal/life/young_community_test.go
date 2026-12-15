package life

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestListYoungEventsQueryPreservesPresenceAndNativePagination(t *testing.T) {
	no, yes := false, true
	tests := []struct {
		name  string
		query YoungEventQuery
		want  url.Values
	}{
		{
			name: "absent filters and native defaults",
			want: url.Values{"page": {"1"}, "pageSize": {"100"}},
		},
		{
			name:  "explicit false and single bound",
			query: YoungEventQuery{Page: -1, PageSize: -1, Active: &no, DateUnknown: &no, DateFrom: " 2026-09-14 ", TimeBasis: " registration "},
			want:  url.Values{"page": {"1"}, "pageSize": {"100"}, "active": {"false"}, "dateUnknown": {"false"}, "dateFrom": {"2026-09-14"}, "timeBasis": {"registration"}},
		},
		{
			name:  "explicit true reserved text and uncapped direct request",
			query: YoungEventQuery{Page: 2, PageSize: 250, Search: " 志愿 & 服务+ ", Category: " 类别 ", Active: &yes, DateUnknown: &yes, OrganizerID: " org/一+& ", TimeBasis: "activity"},
			want:  url.Values{"page": {"2"}, "pageSize": {"250"}, "search": {"志愿 & 服务+"}, "category": {"类别"}, "active": {"true"}, "dateUnknown": {"true"}, "organizerId": {"org/一+&"}, "timeBasis": {"activity"}},
		},
		{
			name: "unknown dates retain every supported filter",
			query: (YoungEventQuery{Page: 3, PageSize: 7, Search: "志愿 服务", Category: "类别", Active: &no, DateUnknown: &no,
				OrganizerID: "org-1", DateFrom: "2026-09-14", DateTo: "2026-09-20", TimeBasis: "registration"}).ForUnknownDates(),
			want: url.Values{"page": {"3"}, "pageSize": {"7"}, "search": {"志愿 服务"}, "category": {"类别"}, "active": {"false"}, "dateUnknown": {"true"}, "organizerId": {"org-1"}, "timeBasis": {"registration"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requests := make(chan url.Values, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.URL.Query()
				_, _ = w.Write([]byte(`{"data":[],"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":0},"meta":{"unknownDateCount":0,"source":{"status":"unknown","lastSyncedAt":null}}}`))
			}))
			defer server.Close()
			_, err := NewClient(server.URL, server.Client()).ListYoungEventsWithQuery(context.Background(), "", test.query)
			if err != nil {
				t.Fatal(err)
			}
			if got := <-requests; !reflect.DeepEqual(got, test.want) {
				t.Fatalf("request = %v, want %v", got, test.want)
			}
		})
	}
}

func TestListAllYoungEventsWithQueryFollowsCompletePagination(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/api/catalog/young-events" || r.URL.Query().Get("organizerId") != "org-1" || r.URL.Query().Get("dateFrom") != "2026-09-14" || r.URL.Query().Get("dateTo") != "2026-09-20" || r.URL.Query().Get("timeBasis") != "registration" {
			t.Fatalf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "" {
			t.Fatalf("public request carried authorization: %q", r.Header.Get("Authorization"))
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page != requests {
			t.Fatalf("page = %d, requests = %d", page, requests)
		}
		data := make([]YoungEvent, 0)
		if page == 1 {
			for i := 0; i < 100; i++ {
				data = append(data, YoungEvent{YoungID: fmt.Sprintf("event-%03d", i)})
			}
		} else {
			data = append(data, YoungEvent{YoungID: "event-100"})
		}
		_ = json.NewEncoder(w).Encode(YoungEventPage{Data: data, Pagination: YoungEventPagination{Page: page, PageSize: 100, Total: 101, TotalPages: 2}})
	}))
	defer server.Close()

	events, err := NewClient(server.URL, server.Client()).ListAllYoungEventsWithQuery(context.Background(), "", YoungEventQuery{
		OrganizerID: "org-1", DateFrom: "2026-09-14", DateTo: "2026-09-20", TimeBasis: "registration", PageSize: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 101 || events[100].YoungID != "event-100" || requests != 2 {
		t.Fatalf("events=%d last=%#v requests=%d", len(events), events[len(events)-1], requests)
	}
}

func TestListAllYoungEventsWithQueryPreservesFreshnessMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		unknown := 2
		if page == 2 {
			unknown = 1
		}
		_ = json.NewEncoder(w).Encode(YoungEventPage{
			Data:       []YoungEvent{{YoungID: fmt.Sprintf("event-%d", page)}},
			Pagination: YoungEventPagination{Page: page, PageSize: 1, Total: 2, TotalPages: 2},
			Meta:       YoungEventMetadata{UnknownDateCount: unknown, Source: map[string]any{"status": "fresh", "lastSyncedAt": "2026-09-15T10:00:00+08:00"}},
		})
	}))
	defer server.Close()

	collection, err := NewClient(server.URL, server.Client()).ListAllYoungEventsWithQueryMetadata(context.Background(), "", YoungEventQuery{PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(collection.Data) != 2 || collection.UnknownDateCount != 2 || collection.Source["status"] != "fresh" || collection.Pagination.TotalPages != 2 {
		t.Fatalf("collection = %#v", collection)
	}
}

func TestPersonalCalendarRequiresCompletePages(t *testing.T) {
	// A smaller server page size and two meetings of the same section are valid.
	fixture := func(page, size, total, pages int, ids ...string) string {
		rows := make([]map[string]string, len(ids))
		for i, id := range ids {
			rows[i] = map[string]string{"id": id, "sectionCode": "CS.01"}
		}
		body, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf(`{"data":%s,"pagination":{"page":%d,"pageSize":%d,"total":%d,"totalPages":%d}}`, body, page, size, total, pages)
	}
	first := fixture(1, 2, 3, 2, "s1", "s2")
	last := fixture(2, 2, 3, 2, "e1")
	for _, tc := range []struct {
		name  string
		pages []string
		want  []string // nil means a failed read
	}{
		{"complete", []string{first, last}, []string{"s1", "s2", "e1"}},
		{"empty", []string{fixture(1, 100, 0, 1)}, []string{}},
		{"missing data", []string{`{"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":1}}`}, nil},
		{"missing total", []string{`{"data":[],"pagination":{"page":1,"pageSize":100,"totalPages":1}}`}, nil},
		{"null page count", []string{`{"data":[],"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":null}}`}, nil},
		{"wrong first page", []string{last}, nil},
		{"short first page", []string{fixture(1, 2, 3, 2, "s1")}, nil},
		{"invalid size", []string{fixture(1, 0, 0, 1)}, nil},
		{"oversized", []string{fixture(1, 101, 1, 1, "s1")}, nil},
		{"invalid total", []string{fixture(1, 1, -1, 1)}, nil},
		{"wrong page count", []string{fixture(1, 1, 2, 1, "s1")}, nil},
		{"too many pages", []string{fixture(1, 2, 200001, 100001, "s1", "s2")}, nil},
		{"duplicate on one page", []string{fixture(1, 2, 2, 1, "s1", "s1")}, nil},
		{"duplicate across pages", []string{first, fixture(2, 2, 3, 2, "s1")}, nil},
		{"blank event ID", []string{first, fixture(2, 2, 3, 2, "  ")}, nil},
		{"repeated page", []string{first, first}, nil},
		{"changed page size", []string{first, fixture(2, 1, 3, 3, "e1")}, nil},
		{"changed total", []string{first, fixture(2, 2, 4, 2, "e1", "e2")}, nil},
		{"changed page count", []string{first, fixture(2, 2, 3, 1, "e1")}, nil},
		{"failed later page", []string{first, "", "", ""}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt, page := 0, 1
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt++
				q := r.URL.Query()
				if r.Method != "GET" || q.Get("page") != strconv.Itoa(page) || q.Get("pageSize") != "100" ||
					q.Get("dateFrom") != "2026-09-18" || q.Get("dateTo") != "2026-09-18" || attempt > len(tc.pages) {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				if tc.pages[attempt-1] == "" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				page++
				_, _ = w.Write([]byte(tc.pages[attempt-1]))
			}))
			defer server.Close()
			got, err := NewClient(server.URL, server.Client()).ListAllPersonalCalendarEvents(t.Context(), "token", "2026-09-18", "2026-09-18")
			if attempt != len(tc.pages) || (err != nil) != (tc.want == nil) || (err != nil && got != nil) {
				t.Fatalf("%d requests, got %+v, error %v", attempt, got, err)
			}
			if err == nil {
				ids := make([]string, len(got))
				for i := range got {
					ids[i] = got[i].ID
				}
				if !reflect.DeepEqual(ids, tc.want) {
					t.Errorf("event IDs = %v, want %v", ids, tc.want)
				}
			}
		})
	}
}

func TestPersonalCalendarCancellationStopsBeforeTheNextPage(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	client := NewClient("https://calendar.invalid", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		cancel()
		const first = `{"data":[{"id":"s1"}],"pagination":{"page":1,"pageSize":1,"total":2,"totalPages":2}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(first))}, nil
	})})
	got, err := client.ListAllPersonalCalendarEvents(ctx, "token", "2026-09-18", "2026-09-18")
	if calls != 1 || !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("%d requests, got %+v, error %v", calls, got, err)
	}
}

func TestPersonalCalendarUsesShanghaiDateBoundsAndBearer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/calendar/events" || r.URL.Query().Get("dateFrom") != "2026-09-14" || r.URL.Query().Get("dateTo") != "2026-09-20" || r.URL.Query().Get("page") != "1" || r.URL.Query().Get("pageSize") != "100" {
			t.Fatalf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"young-1","type":"young_event","at":"2026-09-14T10:00:00+08:00","endsAt":null,"title":"分享","location":null,"url":"/catalog/young-events/young-1","youngId":"young-1"}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`))
	}))
	defer server.Close()

	page, err := NewClient(server.URL, server.Client()).ListPersonalCalendarEvents(context.Background(), "token", "2026-09-14", "2026-09-20", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Data[0].Type != "young_event" || page.Data[0].YoungID != "young-1" {
		t.Fatalf("page = %#v", page)
	}
}

func TestYoungCommentTargetsPublicYoungID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/community/comments" || r.Header.Get("Authorization") != "Bearer token" {
			t.Fatalf("request = %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload["targetType"] != "young-event" || payload["youngId"] != "young-1" || payload["parentId"] != "comment-1" {
			t.Fatalf("payload = %#v", payload)
		}
		_, _ = w.Write([]byte(`{"id":"comment-2"}`))
	}))
	defer server.Close()

	result, err := NewClient(server.URL, server.Client()).CreateYoungComment(context.Background(), "token", "young-1", "回复", "comment-1", "public", false)
	if err != nil {
		t.Fatal(err)
	}
	if result["id"] != "comment-2" {
		t.Fatalf("result = %#v", result)
	}
}

func TestYoungOrganizerURLUsesPublicCatalogPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	client := NewClient(server.URL, server.Client())
	if got := client.YoungOrganizerURL("org-1"); got != server.URL+"/catalog/young-events/organizers/org-1" {
		t.Fatalf("YoungOrganizerURL = %q", got)
	}
	if got := client.YoungOrganizerURL(" "); got != "" {
		t.Fatalf("empty YoungOrganizerURL = %q", got)
	}
}

func TestYoungEventSubscriptionOptionsOnlySendExplicitReminders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/workspace/young-event-subscriptions/event-1" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["subscribed"] != true || body["remindSignup"] != false || body["remindStart"] != true {
			t.Fatalf("body = %#v", body)
		}
		if _, exists := body["remindDeadline"]; exists {
			t.Fatalf("unspecified deadline reminder was sent: %#v", body)
		}
		_, _ = w.Write([]byte(`{"youngId":"event-1","subscribed":true,"remindSignup":false,"remindDeadline":true,"remindStart":true}`))
	}))
	defer server.Close()

	falseValue, trueValue := false, true
	state, err := NewClient(server.URL, server.Client()).SetYoungEventSubscriptionWithOptions(context.Background(), "token", "event-1", true, &falseValue, nil, &trueValue)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Subscribed || state.RemindSignup || !state.RemindDeadline || !state.RemindStart {
		t.Fatalf("state = %#v", state)
	}
}

func TestYoungWorkspaceListsFollowAllPages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if r.URL.Query().Get("pageSize") != "100" {
			t.Fatalf("page size = %q", r.URL.Query().Get("pageSize"))
		}
		if page < 1 || page > 2 {
			t.Fatalf("unexpected page %d for %s", page, r.URL.Path)
		}
		var data any
		switch r.URL.Path {
		case "/api/workspace/young-event-subscriptions":
			items := make([]YoungEventSubscription, 100)
			if page == 2 {
				items = []YoungEventSubscription{{YoungID: "event-100"}}
			}
			data = YoungEventSubscriptionPage{Data: items, Pagination: YoungEventPagination{Page: page, PageSize: 100, Total: 101, TotalPages: 2}}
		case "/api/workspace/young-organizer-subscriptions":
			items := make([]YoungOrganizerSubscription, 100)
			if page == 2 {
				items = []YoungOrganizerSubscription{{OrganizerID: "org-100"}}
			}
			data = YoungOrganizerSubscriptionPage{Data: items, Pagination: YoungEventPagination{Page: page, PageSize: 100, Total: 101, TotalPages: 2}}
		case "/api/workspace/young-notifications":
			items := make([]YoungNotification, 100)
			if page == 2 {
				items = []YoungNotification{{ID: "notification-100"}}
			}
			for i := range items {
				items[i].CreatedAt = "2026-09-01T00:00:00Z"
			}
			data = YoungNotificationPage{Data: items, Pagination: YoungEventPagination{Page: page, PageSize: 100, Total: 101, TotalPages: 2}}
		case "/api/community/comments":
			items := make([]map[string]any, 100)
			if page == 2 {
				items = []map[string]any{{"id": "comment-100"}}
			}
			data = YoungCommentPage{Data: items, Pagination: YoungEventPagination{Page: page, PageSize: 100, Total: 101, TotalPages: 2}}
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(data)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if got, err := client.ListAllYoungEventSubscriptions(context.Background(), "token"); err != nil || len(got) != 101 || !got[0].Subscribed || !got[len(got)-1].Subscribed {
		t.Fatalf("event subscriptions = %d, err=%v", len(got), err)
	}
	if got, err := client.ListAllYoungOrganizerSubscriptions(context.Background(), "token"); err != nil || len(got) != 101 || !got[0].Subscribed || !got[len(got)-1].Subscribed {
		t.Fatalf("organizer subscriptions = %d, err=%v", len(got), err)
	}
	if got, err := client.ListAllYoungNotifications(context.Background(), "token", nil); err != nil || len(got) != 101 {
		t.Fatalf("notifications = %d, err=%v", len(got), err)
	}
	if got, err := client.ListAllYoungComments(context.Background(), "token", "event-1"); err != nil || len(got) != 101 {
		t.Fatalf("comments = %d, err=%v", len(got), err)
	}
}

func TestYoungCommentsLoadsReplyCursorsWithoutDuplicatingAncestors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/community/comments" {
			_, _ = w.Write([]byte(`{"data":[{"id":"root","repliesNextCursor":"next","replies":[{"id":"one","body":"first"}]}],"pagination":{"totalPages":1}}`))
			return
		}
		if r.URL.Path != "/api/community/comments/root/replies" || r.URL.Query().Get("cursor") != "next" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"thread":[{"id":"root","repliesNextCursor":null,"replies":[{"id":"one","body":"first","replies":[{"id":"two","parentId":"one","body":"second"}]}]}],"nextCursor":null}`))
	}))
	defer server.Close()
	rows, err := NewClient(server.URL, server.Client()).ListAllYoungComments(context.Background(), "token", "event")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(rows)
	if len(rows) != 1 || !strings.Contains(string(encoded), `"id":"two"`) || strings.Count(string(encoded), `"id":"one"`) != 1 {
		t.Fatalf("rows=%s", encoded)
	}
}
