package life

import (
	"strings"
	"testing"

	"github.com/Life-USTC/client-core/server/openapi"
)

func TestCronReceiptsMustPreserveTheSchedule(t *testing.T) {
	expression := "30 8,17 * * MON-FRI"
	want := Reminder{Text: "记录数据", Timezone: "Asia/Shanghai", Frequency: openapi.ScheduledReminderFrequencyCron, CronExpression: &expression}
	saved := want
	saved.Id, saved.Version, saved.TimeOfDay = 42, 1, "08:30"
	if !matchingReminder(saved, want) {
		t.Fatal("expected the platform to supply the first clock")
	}
	for _, expr := range []string{"", "30 8 * * MON-FRI", "30 8,17 * *", "30 8,17 * * MON-FRI\n", strings.Repeat("10,", 100) + "20 8 * * *"} {
		other := saved
		other.CronExpression = &expr
		if matchingReminder(other, want) {
			t.Errorf("accepted mismatched schedule %q", expr)
		}
	}
	missing := saved
	missing.CronExpression = nil
	if validReminder(missing) {
		t.Fatal("a clock alone cannot describe a cron rule")
	}
	weekly := saved
	day := int32(1)
	weekly.Weekday = &day
	if validReminder(weekly) {
		t.Fatal("cron rule has a second weekday")
	}
	daily := saved
	daily.Frequency = openapi.ScheduledReminderFrequencyDaily
	if validReminder(daily) {
		t.Fatal("unexpected cron expression on daily reminder")
	}
	daily.CronExpression = nil
	if !validReminder(daily) || matchingReminder(daily, want) {
		t.Fatal("daily rule substituted for cron")
	}
}
