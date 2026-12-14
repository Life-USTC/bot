package commands

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
			var timetables, departures atomic.Int32
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
					t.Error("expected a public GET")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/catalog/bus":
					timetables.Add(1)
					_, _ = io.WriteString(w, `{"campuses":[{"id":1,"nameCn":"东区"},{"id":2,"nameCn":"西区"},{"id":6,"nameCn":"高新"}]}`)
				case "/api/catalog/bus/next":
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
			if timetables.Load() != 1 || departures.Load() != 1 {
				t.Fatalf("got %d timetable and %d departure requests", timetables.Load(), departures.Load())
			}
		})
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
