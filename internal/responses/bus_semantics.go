// Bus semantics: the parts of a shuttle timetable that decide meaning rather
// than pixels — which trip is next, which have already departed, and which
// end of a route a card title names. renderd owns the layout; these answers
// still belong to the bot.

package responses

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/client-core/bus"
)

type busRenderTable struct {
	Header         []string
	HeaderEmphasis []bool
	Rows           []busRenderRow
}

type busRenderRow struct {
	Cells     []string
	Highlight bool
	Departed  bool
}

func busRenderTitle(img *Image) string {
	title := strings.TrimSpace(img.Title)
	title = strings.TrimPrefix(title, "校车 ")
	if title == "校车" || title == "" {
		return "校车"
	}
	return title
}

// BusSchedule keeps the requested boarding direction and Shanghai service date
// with the card, even when a queued message is rendered later. An empty date
// denotes a schedule comparison without a live countdown.
type BusSchedule struct {
	From, To    string
	ServiceDate string
	// Zero-based table indices where another multi-table date begins.
	SectionStarts []int `json:",omitempty"`
}

// LiveMinute is the first departure minute that has not already passed.
func (s BusSchedule) LiveMinute(now time.Time) (int, bool) {
	now = now.In(lifedata.ChinaLocation())
	if s.ServiceDate != now.Format(time.DateOnly) {
		return 0, false
	}
	minute := now.Hour()*60 + now.Minute()
	if now.Second() != 0 || now.Nanosecond() != 0 {
		minute++
	}
	return minute, true
}

// BoardingTime reads the requested stop in the selected direction. Saved
// cards retain explicit estimates, while an empty cell stays unknown.
func (s BusSchedule) BoardingTime(stops, times []string) (bus.StopTime, bool) {
	col := 0
	if s.From != "" {
		col = slices.Index(stops, s.From)
	}
	if col < 0 || col >= len(stops) || col >= len(times) {
		return bus.StopTime{}, false
	}
	if s.To != "" && !slices.Contains(stops[col+1:], s.To) {
		return bus.StopTime{}, false
	}
	value, estimated := strings.CutPrefix(strings.TrimSpace(times[col]), "约")
	minutes, ok := parseBusClock(value)
	return bus.StopTime{Minutes: minutes, Estimated: estimated}, ok
}

func annotateBusRows(tables []busRenderTable, image *Image, now time.Time) (string, string) {
	schedule := image.Bus
	if schedule == nil {
		// Older saved cards carry their endpoints only in the title.
		from, to := parseBusEndpoints(image.Title)
		schedule = &BusSchedule{From: from, To: to, ServiceDate: now.In(lifedata.ChinaLocation()).Format(time.DateOnly)}
	}
	minute, live := schedule.LiveMinute(now)
	var best bus.StopTime
	var next *busRenderRow
	for _, table := range tables {
		for i := range table.Rows {
			row := &table.Rows[i]
			if image.Bus != nil {
				// The command snapshot may be stale by the time of a delivery retry.
				row.Highlight = false
			}
			if !live {
				continue
			}
			departure, ok := schedule.BoardingTime(table.Header, row.Cells)
			if !ok {
				continue
			}
			row.Departed = departure.Minutes < minute
			if !row.Departed && (next == nil || departure.Minutes < best.Minutes) {
				next, best = row, departure
			}
		}
	}
	if next == nil {
		return "", ""
	}
	next.Highlight = true
	local := now.In(lifedata.ChinaLocation())
	return BusClockLabel(best), formatBusWait(best.Minutes - local.Hour()*60 - local.Minute())
}

// BusClockLabel marks estimates in both the timetable and the next-bus hint.
func BusClockLabel(clock bus.StopTime) string {
	value := fmt.Sprintf("%02d:%02d", clock.Minutes/60, clock.Minutes%60)
	if clock.Estimated {
		return "约" + value
	}
	return value
}

func formatBusWait(minutes int) string {
	if minutes <= 0 {
		return "现在"
	}
	return strconv.Itoa(minutes) + " 分钟"
}

func parseBusClock(value string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) != 2 || len(parts[0]) == 0 || len(parts[1]) == 0 {
		return 0, false
	}
	hour, ok := parseTwoDigitNumber(parts[0])
	if !ok {
		return 0, false
	}
	minute, ok := parseTwoDigitNumber(parts[1])
	if !ok || hour > 23 || minute > 59 {
		return 0, false
	}
	return hour*60 + minute, true
}

func parseTwoDigitNumber(value string) (int, bool) {
	if len(value) > 2 {
		return 0, false
	}
	out := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, false
		}
		out = out*10 + int(r-'0')
	}
	return out, true
}

func parseBusEndpoints(title string) (string, string) {
	title = strings.TrimSpace(title)
	prefixes := []string{"校车 · ", "校车 ", "校车", "到 "}
	for _, p := range prefixes {
		if strings.HasPrefix(title, p) {
			title = strings.TrimPrefix(title, p)
			break
		}
	}
	if title == "校车" || title == "" {
		return "", ""
	}
	for _, sep := range []string{"→", "-", "到"} {
		if parts := strings.SplitN(title, sep, 2); len(parts) == 2 {
			return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		}
	}
	return title, ""
}

func richDocumentIsBus(doc richDocument) bool {
	title := strings.TrimSpace(doc.Title)
	return title == "校车" || strings.HasPrefix(title, "校车 ")
}
