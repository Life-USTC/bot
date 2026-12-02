package lifedata

import (
	"strconv"
	"strings"
	"time"
)

// ExamTime combines the API's exam day with a local HHMM or HH:MM clock.
func ExamTime(exam map[string]any, clock string) (time.Time, bool) {
	day, ok := ParseAPITime(FirstString(exam, "examDate", "date"))
	if !ok {
		return time.Time{}, false
	}
	clock = strings.TrimSpace(clock)
	if clock == "24:00" {
		clock = "2400"
	}
	if strings.Contains(clock, ":") {
		parsed, err := time.Parse("15:04", clock)
		if err != nil {
			return time.Time{}, false
		}
		clock = parsed.Format("1504")
	}
	hhmm, err := strconv.Atoi(clock)
	if err != nil || hhmm < 0 || hhmm > 2400 || hhmm%100 >= 60 {
		return time.Time{}, false
	}
	day = day.In(ChinaLocation())
	return time.Date(day.Year(), day.Month(), day.Day(), hhmm/100, hhmm%100, 0, 0, ChinaLocation()), true
}
