package commands

import (
	"context"
	"strconv"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

const (
	nextClassDays = 8
	// The endpoint orders by date, start time and ID. Read a short prefix
	// instead of downloading every meeting and its section for the whole week.
	nextClassLimit = 8
)

func (h Handler) nextClass(ctx context.Context, ident store.Identity) string {
	return h.nextClassAt(ctx, ident, chinaNow())
}

func (h Handler) nextClassAt(ctx context.Context, ident store.Identity, now time.Time) string {
	token, authErr := h.accessToken(ctx, ident)
	if authErr != nil {
		return h.loginFailure(authErr)
	}
	now = now.In(lifedata.ChinaLocation())
	from, _ := lifedata.DayRFC3339Range(now)
	_, to := lifedata.DayRFC3339Range(now.AddDate(0, 0, nextClassDays-1))
	query := life.SubscribedScheduleQuery(from, to)
	query.Set("limit", strconv.Itoa(nextClassLimit))
	rows, token, err := h.readSubscribedMeetings(ctx, ident, token, query)
	if err != nil && !subscribedSchedulesFallbackError(err) {
		return h.commandError("下一节课查不到：", err)
	}
	meeting, start, complete := nextMeeting(rows, now)
	if err != nil || !complete {
		// Older servers omit dates or the entire subscribed schedules route.
		// A full prefix of past meetings also needs a wider search.
		meeting, start, err = h.nextMeetingByDay(ctx, ident, token, now, err != nil)
		if err != nil {
			return h.commandError("下一节课查不到：", err)
		}
	} else if meeting != nil {
		h.annotatePersonalKinds(ctx, ident, token, []map[string]any{meeting})
	}
	if meeting == nil {
		h.markData(map[string]any{
			"operation": "next_class", "from": now.Format(time.RFC3339), "days_checked": nextClassDays, "schedule": nil,
		})
		return h.notFound("接下来一周没查到课。")
	}
	day := start.Format(time.DateOnly)
	prefix := "下一节课："
	if day == now.AddDate(0, 0, 1).Format(time.DateOnly) {
		prefix = "明天下一节："
	} else if day != now.Format(time.DateOnly) {
		prefix = textutil.MonospaceDigits(start.Format("01-02")) + " 下一节："
	}
	h.markData(map[string]any{
		"operation": "next_class", "date": day, "schedule": compactSchedule(meeting),
	})
	return prefix + "\n" + formatSchedule(meeting)
}

func nextMeeting(rows []map[string]any, now time.Time) (meeting map[string]any, start time.Time, complete bool) {
	year, month, day := now.Date()
	end := time.Date(year, month, day+nextClassDays, 0, 0, 0, 0, now.Location())
	for _, row := range rows {
		date, ok := lifedata.ParseAPITime(lifedata.FirstString(row, "date"))
		if !ok {
			return nil, time.Time{}, false
		}
		candidate := lifedata.ScheduleStartTime(row, date.In(now.Location()), now.Location())
		if candidate.Before(now) || !candidate.Before(end) {
			continue
		}
		if meeting == nil || candidate.Before(start) {
			meeting, start = row, candidate
		}
	}
	return meeting, start, meeting != nil || len(rows) < nextClassLimit
}

func (h Handler) nextMeetingByDay(ctx context.Context, ident store.Identity, token string, now time.Time, useSections bool) (map[string]any, time.Time, error) {
	fetch := h.schedulesForDay
	if useSections {
		fetch = h.schedulesForDayBySections
	}
	for offset := 0; offset < nextClassDays; offset++ {
		day := now.AddDate(0, 0, offset)
		rows, refreshed, err := fetch(ctx, ident, token, day)
		token = refreshed
		if err != nil {
			return nil, time.Time{}, err
		}
		for _, row := range rows {
			start := lifedata.ScheduleStartTime(row, day, now.Location())
			if !start.IsZero() && !start.Before(now) {
				return row, start, nil
			}
		}
	}
	return nil, time.Time{}, nil
}
