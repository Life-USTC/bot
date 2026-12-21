package commands

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestBusCalendarWeekendQueriesEachShanghaiDate(t *testing.T) {
	const routes = `[{"id":5,"stops":[{"campus":{"nameCn":"东区"}},{"campus":{"nameCn":"西区"}}]}]`
	var calls atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/catalog/bus/calendar" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		calls.Add(1)
		switch r.URL.Query().Get("serviceDate") {
		case "2026-12-19":
			_, _ = fmt.Fprintf(w, `{"routes":%s,"service":{"date":"2026-12-19","status":"scheduled","season":"term","kind":"makeup","tables":[]},
   "trips":[{"routeId":5,"dayType":"saturday","departureMinutes":480,"departureTime":"08:00",
    "serviceInfo":{"extra":true,"title":"研考加班车","via":"经科花西苑北门","boarding":"体育馆乘车"},
    "stopTimes":[{"campusName":"东区","time":"08:00","minutesSinceMidnight":480},
                 {"campusName":"西区","time":"08:20","minutesSinceMidnight":500,"estimated":true}]}]}`, routes)
		case "2026-12-20":
			_, _ = fmt.Fprintf(w, `{"routes":%s,"service":{"date":"2026-12-20","status":"scheduled","kind":"holiday","tables":[{"pattern":"off","routeIds":[5]}]},"trips":[]}`, routes)
		default:
			t.Errorf("unexpected date %s", r.URL)
			http.Error(w, "bad date", http.StatusBadRequest)
		}
	}))
	defer stub.Close()
	h := Handler{Life: life.NewClient(stub.URL, stub.Client())}
	// Already Saturday in Shanghai.
	now := time.Date(2026, 12, 18, 16, 3, 0, 0, time.UTC)
	resp := h.busResponseAt(t.Context(), store.Identity{ConversationType: "group"}, []string{"周末", "东区", "西区"}, now)
	if calls.Load() != 2 || resp.Image == nil {
		t.Fatalf("calls=%d reply=%+v", calls.Load(), resp)
	}
	text := resp.Image.RichText
	for _, part := range []string{"2026-12-19", "调休上班", "研考加班车", "经科花西苑北门", "体育馆乘车", "约08:20", "2026-12-20", "节假日", "所选线路当天停运"} {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q in %s", part, text)
		}
	}
	sections := resp.Data.(map[string]any)["sections"].([]map[string]any)
	if len(sections) != 2 || len(sections[0]["items"].([]map[string]any)) != 1 || len(sections[1]["items"].([]map[string]any)) != 0 || sections[1]["status"] == nil {
		t.Fatalf("cross-date results %#v", sections)
	}
}

func TestBusCalendarDateSelectorsAndUnpublishedDays(t *testing.T) {
	now := time.Date(2027, 1, 17, 16, 2, 0, 0, time.UTC)
	for _, tc := range []struct{ selector, date string }{{"", "2027-01-18"}, {"周一", "2027-01-18"}, {"周二", "2027-01-19"}, {"明天", "2027-01-19"}, {"工作日", ""}} {
		t.Run("selector-"+tc.selector, func(t *testing.T) {
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/catalog/bus/calendar" || r.URL.Query().Get("serviceDate") != tc.date || (tc.date == "" && r.URL.Query().Has("serviceDate")) {
					t.Errorf("bad service date %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.date == "" {
					_, _ = io.WriteString(w, busPreferenceTestData)
					return
				}
				_, _ = fmt.Fprintf(w, `{"service":{"date":%q,"status":"unpublished","tables":[]},"routes":[],"trips":[]}`, tc.date)
			}))
			defer stub.Close()
			h := Handler{Life: life.NewClient(stub.URL, stub.Client())}
			resp := h.busResponseAt(t.Context(), store.Identity{ConversationType: "group"}, strings.Fields(tc.selector+" 东区 西区"), now)
			if resp.Image == nil {
				t.Fatalf("unexpected failure %+v", resp)
			}
			text := resp.Image.RichText
			if tc.date == "" {
				if !strings.Contains(text, "23:00") || strings.Contains(text, "尚未公布") {
					t.Errorf("preview: %s", text)
				}
			} else if !strings.Contains(text, tc.date) || !strings.Contains(text, "尚未公布") || strings.Contains(text, "停运") || strings.Contains(text, "23:00") {
				t.Errorf("unpublished: %s", text)
			}
		})
	}
}

func TestBusCalendarNewBoardingStops(t *testing.T) {
	for text, want := range map[string][]string{
		"明天高新南门到东区校车":   {"明天", "高新南门", "东区"},
		"校车东区到高新校区南门":   {"东区", "高新南门"},
		"校车国金院到东区":      {"国金院", "东区"},
		"国际金融研究院到高新区校车": {"国金院", "高新区"},
	} {
		if args := busArgsFromText(text); !slices.Equal(args, want) {
			t.Errorf("busArgsFromText(%q)=%v want %v", text, args, want)
		}
	}
}

func TestNextBusCalendarIncludesOperatingNotes(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"extra", `{"timeZone":"Asia/Shanghai","service":{"date":"2026-12-20","season":"term","status":"scheduled"},"nextDeparture":{"serviceDate":"2026-12-20","departureTime":"18:00","arrivalTime":null,"serviceInfo":{"extra":true,"title":"研考加班车","boarding":"师生活动中心南侧"}}}`, []string{"18:00", "到站 未公布", "研考加班车", "师生活动中心南侧"}},
		{"unpublished", `{"timeZone":"Asia/Shanghai","service":{"date":"2027-01-18","status":"unpublished"},"nextDeparture":null}`, []string{"2027-01-18", "尚未公布"}},
		{"next day", `{"timeZone":"Asia/Shanghai","service":{"date":"2026-12-20","status":"suspended"},"nextService":{"date":"2026-12-21","season":"term","status":"scheduled"},"nextDeparture":{"serviceDate":"2026-12-21","departureTime":"07:20","serviceInfo":{"added":true,"boarding":"南门"}}}`, []string{"2026-12-20 停运", "2026-12-21 · 学期中", "07:20", "新增班次", "南门"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/catalog/bus/calendar/next" {
					t.Errorf("unexpected %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer stub.Close()
			h := Handler{Life: life.NewClient(stub.URL, stub.Client())}
			resp := h.nextBusDepartureResponse(t.Context(), busRouteQuery{From: "西区", To: "高新区"}, 2, 6, time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC))
			if resp.Image == nil {
				t.Fatalf("unexpected result %+v", resp)
			}
			for _, want := range tc.want {
				if !strings.Contains(resp.Image.RichText, want) {
					t.Errorf("missing %q in %s", want, resp.Image.RichText)
				}
			}
		})
	}
}

func TestBusServiceInformationScopedByDate(t *testing.T) {
	notice := map[string]any{"title": "常规", "via": "东区"}
	extra := map[string]any{"title": "加班车", "boarding": "北门"}
	sections := busImageSectionsData([]busImageSection{
		{Items: []busItem{{Info: notice}, {Info: map[string]any{"via": "东区", "title": "常规"}}, {Info: extra}, {}}},
		{Items: []busItem{{Info: extra}}},
	}, nil)
	for i, section := range sections {
		info := section["service_info_by_id"].(map[string]map[string]any)
		rows := section["items"].([]map[string]any)
		if len(info) != 2-i {
			t.Fatal("duplicated service notice")
		}
		for j, row := range rows {
			if j == 3 {
				if row["service_info_id"] != nil {
					t.Fatal("invented notice")
				}
				continue
			}
			id := row["service_info_id"].(string)
			if (info[id]["title"] == "加班车") != (i == 1 || j == 2) {
				t.Fatal("wrong trip notice")
			}
		}
	}
}
