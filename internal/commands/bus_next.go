package commands

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/responses"
)

var nextBusScheduleSelectorRE = regexp.MustCompile(busScheduleSelectorRE.String() + `|(?i:\b(?:monday|tuesday|wednesday|thursday|friday)\b)`)

func nextBusWorkday(token string) (time.Weekday, bool) {
	switch token {
	case "周一", "星期一", "礼拜一", "monday":
		return time.Monday, true
	case "周二", "星期二", "礼拜二", "tuesday":
		return time.Tuesday, true
	case "周三", "星期三", "礼拜三", "wednesday":
		return time.Wednesday, true
	case "周四", "星期四", "礼拜四", "thursday":
		return time.Thursday, true
	case "周五", "星期五", "礼拜五", "friday":
		return time.Friday, true
	default:
		return 0, false
	}
}

func nextBusArgsError(args []string, options busQueryOptions) string {
	if len(options.Schedules) > 1 || len(options.Schedules) == 1 && options.Schedules[0].Date.IsZero() {
		return "请为下一班查询指定一个日期，例如：校车 下一班 明天 东区 西区。"
	}
	if options.ShowAll {
		return "请分别查询下一班和完整时刻表。"
	}
	if _, valid := parseNextBusRoute(args); valid || len(args) == 0 && options.UsePreferredRoute {
		return ""
	}
	return "请指定两个不同的站点，例如：校车 下一班 东区 西区。"
}

func parseNextBusRoute(args []string) (busRouteQuery, bool) {
	tokens := copyArgs(args)
	stops := 0
	for i, arg := range tokens {
		if knownCampusName(arg) {
			stops++
			continue
		}
		switch normToken(arg) {
		case "from", "从", "to", "到", "去", "往":
			if i+1 >= len(tokens) || !knownCampusName(tokens[i+1]) {
				return busRouteQuery{}, false
			}
			if normToken(arg) == "去" || normToken(arg) == "往" {
				tokens[i] = "to"
			}
		default:
			return busRouteQuery{}, false
		}
	}
	route := parseBusRouteArgs(tokens)
	return route, stops == 2 && route.From != "" && route.To != "" && route.From != route.To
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

func (h Handler) indexedNextBusStops(ctx context.Context, route busRouteQuery) (int, int, bool) {
	// Give route discovery a short budget so older or slow servers can
	// still serve the same request through the full timetable.
	indexCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	index, err := h.Life.ListBusRoutes(indexCtx, 0, 0)
	if err != nil {
		return 0, 0, false
	}

	stops := make(map[string]int, 2)
	for _, indexedRoute := range lifedata.MapSlice(index["routes"]) {
		for _, stop := range lifedata.MapSlice(indexedRoute["stops"]) {
			campus, _ := stop["campus"].(map[string]any)
			id, ok := lifedata.IntValue(campus["id"])
			if !ok || id <= 0 {
				continue
			}
			for _, name := range []string{route.From, route.To} {
				if !busCampusMatches(campus, name) {
					continue
				}
				if previous := stops[name]; previous != 0 && previous != id {
					return 0, 0, false
				}
				stops[name] = id
			}
		}
	}
	from, to := stops[route.From], stops[route.To]
	return from, to, from != 0 && to != 0 && from != to
}

func (h Handler) nextBusResponse(ctx context.Context, timetable map[string]any, routeArgs []string, at time.Time) Response {
	reply := Response{Kind: "bus"}
	route, valid := parseNextBusRoute(routeArgs)
	if !valid {
		reply.Text = h.invalidInput("请指定两个不同的站点，例如：校车 下一班 东区 西区。")
		return reply
	}
	from, hasFrom := campusIDByName(timetable, route.From)
	to, hasTo := campusIDByName(timetable, route.To)
	if !hasFrom || !hasTo {
		reply.Text = h.notFound("当前时刻表没有匹配的站点。发送「校车」核对站名。")
		return reply
	}
	return h.nextBusDepartureResponse(ctx, route, from, to, at)
}

func (h Handler) nextBusDepartureResponse(ctx context.Context, route busRouteQuery, from, to int, at time.Time) Response {
	reply := Response{Kind: "bus"}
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
	data := map[string]any{
		"operation": "bus_next", "route": []string{route.From, route.To},
		"at_time": at, "timezone": result.TimeZone, "next_departure": trip,
	}
	reply.Data = data
	const title = "下一班校车"
	lines := []string{route.From + " → " + route.To}
	if result.Service != nil {
		data["service"] = result.Service
	}
	if result.NextService != nil {
		data["next_service"] = result.NextService
	}
	if context := busNextContext(result.Service); context != "" && (trip == nil || result.NextService == nil || result.Service.Status != "scheduled") {
		lines = append(lines, context)
	}
	if trip == nil {
		h.markOutcome(CapabilityOutcomeNotFound)
		if result.Service == nil || result.Service.Status == "scheduled" {
			lines = append(lines, "未查到这两个站点之间的下一班校车。")
		}
	} else {
		if context := busNextContext(result.NextService); context != "" {
			lines = append(lines, context)
		}
		lines = append(lines,
			"发车 "+nextBusClock(trip.DepartureTime, trip.DepartureAtMs, trip.ServiceDate.Format(time.DateOnly), trip.DepartureEstimated),
			"到站 "+nextBusClock(trip.ArrivalTime, trip.ArrivalAtMs, "", trip.ArrivalEstimated),
			"北京时间",
		)
		lines = append(lines, busDepartureNotes(trip.ServiceInfo)...)
	}
	body := strings.Join(lines, "\n")
	reply.Image = responses.NewRichTextImage("bus_next", "# "+title+"\n\n"+body, title+"\n"+body)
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
