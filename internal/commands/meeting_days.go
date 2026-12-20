package commands

import (
	"sort"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/textutil"
)

// A range response can contain a weekday without an assigned date. Keep those
// meetings together under the empty key instead of repeating them on every day.
func schedulesByDay(meetings []map[string]any) map[string][]map[string]any {
	days := make(map[string][]map[string]any)
	loc := lifedata.ChinaLocation()
	for _, meeting := range meetings {
		key := ""
		if day, ok := lifedata.ParseAPITime(lifedata.FirstString(meeting, "date")); ok {
			key = day.In(loc).Format(time.DateOnly)
		}
		days[key] = append(days[key], meeting)
	}
	for _, rows := range days {
		lifedata.SortSchedulesByStart(rows)
	}
	return days
}

func meetingWeekday(meeting map[string]any) string {
	if day := lifedata.FirstInt(meeting, "weekday"); day >= 1 && day <= 7 {
		return weeklyScheduleDayLabels[day%7]
	}
	return ""
}

func meetingDetails(meeting map[string]any) string {
	start := lifedata.PublishedClock(lifedata.FirstString(meeting, "startTime"))
	end := lifedata.PublishedClock(lifedata.FirstString(meeting, "endTime"))
	place := textutil.MonospaceASCII(lifedata.SchedulePlaceLabel(meeting))
	return textutil.JoinNonEmpty(" · ", publishedTimeRange(start, end), place)
}

func sectionMeetingLines(rows []map[string]any) ([]string, []map[string]any) {
	if len(rows) == 0 {
		return nil, rows
	}
	days := schedulesByDay(rows)
	keys := make([]string, 0, len(days))
	for key := range days {
		if key != "" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	if days[""] != nil {
		keys = append(keys, "")
	}
	title := lifedata.ScheduleCourseLabel(rows[0])
	if code := lifedata.NestedString(rows[0], "section", "code"); code != "" && code != title {
		title = textutil.JoinNonEmpty(" · ", title, code)
	}
	lines := make([]string, 0, len(rows)+len(keys)+1)
	if title != "" {
		lines = append(lines, title)
	}
	ordered := make([]map[string]any, 0, len(rows))
	for _, key := range keys {
		label := "日期待定"
		if key != "" {
			day, _ := time.Parse(time.DateOnly, key)
			label = key + " " + lifedata.ChineseWeekday(day)
		}
		lines = append(lines, "", label)
		for _, meeting := range days[key] {
			details := meetingDetails(meeting)
			if key == "" {
				details = textutil.JoinNonEmpty(" · ", meetingWeekday(meeting), details)
			}
			lines = append(lines, details)
			ordered = append(ordered, meeting)
		}
	}
	return lines, ordered
}
