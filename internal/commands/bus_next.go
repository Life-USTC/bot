package commands

import (
	"context"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/responses"
)

func nextBusArgsError(args []string, options busQueryOptions) string {
	if len(options.Schedules) > 1 || len(options.Schedules) == 1 && options.Schedules[0].Date.IsZero() {
		return "请为下一班查询指定一个日期，例如：校车 下一班 明天 东区 西区。"
	}
	if options.ShowAll {
		return "请分别查询下一班和完整时刻表。"
	}
	count := 0
	for _, arg := range args {
		if knownCampusName(arg) {
			count++
		}
	}
	if count == 2 || count == 0 && options.UsePreferredRoute {
		return ""
	}
	return "请指定两个站点，例如：校车 下一班 东区 西区。"
}

func nextBusQueryTime(options busQueryOptions, now time.Time) time.Time {
	if options.After {
		return options.Now
	}
	if len(options.Schedules) == 1 && !sameCalendarDate(options.Schedules[0].Date, now) {
		return options.Schedules[0].Date
	}
	return now.In(lifedata.ChinaLocation())
}

func (h Handler) nextBusResponse(ctx context.Context, timetable map[string]any, route busRouteQuery, at time.Time) Response {
	reply := Response{Kind: "bus"}
	if route.From == "" || route.To == "" || route.From == route.To {
		reply.Text = h.invalidInput("请指定两个不同的站点，例如：校车 下一班 东区 西区。")
		return reply
	}
	from, hasFrom := campusIDByName(timetable, route.From)
	to, hasTo := campusIDByName(timetable, route.To)
	if !hasFrom || !hasTo {
		reply.Text = h.notFound("当前时刻表没有匹配的站点。发送「校车」核对站名。")
		return reply
	}

	result, err := h.Life.NextBusDeparture(ctx, from, to, at)
	if err != nil {
		reply.Text = h.commandError("下一班校车查不到：", err)
		return reply
	}
	trip := result.NextDeparture
	if !result.TimeZone.Valid() || trip != nil && trip.ServiceDate.IsZero() {
		reply.Text = h.failed("校车服务没有返回有效的班次日期，请稍后再查。")
		return reply
	}
	reply.Data = map[string]any{
		"operation": "bus_next", "route": []string{route.From, route.To},
		"at_time": at, "timezone": result.TimeZone, "next_departure": trip,
	}
	const title = "下一班校车"
	lines := []string{route.From + " → " + route.To}
	if trip == nil {
		h.markOutcome(CapabilityOutcomeNotFound)
		lines = append(lines, "未查到这两个站点之间的下一班校车。")
	} else {
		lines = append(lines,
			"发车 "+nextBusClock(trip.DepartureTime, trip.DepartureAtMs, trip.ServiceDate.Format(time.DateOnly), trip.DepartureEstimated),
			"到站 "+nextBusClock(trip.ArrivalTime, trip.ArrivalAtMs, "", trip.ArrivalEstimated),
			"北京时间",
		)
	}
	richText := "# " + title + "\n\n" + strings.Join(lines, "\n\n")
	reply.Image = responses.NewRichTextImage("bus_next", richText, title+"\n"+strings.Join(lines, "\n"))
	return reply
}

func nextBusClock(clock *string, timestamp *int64, date string, estimated bool) string {
	if clock == nil {
		return "未公布"
	}
	published := lifedata.PublishedClock(*clock)
	if published == "" {
		return "未公布"
	}
	if estimated {
		published = "约 " + published
	}
	if timestamp != nil {
		date = time.UnixMilli(*timestamp).In(lifedata.ChinaLocation()).Format(time.DateOnly)
	}
	if date == "" {
		return published + "（日期未公布）"
	}
	return date + " " + published
}
