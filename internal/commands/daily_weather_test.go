package commands

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/weather"
)

func dailyWeatherHandler(t *testing.T) Handler {
	t.Helper()
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return Handler{Store: s}
}

func TestDailyWeatherOptInAndShortReplies(t *testing.T) {
	h := dailyWeatherHandler(t)
	id, ctx := testIdentity(), t.Context()
	for _, tc := range []struct {
		cmd           string
		enabled       bool
		campus, clock string
		rain          bool
	}{
		{"天气提醒", false, weather.Both, "07:00", false},
		{"通知 开", false, weather.Both, "07:00", false},
		{"开本部降雨提醒", false, weather.Both, "07:00", true},
		{"开天气提醒", true, weather.Both, "07:00", true},
		{"开高新天气提醒 ７：３０", true, weather.Gaoxin, "07:30", true},
		{"天气提醒 状态", true, weather.Gaoxin, "07:30", true},
		{"关天气提醒", false, weather.Gaoxin, "07:30", true},
		{"每日天气提醒", false, weather.Gaoxin, "07:30", true},
		{"开启每日天气提醒", true, weather.Gaoxin, "07:30", true},
		{"天气提醒 开 本部", true, weather.Main, "07:30", true},
		{"每天早上6点25分给我推送本部的天气预报", true, weather.Main, "06:25", true},
		{"每天早上7点给我发高新天气", true, weather.Gaoxin, "07:00", true},
		{"每天6点半提醒我本部天气", true, weather.Main, "06:30", true},
		{"开双校区天气提醒 7:00", true, weather.Both, "07:00", true},
		{"通知 天气提醒 开 高新 8:05", true, weather.Gaoxin, "08:05", true},
		{"关降雨提醒", true, weather.Gaoxin, "08:05", false},
		{"通知", true, weather.Gaoxin, "08:05", false},
		{"开高新降雨提醒", true, weather.Gaoxin, "08:05", true},
		{"通知 关", false, weather.Gaoxin, "08:05", false},
		{"通知 开", false, weather.Gaoxin, "08:05", false},
		{"notify weather on main 0:00", true, weather.Main, "00:00", false},
		{"取消天气提醒", false, weather.Main, "00:00", false},
	} {
		out, handled := h.HandleOutcome(ctx, Input{Text: tc.cmd, Identity: id})
		if !handled || out.Status != CapabilityOutcomeSuccess || !strings.Contains(out.Response.Text, "每日天气") {
			t.Fatalf("%q %v %s", tc.cmd, out.Status, out.Response.Text)
		}
		daily, err := h.Store.DailyWeatherSettings(ctx, id)
		if err != nil || daily.Enabled != tc.enabled || daily.Campus != tc.campus || daily.TimeOfDay != tc.clock {
			t.Fatalf("%q settings=%+v, err=%v", tc.cmd, daily, err)
		}
		rain, err := h.Store.RainSettings(ctx, id)
		if err != nil || rain.Enabled != tc.rain {
			t.Fatalf("%q rain=%+v, err=%v", tc.cmd, rain, err)
		}
		if inv, ok := ParseInvocation(tc.cmd); ok && firstArgIs(inv.Args, "weather") {
			if !message.IsBriefStatus(out.Response.Text) || out.Response.Image != nil {
				t.Fatalf("%q should give an inline reply, got %q", tc.cmd, out.Response.Text)
			}
			if tc.enabled && (!strings.Contains(out.Response.Text, weather.Name(tc.campus)) || !strings.Contains(out.Response.Text, tc.clock)) {
				t.Fatalf("%q missing schedule: %q", tc.cmd, out.Response.Text)
			}
			data, err := json.Marshal(out.Response.Data)
			if err != nil || strings.Contains(string(data), "UserID") {
				t.Fatalf("model data: %s %v", data, err)
			}
		}
	}
}

func TestDailyWeatherPrivateAndExplicit(t *testing.T) {
	h := dailyWeatherHandler(t)
	id, ctx := testIdentity(), t.Context()
	group := id
	group.ConversationType = "group"
	group.ConversationID = "101"
	for _, raw := range []string{"天气提醒", "开高新天气提醒 7:30", "每天7点发天气", "通知 天气 开"} {
		out, _ := h.HandleResponse(ctx, Input{Text: raw, Identity: group})
		if !strings.Contains(out.Text, "私聊") {
			t.Fatalf("group %q: %q", raw, out.Text)
		}
	}
	for _, raw := range []string{"帮助", "帮助 天气", "帮助 天气提醒"} {
		out, _ := h.HandleResponse(ctx, Input{Text: raw, Identity: group})
		// The original query is echoed separately, including any typed alias.
		data, err := json.Marshal(out.Data.(map[string]any)["commands"])
		if err != nil || strings.Contains(out.Text+string(data), "天气提醒") || !strings.Contains(out.Text, "高新天气") {
			t.Fatalf("shared %q: %.400s %v", raw, out.Text, err)
		}
		out, _ = h.HandleResponse(ctx, Input{Text: raw, Identity: id})
		if !strings.Contains(out.Text, "天气提醒") {
			t.Fatalf("missing private weather help %q: %s", raw, out.Text)
		}
	}
	for _, raw := range []string{"开天气提醒？", "开天气提醒 7:05？", "开天气提醒 7:5", "开天气提醒 24:00", "开天气提醒 12:60", "开高新天气提醒 本部", "开天气提醒 7:00 8:00", "通知 天气 开 月球", "天气提醒 开 8点70分", "天气提醒 7:30", "开天气提醒\n开本部降雨提醒", "通知 天气 关 高新"} {
		if inv, ok := ParseInvocation(raw); ok && inv.Policy().Effect != EffectRead {
			t.Errorf("%q parsed as mutation: %+v", raw, inv)
		}
		h.Handle(ctx, Input{Text: raw, Identity: id})
	}
	got, err := h.Store.DailyWeatherSettings(ctx, id)
	if err != nil || got.Enabled || got.Revision != 0 {
		t.Fatalf("implicit opt-in: %+v, %v", got, err)
	}
	for _, raw := range []string{"天气", "高新天气", "今天天气怎么样"} {
		if inv, ok := ParseInvocation(raw); !ok || inv.ID() != CapabilityWeather || inv.Policy().Effect != EffectRead {
			t.Fatalf("public query %q: %+v", raw, inv)
		}
	}
	if inv, ok := ParseInvocation("每天7点提醒我看天气后浇花"); !ok || inv.ID() != CapabilityReminder {
		t.Fatalf("ordinary recurring reminder: %+v", inv)
	}
}

func TestDailyWeatherAgentPreflightUsesSavedScheduleWithoutOAuth(t *testing.T) {
	h := dailyWeatherHandler(t)
	id, ctx := testIdentity(), t.Context()
	if err := h.Store.SaveCredential(ctx, id, store.Credential{ClientID: "test", AccessToken: "unused", Scope: "workspace.notification-preference:read", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	saved, err := h.Store.SaveDailyWeatherSettings(ctx, store.DailyWeatherSettings{Identity: id, Campus: weather.Gaoxin, TimeOfDay: "07:30"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	input := Input{Identity: id}
	desc, err := h.DescribeInvocation(ctx, input, CapabilityNotify, []string{"weather", "on"})
	if err != nil || desc.Receipt == nil || desc.Receipt.Subject != "每日天气 · 高新校区 07:30：开" || !slices.Equal(desc.Invocation.Args, []string{"weather", "on", "高新校区", "07:30"}) || desc.Invocation.Policy().Effect != EffectWrite {
		t.Fatalf("preflight: %+v %+v %v", desc, desc.Receipt, err)
	}
	got, err := h.Store.DailyWeatherSettings(ctx, id)
	if err != nil || got != saved {
		t.Fatalf("preflight mutated settings: %+v %v", got, err)
	}
	reply, ok := h.HandleInvocationResponse(ctx, input, desc.Invocation)
	if !ok || !strings.Contains(reply.Text, "已开启每日天气") {
		t.Fatalf("execute = %s", reply.Text)
	}
	if inv, ok := ParseInvocation("天气提醒"); !ok || inv.Policy().Effect != EffectRead {
		t.Fatalf("expected read: %+v", inv)
	}
}
