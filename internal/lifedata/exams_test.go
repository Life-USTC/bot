package lifedata

import (
	"testing"
	"time"
)

func TestExamClockAndRemindersAgree(t *testing.T) {
	exam := map[string]any{"examDate": "2026-12-13T16:00:00Z"}
	for _, tc := range []struct{ input, display, instant string }{
		{"0", "00:00", "2026-12-14T00:00:00+08:00"},
		{"930", "09:30", "2026-12-14T09:30:00+08:00"},
		{"9:30", "09:30", "2026-12-14T09:30:00+08:00"},
		{"24:00", "24:00", "2026-12-15T00:00:00+08:00"},
		{"", "", ""}, {"1260", "", ""}, {"24:01", "", ""}, {"bad", "", ""},
	} {
		if got := PublishedClock(tc.input); got != tc.display {
			t.Errorf("PublishedClock(%q) = %q, want %q", tc.input, got, tc.display)
		}
		at, ok := ExamTime(exam, tc.input)
		if ok != (tc.instant != "") || (ok && at.Format(time.RFC3339) != tc.instant) {
			t.Errorf("ExamTime(%q) = %v, %v, want %q", tc.input, at, ok, tc.instant)
		}
	}
	if _, ok := ExamTime(map[string]any{}, "900"); ok {
		t.Fatal("created a reminder for an undated exam")
	}
}
