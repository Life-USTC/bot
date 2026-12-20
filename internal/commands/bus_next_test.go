package commands

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestNextBusUsesDatedPublicDeparture(t *testing.T) {
	const settledNextTrip = `{"serviceDate":"2026-12-13","departureTime":"23:40","arrivalTime":"00:20","arrivalAtMs":1797178800000,"arrivalEstimated":true}`
	const unknownArrivalTrip = `{"serviceDate":"2026-12-13","departureTime":"06:50","arrivalTime":null,"arrivalAtMs":null}`
	const routeIndex = `{"routes":[{"stops":[{"campus":{"id":1,"nameCn":"东区"}},{"campus":{"id":2,"nameCn":"西区"}}]},{"stops":[{"campus":{"id":2,"nameCn":"西区"}},{"campus":{"id":6,"nameCn":"高新"}}]}]}`
	now := time.Date(2026, 12, 11, 15, 40, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, command, followUp, atTime, from, to, trip string
		want                                            []string
		outcome                                         CapabilityOutcomeStatus
	}{
		{
			"after today's last bus", "东区到西区校车下一班", "", "2026-12-11T23:40:00+08:00", "1", "2", settledNextTrip,
			[]string{"东区 → 西区", "发车 2026-12-13 23:40", "到站 2026-12-14 约 00:20", "北京时间"}, CapabilityOutcomeSuccess,
		},
		{
			"requested date and missing arrival", "校车 下一班 周日 西区 东区", "", "2026-12-13T00:00:00+08:00", "2", "1", unknownArrivalTrip,
			[]string{"西区 → 东区", "发车 2026-12-13 06:50", "到站 未公布"}, CapabilityOutcomeSuccess,
		},
		{
			"no service after a selected time", "bus next 东区 西区 after 23:50", "", "2026-12-11T23:50:00+08:00", "1", "2", "null",
			[]string{"东区 → 西区", "未查到这两个站点之间的下一班校车"}, CapabilityOutcomeNotFound,
		},
		{
			"explicit direction and campus alias", "校车 下一班 从 西区 到 高新", "", "2026-12-11T23:40:00+08:00", "2", "6", unknownArrivalTrip,
			[]string{"西区 → 高新区", "发车 2026-12-13 06:50"}, CapabilityOutcomeSuccess,
		},
		{
			"follow-up retains the direction and next trip", "校车 下一班 今天 往 高新 从 西区", "周日呢", "2026-12-13T00:00:00+08:00", "2", "6", unknownArrivalTrip,
			[]string{"西区 → 高新区", "发车 2026-12-13 06:50"}, CapabilityOutcomeSuccess,
		},
		{
			"natural destination first with 往", "往高新的从西区出发的校车下一班", "", "2026-12-11T23:40:00+08:00", "2", "6", unknownArrivalTrip,
			[]string{"西区 → 高新区"}, CapabilityOutcomeSuccess,
		},
		{
			"natural destination first with 到", "到高新，从西区出发的校车下一班", "", "2026-12-11T23:40:00+08:00", "2", "6", unknownArrivalTrip,
			[]string{"西区 → 高新区"}, CapabilityOutcomeSuccess,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var indexes, departures atomic.Int32
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
					t.Error("expected a public GET")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/catalog/bus/routes":
					indexes.Add(1)
					_, _ = io.WriteString(w, routeIndex)
				case "/api/catalog/bus/calendar/next":
					departures.Add(1)
					query := r.URL.Query()
					if query.Get("originCampusId") != tc.from || query.Get("destinationCampusId") != tc.to ||
						query.Get("atTime") != tc.atTime || query.Get("limit") != "1" {
						t.Errorf("unexpected departure request %s", r.URL)
					}
					_, _ = fmt.Fprintf(w, `{"timeZone":"Asia/Shanghai","nextDeparture":%s}`, tc.trip)
				default:
					t.Errorf("unexpected request %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer stub.Close()
			handler := Handler{Life: life.NewClient(stub.URL, stub.Client()), execution: &capabilityExecutionState{}}
			parsed := handler.parseResult(tc.command)
			if !parsed.Valid() || parsed.Invocation.Policy().DataScope != DataScopePublic {
				t.Fatalf("not a public bus command: %#v", parsed)
			}
			invocation := parsed.Invocation
			if tc.followUp != "" {
				var ok bool
				invocation, ok = ParsePublicFollowUp(invocation, tc.followUp)
				if !ok || invocation.Policy().DataScope != DataScopePublic {
					t.Fatalf("not a public bus follow-up: %#v", invocation)
				}
			}
			group := store.Identity{Platform: "napcat", UserID: "synthetic", ConversationType: "group", ConversationID: "test"}
			outcome := outcomeFromResponse(handler, handler.busResponseAt(t.Context(), group, invocation.Args, now))
			if outcome.Status != tc.outcome || outcome.Response.Image == nil || outcome.Response.Text != "" {
				t.Fatalf("unexpected bus result %#v", outcome)
			}
			if err := responses.ValidateImage(outcome.Response.Image); err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(outcome.Response.Image.AltText, want) {
					t.Errorf("missing %q in %q", want, outcome.Response.Image.AltText)
				}
			}
			if indexes.Load() != 1 || departures.Load() != 1 {
				t.Fatalf("got %d route-index and %d departure requests", indexes.Load(), departures.Load())
			}
		})
	}
}

func TestNextBusNamedWeekdays(t *testing.T) {
	const base = "校车 下一班 东区 西区"
	for _, tc := range []struct {
		name, input, followUp, now, wantAt string
	}{
		{"current weekday", "校车 下一班 星期四 东区 西区", "", "2026-12-31T08:59:00Z", "2026-12-31T16:59:00+08:00"},
		{"immediately past weekday", "校车 下一班 礼拜四 东区 西区", "", "2026-12-31T16:01:00Z", "2027-01-07T00:00:00+08:00"},
		{"year rollover in a quote", base, "周一呢", "2026-12-31T15:59:00Z", "2027-01-04T00:00:00+08:00"},
		{"English date and Chinese stops", "bus next Monday 东区 西区", "", "2026-12-31T15:58:00Z", "2027-01-04T00:00:00+08:00"},
		{"English quote replaces a named date", "校车 下一班 MONDAY 东区 西区", "Tuesday?", "2026-12-31T15:57:00Z", "2027-01-05T00:00:00+08:00"},
		{"natural Chinese date", "周三从东区到西区的校车下一班", "", "2026-12-31T15:56:00Z", "2027-01-06T00:00:00+08:00"},
		{"named date and departure clock", "bus next 周五 east west after 09:10", "", "2026-12-31T15:55:00Z", "2027-01-01T09:10:00+08:00"},
		{"relative day", base + " 明天", "", "2026-12-31T15:54:00Z", "2027-01-01T00:00:00+08:00"},
		{"generic weekday", base + " 工作日", "", "2026-12-31T15:53:00Z", ""},
		{"two named dates", base + " Monday 周二", "", "2026-12-31T15:52:00Z", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			var routeReads, departureReads atomic.Int32
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
					t.Error("expected a public GET")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/catalog/bus/routes":
					routeReads.Add(1)
					_, _ = io.WriteString(w, `{"routes":[{"stops":[{"campus":{"id":1,"nameCn":"东区"}},{"campus":{"id":2,"nameCn":"西区"}}]}]}`)
				case "/api/catalog/bus/calendar/next":
					departureReads.Add(1)
					if tc.wantAt == "" {
						t.Error("invalid date selection reached the departure endpoint")
						http.NotFound(w, r)
						return
					}
					q := r.URL.Query()
					if q.Get("atTime") != tc.wantAt || q.Get("originCampusId") != "1" || q.Get("destinationCampusId") != "2" || q.Get("limit") != "1" {
						t.Errorf("unexpected departure query: %s", q.Encode())
					}
					_, _ = fmt.Fprintf(w, `{"timeZone":"Asia/Shanghai","nextDeparture":{"serviceDate":%q,"departureTime":"17:20","arrivalTime":null}}`, tc.wantAt[:10])
				default:
					t.Errorf("unexpected endpoint: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer stub.Close()
			h := Handler{Life: life.NewClient(stub.URL, stub.Client()), execution: &capabilityExecutionState{}}
			parsed := h.parseResult(tc.input)
			group := store.Identity{Platform: "napcat", UserID: "synthetic", ConversationType: "group", ConversationID: "shuttle-date"}
			input := Input{Identity: group, Text: tc.input, SuppressLog: true}
			if tc.wantAt == "" {
				outcome, handled := h.handleParsedResponse(t.Context(), input, parsed, now)
				if !handled || outcome.Status != CapabilityOutcomeInvalidInput || routeReads.Load() != 0 || departureReads.Load() != 0 {
					t.Fatalf("invalid selection performed a lookup or produced a result: %#v", outcome)
				}
				return
			}
			if !parsed.Valid() || parsed.Invocation.Policy().DataScope != DataScopePublic {
				outcome, _ := h.handleParsedResponse(t.Context(), input, parsed, now)
				t.Logf("user-facing reply: %q", outcome.Response.Text)
				t.Fatalf("not a public bus query: %#v", parsed)
			}
			invocation := parsed.Invocation
			if tc.followUp != "" {
				var ok bool
				invocation, ok = ParsePublicFollowUp(invocation, tc.followUp)
				if !ok || invocation.Policy().DataScope != DataScopePublic {
					t.Fatalf("not a public bus follow-up: %#v", invocation)
				}
			}
			outcome := outcomeFromResponse(h, h.busResponseAt(t.Context(), group, invocation.Args, now))
			if outcome.Status != CapabilityOutcomeSuccess || outcome.Response.Image == nil {
				t.Fatalf("expected a dated next-trip card, got %q (%s)", outcome.Response.Text, outcome.Status)
			}
			if err := responses.ValidateImage(outcome.Response.Image); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(outcome.Response.Image.AltText, "发车 "+tc.wantAt[:10]+" 17:20") || routeReads.Load() != 1 || departureReads.Load() != 1 {
				t.Fatalf("bad dated card or lookup count: %q (%d route reads, %d departure reads)", outcome.Response.Image.AltText, routeReads.Load(), departureReads.Load())
			}
		})
	}
}

func TestNextBusFallsBackFromRouteIndex(t *testing.T) {
	type scenario struct {
		name, origin, destination, index string
		from, to, status                 int
	}
	const eastStop = `{"campus":{"id":11,"namePrimary":"East Campus"}}`
	const westStop = `{"campus":{"id":22,"nameCn":"西区"}}`
	cases := []scenario{
		{"older-server", "东区", "西区", "", 11, 22, http.StatusNotFound},
		{"empty-index", "东区", "西区", `{"routes":[]}`, 11, 22, http.StatusOK},
		{"malformed-index", "东区", "西区", `{"routes":false}`, 11, 22, http.StatusOK},
		{"ambiguous-index", "东区", "西区", `{"routes":[{"stops":[` + eastStop + `,` + westStop + `,{"campus":{"id":55,"nameCn":"东区"}}]}]}`, 11, 22, http.StatusOK},
	}
	for i, absent := range []string{"东区", "西区", "南区", "北区", "中区", "高新区", "先研院", "太湖路园区"} {
		present, stop, presentID := "东区", eastStop, 11
		if absent == present {
			present, stop, presentID = "西区", westStop, 22
		}
		index := `{"routes":[{"stops":[` + stop + `]}]}`
		cases = append(cases,
			scenario{"unserved-origin/" + absent, absent, present, index, 80 + i, presentID, http.StatusOK},
			scenario{"unserved-destination/" + absent, present, absent, index, presentID, 80 + i, http.StatusOK},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				paths = append(paths, r.URL.Path)
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
					t.Error("expected a public GET")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/catalog/bus/routes":
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.index)
				case "/api/catalog/bus":
					_, _ = fmt.Fprintf(w, `{"campuses":[{"id":%d,"nameCn":%q},{"id":%d,"nameCn":%q}]}`, tc.from, tc.origin, tc.to, tc.destination)
				case "/api/catalog/bus/calendar/next":
					query := r.URL.Query()
					if query.Get("originCampusId") != fmt.Sprint(tc.from) || query.Get("destinationCampusId") != fmt.Sprint(tc.to) {
						t.Errorf("expected full timetable IDs in %s", r.URL)
					}
					_, _ = io.WriteString(w, `{"timeZone":"Asia/Shanghai","nextDeparture":null}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			handler := Handler{Life: life.NewClient(server.URL, server.Client()), execution: &capabilityExecutionState{}}
			parsed := handler.parseResult("校车 下一班 " + tc.origin + " " + tc.destination)
			if !parsed.Valid() {
				t.Fatalf("invalid route %#v", parsed)
			}
			outcome := outcomeFromResponse(handler, handler.busResponseAt(t.Context(), store.Identity{}, parsed.Invocation.Args, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)))
			if outcome.Status != CapabilityOutcomeNotFound || outcome.Response.Image == nil ||
				!strings.Contains(outcome.Response.Image.AltText, tc.origin+" → "+tc.destination) {
				t.Fatalf("unexpected result %#v", outcome)
			}
			mu.Lock()
			defer mu.Unlock()
			want := []string{"/api/catalog/bus/routes", "/api/catalog/bus", "/api/catalog/bus/calendar/next"}
			if !slices.Equal(paths, want) {
				t.Fatalf("requests = %v, want %v", paths, want)
			}
		})
	}
}

func TestNextBusRouteIndexCancellationSkipsFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/catalog/bus/routes" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	handler := Handler{Life: life.NewClient(server.URL, server.Client()), execution: &capabilityExecutionState{effect: EffectRead}}
	outcome := outcomeFromResponse(handler, handler.busResponseAt(ctx, store.Identity{}, []string{"下一班", "东区", "西区"}, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)))
	if outcome.Status != CapabilityOutcomeFailed || calls.Load() != 1 || outcome.Response.Image != nil {
		t.Fatalf("requests = %d, outcome = %#v", calls.Load(), outcome)
	}
}

func TestNextBusSavedRouteKeepsPrivatePreferenceLookup(t *testing.T) {
	ident := testIdentity()
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.URL.Path)
		if r.Method != http.MethodGet {
			t.Error("expected a read")
		}
		var token string
		var body string
		switch r.URL.Path {
		case "/api/catalog/bus":
			body = busPreferenceTestData
		case "/api/workspace/bus-preferences":
			token = "Bearer access"
			body = `{"preference":{"preferredOriginCampusId":3,"preferredDestinationCampusId":1,"showDepartedTrips":false}}`
		case "/api/catalog/bus/calendar/next":
			query := r.URL.Query()
			if query.Get("originCampusId") != "3" || query.Get("destinationCampusId") != "1" {
				t.Errorf("expected the saved route, got %s", r.URL.RawQuery)
			}
			body = `{"timeZone":"Asia/Shanghai","nextDeparture":null}`
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != token {
			t.Errorf("wrong authorization scope on %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	handler := testAuthedHandler(t, server, ident)
	response := handler.busResponseAt(t.Context(), ident, []string{"下一班", "我的路线"}, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	if response.Image == nil || !strings.Contains(response.Image.AltText, "南区 → 东区") {
		t.Fatalf("unexpected saved route response %#v", response)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"/api/catalog/bus", "/api/workspace/bus-preferences", "/api/catalog/bus/calendar/next"}
	if !slices.Equal(paths, want) {
		t.Fatalf("requests = %v, want %v", paths, want)
	}
}

func TestNextBusRejectsAnAmbiguousDirection(t *testing.T) {
	for _, input := range []string{
		"校车 下一班 东区 东区",
		"校车 下一班 东区 西区 高新",
		"校车 下一班 从 东区 从 西区",
		"校车 下一班 到 东区 西区 往",
		"到东区到西区校车下一班",
	} {
		parsed := (Handler{}).parseResult(input)
		if parsed.Status != ParseStatusInvalid {
			t.Errorf("%q parsed with status %q", input, parsed.Status)
		}
	}
}
