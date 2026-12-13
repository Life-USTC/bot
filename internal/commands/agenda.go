package commands

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

const agendaCalendarLinkProbability = 1.0 / 16

var agendaRandFloat = rand.Float64

func (h Handler) agenda(ctx context.Context, ident store.Identity, args []string) string {
	date, ok := agendaDate(args, chinaNow())
	if !ok {
		return h.invalidInput("日期格式看不懂，试试：日程 / 日程 明天 / 日程 9-20 / 日程 2026-09-20")
	}
	token, ok := h.accessToken(ctx, ident)
	if !ok {
		return h.loginRequired()
	}
	dateString := date.In(lifedata.ChinaLocation()).Format("2006-01-02")
	events, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) ([]life.PersonalCalendarEvent, error) {
		return h.Life.ListAllPersonalCalendarEvents(ctx, token, dateString, dateString)
	})
	if err != nil {
		return h.commandError("日程查不到：", err)
	}
	h.markData(map[string]any{"operation": "personal_calendar", "date": dateString, "events": events})
	reply := formatAgenda(date, events)
	if len(events) > 0 && agendaRandFloat() < agendaCalendarLinkProbability {
		if url := h.agendaCalendarURL(ctx, ident); url != "" {
			reply += "\n\n日历订阅链接：" + url
		}
	}
	return reply
}

// agendaCalendarURL 静默取当前用户的 iCalendar 链接；任何失败都不影响主回复。
func (h Handler) agendaCalendarURL(ctx context.Context, ident store.Identity) string {
	token, ok := h.accessToken(ctx, ident)
	if !ok {
		return ""
	}
	data, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) (map[string]any, error) {
		return h.Life.CurrentSubscription(ctx, token)
	})
	if err != nil {
		return ""
	}
	return lifedata.NestedString(data, "subscription", "calendarUrl")
}

func agendaDate(args []string, now time.Time) (time.Time, bool) {
	loc := lifedata.ChinaLocation()
	now = now.In(loc)
	if len(args) == 0 {
		return now, true
	}
	if len(args) != 1 {
		return time.Time{}, false
	}
	switch commandToken(args[0]) {
	case "今天", "今日", "today":
		return now, true
	case "明天", "明日", "tomorrow":
		return now.AddDate(0, 0, 1), true
	case "后天":
		return now.AddDate(0, 0, 2), true
	}
	return parseScheduleDateToken(args[0], now)
}

var agendaGroupOrder = []struct {
	Type       string
	Label      string
	ActionList string
}{
	{Type: "schedule", Label: "课程"},
	{Type: "exam", Label: "考试"},
	{Type: "homework_due", Label: "作业截止", ActionList: "作业 全部"},
	{Type: "todo_due", Label: "待办截止", ActionList: "待办 全部"},
	{Type: "young_event", Label: "第二课堂"},
}

func formatAgenda(date time.Time, events []life.PersonalCalendarEvent) string {
	date = date.In(lifedata.ChinaLocation())
	title := textutil.MonospaceDigits(date.Format(time.DateOnly)) + " 日程："
	if len(events) == 0 {
		return title + "\n暂无安排。"
	}
	grouped := make(map[string][]life.PersonalCalendarEvent, len(agendaGroupOrder))
	var extra []life.PersonalCalendarEvent
	for _, event := range events {
		known := false
		for _, group := range agendaGroupOrder {
			if event.Type == group.Type {
				known = true
				break
			}
		}
		if known {
			grouped[event.Type] = append(grouped[event.Type], event)
		} else {
			extra = append(extra, event)
		}
	}
	lines := []string{title}
	appendGroup := func(label, actionList string, items []life.PersonalCalendarEvent) {
		if len(items) == 0 {
			return
		}
		lines = append(lines, "", fmt.Sprintf("%s (%d)：", label, len(items)))
		for i, event := range items {
			detail := formatAgendaEvent(date, event)
			// A day's position can identify a different task in the action list.
			if actionList != "" {
				lines = append(lines, "• "+textutil.MonospaceDigits(detail))
			} else {
				lines = append(lines, formatNumberedLine(i+1, detail))
			}
		}
		if actionList != "" {
			lines = append(lines, "发送「"+actionList+"」核对编号。")
		}
	}
	for _, group := range agendaGroupOrder {
		appendGroup(group.Label, group.ActionList, grouped[group.Type])
	}
	appendGroup("其他", "", extra)
	return strings.Join(lines, "\n")
}

func formatAgendaEvent(day time.Time, event life.PersonalCalendarEvent) string {
	title := textutil.FirstNonEmpty(event.Title, "未命名安排")
	if label := lifedata.SubscriptionKindLabel(event.SubscriptionKind); label != "" {
		title += "（" + label + "）"
	}
	when := agendaTimeRange(day, event)
	if event.Type == "exam" {
		return strings.TrimRight(strings.Join([]string{when, title, event.SectionCode, event.Location}, "\t"), "\t")
	}
	return textutil.JoinNonEmpty(" · ", when+" "+title, event.SectionCode, event.Location)
}

func agendaTimeRange(day time.Time, event life.PersonalCalendarEvent) string {
	start, hasStart := lifedata.ParseAPITime(event.At)
	end, hasEnd := lifedata.ParseAPITime(event.EndsAt)
	start, end = start.In(day.Location()), end.In(day.Location())
	hasStart = hasStart && (event.HasTime == nil || *event.HasTime)
	switch {
	case !hasStart && !hasEnd:
		return "时间待定"
	case !hasStart:
		return "…–" + agendaClock(day, end)
	case !hasEnd && event.Type == "exam":
		return agendaClock(day, start) + "–…"
	case !hasEnd:
		return agendaClock(day, start)
	default:
		startClock, endClock := agendaClock(day, start), agendaClock(day, end)
		if !sameAgendaDay(day, start) && sameAgendaDay(day, end) {
			endClock = "当日 " + endClock
		}
		return startClock + "–" + endClock
	}
}

func sameAgendaDay(a, b time.Time) bool {
	return a.Year() == b.Year() && a.YearDay() == b.YearDay()
}

// A single date query can include an event that started the previous evening.
func agendaClock(day, at time.Time) string {
	switch {
	case sameAgendaDay(day, at):
		return at.Format("15:04")
	case sameAgendaDay(day.AddDate(0, 0, -1), at):
		return "前一天 " + at.Format("15:04")
	case sameAgendaDay(day.AddDate(0, 0, 1), at):
		return "次日 " + at.Format("15:04")
	default:
		return at.Format("2006-01-02 15:04")
	}
}
