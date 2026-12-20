package life

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestBusCalendarCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name         string
		code         int
		wantFallback bool
		wantErr      bool
	}{
		{"legacy API", 404, true, false},
		{"wrong date", 200, false, true},
		{"outage", 503, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fallback atomic.Int32
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/catalog/bus/calendar", "/api/catalog/bus/calendar/next":
					w.WriteHeader(tc.code)
					_, _ = io.WriteString(w, `{"service":{"date":"2026-12-20"}}`)
				case "/api/catalog/bus":
					fallback.Add(1)
					_, _ = io.WriteString(w, `{"locale":"zh","trips":[]}`)
				case "/api/catalog/bus/next":
					fallback.Add(1)
					if r.URL.Query().Get("originCampusId") != "1" || r.URL.Query().Get("destinationCampusId") != "6" || r.URL.Query().Get("atTime") != "2026-12-21T00:00:00Z" {
						t.Errorf("legacy departure request %s", r.URL)
					}
					_, _ = io.WriteString(w, `{"timeZone":"Asia/Shanghai","nextDeparture":{"serviceDate":"2026-12-21","departureTime":"07:20"}}`)
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}))
			defer stub.Close()
			c := NewClient(stub.URL, stub.Client())
			data, err := c.BusOn(t.Context(), "2026-12-21")
			if (err != nil) != tc.wantErr || tc.wantFallback && data["locale"] != "zh" {
				t.Fatalf("timetable = %v err = %v", data, err)
			}
			if tc.code != 200 {
				next, err := c.NextBusDeparture(t.Context(), 1, 6, time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC))
				if (err != nil) != tc.wantErr || tc.wantFallback && next.NextDeparture == nil {
					t.Errorf("departure = %v err = %v", next, err)
				}
			}
			if tc.wantFallback && fallback.Load() != 2 || !tc.wantFallback && fallback.Load() != 0 {
				t.Errorf("fallback calls %d", fallback.Load())
			}
		})
	}
}
