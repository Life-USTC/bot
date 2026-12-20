package commands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
)

const busPreferenceTestData = `{
	"campuses":[
		{"id":1,"nameCn":"东区","namePrimary":"东区"},
		{"id":2,"nameCn":"西区","namePrimary":"西区"},
		{"id":3,"nameCn":"南区","namePrimary":"南区"}
	],
	"routes":[
		{"id":1,"stops":[
			{"campus":{"nameCn":"东区"}},
			{"campus":{"nameCn":"西区"}}
		]},
		{"id":2,"stops":[
			{"campus":{"nameCn":"南区"}},
			{"campus":{"nameCn":"东区"}}
		]}
	],
	"trips":[
		{"routeId":1,"dayType":"weekday","departureTime":"23:00","departureMinutes":1380,"arrivalTime":"23:20","stopTimes":[
			{"campusName":"东区","time":"23:00"},
			{"campusName":"西区","time":"23:20"}
		]},
		{"routeId":2,"dayType":"weekday","departureTime":"23:10","departureMinutes":1390,"arrivalTime":"23:30","stopTimes":[
			{"campusName":"南区","time":"23:10"},
			{"campusName":"东区","time":"23:30"}
		]}
	]
}`

func TestHandleGroupOnlyAllowsBusKeywords(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{
			"routes":[
				{"id":1,"stops":[
					{"campus":{"nameCn":"东区"}},
					{"campus":{"nameCn":"北区"}},
					{"campus":{"nameCn":"西区"}}
				]}
			],
			"trips":[
				{"routeId":1,"dayType":"weekday","departureTime":"23:59","departureMinutes":1439,"arrivalTime":"23:59","stopTimes":[
					{"campusName":"东区","time":"23:59"},
					{"campusName":"北区"},
					{"campusName":"西区","time":"23:59"}
				]},
				{"routeId":1,"dayType":"saturday","departureTime":"23:59","departureMinutes":1439,"arrivalTime":"23:59","stopTimes":[
					{"campusName":"东区","time":"23:59"},
					{"campusName":"北区"},
					{"campusName":"西区","time":"23:59"}
				]}
			]
		}`))
	}))
	defer server.Close()

	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	// This test covers group routing; select the fixture's schedule explicitly
	// so the reply does not depend on the current weekday or departure cutoff.
	groupInput := Input{
		Text: "工作日 东区到西区校车还有吗",
		Identity: store.Identity{
			Platform:         "napcat",
			UserID:           "42",
			ConversationType: "group",
			ConversationID:   "100",
		},
	}
	response, ok := handler.HandleResponse(context.Background(), groupInput)
	if !ok {
		t.Fatal("group bus message was not handled")
	}
	if response.Text != "" || response.Image == nil ||
		!strings.Contains(response.Image.RichText, "| **东区** | 北区 | **西区** |\n| --- | --- | --- |\n| 23:59 |  | 23:59 |") {
		t.Fatalf("bus image response = %#v", response)
	}
	data, ok := response.Data.(map[string]any)
	if !ok || data["operation"] != "bus" || data["network"] == nil {
		t.Fatalf("bus Data = %#v", response.Data)
	}
	if network, _ := data["network"].(map[string]any); network == nil || network["trips"] != nil {
		t.Fatalf("model payload still carries the full timetable: %#v", data["network"])
	}

	groupInput.Identity.ConversationType = " GROUP "
	_, ok = handler.Handle(context.Background(), groupInput)
	if !ok {
		t.Fatal("padded/cased group bus message was not handled")
	}

	groupInput.Text = "td"
	reply, ok := handler.Handle(context.Background(), groupInput)
	if !ok || reply != "此功能涉及个人数据，请私聊 Presto 使用。" {
		t.Fatalf("group personal command reply = %q, ok = %v", reply, ok)
	}

	groupInput.Text = "[CQ:image,summary=&#91;动画表情&#93;,file=1.png,sub_type=1,url=https://example.invalid/download?rkey=CAQSMJSxCxAi3h4QEhInHuJOdWi5QXU7]"
	reply, ok = handler.Handle(context.Background(), groupInput)
	if ok || reply != "" {
		t.Fatalf("group image reply = %q, ok = %v", reply, ok)
	}

	groupInput.Text = "[CQ:image,file=1.png] 校车 工作日"
	response, ok = handler.HandleResponse(context.Background(), groupInput)
	if !ok || response.Text != "" || response.Image == nil || !strings.Contains(response.Image.RichText, "23:59") {
		t.Fatalf("group image caption response = %#v, ok = %v", response, ok)
	}
}

func TestBusImageResponseShowsEveryTripPerRoute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{
			"routes":[{"id":1,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"西区"}}]}],
			"trips":[
				{"routeId":1,"dayType":"weekday","departureTime":"08:00","departureMinutes":480,"arrivalTime":"08:15","stopTimes":[{"campusName":"东区","time":"08:00"},{"campusName":"西区","time":"08:15"}]},
				{"routeId":1,"dayType":"weekday","departureTime":"09:00","departureMinutes":540,"arrivalTime":"09:15","stopTimes":[{"campusName":"东区","time":"09:00"},{"campusName":"西区","time":"09:15"}]},
				{"routeId":1,"dayType":"weekday","departureTime":"10:00","departureMinutes":600,"arrivalTime":"10:15","stopTimes":[{"campusName":"东区","time":"10:00"},{"campusName":"西区","time":"10:15"}]},
				{"routeId":1,"dayType":"weekday","departureTime":"11:00","departureMinutes":660,"arrivalTime":"11:15","stopTimes":[{"campusName":"东区","time":"11:00"},{"campusName":"西区","time":"11:15"}]},
				{"routeId":1,"dayType":"weekday","departureTime":"12:00","departureMinutes":720,"arrivalTime":"12:15","stopTimes":[{"campusName":"东区","time":"12:00"},{"campusName":"西区","time":"12:15"}]}
			]
		}`))
	}))
	defer server.Close()

	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	now := time.Date(2026, 6, 2, 10, 30, 0, 0, lifedata.ChinaLocation())
	response := handler.busResponseAt(context.Background(), store.Identity{}, []string{"al", "已发车", "开"}, now)
	if response.Text != "" || response.Image == nil {
		t.Fatalf("bus response = %#v", response)
	}
	for _, want := range []string{"08:00", "09:00", "10:00", "11:00", "12:00"} {
		if !strings.Contains(response.Image.RichText, want) {
			t.Fatalf("image missing %s: %q", want, response.Image.RichText)
		}
	}
}

func TestBusImageResponseOverviewShowsAllRoutesIncludingDepartedTrips(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(busPreferenceTestData))
	}))
	defer server.Close()

	handler := Handler{
		Life: life.NewClient(server.URL, server.Client()),
	}
	now := time.Date(2026, 6, 2, 23, 5, 0, 0, lifedata.ChinaLocation())
	response := handler.busResponseAt(context.Background(), store.Identity{ConversationType: "group"}, nil, now)
	if response.Text != "" || response.Image == nil {
		t.Fatalf("bus response = %#v", response)
	}
	for _, want := range []string{"东区", "西区", "南区", "23:00", "23:10"} {
		if !strings.Contains(response.Image.RichText, want) {
			t.Fatalf("image missing %s: %q", want, response.Image.RichText)
		}
	}
}

func TestBusImageResponseFiltersExplicitRouteInBothDirections(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{
			"routes":[
				{"id":1,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"先研院"}},{"campus":{"nameCn":"高新区"}}]},
				{"id":2,"stops":[{"campus":{"nameCn":"高新区"}},{"campus":{"nameCn":"先研院"}},{"campus":{"nameCn":"东区"}}]},
				{"id":3,"stops":[{"campus":{"nameCn":"南区"}},{"campus":{"nameCn":"东区"}}]}
			],
			"trips":[
				{"routeId":1,"dayType":"weekday","departureTime":"08:00","departureMinutes":480,"arrivalTime":"08:40"},
				{"routeId":2,"dayType":"weekday","departureTime":"09:00","departureMinutes":540,"arrivalTime":"09:40"},
				{"routeId":3,"dayType":"weekday","departureTime":"09:10","departureMinutes":550,"arrivalTime":"09:25"}
			]
		}`))
	}))
	defer server.Close()

	handler := Handler{
		Life: life.NewClient(server.URL, server.Client()),
	}
	now := time.Date(2026, 6, 2, 10, 0, 0, 0, lifedata.ChinaLocation())
	response := handler.busResponseAt(context.Background(), store.Identity{ConversationType: "group"}, []string{"东区", "高新区"}, now)
	if response.Text != "" || response.Image == nil {
		t.Fatalf("bus response = %#v", response)
	}
	for _, want := range []string{"08:00", "08:40", "09:00", "09:40"} {
		if !strings.Contains(response.Image.RichText, want) {
			t.Fatalf("image missing %s: %q", want, response.Image.RichText)
		}
	}
	for _, unwanted := range []string{"南区", "09:10", "09:25"} {
		if strings.Contains(response.Image.RichText, unwanted) {
			t.Fatalf("image contains unrelated route %s: %q", unwanted, response.Image.RichText)
		}
	}
}

func TestBusImageResponseIsImageOnlyAndPreservesStructuredTrips(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{
			"routes":[{"id":1,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"北区"}},{"campus":{"nameCn":"西区"}}]}],
			"trips":[{"routeId":1,"dayType":"weekday","departureTime":"08:00","departureMinutes":480,"arrivalTime":"08:15","stopTimes":[{"campusName":"东区","time":"08:00"},{"campusName":"北区"},{"campusName":"西区","time":"08:15"}]}]
		}`))
	}))
	defer server.Close()

	now := time.Date(2026, 6, 2, 7, 0, 0, 0, lifedata.ChinaLocation())
	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	response := handler.busResponseAt(context.Background(), store.Identity{ConversationType: "group"}, []string{"东区", "西区"}, now)
	if response.Text != "" {
		t.Fatalf("successful bus response text = %q, want empty", response.Text)
	}
	if response.Image == nil || response.Image.Kind != "bus" {
		t.Fatalf("successful bus response image = %#v", response.Image)
	}
	if !strings.Contains(response.Image.RichText, "**东区**") || !strings.Contains(response.Image.RichText, "**西区**") || !strings.Contains(response.Image.RichText, "08:15") {
		t.Fatalf("bus image rich text = %q", response.Image.RichText)
	}
	data, ok := response.Data.(map[string]any)
	if !ok || data["network"] == nil {
		t.Fatalf("bus structured data = %#v", response.Data)
	}
	items, ok := data["items"].([]map[string]any)
	if !ok || len(items) != 1 || items[0]["route_id"] != "1" {
		t.Fatalf("bus selected items = %#v", data["items"])
	}
	encoded, err := json.Marshal(response.Data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(encoded), `"departure_time":"08:00"`) != 1 || !strings.Contains(string(encoded), `"name":"北区"`) {
		t.Fatalf("expected a single copy of each trip and all stops: %s", encoded)
	}
}

func TestBusImageResponseRendersEmptyScheduleCardWithoutTextFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"routes":[],"trips":[]}`))
	}))
	defer server.Close()

	now := time.Date(2026, 6, 2, 7, 0, 0, 0, lifedata.ChinaLocation())
	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	response := handler.busResponseAt(context.Background(), store.Identity{ConversationType: "group"}, []string{"周日"}, now)
	if response.Text != "" {
		t.Fatalf("empty successful bus response text = %q, want empty", response.Text)
	}
	if response.Image == nil || !strings.Contains(response.Image.RichText, "没有查到校车。") {
		t.Fatalf("empty schedule image = %#v", response.Image)
	}
	if err := responses.ValidateImage(response.Image); err != nil {
		t.Fatalf("empty schedule card is not renderable: %v", err)
	}
}

func TestHandleResponseBusSuccessUsesImageOnlyBoundary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"routes":[],"trips":[]}`))
	}))
	defer server.Close()

	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	response, ok := handler.HandleResponse(context.Background(), Input{
		Text:     "校车",
		Identity: store.Identity{Platform: "napcat", UserID: "42", ConversationType: "group", ConversationID: "100"},
	})
	if !ok || response.Text != "" || response.Image == nil || response.Image.Kind != "bus" {
		t.Fatalf("handled bus response = %#v, ok = %v", response, ok)
	}
	if response.Data == nil || !strings.Contains(response.Image.RichText, "没有查到校车。") {
		t.Fatalf("bus response lost structured result or empty card: %#v", response)
	}
}

func TestBusImageResponseKeepsFullStopsForRealisticEastWestRoutes(t *testing.T) {
	data := realisticEastWestBusTestData()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if err := json.NewEncoder(w).Encode(data); err != nil {
			t.Fatal(err)
		}
	}))
	defer server.Close()

	now := time.Date(2026, 9, 9, 10, 0, 0, 0, lifedata.ChinaLocation())
	items := nextBusItemsWithOptions(data, []string{"东区", "西区"}, now, busQueryOptions{
		ExplicitRoute:      true,
		BidirectionalRoute: true,
		ShowAll:            true,
		ShowDeparted:       true,
	})
	if len(items) != 8 {
		t.Fatalf("selected items = %d, want 8: %#v", len(items), items)
	}
	counts := map[string]int{}
	for _, item := range items {
		counts[item.RouteID]++
	}
	for _, routeID := range []string{"1", "2", "7", "8"} {
		if counts[routeID] != 2 {
			t.Fatalf("route %s selected %d trips, want 2: counts=%v items=%#v", routeID, counts[routeID], counts, items)
		}
	}
	for _, item := range items {
		switch item.RouteID {
		case "7":
			if got := busItemStopNames(item); !slices.Equal(got, []string{"高新区", "先研院", "西区", "东区"}) {
				t.Fatalf("route 7 stops = %#v", got)
			}
			if item.Stops[2].Time != "" {
				t.Fatalf("route 7 West Campus time = %q, want unknown", item.Stops[2].Time)
			}
		case "8":
			if got := busItemStopNames(item); !slices.Equal(got, []string{"东区", "西区", "先研院", "高新区"}) {
				t.Fatalf("route 8 stops = %#v", got)
			}
		}
	}

	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	for _, query := range [][]string{{"东区", "西区"}, {"西区", "东区"}} {
		t.Run(strings.Join(query, "-"), func(t *testing.T) {
			response := handler.busResponseAt(context.Background(), store.Identity{ConversationType: "group"}, query, now)
			if response.Text != "" || response.Image == nil {
				t.Fatalf("bus response = %#v", response)
			}
			for _, header := range []string{
				"| **东区** | 北区 | **西区** |",
				"| **西区** | 北区 | **东区** |",
				"| 高新区 | 先研院 | **西区** | **东区** |",
				"| **东区** | **西区** | 先研院 | 高新区 |",
			} {
				if !strings.Contains(response.Image.RichText, header) {
					t.Fatalf("image missing complete route header %q: %q", header, response.Image.RichText)
				}
			}
			for _, departure := range []string{"06:40", "06:50", "16:40", "16:50"} {
				if !strings.Contains(response.Image.RichText, departure) {
					t.Fatalf("image missing full-timetable departure %s: %q", departure, response.Image.RichText)
				}
			}
		})
	}
}

func realisticEastWestBusTestData() map[string]any {
	route := func(id int, names ...string) map[string]any {
		stops := make([]any, 0, len(names))
		for _, name := range names {
			stops = append(stops, map[string]any{"campus": map[string]any{"nameCn": name}})
		}
		return map[string]any{"id": id, "stops": stops}
	}
	trip := func(routeID, departure int, departureTime, arrivalTime string, stops ...busStop) map[string]any {
		rawStops := make([]any, 0, len(stops))
		for _, stop := range stops {
			timeValue := any(stop.Time)
			if stop.Time == "" {
				timeValue = nil
			}
			rawStops = append(rawStops, map[string]any{"campusName": stop.Name, "time": timeValue})
		}
		return map[string]any{
			"routeId": routeID, "dayType": "weekday",
			"departureTime": departureTime, "departureMinutes": departure,
			"arrivalTime": arrivalTime, "stopTimes": rawStops,
		}
	}
	return map[string]any{
		"routes": []any{
			route(1, "东区", "北区", "西区"),
			route(2, "西区", "北区", "东区"),
			route(7, "高新区", "先研院", "西区", "东区"),
			route(8, "东区", "西区", "先研院", "高新区"),
		},
		"trips": []any{
			trip(1, 450, "07:30", "07:40", busStop{Name: "东区", Time: "07:30"}, busStop{Name: "北区"}, busStop{Name: "西区", Time: "07:40"}),
			trip(1, 990, "16:30", "16:40", busStop{Name: "东区", Time: "16:30"}, busStop{Name: "北区"}, busStop{Name: "西区", Time: "16:40"}),
			trip(2, 455, "07:35", "07:45", busStop{Name: "西区", Time: "07:35"}, busStop{Name: "北区"}, busStop{Name: "东区", Time: "07:45"}),
			trip(2, 995, "16:35", "16:45", busStop{Name: "西区", Time: "16:35"}, busStop{Name: "北区"}, busStop{Name: "东区", Time: "16:45"}),
			trip(7, 400, "06:40", "07:25", busStop{Name: "高新区", Time: "06:40"}, busStop{Name: "先研院", Time: "06:45"}, busStop{Name: "西区"}, busStop{Name: "东区", Time: "07:25"}),
			trip(7, 1000, "16:40", "17:25", busStop{Name: "高新区", Time: "16:40"}, busStop{Name: "先研院", Time: "16:45"}, busStop{Name: "西区"}, busStop{Name: "东区", Time: "17:25"}),
			trip(8, 410, "06:50", "07:40", busStop{Name: "东区", Time: "06:50"}, busStop{Name: "西区", Time: "07:00"}, busStop{Name: "先研院"}, busStop{Name: "高新区", Time: "07:40"}),
			trip(8, 1010, "16:50", "17:40", busStop{Name: "东区", Time: "16:50"}, busStop{Name: "西区", Time: "17:00"}, busStop{Name: "先研院"}, busStop{Name: "高新区", Time: "17:40"}),
		},
	}
}

func TestBusResponseRendersAllRoutesInImageSchedule(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{
			"routes":[{"id":1,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"西区"}}]}],
			"trips":[{"routeId":1,"dayType":"weekday","departureTime":"09:00","departureMinutes":540,"arrivalTime":"09:15"}]
		}`))
	}))
	defer server.Close()

	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	now := time.Date(2026, 6, 2, 10, 0, 0, 0, lifedata.ChinaLocation())
	response := handler.busResponseAt(context.Background(), store.Identity{}, nil, now)
	if response.Text != "" || response.Image == nil || response.Data == nil {
		t.Fatalf("bus response = %#v", response)
	}
	data, ok := response.Data.(map[string]any)
	if !ok || len(data["items"].([]map[string]any)) != 1 {
		t.Fatalf("schedule items = %#v, want all routes", data["items"])
	}
}

func TestBusPreferenceCatalogFailureStopsBeforeSave(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/catalog/bus" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	result, ok := h.HandleOutcome(t.Context(), Input{Text: "校车 已发车 开", Identity: ident})
	if !ok || result.Status != CapabilityOutcomeFailed || !strings.Contains(result.Response.Text, "没有保存") {
		t.Fatalf("unexpected outcome %+v", result)
	}
}

func TestBusPreferenceReceipts(t *testing.T) {
	const (
		saved  = `{"preference":{"preferredOriginCampusId":1,"preferredDestinationCampusId":2,"showDepartedTrips":false}}`
		unset  = `{"preference":{"preferredOriginCampusId":null,"preferredDestinationCampusId":null,"showDepartedTrips":false}}`
		update = "校车 已发车 开"
	)
	for _, tc := range []struct {
		name, command, read, reply string
		code, writes               int
		want                       CapabilityOutcomeStatus
		hint                       string
	}{
		{"unset route", "校车 已发车 关", unset, unset, 200, 1, CapabilityOutcomeSuccess, "已发车：不显示"},
		{"missing campus", update, `{"preference":{"preferredOriginCampusId":1,"showDepartedTrips":false}}`, "", 200, 0, CapabilityOutcomeFailed, "没有保存"},
		{"null switch", "校车 设置 南区 东区", `{"preference":{"preferredOriginCampusId":1,"preferredDestinationCampusId":2,"showDepartedTrips":null}}`, "", 200, 0, CapabilityOutcomeFailed, "没有保存"},
		{"invalid campus", update, `{"preference":{"preferredOriginCampusId":0,"preferredDestinationCampusId":2,"showDepartedTrips":false}}`, "", 200, 0, CapabilityOutcomeFailed, "没有保存"},
		{"local setting", "校车 南区 开", "{}", "", 200, 0, CapabilityOutcomeFailed, "没有保存"},
		{"read only", "校车 偏好", "{}", "", 200, 0, CapabilityOutcomeFailed, "校车偏好"},
		{"empty receipt", update, saved, "{}", 200, 1, CapabilityOutcomeUnknown, "校车 偏好"},
		{"missing switch", "校车 已发车 关", saved, `{"preference":{"preferredOriginCampusId":1,"preferredDestinationCampusId":2}}`, 200, 1, CapabilityOutcomeUnknown, "校车 偏好"},
		{"omitted null", "校车 已发车 关", unset, `{"preference":{"preferredDestinationCampusId":null,"showDepartedTrips":false}}`, 200, 1, CapabilityOutcomeUnknown, "校车 偏好"},
		{"wrong route", update, saved, `{"preference":{"preferredOriginCampusId":1,"preferredDestinationCampusId":3,"showDepartedTrips":true}}`, 200, 1, CapabilityOutcomeUnknown, "校车 偏好"},
		{"stale switch", update, saved, saved, 200, 1, CapabilityOutcomeUnknown, "校车 偏好"},
		{"interrupted reply", update, saved, `{"private":"sensitive"`, 200, 1, CapabilityOutcomeUnknown, "校车 偏好"},
		{"unavailable", update, saved, `{"error":"sensitive"}`, 503, 1, CapabilityOutcomeUnknown, "校车 偏好"},
		{"rejected", update, saved, `{"error":"sensitive"}`, 403, 1, CapabilityOutcomeFailed, "保存失败"},
		{"signed out during save", update, saved, `{"error":"sensitive"}`, 401, 1, CapabilityOutcomeFailed, "校车 偏好"},
		{"session changed", update, saved, `{"error":"sensitive"}`, 409, 1, CapabilityOutcomeFailed, "校车 偏好"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus":
					_, _ = w.Write([]byte(busPreferenceTestData))
				case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
					reads.Add(1)
					_, _ = w.Write([]byte(tc.read))
				case r.Method == http.MethodPost && r.URL.Path == "/api/workspace/bus-preferences":
					writes.Add(1)
					w.WriteHeader(tc.code)
					_, _ = w.Write([]byte(tc.reply))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			}))
			defer server.Close()

			ident := testIdentity()
			h := testAuthedHandlerWithRefresh(t, server, ident)
			out, handled := h.HandleOutcome(t.Context(), Input{Text: tc.command, Identity: ident})
			if !handled || reads.Load() != 1 || int(writes.Load()) != tc.writes || out.Status != tc.want {
				t.Fatalf("handled=%v reads=%d writes=%d result=%+v", handled, reads.Load(), writes.Load(), out)
			}
			if !strings.Contains(out.Response.Text, tc.hint) || strings.Contains(out.Response.Text, "sensitive") {
				t.Fatalf("reply %q", out.Response.Text)
			}
			if tc.want != CapabilityOutcomeSuccess && (out.Response.Data != nil || strings.Contains(out.Response.Text, "已更新校车偏好")) {
				t.Fatalf("unverified result %+v", out)
			}
			if settings, err := h.Store.BusSettings(t.Context(), ident); err != nil || settings.ShowSouthCampus {
				t.Fatalf("local settings changed: %+v, err=%v", settings, err)
			}
		})
	}
}

func TestBusPreferencesRequireReadableLocalSettings(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandlerWithRefresh(t, server, ident)
	// Keep authentication available while local preference reads fail.
	local, err := store.Open(t.TempDir() + "/settings.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	h.Store = local
	for _, command := range []string{"校车 偏好", "校车 南区 关", "校车 已发车 开"} {
		out, ok := h.HandleOutcome(t.Context(), Input{Text: command, Identity: ident})
		if !ok || out.Status != CapabilityOutcomeFailed || out.Response.Data != nil ||
			!strings.Contains(out.Response.Text, "未能读取南区显示设置") || calls.Load() != 0 {
			t.Fatalf("%q: handled=%v result=%+v API calls=%d", command, ok, out, calls.Load())
		}
	}
}

func TestBusPreferenceSaveUsesTokenFromSuccessfulRead(t *testing.T) {
	var reads, refreshes, writes atomic.Int32
	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case handleOAuthRefreshMetadata(w, r, serverURL):
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			refreshes.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"refreshed","refresh_token":"refresh","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus":
			_, _ = w.Write([]byte(busPreferenceTestData))
		case r.URL.Path == "/api/workspace/bus-preferences":
			if r.Method == http.MethodGet && reads.Add(1) == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") != "Bearer refreshed" {
				t.Error("stale credential used after read refresh")
			}
			if r.Method == http.MethodPost {
				writes.Add(1)
				_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":1,"preferredDestinationCampusId":null,"showDepartedTrips":true}}`))
				return
			}
			_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":1,"preferredDestinationCampusId":null,"showDepartedTrips":false}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	serverURL = server.URL
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandlerWithRefresh(t, server, ident)
	out, ok := h.HandleOutcome(t.Context(), Input{Text: "校车 已发车 开", Identity: ident})
	if !ok || out.Status != CapabilityOutcomeSuccess || reads.Load() != 2 || writes.Load() != 1 || refreshes.Load() != 1 {
		t.Fatalf("reads=%d writes=%d refreshes=%d result=%+v", reads.Load(), writes.Load(), refreshes.Load(), out)
	}
}

func TestHandleBusPreferencesViewAndSet(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	var saved map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus":
			_, _ = w.Write([]byte(busPreferenceTestData))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			if got := r.Header.Get("Authorization"); got != "Bearer access" {
				t.Fatalf("authorization = %q", got)
			}
			_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":1,"preferredDestinationCampusId":2,"showDepartedTrips":false}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspace/bus-preferences":
			if got := r.Header.Get("Authorization"); got != "Bearer access" {
				t.Fatalf("authorization = %q", got)
			}
			if err := json.NewDecoder(r.Body).Decode(&saved); err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":3,"preferredDestinationCampusId":1,"showDepartedTrips":true}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "校车偏好", Identity: ident})
	if !ok {
		t.Fatal("preference command was not handled")
	}
	if !strings.Contains(reply, "路线：东区 → 西区") || !strings.Contains(reply, "已发车：不显示") {
		t.Fatalf("reply = %q", reply)
	}

	reply, ok = handler.Handle(ctx, Input{Text: "校车 设置 南区 东区 已发车 开", Identity: ident})
	if !ok {
		t.Fatal("set preference command was not handled")
	}
	if saved["preferredOriginCampusId"] != float64(3) ||
		saved["preferredDestinationCampusId"] != float64(1) ||
		saved["showDepartedTrips"] != true {
		t.Fatalf("saved = %#v", saved)
	}
	if !strings.Contains(reply, "已更新校车偏好：") ||
		!strings.Contains(reply, "路线：南区 → 东区") ||
		!strings.Contains(reply, "已发车：显示") ||
		!strings.Contains(reply, "南区：不显示") {
		t.Fatalf("reply = %q", reply)
	}

	reply, ok = handler.Handle(ctx, Input{Text: "校车 设置 南区 开", Identity: ident})
	if !ok {
		t.Fatal("set south preference command was not handled")
	}
	if !strings.Contains(reply, "南区：显示") {
		t.Fatalf("reply = %q", reply)
	}
	settings, err := handler.Store.BusSettings(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ShowSouthCampus {
		t.Fatalf("settings = %#v", settings)
	}
}

func TestHandleBusBarePrivateQueryReturnsStructuredResult(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus/calendar":
			_, _ = w.Write([]byte(busPreferenceTestData))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":3,"preferredDestinationCampusId":1,"showDepartedTrips":true}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	response := handler.busResponseAt(ctx, ident, nil, time.Date(2026, 6, 2, 23, 5, 0, 0, lifedata.ChinaLocation()))
	if response.Text != "" || response.Data == nil {
		t.Fatalf("bus response = %#v", response)
	}
}

func TestHandleBusBarePrivateQueryCanShowSouth(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus/calendar":
			_, _ = w.Write([]byte(busPreferenceTestData))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":3,"preferredDestinationCampusId":1,"showDepartedTrips":true}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	if err := handler.Store.SaveBusSettings(ctx, store.BusSettings{Identity: ident, ShowSouthCampus: true}); err != nil {
		t.Fatal(err)
	}
	response := handler.busResponseAt(ctx, ident, nil, time.Date(2026, 6, 2, 23, 5, 0, 0, lifedata.ChinaLocation()))
	if response.Text != "" || response.Data == nil {
		t.Fatalf("bus response = %#v", response)
	}
}

func TestHandleBusExplicitSouthRouteIgnoresSouthPreference(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus/calendar":
			_, _ = w.Write([]byte(busPreferenceTestData))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			_, _ = w.Write([]byte(`{"preference":{"showDepartedTrips":false}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	response := handler.busResponseAt(ctx, ident, []string{"南区", "东区"}, time.Date(2026, 6, 2, 22, 0, 0, 0, lifedata.ChinaLocation()))
	if response.Text != "" || response.Data == nil {
		t.Fatalf("bus response = %#v", response)
	}
}

func TestHandleBusPreferredRouteUsesSavedPreferences(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus/calendar":
			_, _ = w.Write([]byte(busPreferenceTestData))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":3,"preferredDestinationCampusId":1,"showDepartedTrips":false}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	response := handler.busResponseAt(ctx, ident, []string{"我的路线"}, time.Date(2026, 6, 2, 22, 0, 0, 0, lifedata.ChinaLocation()))
	if response.Text != "" || response.Data == nil || response.Image == nil {
		t.Fatalf("bus response = %#v", response)
	}
	if !strings.Contains(response.Image.Title, "南区 → 东区") || strings.Contains(response.Image.RichText, "西区") {
		t.Fatalf("expected only the saved route, got %s", response.Image.RichText)
	}
}

func TestHandleBusExplicitRouteShowsAllMatchingTripsWithPreference(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus/calendar":
			_, _ = w.Write([]byte(`{
				"routes":[{"id":1,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"高新区"}}]}],
				"trips":[
					{"routeId":1,"dayType":"weekday","departureTime":"08:00","departureMinutes":480,"arrivalTime":"08:40","stopTimes":[
						{"campusName":"东区","time":"08:00"},{"campusName":"高新区","time":"08:40"}
					]},
					{"routeId":1,"dayType":"weekday","departureTime":"09:00","departureMinutes":540,"arrivalTime":"09:40","stopTimes":[
						{"campusName":"东区","time":"09:00"},{"campusName":"高新区","time":"09:40"}
					]},
					{"routeId":1,"dayType":"weekday","departureTime":"10:00","departureMinutes":600,"arrivalTime":"10:40","stopTimes":[
						{"campusName":"东区","time":"10:00"},{"campusName":"高新区","time":"10:40"}
					]}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			_, _ = w.Write([]byte(`{"preference":{"showDepartedTrips":false}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	response := handler.busResponseAt(ctx, ident, []string{"东区", "高新区"}, time.Date(2026, 6, 2, 8, 30, 0, 0, lifedata.ChinaLocation()))
	if response.Text != "" || response.Data == nil {
		t.Fatalf("bus response = %#v", response)
	}
	encoded, err := json.Marshal(response.Data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"departure_time":"08:00"`) ||
		!strings.Contains(string(encoded), `"departure_time":"09:00"`) ||
		!strings.Contains(string(encoded), `"departure_time":"10:00"`) {
		t.Fatalf("structured schedule = %s", encoded)
	}
}

func TestHandleBusExplicitRouteCanShowDepartedTripsFromPreference(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus/calendar":
			_, _ = w.Write([]byte(`{
				"routes":[{"id":1,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"高新区"}}]}],
				"trips":[
					{"routeId":1,"dayType":"weekday","departureTime":"08:00","departureMinutes":480,"arrivalTime":"08:40","stopTimes":[
						{"campusName":"东区","time":"08:00"},{"campusName":"高新区","time":"08:40"}
					]},
					{"routeId":1,"dayType":"weekday","departureTime":"09:00","departureMinutes":540,"arrivalTime":"09:40","stopTimes":[
						{"campusName":"东区","time":"09:00"},{"campusName":"高新区","time":"09:40"}
					]}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			_, _ = w.Write([]byte(`{"preference":{"showDepartedTrips":true}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	response := handler.busResponseAt(ctx, ident, []string{"东区", "高新区"}, time.Date(2026, 6, 2, 8, 30, 0, 0, lifedata.ChinaLocation()))
	if response.Text != "" || response.Data == nil {
		t.Fatalf("bus response = %#v", response)
	}
	encoded, err := json.Marshal(response.Data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"departure_time":"08:00"`) ||
		!strings.Contains(string(encoded), `"departure_time":"09:00"`) ||
		!strings.Contains(string(encoded), `"highlight":true`) {
		t.Fatalf("structured schedule = %s", encoded)
	}
}

func TestHandleBusExplicitRouteShowsAllStops(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{
			"routes":[{"id":1,"stops":[
				{"campus":{"nameCn":"东区"}},
				{"campus":{"nameCn":"西区"}},
				{"campus":{"nameCn":"先研院"}},
				{"campus":{"nameCn":"高新区"}}
			]}],
			"trips":[{"routeId":1,"dayType":"weekday","departureTime":"08:00","departureMinutes":480,"arrivalTime":"09:00","stopTimes":[
				{"campusName":"东区","time":"08:00"},
				{"campusName":"西区","time":"08:10"},
				{"campusName":"先研院","time":"08:30"},
				{"campusName":"高新区","time":"09:00"}
			]}]
		}`))
	}))
	defer server.Close()

	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	response := handler.busResponseAt(ctx, ident, []string{"东区", "西区"}, time.Date(2026, 6, 2, 7, 0, 0, 0, lifedata.ChinaLocation()))
	if response.Text != "" || response.Image == nil {
		t.Fatalf("bus response = %#v", response)
	}
	for _, want := range []string{"东区", "西区", "先研院", "高新区", "08:00", "08:10", "08:30", "09:00"} {
		if !strings.Contains(response.Image.RichText, want) {
			t.Fatalf("explicit route image missing %q: %s", want, response.Image.RichText)
		}
	}
}

func TestHandleBusExplicitRouteSplitsRouteVariants(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/catalog/bus/calendar":
			_, _ = w.Write([]byte(`{
				"routes":[
					{"id":1,"stops":[
						{"campus":{"nameCn":"东区"}},
						{"campus":{"nameCn":"西区"}}
					]},
					{"id":2,"stops":[
						{"campus":{"nameCn":"东区"}},
						{"campus":{"nameCn":"北区"}},
						{"campus":{"nameCn":"西区"}}
					]}
				],
				"trips":[
					{"routeId":2,"dayType":"weekday","departureTime":"09:20","departureMinutes":560,"arrivalTime":"09:35","stopTimes":[
						{"campusName":"东区","time":"09:20"},{"campusName":"北区"},{"campusName":"西区","time":"09:35"}
					]},
					{"routeId":1,"dayType":"weekday","departureTime":"09:30","departureMinutes":570,"arrivalTime":"09:40","stopTimes":[
						{"campusName":"东区","time":"09:30"},{"campusName":"西区","time":"09:40"}
					]}
				]
			}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			_, _ = w.Write([]byte(`{"preference":{"showDepartedTrips":false}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	response := handler.busResponseAt(ctx, ident, []string{"东区", "西区"}, time.Date(2026, 6, 2, 9, 0, 0, 0, lifedata.ChinaLocation()))
	if response.Text != "" || response.Image == nil {
		t.Fatalf("bus response = %#v", response)
	}
	for _, want := range []string{"| **东区** | **西区** |", "| 09:30 | 09:40 |", "| **东区** | 北区 | **西区** |", "| 09:20 |  | 09:35 |"} {
		if !strings.Contains(response.Image.RichText, want) {
			t.Fatalf("image missing %q: %s", want, response.Image.RichText)
		}
	}
}

func TestNextBusItemsFiltersRoute(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": float64(1),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
					map[string]any{"campus": map[string]any{"nameCn": "北区"}},
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
				},
			},
			map[string]any{
				"id": float64(2),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{"routeId": float64(2), "dayType": "weekday", "departureTime": "09:00", "departureMinutes": float64(540), "arrivalTime": "09:15"},
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "09:20", "departureMinutes": float64(560), "arrivalTime": "09:35"},
		},
	}
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	items := nextBusItems(data, []string{"东区", "西区"}, now)
	if len(items) != 1 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].DepartureTime != "09:20" || items[0].Route != "东区 → 北区 → 西区" {
		t.Fatalf("item = %#v", items[0])
	}
}

func TestNextBusItemsUsesShanghaiTime(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": float64(1),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "08:30", "departureMinutes": float64(510), "arrivalTime": "08:45"},
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "09:20", "departureMinutes": float64(560), "arrivalTime": "09:35"},
		},
	}
	now := time.Date(2026, 6, 2, 1, 0, 0, 0, time.UTC)
	items := nextBusItems(data, []string{"东区", "西区"}, now)
	if len(items) != 1 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].DepartureTime != "09:20" {
		t.Fatalf("item = %#v", items[0])
	}
}

func TestBusQueryArgsSupportsAfterTime(t *testing.T) {
	now := time.Date(2026, 6, 2, 8, 0, 0, 0, lifedata.ChinaLocation())
	args, options := busQueryArgs([]string{"高新区", "东区", "after", "09:25"}, now)
	if strings.Join(args, " ") != "高新区 东区" {
		t.Fatalf("args = %#v", args)
	}
	if options.Now.IsZero() || options.Now.Hour() != 9 || options.Now.Minute() != 25 {
		t.Fatalf("options = %#v", options)
	}
	if !options.After {
		t.Fatalf("options.After = false")
	}
	args, options = busQueryArgs([]string{"高新区", "东区", "after", "2026-06-09", "09:25"}, now)
	if strings.Join(args, " ") != "高新区 东区" || !options.After || options.Now.Day() != 9 || options.Now.Hour() != 9 || options.Now.Minute() != 25 {
		t.Fatalf("date args = %#v options = %#v", args, options)
	}
}

func TestBusQueryArgsSupportsServiceDaysAndDates(t *testing.T) {
	now := time.Date(2026, 8, 31, 14, 0, 0, 0, lifedata.ChinaLocation())
	tests := map[string]struct {
		wantDay  string
		wantDate string
	}{
		"周六":         {wantDay: "saturday", wantDate: "2026-09-05"},
		"星期天":        {wantDay: "sunday", wantDate: "2026-09-06"},
		"周一-周五":      {wantDay: "weekday"},
		"周三":         {wantDay: "weekday", wantDate: "2026-09-02"},
		"周中":         {wantDay: "weekday"},
		"工作日":        {wantDay: "weekday"},
		"2026-09-05": {wantDay: "saturday", wantDate: "2026-09-05"},
		"2026年9月6日":  {wantDay: "sunday", wantDate: "2026-09-06"},
		"9月7号":       {wantDay: "weekday", wantDate: "2026-09-07"},
		"明天":         {wantDay: "weekday", wantDate: "2026-09-01"},
	}
	for selector, want := range tests {
		t.Run(selector, func(t *testing.T) {
			args, options := busQueryArgs([]string{"太湖路园区", "东区", selector}, now)
			if strings.Join(args, " ") != "太湖路园区 东区" {
				t.Fatalf("args = %#v", args)
			}
			if len(options.Schedules) != 1 || options.Schedules[0].ServiceDay != want.wantDay || !options.ShowDeparted || options.QueryError != "" {
				t.Fatalf("options = %#v", options)
			}
			if want.wantDate == "" {
				if !options.Schedules[0].Date.IsZero() {
					t.Fatalf("schedule date = %v, want zero", options.Schedules[0].Date)
				}
			} else if got := options.Schedules[0].Date.Format("2006-01-02"); got != want.wantDate {
				t.Fatalf("date = %s, want %s", got, want.wantDate)
			}
		})
	}
}

func TestBusQueryArgsSupportsWeekendAndRejectsIncompatibleOrInvalidDates(t *testing.T) {
	now := time.Date(2026, 8, 31, 14, 0, 0, 0, lifedata.ChinaLocation())
	for _, args := range [][]string{{"周末"}, {"周六", "周日"}} {
		_, options := busQueryArgs(args, now)
		if options.QueryError != "" || len(options.Schedules) != 2 || options.Schedules[0].ServiceDay != "saturday" || options.Schedules[1].ServiceDay != "sunday" {
			t.Fatalf("args %v options = %#v", args, options)
		}
	}
	for _, args := range [][]string{{"周六", "周一"}, {"2026-02-30"}} {
		_, options := busQueryArgs(args, now)
		if options.QueryError == "" {
			t.Fatalf("args %v did not produce an error: %#v", args, options)
		}
	}
}

func TestBusImageResponseReturnsSaturdayAndSundayAsSeparateDatedSections(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"routes":[{"id":1,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"西区"}}]}],
			"trips":[
				{"routeId":1,"dayType":"weekday","departureTime":"07:00","departureMinutes":420,"arrivalTime":"07:15"},
				{"routeId":1,"dayType":"saturday","departureTime":"08:00","departureMinutes":480,"arrivalTime":"08:15"},
				{"routeId":1,"dayType":"sunday","departureTime":"09:00","departureMinutes":540,"arrivalTime":"09:15"}
			]
		}`))
	}))
	defer server.Close()

	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	now := time.Date(2026, 8, 31, 14, 0, 0, 0, lifedata.ChinaLocation())
	response := handler.busResponseAt(context.Background(), store.Identity{}, []string{"周六", "周日", "东区", "西区"}, now)
	if response.Text != "" || response.Image == nil {
		t.Fatalf("bus response = %#v", response)
	}
	encoded, err := json.Marshal(response.Data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(encoded), `"departure_time"`) != 2 || !strings.Contains(string(encoded), `"sections"`) {
		t.Fatalf("expected each trip once in dated sections: %s", encoded)
	}
	for _, want := range []string{"## 2026-09-05（周六）", "08:00", "## 2026-09-06（周日）", "09:00"} {
		if !strings.Contains(response.Image.RichText, want) {
			t.Fatalf("image missing %q: %q", want, response.Image.RichText)
		}
	}
	if strings.Contains(response.Image.RichText, "07:00") {
		t.Fatalf("image contains weekday trip: %q", response.Image.RichText)
	}

	weekday := handler.busResponseAt(context.Background(), store.Identity{}, []string{"2026-09-07", "东区", "西区"}, now)
	if weekday.Text != "" || weekday.Image == nil || !strings.Contains(weekday.Image.RichText, "校车 · 2026-09-07（周一）") || !strings.Contains(weekday.Image.RichText, "07:00") {
		t.Fatalf("weekday image = %#v", weekday.Image)
	}
}

func TestBusImageResponseSpecificDateLabelsNoService(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"routes":[],"trips":[]}`))
	}))
	defer server.Close()
	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	now := time.Date(2026, 8, 31, 14, 0, 0, 0, lifedata.ChinaLocation())
	response := handler.busResponseAt(context.Background(), store.Identity{}, []string{"周日"}, now)
	if response.Text != "" || response.Image == nil ||
		!strings.Contains(response.Image.RichText, "校车 · 2026-09-06（周日）") ||
		!strings.Contains(response.Image.RichText, "没有查到校车") {
		t.Fatalf("bus image = %#v", response.Image)
	}
}

func TestNextBusItemsSeparatesWeekdaySaturdayAndSunday(t *testing.T) {
	data := map[string]any{
		"routes": []any{map[string]any{
			"id": float64(13),
			"stops": []any{
				map[string]any{"campus": map[string]any{"nameCn": "太湖路园区"}},
				map[string]any{"campus": map[string]any{"nameCn": "东区"}},
			},
		}},
		"trips": []any{
			map[string]any{"routeId": float64(13), "dayType": "weekday", "departureTime": "09:10", "departureMinutes": float64(550), "arrivalTime": "09:40"},
			map[string]any{"routeId": float64(13), "dayType": "saturday", "departureTime": "07:10", "departureMinutes": float64(430), "arrivalTime": "07:40"},
			map[string]any{"routeId": float64(13), "dayType": "sunday", "departureTime": "11:30", "departureMinutes": float64(690), "arrivalTime": "12:00"},
		},
	}
	now := time.Date(2026, 8, 31, 20, 0, 0, 0, lifedata.ChinaLocation())
	for selector, wantTime := range map[string]string{"工作日": "09:10", "周六": "07:10", "周日": "11:30", "2026-09-05": "07:10", "2026-09-06": "11:30"} {
		t.Run(selector, func(t *testing.T) {
			args, options := busQueryArgs([]string{"太湖路园区", "东区", selector}, now)
			items := nextBusItemsWithOptions(data, args, now, options)
			if len(items) != 1 || items[0].DepartureTime != wantTime {
				t.Fatalf("items = %#v, options = %#v", items, options)
			}
		})
	}
}

func TestNextBusItemsUsesAfterTimeOption(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": float64(1),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "高新区"}},
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "06:40", "departureMinutes": float64(400), "arrivalTime": "07:25"},
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "09:40", "departureMinutes": float64(580), "arrivalTime": "10:25"},
		},
	}
	now := time.Date(2026, 6, 2, 8, 0, 0, 0, lifedata.ChinaLocation())
	after := time.Date(2026, 6, 2, 9, 25, 0, 0, lifedata.ChinaLocation())
	items := nextBusItemsWithOptions(data, []string{"高新区", "东区"}, now, busQueryOptions{Now: after})
	if len(items) != 1 || items[0].DepartureTime != "09:40" {
		t.Fatalf("items = %#v", items)
	}
	items = nextBusItemsWithOptions(data, []string{"高新区", "东区"}, now, busQueryOptions{Now: after, ShowDeparted: true, After: true})
	if len(items) != 1 || items[0].DepartureTime != "09:40" {
		t.Fatalf("show departed with after items = %#v", items)
	}
}

func TestNextBusItemsSupportsDestinationOnlyFilter(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": float64(1),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
				},
			},
			map[string]any{
				"id": float64(2),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "09:20", "departureMinutes": float64(560), "arrivalTime": "09:35"},
			map[string]any{"routeId": float64(2), "dayType": "weekday", "departureTime": "09:30", "departureMinutes": float64(570), "arrivalTime": "09:45"},
		},
	}
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	items := nextBusItems(data, []string{"到", "东区"}, now)
	if len(items) != 1 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].Route != "西区 → 东区" {
		t.Fatalf("item = %#v", items[0])
	}
}

func TestNextBusItemsSkipsInvalidDepartureMinutes(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": float64(1),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureMinutes": float64(560.5), "arrivalTime": "09:35"},
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "09:30", "departureMinutes": float64(570), "arrivalTime": "09:45"},
		},
	}
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	items := nextBusItems(data, []string{"东区", "西区"}, now)
	if len(items) != 1 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].DepartureTime != "09:30" {
		t.Fatalf("item = %#v", items[0])
	}
}

func TestNextBusItemsIgnoresBlankRouteIDs(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": "   ",
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "南区"}},
					map[string]any{"campus": map[string]any{"nameCn": "高新区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{
				"routeId":          "missing-route",
				"dayType":          "weekday",
				"departureTime":    "09:20",
				"departureMinutes": float64(560),
				"arrivalTime":      "09:35",
				"stopTimes": []any{
					map[string]any{"campusName": "东区", "time": "09:20"},
					map[string]any{"campusName": "西区", "time": "09:35"},
				},
			},
		},
	}
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	items := nextBusItems(data, []string{"东区", "西区"}, now)
	if len(items) != 1 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].Route != "东区 → 西区" {
		t.Fatalf("item = %#v", items[0])
	}
}

func TestNextBusByRouteReturnsOneTripPerRoute(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": float64(1),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
				},
			},
			map[string]any{
				"id": float64(2),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "09:10", "departureMinutes": float64(550), "arrivalTime": "09:25"},
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "10:10", "departureMinutes": float64(610), "arrivalTime": "10:25"},
			map[string]any{"routeId": float64(2), "dayType": "weekday", "departureTime": "09:30", "departureMinutes": float64(570), "arrivalTime": "09:45"},
		},
	}
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	items := nextBusByRoute(data, nil, now)
	if len(items) != 2 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].Route != "东区 → 西区" || items[0].DepartureTime != "09:10" {
		t.Fatalf("first item = %#v", items[0])
	}
	if items[1].Route != "西区 → 东区" || items[1].DepartureTime != "09:30" {
		t.Fatalf("second item = %#v", items[1])
	}
}

func TestNextBusItemsByRouteLimitReturnsMultipleTripsPerRoute(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": float64(1),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
				},
			},
			map[string]any{
				"id": float64(2),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "09:10", "departureMinutes": float64(550), "arrivalTime": "09:25"},
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "10:10", "departureMinutes": float64(610), "arrivalTime": "10:25"},
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "11:10", "departureMinutes": float64(670), "arrivalTime": "11:25"},
			map[string]any{"routeId": float64(1), "dayType": "weekday", "departureTime": "12:10", "departureMinutes": float64(730), "arrivalTime": "12:25"},
			map[string]any{"routeId": float64(2), "dayType": "weekday", "departureTime": "09:30", "departureMinutes": float64(570), "arrivalTime": "09:45"},
		},
	}
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	items := nextBusItemsByRouteLimitWithOptions(data, nil, now, busQueryOptions{}, 3)
	if len(items) != 4 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].DepartureTime != "09:10" || items[1].DepartureTime != "10:10" || items[2].DepartureTime != "11:10" {
		t.Fatalf("east-west items = %#v", items)
	}
	if strings.Contains(strings.Join([]string{items[0].DepartureTime, items[1].DepartureTime, items[2].DepartureTime}, " "), "12:10") {
		t.Fatalf("limit did not apply: %#v", items)
	}
}

func TestNextBusByRouteSortsByDepartureCampus(t *testing.T) {
	data := map[string]any{
		"routes": []any{
			map[string]any{
				"id": float64(1),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
				},
			},
			map[string]any{
				"id": float64(2),
				"stops": []any{
					map[string]any{"campus": map[string]any{"nameCn": "西区"}},
					map[string]any{"campus": map[string]any{"nameCn": "东区"}},
				},
			},
		},
		"trips": []any{
			map[string]any{"routeId": float64(2), "dayType": "weekday", "departureTime": "09:05", "departureMinutes": float64(545), "arrivalTime": "09:20"},
			map[string]any{
				"routeId":          float64(1),
				"dayType":          "weekday",
				"departureTime":    "09:30",
				"departureMinutes": float64(570),
				"arrivalTime":      "09:45",
				"stopTimes": []any{
					map[string]any{"campusName": "东区", "time": "09:30"},
					map[string]any{"campusName": "北区"},
					map[string]any{"campusName": "西区", "time": "09:45"},
				},
			},
		},
	}
	now := time.Date(2026, 6, 2, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	items := nextBusByRoute(data, nil, now)
	if len(items) != 2 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].DepartureCampus != "东区" || items[1].DepartureCampus != "西区" {
		t.Fatalf("items = %#v", items)
	}
	richText := busImageForSections([]busImageSection{{Items: items}}, responses.BusSchedule{}).RichText
	if !strings.Contains(richText, "| 东区 | 北区 | 西区 |\n| --- | --- | --- |\n| 09:30 |  | 09:45 |") ||
		!strings.Contains(richText, "| 西区 | 东区 |\n| --- | --- |\n| 09:05 | 09:20 |") {
		t.Fatalf("rich bus tables = %q", richText)
	}
}

func TestBusArgsFromTextAcceptsEnglishCampusAliases(t *testing.T) {
	tests := map[string][]string{
		"Any BUS from EAST campus to west campus?": {"东区", "西区"},
		"bus from gx to north":                     {"高新区", "北区"},
		"校车 高新 到 东区":                               {"高新区", "东区"},
		"校车 高新校区 到 东区":                             {"高新区", "东区"},
		"校车 高新区 到 东区":                              {"高新区", "东区"},
		"校车 高新园区 到 东区":                             {"高新区", "东区"},
		"bus from gaoxin to east":                  {"高新区", "东区"},
		"bus to west campus":                       {"到", "西区"},
		"校车到西区":                                    {"到", "西区"},
		"bus to northeast tomorrow":                {"tomorrow"},
		"bus from northeast to north":              {"北区"},
	}
	for text, want := range tests {
		got := busArgsFromText(text)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("%q args = %#v, want %#v", text, got, want)
		}
	}
}

func TestBusArgsFromTextSupportsTaihuAndScheduleSelectors(t *testing.T) {
	tests := map[string][]string{
		"周六太湖路园区到东区校车":                                {"周六", "太湖路园区", "东区"},
		"2026-09-06 东区到太湖路校区班车":                       {"2026-09-06", "东区", "太湖路园区"},
		"bus from taihu campus to east campus sunday": {"太湖路园区", "东区", "sunday"},
	}
	for text, want := range tests {
		got := busArgsFromText(text)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("%q args = %#v, want %#v", text, got, want)
		}
	}
}

func TestParseInvocationAcceptsBusScheduleOnly(t *testing.T) {
	for _, text := range []string{"校车 周六", "校车 周日", "校车 工作日", "校车 周中", "校车 周一-周五", "校车 2026-09-05"} {
		invocation, ok := ParseInvocation(text)
		if !ok || invocation.Name != "bus" {
			t.Fatalf("ParseInvocation(%q) = %#v, %v", text, invocation, ok)
		}
	}
}

func TestBusArgsFromTextAvoidsOneCharCampusInsideWords(t *testing.T) {
	tests := map[string][]string{
		"校车中午到西区": {"到", "西区"},
		"校车东到西":   {"东区", "西区"},
		"xc 东 西":  {"东区", "西区"},
	}
	for text, want := range tests {
		got := busArgsFromText(text)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("%q args = %#v, want %#v", text, got, want)
		}
	}
}

func TestBusArgsFromTextKeepsRepeatedCampusEndpoints(t *testing.T) {
	tests := map[string][]string{
		"东区到东区校车":               {"东区", "东区"},
		"bus from east to east": {"东区", "东区"},
	}
	for text, want := range tests {
		got := busArgsFromText(text)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("%q args = %#v, want %#v", text, got, want)
		}
	}
}

func TestBusQueryArgsRecognizesShowDeparted(t *testing.T) {
	now := time.Now()
	_, options := busQueryArgs([]string{"东区", "西区", "已发车", "开"}, now)
	if !options.ShowDeparted {
		t.Fatalf("ShowDeparted = false, want true")
	}
	_, options = busQueryArgs([]string{"东区", "西区", "已发车", "关"}, now)
	if options.ShowDeparted {
		t.Fatalf("ShowDeparted = true, want false")
	}
	_, options = busQueryArgs([]string{"东区", "西区", "已发车"}, now)
	if !options.ShowDeparted {
		t.Fatalf("ShowDeparted = false, want true for bare 已发车")
	}
	_, options = busQueryArgs([]string{"东区", "西区"}, now)
	if options.ShowDeparted {
		t.Fatalf("ShowDeparted = true, want false by default")
	}
}

func TestBusQueryArgsTreatsAlAsAllAlias(t *testing.T) {
	args, options := busQueryArgs([]string{"al", "已发车", "开"}, time.Now())
	if len(args) != 0 {
		t.Fatalf("args = %#v, want empty route args for all alias", args)
	}
	if !options.ShowDeparted {
		t.Fatalf("ShowDeparted = false, want true")
	}
	if options.ExplicitRoute {
		t.Fatalf("ExplicitRoute = true, want false for all alias")
	}
	if !options.ShowAll {
		t.Fatalf("ShowAll = false, want true for all alias")
	}
}

func TestBusNetworkForModelDropsTheFullTimetable(t *testing.T) {
	data := map[string]any{
		"trips":    []any{map[string]any{"routeId": 1}},
		"routes":   []any{map[string]any{"id": 1}},
		"campuses": []any{map[string]any{"id": 1}},
		"version":  map[string]any{"id": 7},
	}
	slim := busNetworkForModel(data)
	if _, present := slim["trips"]; present {
		t.Fatal("the full timetable must not reach the model payload")
	}
	if slim["routes"] == nil || slim["campuses"] == nil || slim["version"] == nil {
		t.Fatalf("route, campus and version context must survive: %#v", slim)
	}
	// The same network value is still handed to the text and image formatters,
	// so slimming the model payload must not reach back into the caller's map.
	if data["trips"] == nil {
		t.Fatal("the caller's network data was mutated")
	}
	if busNetworkForModel(nil) != nil {
		t.Fatal("a nil network must stay nil")
	}
}

func TestBusEstimateAtIntermediateStop(t *testing.T) {
	// Saturday trip 7082, plus a return service that leaves first.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/catalog/bus/calendar" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"trips":[
		  {"routeId":8,"dayType":"saturday","departureMinutes":770,"stopTimes":[
		    {"campusName":"东区","time":"12:50","minutesSinceMidnight":770},
		    {"campusName":"西区","time":"13:00","minutesSinceMidnight":780},
		    {"campusName":"先研院","time":null,"minutesSinceMidnight":null,"isPassThrough":true},
		    {"campusName":"高新","time":"13:40","minutesSinceMidnight":820}]},
		  {"routeId":7,"dayType":"saturday","departureMinutes":480,"stopTimes":[
		    {"campusName":"高新","time":"08:00","minutesSinceMidnight":480},
		    {"campusName":"先研院","time":"08:05","minutesSinceMidnight":485}]}
		]}`))
	}))
	defer server.Close()
	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	for _, tc := range []struct {
		at   string
		live bool
	}{
		{"2026-12-12T00:00:00Z", true},
		{"2026-12-12T13:20:00+08:00", true},
		{"2026-12-12T13:20:00.001+08:00", false},
	} {
		t.Run(tc.at, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			r := handler.busResponseAt(t.Context(), store.Identity{ConversationType: "group"}, []string{"先研院", "高新"}, now)
			if r.Image == nil || !strings.Contains(r.Image.RichText, "| 13:00 | 约13:20 | 13:40 |") {
				t.Fatalf("missing marked stop estimate in %+v", r.Image)
			}
			items := r.Data.(map[string]any)["items"].([]map[string]any)
			if len(items) != 2 {
				t.Fatalf("expected both directions, got %d items", len(items))
			}
			for _, item := range items {
				want := item["route_id"] == "8" && tc.live
				if item["highlight"] != want || (item["boarding_estimated"] == true) != want ||
					(item["boarding_time"] == "13:20") != want {
					t.Errorf("incorrect boarding hint %+v", item)
				}
				if item["route_id"] == "8" {
					stop := item["stops"].([]map[string]string)[2]
					if stop["time"] != "" || stop["estimated_time"] != "13:20" {
						t.Errorf("lost raw time or estimate %+v", stop)
					}
				}
			}
		})
	}
}

func TestBusStopEstimateNeedsPublishedBounds(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after any
		passThrough   bool
		want          string
	}{
		{"two gaps share nearest bounds", 420, 425, true, "约07:03"},
		{"one side missing", nil, 425, true, ""},
		{"crosses midnight", 1430, 10, true, ""},
		{"legacy blank", 420, 425, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trip := map[string]any{"stopTimes": []any{
				map[string]any{"campusName": "东区", "minutesSinceMidnight": tc.before},
				map[string]any{"campusName": "西区", "isPassThrough": tc.passThrough},
				map[string]any{"campusName": "先研院", "isPassThrough": tc.passThrough},
				map[string]any{"campusName": "高新", "minutesSinceMidnight": tc.after},
			}}
			stops := busStops(trip, nil, "", "")
			for _, stop := range stops[1:3] {
				if stop.Time != "" || stop.displayTime() != tc.want {
					t.Errorf("raw %q, shown %q, want %q", stop.Time, stop.displayTime(), tc.want)
				}
			}
		})
	}
}

func TestBusCardBoardingDirectionAndDate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/bus/calendar" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{
			"routes":[
				{"id":1,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"西区"}},{"campus":{"nameCn":"高新区"}}]},
				{"id":2,"stops":[{"campus":{"nameCn":"高新区"}},{"campus":{"nameCn":"西区"}},{"campus":{"nameCn":"东区"}}]}
			],
			"trips":[
				{"routeId":1,"dayType":"weekday","departureTime":"06:50","departureMinutes":410,"stopTimes":[
					{"campusName":"东区","time":"06:50"},{"campusName":"西区","time":"07:00"},{"campusName":"高新区","time":"07:40"}]},
				{"routeId":2,"dayType":"weekday","departureTime":"06:57","departureMinutes":417,"stopTimes":[
					{"campusName":"高新区","time":"06:57"},{"campusName":"西区","time":"07:25"},{"campusName":"东区","time":"07:36"}]}
			]
		}`))
	}))
	defer server.Close()

	ident := testIdentity()
	handler := testAuthedHandler(t, server, ident)
	now := time.Date(2026, 12, 13, 22, 55, 0, 0, time.UTC)
	for _, tc := range []struct {
		query, routeID, boarding string
	}{
		{"西区 高新区", "1", "07:00"},
		{"从 西区 到 高新", "1", "07:00"},
		{"高新区 西区", "2", "06:57"},
		{"今天 西区 高新", "1", "07:00"},
		{"明天 西区 高新", "", ""},
		{"", "2", "06:57"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			resp := handler.busResponseAt(t.Context(), ident, strings.Fields(tc.query), now)
			if resp.Image == nil || resp.Image.Bus == nil {
				t.Fatalf("missing bus card for %q", tc.query)
			}
			items := resp.Data.(map[string]any)["items"].([]map[string]any)
			if len(items) != 2 {
				t.Fatalf("expected both directions, got %d rows", len(items))
			}
			for _, item := range items {
				want := tc.routeID != "" && item["route_id"] == tc.routeID
				if item["highlight"] != want || (want && item["boarding_time"] != tc.boarding) {
					t.Errorf("wrong selected trip in %#v", item)
				}
			}
		})
	}
}

func TestSavedBusRoutesArePrivate(t *testing.T) {
	for _, args := range [][]string{{"我的路线"}, {"明天", "偏好路线"}, {"preferred"}} {
		inv, ok := NewInvocation(CapabilityBus, args)
		if !ok || inv.Policy().DataScope != DataScopeUserPrivate || inv.Policy().Effect != EffectRead {
			t.Errorf("saved route args %v must resolve to a private read", args)
		}
		if _, ok := ParsePublicFollowUp(inv, "周日呢"); ok {
			t.Errorf("private route %v accepted as a public follow-up", args)
		}
	}
}

func TestBusCardLabelsDirectionsPerServiceDate(t *testing.T) {
	// The requested stops can be in the middle of the route. The earlier
	// opposite departure must not become the user's next bus.
	fromWest := busItem{RouteID: "1", Stops: []busStop{
		{Name: "东区", Time: "09:50"}, {Name: "西区", Time: "10:00"}, {Name: "高新区", Time: "10:25"},
	}}
	fromGaoxin := busItem{RouteID: "2", Stops: []busStop{
		{Name: "高新区", Time: "10:10"}, {Name: "西区", Time: "10:35"}, {Name: "东区", Time: "10:45"},
	}}
	request := responses.BusSchedule{From: "高新区", To: "西区", ServiceDate: "2026-12-20"}
	now := time.Date(2026, 12, 20, 9, 55, 0, 0, lifedata.ChinaLocation())
	for _, tc := range []struct {
		name  string
		items []busItem
		want  []string
	}{
		{"both", []busItem{fromWest, fromGaoxin}, []string{"## 去程 · 高新区 → 西区", "| 10:10 | 10:35 | 10:45 | ✨ |", "## 返程 · 西区 → 高新区", "| 09:50 | 10:00 | 10:25 |"}},
		{"only reverse", []busItem{fromWest}, []string{"## 仅有反向班次 · 西区 → 高新区", "| 09:50 | 10:00 | 10:25 |"}},
		{"outbound", []busItem{fromGaoxin}, []string{"| 10:10 | 10:35 | 10:45 | ✨ |"}},
		{"empty", nil, []string{"没有查到校车。"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			markNextBusItem(tc.items, request, now)
			card := busImageForSections([]busImageSection{{Items: tc.items}}, request)
			if !reflect.DeepEqual(card.Bus, &request) || !strings.HasPrefix(card.RichText, "# 校车 · 高新区 → 西区\n") {
				t.Fatalf("lost the requested direction: %#v", card)
			}
			if err := responses.ValidateImage(card); err != nil {
				t.Fatal(err)
			}
			expected := strings.Join(tc.want, "\n")
			if strings.Count(card.RichText, "## ") != strings.Count(expected, "## ") ||
				strings.Count(card.RichText, "✨") != strings.Count(expected, "✨") {
				t.Fatalf("unexpected headings or live departures: %s", card.RichText)
			}
			rest := card.RichText
			for _, want := range tc.want {
				var ok bool
				_, rest, ok = strings.Cut(rest, want)
				if !ok {
					t.Fatalf("missing or out-of-order %q: %s", want, card.RichText)
				}
			}
		})
	}

	request.ServiceDate = ""
	card := busImageForSections([]busImageSection{
		{Label: "周六", Items: []busItem{fromWest, fromGaoxin}},
		{Label: "周日", Items: []busItem{fromWest}},
		{Label: "周一"},
	}, request)
	if len(card.Bus.SectionStarts) != 0 {
		t.Fatal("two single tables should share a row")
	}
	for _, heading := range []string{"周六 · 去程", "周六 · 返程", "周日 · 仅有反向班次", "周一\n\n| 状态 |"} {
		if !strings.Contains(card.RichText, "## "+heading+"\n") {
			t.Errorf("missing %q in %s", heading, card.RichText)
		}
	}

	for _, first := range []busImageSection{
		{Label: "周六", EmptyMessage: "停运"},
		{Label: "周六", Items: []busItem{fromWest}},
	} {
		card := busImageForSections([]busImageSection{
			first, {Label: "周日", Items: []busItem{fromWest, fromGaoxin}},
		}, request)
		if !slices.Equal(card.Bus.SectionStarts, []int{1}) {
			t.Fatalf("Sunday's pair must start a new row after Saturday: %+v", card.Bus)
		}
	}
}

func TestBusCardPairsOppositeRoutes(t *testing.T) {
	trip := func(id, route string) busItem {
		item := busItem{RouteID: id}
		for _, stop := range strings.Fields(route) {
			item.Stops = append(item.Stops, busStop{Name: stop, Time: "08:00"})
		}
		return item
	}
	for _, tc := range []struct {
		name    string
		request responses.BusSchedule
		items   []busItem
		want    []string
	}{
		{
			name: "south routes in the full timetable",
			items: []busItem{
				trip("3", "东区 南区"), trip("5", "西区 北区 南区"),
				trip("4", "南区 东区"), trip("6", "南区 北区 西区"),
			},
			want: []string{"东区 南区", "南区 东区", "西区 北区 南区", "南区 北区 西区"},
		},
		{
			name:    "requested direction at an intermediate stop goes on the left",
			request: responses.BusSchedule{From: "西区", To: "东区"},
			items: []busItem{
				trip("1", "东区 北区 西区"), trip("2", "西区 北区 东区"),
				trip("7", "高新区 先研院 西区 东区"), trip("8", "东区 西区 先研院 高新区"),
			},
			want: []string{"高新区 先研院 西区 东区", "东区 西区 先研院 高新区", "西区 北区 东区", "东区 北区 西区"},
		},
		{
			name:    "the requested segment has different route termini",
			request: responses.BusSchedule{From: "西区", To: "东区"},
			items: []busItem{
				trip("1", "东区 北区 西区"), trip("7", "高新区 先研院 西区 东区"),
			},
			want: []string{"高新区 先研院 西区 东区", "东区 北区 西区"},
		},
		{
			name: "reserve exact matches before asymmetric returns and one-way routes",
			items: []busItem{
				trip("a", "东区 西区"), trip("b", "东区 北区 西区"),
				trip("c", "西区 北区 东区"), trip("d", "西区 中区 东区"),
				trip("e", "东区 西区 高新区"),
			},
			want: []string{"东区 北区 西区", "西区 北区 东区", "东区 西区", "西区 中区 东区", "东区 西区 高新区"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card := busImageForSections([]busImageSection{{Items: tc.items}}, tc.request)
			if card.AltText != card.RichText || strings.Count(card.RichText, "\n| 08:00") != len(tc.items) {
				t.Fatalf("unexpected trips or alternative text: %s", card.RichText)
			}
			rest := strings.ReplaceAll(card.RichText, "**", "")
			for i, stops := range tc.want {
				header := "| " + strings.ReplaceAll(stops, " ", " | ") + " |"
				if tc.request.From != "" {
					from, to := tc.request.From, tc.request.To
					if i%2 == 0 {
						header = "## 去程 · " + from + " → " + to + "\n\n" + header
					} else {
						header = "## 返程 · " + to + " → " + from + "\n\n" + header
					}
				}
				var ok bool
				_, rest, ok = strings.Cut(rest, header)
				if !ok {
					t.Fatalf("missing or out-of-order %q in %s", header, card.RichText)
				}
			}
		})
	}
}
