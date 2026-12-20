package commands

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/testplatform"
	"github.com/Life-USTC/Bot/internal/weather"
)

func notificationHandler(t *testing.T, db *store.Store, id store.Identity) (Handler, *testplatform.Reminders) {
	t.Helper()
	if db == nil {
		var err error
		db, err = store.Open(t.TempDir() + "/bot.db")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
	}
	platform := testplatform.New(t, db, id)
	return Handler{Store: db, Auth: platform.Auth, Life: platform.Life}, platform
}

func TestDailyWeatherOptInAndShortReplies(t *testing.T) {
	h, platform := notificationHandler(t, nil, testIdentity())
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
		if !handled || out.Status != CapabilityOutcomeSuccess || out.Response.Text == "" {
			t.Fatalf("%q %v %s", tc.cmd, out.Status, out.Response.Text)
		}
		saved := platform.Weather()
		campus := string(saved.DailyCampus)
		if campus == "both" {
			campus = weather.Both
		}
		if saved.DailyQQ != tc.enabled || campus != tc.campus || saved.DailyTime != tc.clock || saved.RainQQ != tc.rain {
			t.Fatalf("%q platform settings=%+v", tc.cmd, saved)
		}
		if tc.cmd == "通知 关" && (!saved.DailyEnabled || !saved.RainEnabled) {
			t.Fatal("muting QQ disabled inbox rules")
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
	h, platform := notificationHandler(t, nil, testIdentity())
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
	for _, raw := range []string{"帮助", "帮助 天气", "帮助 天气提醒", "帮助 降雨提醒"} {
		out, _ := h.HandleResponse(ctx, Input{Text: raw, Identity: group})
		// The original query is echoed separately, including any typed alias.
		data, err := json.Marshal(out.Data.(map[string]any)["commands"])
		if err != nil || containsAny(out.Text+string(data), []string{"天气提醒", "降雨提醒"}) || !strings.Contains(out.Text, "高新天气") {
			t.Fatalf("shared %q: %.400s %v", raw, out.Text, err)
		}
		out, _ = h.HandleResponse(ctx, Input{Text: raw, Identity: id})
		if !strings.Contains(out.Text, "天气提醒") || (raw != "帮助" && !strings.Contains(out.Text, "关降雨提醒")) {
			t.Fatalf("missing private weather help %q: %s", raw, out.Text)
		}
	}
	for _, raw := range []string{"开天气提醒？", "开天气提醒 7:05？", "开天气提醒 7:5", "开天气提醒 24:00", "开天气提醒 12:60", "开高新天气提醒 本部", "开天气提醒 7:00 8:00", "通知 天气 开 月球", "天气提醒 开 8点70分", "天气提醒 7:30", "开天气提醒\n开本部降雨提醒", "通知 天气 关 高新"} {
		if inv, ok := ParseInvocation(raw); ok && inv.Policy().Effect != EffectRead {
			t.Errorf("%q parsed as mutation: %+v", raw, inv)
		}
		h.Handle(ctx, Input{Text: raw, Identity: id})
	}
	if got := platform.Weather(); got.DailyEnabled || got.Version != 0 {
		t.Fatalf("implicit opt-in: %+v", got)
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

func TestDailyWeatherAgentPreflightPinsSavedScheduleAndLogin(t *testing.T) {
	h, platform := notificationHandler(t, nil, testIdentity())
	id, ctx := testIdentity(), t.Context()
	saved := platform.Weather()
	saved.DailyCampus, saved.DailyTime, saved.Version = weather.Gaoxin, "07:30", 4
	platform.SetWeather(saved)
	input := Input{Identity: id}
	desc, err := h.DescribeInvocation(ctx, input, CapabilityNotify, []string{"weather", "on"})
	if err != nil || desc.Receipt == nil || desc.Receipt.Subject != "每日天气 · 高新校区 07:30（站内和 QQ）：开" || !slices.Equal(desc.Invocation.Args, []string{"weather", "on", "高新校区", "07:30"}) || desc.Invocation.Policy().Effect != EffectWrite || desc.Receipt.WeatherVersion != 4 || desc.Receipt.WeatherClientID != "device" {
		t.Fatalf("preflight: %+v %+v %v", desc, desc.Receipt, err)
	}
	if platform.Weather() != saved {
		t.Fatal("preflight mutated platform")
	}
	input.PreparedReceipt = desc.Receipt
	reply, ok := h.HandleInvocationResponse(ctx, input, desc.Invocation)
	if !ok || !strings.Contains(reply.Text, "已开启每日天气") || platform.Weather().Version != 5 {
		t.Fatalf("execute = %s", reply.Text)
	}
	reply, ok = h.HandleInvocationResponse(ctx, input, desc.Invocation)
	if !ok || !strings.Contains(reply.Text, "已在其他地方更改") || platform.Weather().Version != 5 {
		t.Fatalf("stale receipt: %s", reply.Text)
	}
	if inv, ok := ParseInvocation("天气提醒"); !ok || inv.Policy().Effect != EffectRead {
		t.Fatalf("expected read: %+v", inv)
	}
	desc, err = h.DescribeInvocation(ctx, Input{Identity: id}, CapabilityNotify, []string{"rain", "on"})
	if err != nil || desc.Receipt == nil || !slices.Equal(desc.Invocation.Args, []string{"rain", "on", "本部"}) {
		t.Fatalf("rain: %+v %v", desc, err)
	}
	input.PreparedReceipt = desc.Receipt
	cred, err := h.Store.Credential(ctx, id)
	if err != nil || cred == nil {
		t.Fatal(err)
	}
	cred.ClientID = "another"
	if err = h.Store.SaveCredential(ctx, id, *cred); err != nil {
		t.Fatal(err)
	}
	reply, ok = h.HandleInvocationResponse(ctx, input, desc.Invocation)
	if !ok || !strings.Contains(reply.Text, "已在其他地方更改") || platform.Weather().RainEnabled {
		t.Fatalf("new login accepted old change: %s", reply.Text)
	}
}

func TestNoLocalFallbackForMissingWeatherGrants(t *testing.T) {
	h, p := notificationHandler(t, nil, testIdentity())
	ctx, id := t.Context(), testIdentity()
	for _, scope := range []string{"workspace.notification-preference:read", "workspace.notification-preference:write", "workspace.notification:read", "workspace.exam:read"} {
		if err := h.Store.SaveCredential(ctx, id, store.Credential{ClientID: "device", AccessToken: "access", Scope: scope, Resource: p.Auth.Server, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{"开天气提醒", "开降雨提醒"} {
			inv, ok := ParseInvocation(raw)
			if !ok {
				t.Fatal(raw)
			}
			got, err := h.ExecuteCapability(ctx, Input{Identity: id}, inv.ID(), inv.Args)
			if err != nil || !strings.Contains(got.Response.Text, "登录") || p.Weather().Version != 0 {
				t.Fatalf("scope %s command %s: %s", scope, raw, got.Response.Text)
			}
		}
	}
}
