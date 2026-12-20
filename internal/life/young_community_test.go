package life

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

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

func TestYoungNotificationLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	client := NewClient(server.URL, server.Client())
	if got := client.YoungEventURL(" event/id "); got != server.URL+"/catalog/young-events/event%2Fid" || client.YoungEventURL(" ") != "" {
		t.Fatalf("YoungEventURL = %q", got)
	}
	if got := client.YoungOrganizerURL("org-1"); got != server.URL+"/catalog/young-organizers/org-1" {
		t.Fatalf("YoungOrganizerURL = %q", got)
	}
	if got := client.YoungOrganizerURL(" "); got != "" {
		t.Fatalf("empty YoungOrganizerURL = %q", got)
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
				items = []YoungEventSubscription{{Event: &youngFavorite{Name: "last"}}}
			}
			data = YoungEventSubscriptionPage{Data: items, Pagination: YoungEventPagination{Page: page, PageSize: 100, Total: 101, TotalPages: 2}}
		case "/api/workspace/young-organizer-subscriptions":
			items := make([]YoungOrganizerSubscription, 100)
			if page == 2 {
				items = []YoungOrganizerSubscription{{Organizer: &youngFavorite{Name: "last"}}}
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
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(data)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if got, err := client.ListAllYoungEventSubscriptions(context.Background(), "token"); err != nil || len(got) != 101 || got[100].Event == nil || got[100].Event.Name != "last" {
		t.Fatalf("event subscriptions = %d, err=%v", len(got), err)
	}
	if got, err := client.ListAllYoungOrganizerSubscriptions(context.Background(), "token"); err != nil || len(got) != 101 || got[100].Organizer == nil || got[100].Organizer.Name != "last" {
		t.Fatalf("organizer subscriptions = %d, err=%v", len(got), err)
	}
	if got, err := client.ListAllYoungNotifications(context.Background(), "token", nil); err != nil || len(got) != 101 {
		t.Fatalf("notifications = %d, err=%v", len(got), err)
	}
}

func TestDirectoryDestinationsKeepIDsAndPrivateSelectionsSeparate(t *testing.T) {
	const base = "https://life.example"
	client := NewClient(base, http.DefaultClient)
	if got := client.YoungOrganizerURL("school:a+b%社会"); got != base+"/catalog/young-organizers/school%3Aa%2Bb%25%E7%A4%BE%E4%BC%9A" {
		t.Errorf("organizer URL %q", got)
	}
	if got := client.YoungEventURL("001/活动"); got != base+"/catalog/young-events/001%2F%E6%B4%BB%E5%8A%A8" {
		t.Errorf("event URL %q", got)
	}
	for _, path := range []string{"/search?list=saved", "/news?list=saved", "/catalog/sections/42#exams"} {
		if got := client.WebURL(path); got != base+path {
			t.Errorf("unexpected URL %q", got)
		}
	}
	for _, path := range []string{"/search?list=saved&q=private", "/news?list=saved#private", "//other.example/search?list=saved", "https://other.example/news?list=saved"} {
		if got := client.WebURL(path); got != base+"/workspace/notifications" {
			t.Errorf("unexpected URL %q", got)
		}
	}
}
