package commands

import (
	"strings"
	"testing"
)

func TestRainCommandsRequireExplicitOptInAndKeepCampus(t *testing.T) {
	h, p := notificationHandler(t, nil, testIdentity())
	ident := testIdentity()
	for _, tc := range []struct {
		command string
		enabled bool
		campus  string
	}{
		{"通知", false, "ustc-main"}, {"通知 开", false, "ustc-main"}, {"通知 降雨 开 高新", true, "ustc-gaoxin"}, {"通知 降雨 关", false, "ustc-gaoxin"}, {"通知 降雨 开 本部", true, "ustc-main"}, {"通知 关", false, "ustc-main"},
	} {
		reply, handled := h.Handle(t.Context(), Input{Text: tc.command, Identity: ident})
		if !handled || reply == "" {
			t.Fatalf("%s reply=%s", tc.command, reply)
		}
		settings := p.Weather()
		if settings.RainQQ != tc.enabled || string(settings.RainCampus) != tc.campus {
			t.Fatalf("%s: %+v", tc.command, settings)
		}
	}
	checkReminderCommand(t, h, "降雨提醒", "仅站内", "本部", "开降雨提醒")
	for _, raw := range []string{"通知 降雨 开 月球", "通知 降雨 开 高新 本部", "通知 降雨 或许"} {
		if _, ok := h.parse(raw); ok {
			t.Fatalf("invalid input accepted: %s", raw)
		}
	}
	group := ident
	group.ConversationType = "group"
	group.ConversationID = "group"
	reply, _ := h.Handle(t.Context(), Input{Text: "通知 降雨 开 高新", Identity: group})
	if !strings.Contains(reply, "私聊") {
		t.Fatal(reply)
	}
	if settings := p.Weather(); settings.RainQQ || !settings.RainEnabled || settings.RainCampus != "ustc-main" {
		t.Fatalf("group changed setting: %+v", settings)
	}
}
