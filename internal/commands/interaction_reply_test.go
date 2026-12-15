package commands

import "testing"

func TestInteractionReplyCalendarFormats(t *testing.T) {
	const receipt = "[私有日历订阅链接已发送]"
	tests := []struct {
		name  string
		reply string
		want  string
	}{
		{"standalone WebCal", "日历订阅链接：\nwebcal://calendar.example/sample.ics", receipt},
		{"standalone relative link", "日历订阅链接：\n/feeds/sample.ics", receipt},
		{"inline mixed-case scheme", "写报告\n\n日历订阅链接：HtTpS://calendar.example/sample.ics", "写报告\n\n" + receipt},
		{"ordinary heading in prose", "日历订阅链接：可从设置查看。", "日历订阅链接：可从设置查看。"},
		{"ordinary multiline heading", "设置说明\n日历订阅链接：\n可在设置中查看。", "设置说明\n日历订阅链接：\n可在设置中查看。"},
		{"empty standalone heading", "日历订阅链接：\n", "日历订阅链接：\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := InteractionReply(test.reply); got != test.want {
				t.Errorf("summary = %q, want %q", got, test.want)
			}
		})
	}
}
