package commands

import (
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/client-core/server/openapi"
)

func selectionDate(selection busScheduleSelection, now time.Time) string {
	if !selection.Date.IsZero() {
		return selection.Date.In(lifedata.ChinaLocation()).Format(time.DateOnly)
	}
	if selection.ServiceDay != "" {
		return ""
	}
	return now.In(lifedata.ChinaLocation()).Format(time.DateOnly)
}

func busPeriod(season, kind string) string {
	switch kind {
	case "holiday":
		return "节假日"
	case "makeup":
		return "调休上班"
	}
	switch season {
	case "summer":
		return "暑假"
	case "winter":
		return "寒假"
	case "term":
		return "学期中"
	}
	return ""
}

func busCalendarSection(data map[string]any, items []busItem, selection busScheduleSelection, query busRouteQuery) busImageSection {
	service, _ := data["service"].(map[string]any)
	section := busImageSection{Label: busScheduleLabel(selection), Items: items, Service: service}
	if service == nil {
		return section
	}
	if section.Label == "" {
		section.Label = lifedata.FirstString(service, "date")
	}
	if period := busPeriod(lifedata.FirstString(service, "season"), lifedata.FirstString(service, "kind")); period != "" {
		section.Label += " · " + period
	}
	if service["status"] == "unpublished" {
		section.EmptyMessage = "学校尚未公布这一天的班车安排。"
		section.Items = nil
	} else if service["status"] == "suspended" || len(items) == 0 && busRouteSuspended(data, service, query) {
		section.EmptyMessage = "所选线路当天停运。"
		section.Items = nil
	}
	return section
}

func busRouteSuspended(data, service map[string]any, query busRouteQuery) bool {
	off := map[string]bool{}
	for _, table := range lifedata.MapSlice(service["tables"]) {
		if table["pattern"] != "off" {
			continue
		}
		ids, _ := table["routeIds"].([]any)
		for _, v := range ids {
			if id, ok := lifedata.IntValue(v); ok {
				off[strconv.Itoa(id)] = true
			}
		}
	}
	if len(off) == 0 {
		return false
	}
	matched := false
	for id, route := range busRouteMap(data["routes"]) {
		stops := route.StopNames
		if !routeMatches(stops, query.From, query.To) && !routeMatches(stops, query.To, query.From) {
			continue
		}
		if !off[id] {
			return false
		}
		matched = true
	}
	return matched
}

// Keep notes out of the clock columns so retries can still recompute boarding
// times and highlights. Each table covers one route in one direction.
func busGroupLabel(label string, group []busItem) string {
	var notes, added []string
	if label != "" {
		notes = append(notes, label)
	}
	info := group[0].Info
	if info["extra"] == true {
		notes = append(notes, lifedata.FirstString(info, "title"))
	}
	if boarding := lifedata.FirstString(info, "boarding"); boarding != "" {
		notes = append(notes, boarding)
	}
	for _, trip := range group {
		if trip.Info["added"] == true {
			added = append(added, trip.DepartureTime)
		}
		if via := lifedata.FirstString(trip.Info, "via"); via != "" {
			notes = append(notes, trip.DepartureTime+" "+via)
		}
	}
	if len(added) > 0 {
		notes = append(notes, "新增 "+strings.Join(added, "、"))
	}
	return strings.Join(notes, " · ")
}

func busNextContext(service *openapi.BusOperatingServiceSchema) string {
	if service == nil {
		return ""
	}
	date := service.Date.Format(time.DateOnly)
	switch service.Status {
	case "unpublished":
		return date + " 的班车安排尚未公布。"
	case "suspended":
		return date + " 停运。"
	}
	var season, kind string
	if service.Season != nil {
		season = string(*service.Season)
	}
	if service.Kind != nil {
		kind = string(*service.Kind)
	}
	if period := busPeriod(season, kind); period != "" {
		return date + " · " + period
	}
	return ""
}

func busDepartureNotes(info *openapi.BusTripInfoSchema) []string {
	if info == nil {
		return nil
	}
	var notes []string
	if info.Extra {
		notes = append(notes, info.Title)
	} else if info.Added {
		notes = append(notes, "新增班次")
	}
	for _, line := range []*string{info.Via, info.Boarding} {
		if line != nil && *line != "" {
			notes = append(notes, *line)
		}
	}
	return notes
}
