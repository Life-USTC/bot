package commands

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Life-USTC/Bot/internal/store"
)

func TestNaturalLanguageFallsThroughToAgent(t *testing.T) {
	handler := Handler{}
	shouldMiss := []string{
		"提醒我这周三之前我得把显微成像的数据集之类的研究清楚了",
		"反馈校车时间需要进一步整理",
		"建议你改进校车显示",
		"意见很大啊",
		"通知课表开",
		"提醒 我周三研究清楚",
		"安排 一下明天行程",
		"我 明天有课吗",
		"作业 帮我看看还有啥",
		"AI 帮我规划行程",
		"校车 我明天怎么走",
		"工具 都有哪些",
		"个人 信息",
		"车 怎么坐去东区",
		"push 一下",
		"p 通不通",
	}
	for _, text := range shouldMiss {
		if cmd, ok := handler.parse(text); ok {
			t.Fatalf("%q unexpectedly parsed as %#v", text, cmd)
		}
	}
}

func TestAmbiguousBusPreferencesStopBeforeAccess(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	for _, text := range []string{
		"校车 偏好 设置 南区 开 已发车 开",
		"bus prefs set south-campus on departed on",
		"校车偏好 设置 东区 西区",
		"buspreferences set east west",
		"校车 默认 南区 开",
		"车偏好 已发车 开",
		"xc 默认 多余",
		"bus Pref departed on",
		"bus preference extra",
		"校车偏好 查看 南区 开",
		"bus prefs get east west",
		"校车 偏好 路线 东区 西区 南区",
		"校车 设置 东区 西区 南区",
		"校车设置 南区 东区 西区 北区",
		"bus set east west south departed on",
		"校车 设置 已发车 开 已发车 关",
		"校车 设置 已发车 东区 西区 已出发",
		"bus set departed off show-departed on",
		"bus set show-south on south-campus off",
		"校车 设置 南区 开 南区 关",
	} {
		out, ok := h.HandleOutcome(t.Context(), Input{Text: text, Identity: ident})
		if !ok || out.Status != CapabilityOutcomeInvalidInput || !strings.Contains(out.Response.Text, "校车 偏好 路线 东区 西区") {
			t.Errorf("%q handled=%v, status=%q, reply=%q", text, ok, out.Status, out.Response.Text)
		}
		parsed := ParseCommand(text)
		if parsed.Status != ParseStatusInvalid || parsed.Invocation.Policy().DataScope != DataScopeUserPrivate {
			t.Errorf("%q must stay a recognized, private invalid command", text)
			continue
		}
		args := parsed.Invocation.Args
		inv, ok := RestoreInvocation(CapabilityBus, args)
		if !ok {
			t.Fatalf("cannot restore the bus invocation for %q", text)
		}
		restored, handled := h.HandleInvocationOutcome(t.Context(), Input{Identity: ident}, inv)
		agent, err := h.ExecuteCapability(t.Context(), Input{Identity: ident}, CapabilityBus, args)
		if !handled || restored.Status != CapabilityOutcomeInvalidInput || err != nil || agent.Status != CapabilityOutcomeInvalidInput {
			t.Errorf("%q restored=%q, agent=%q, error=%v", text, restored.Status, agent.Status, err)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("made %d network calls before validation", calls.Load())
	}
	if settings, err := h.Store.BusSettings(t.Context(), ident); err != nil || settings.ShowSouthCampus {
		t.Errorf("unexpected local settings %+v, err=%v", settings, err)
	}
}

func TestBusPreferenceAliasesRemainPrivateReads(t *testing.T) {
	for _, text := range []string{
		"校车 偏好", "校车偏好", "校车默认", "车 偏好", "车默认", "xc偏好", "xc 默认",
		"bus pref", "BusPrefs", "bus preference", "buspreferences",
		"校车 偏好 查看", "校车偏好 查询", "bus prefs GET", "buspreferences show",
	} {
		inv, ok := ParseInvocation(text)
		if !ok || inv.Name != "bus" || len(inv.Args) != 1 || inv.Args[0] != "偏好" ||
			inv.Policy().Effect != EffectRead || inv.Policy().DataScope != DataScopeUserPrivate {
			t.Errorf("%q did not select a private preference read", text)
		}
	}
}

func TestBusPreferenceOptionsKeepPrivateWritePolicy(t *testing.T) {
	for _, text := range []string{
		"校车 偏好 路线 东区 西区",
		"校车 偏好 已发车 开",
		"校车 偏好 南区 关",
		"校车 设置 南区 东区 已发车 开",
		"校车 设置 已发车 关 东区 南区",
		"校车 设置 南区 开",
		"校车 设置 已出发",
		"bus set show-south off",
		"bus set east west departed",
		"bus set EAST west DeParted OFF",
		"bus set show-departed off south east",
	} {
		invocation, ok := ParseInvocation(text)
		if !ok || invocation.Policy().Effect != EffectWrite || invocation.Policy().DataScope != DataScopeUserPrivate {
			t.Errorf("valid private preference rejected or misclassified: %q", text)
		}
	}
}

func TestFixedPatternsStillParse(t *testing.T) {
	handler := Handler{}
	tests := map[string]string{
		"提醒 课表 开":      "notify",
		"通知 作业 关":      "notify",
		"通知 课表 开":      "notify",
		"通知 待办 开":      "notify",
		"反馈 校车时间需要整理":  "feedback",
		"今日课表":         "schedule",
		"明日课表":         "schedule",
		"课表 今天":        "schedule",
		"今天 课表":        "schedule",
		"待办":           "todo",
		"td 写报告":       "todo",
		"作业":           "homework",
		"作业 done 1":    "homework",
		"校车":           "bus",
		"xc 东区 西区":     "bus",
		"课程 数学分析":      "course",
		"老师 程艺":        "teacher",
		"给我26秋课表的订阅链接": "subscription",
		"请给我日历订阅链接":    "subscription",
		"帮助":           "help",
		"/help":        "help",
	}
	for text, want := range tests {
		cmd, ok := handler.parse(text)
		if !ok || cmd.Name != want {
			t.Fatalf("%q parsed as %#v ok=%v, want %q", text, cmd, ok, want)
		}
	}
}

func TestNaturalCalendarLinkRequestUsesHostCommand(t *testing.T) {
	cmd, ok := (Handler{}).parse("给我26秋课表的日历订阅链接")
	if !ok || cmd.Name != "subscription" || len(cmd.Args) != 1 || cmd.Args[0] != "link" {
		t.Fatalf("parsed as %#v, ok=%v", cmd, ok)
	}
}

func TestGroupAtHelpParsesAfterCQStrip(t *testing.T) {
	handler := Handler{}
	group := store.Identity{Platform: "napcat", UserID: "1", ConversationType: "group", ConversationID: "9"}

	reply, ok := handler.Handle(t.Context(), Input{
		Text:     "[CQ:at,qq=3889719924] /help",
		Identity: group,
	})
	if !ok || reply == "" {
		t.Fatalf("group @help reply=%q ok=%v", reply, ok)
	}

	reply, ok = handler.Handle(t.Context(), Input{
		Text:     "课表",
		Identity: group,
	})
	if !ok || reply != "此功能涉及个人数据，请私聊 Presto 使用。" {
		t.Fatalf("shared capability guard reply=%q ok=%v", reply, ok)
	}

	reply, ok = handler.Handle(t.Context(), Input{
		Text:     "[CQ:at,qq=3889719924] 课表",
		Identity: group,
	})
	if !ok || reply != "此功能涉及个人数据，请私聊 Presto 使用。" {
		t.Fatalf("group @课表 reply=%q ok=%v", reply, ok)
	}

	reply, ok = handler.Handle(t.Context(), Input{
		Text:     "[CQ:at,qq=3889719924] 课表 help",
		Identity: group,
	})
	if !ok || !strings.Contains(reply, "课表 帮助：") {
		t.Fatalf("group @课表 help reply=%q ok=%v", reply, ok)
	}
}
