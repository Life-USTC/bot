package lifedata

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/textutil"
)

// ExamTime combines the API's exam day with a local HHMM or HH:MM clock.
func ExamTime(exam map[string]any, clock string) (time.Time, bool) {
	day, ok := ParseAPITime(FirstString(exam, "examDate", "date"))
	if !ok {
		return time.Time{}, false
	}
	hhmm, ok := parsePublishedClock(clock)
	if !ok {
		return time.Time{}, false
	}
	loc := ChinaLocation()
	day = day.In(loc)
	return time.Date(day.Year(), day.Month(), day.Day(), hhmm/100, hhmm%100, 0, 0, loc), true
}

// PublishedClock formats a published clock, leaving missing or invalid times empty.
func PublishedClock(value string) string {
	hhmm, ok := parsePublishedClock(value)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", hhmm/100, hhmm%100)
}

func parsePublishedClock(clock string) (int, bool) {
	clock = textutil.PlainDigits(strings.TrimSpace(clock))
	if clock == "" {
		return 0, false
	}
	if clock == "24:00" {
		clock = "2400"
	}
	if strings.Contains(clock, ":") {
		parsed, err := time.Parse("15:04", clock)
		if err != nil {
			return 0, false
		}
		return parsed.Hour()*100 + parsed.Minute(), true
	}
	hhmm, err := strconv.Atoi(clock)
	if err != nil || hhmm < 0 || hhmm > 2400 || hhmm%100 >= 60 {
		return 0, false
	}
	return hhmm, true
}
