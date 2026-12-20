package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/notify"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestReadErrorSeparatesIssueFromNextStep(t *testing.T) {
	for code, hint := range map[int]string{400: "核对", 403: "权限", 404: "核对", 408: "超时", 409: "核对", 429: "稍后", 502: "稍后"} {
		h := Handler{execution: &capabilityExecutionState{effect: EffectRead}}
		got := h.commandError("暂时无法读取消息中心", life.HTTPError{StatusCode: code, Path: "/private", Body: "sample-secret"})
		if !strings.Contains(got, "消息中心") || !strings.Contains(got, "\n") || !strings.Contains(got, hint) || strings.Contains(got, "HTTP") || strings.Contains(got, "private") || strings.Contains(got, "sample-secret") || h.execution.status != CapabilityOutcomeFailed {
			t.Errorf("%d => %q, status=%s", code, got, h.execution.status)
		}
	}
}

func TestUncertainWriteSuggestsOnlyAPrivateRead(t *testing.T) {
	for cmd, check := range map[string]string{
		"待办 添加 买牛奶": "全部待办", "作业完成1": "全部作业", "班级收藏 取消 MATH1001.01": "班级收藏",
		"通知 已读 DemoID": "消息", "通知 课表 开": "通知", "周期提醒 删除 1": "我的提醒", "校车 偏好 路线 东区 西区": "校车 偏好",
	} {
		inv, ok := ParseInvocation(cmd)
		if !ok || inv.Policy().Effect == EffectRead {
			t.Fatalf("expected a change: %s", cmd)
		}
		verify, ok := ParseInvocation(check)
		if !ok || verify.Policy().Effect != EffectRead || verify.Policy().DataScope != DataScopeUserPrivate {
			t.Fatalf("unsafe guidance %s", check)
		}
		h := Handler{execution: &capabilityExecutionState{effect: inv.Policy().Effect, verifyWith: verificationCommand(inv)}}
		text := h.commandError("修改失败：", context.DeadlineExceeded)
		if h.execution.status != CapabilityOutcomeUnknown || strings.Contains(text, "失败") || strings.Contains(text, "成功") || !strings.Contains(text, "「"+check+"」") || !strings.Contains(text, "不会自动重试") {
			t.Errorf("%s => %s", cmd, text)
		}
	}
}

func TestMissingNotificationReceiptRemainsUnconfirmed(t *testing.T) {
	for _, body := range []string{"", "{", `{"id":"other","success":true}`, `{"id":"sample","success":false}`} {
		t.Run(fmt.Sprint(len(body)), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/sample/read") {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				calls.Add(1)
				_, _ = fmt.Fprint(w, body)
			}))
			defer srv.Close()
			id := testIdentity()
			h := testAuthedHandlerWithCredential(t, srv, id, store.Credential{ClientID: "fixture", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Scope: notify.WorkspaceWriteScope})
			out, ok := h.HandleOutcome(t.Context(), Input{Identity: id, Text: "通知 已读 sample"})
			if !ok || out.Status != CapabilityOutcomeUnknown || !strings.Contains(out.Response.Text, "未能确认") || !strings.Contains(out.Response.Text, "「消息」") || calls.Load() != 1 {
				t.Fatalf("outcome %+v, requests=%d", out, calls.Load())
			}
		})
	}
}

func TestIncompleteInboxKeepsFilterAndPageInRecovery(t *testing.T) {
	for input, want := range map[string]string{"消息": "消息", "未读第2页": "未读第2页", "通知 全部 3": "消息第3页"} {
		t.Run(input, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/notifications" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				_, _ = fmt.Fprint(w, `{"data":[{"title":"不可使用的片段"}],"pagination":{"page":1,"pageSize":5,"total":6,"totalPages":2}}`)
			}))
			defer server.Close()
			id := testIdentity()
			h := testAuthedHandlerWithCredential(t, server, id, store.Credential{ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Scope: notify.WorkspaceReadScope})
			out, handled := h.HandleOutcome(t.Context(), Input{Identity: id, Text: input})
			r := out.Response
			if !handled || out.Status != CapabilityOutcomeFailed || r.Data != nil || !strings.Contains(r.Text, "不完整") || !strings.Contains(r.Text, "「"+want+"」") || strings.Contains(r.Text, "片段") {
				t.Errorf("unexpected incomplete result: %+v", out)
			}
			check, ok := ParseInvocation(want)
			if !ok || check.Policy().Effect != EffectRead || check.ID() != CapabilityNotify {
				t.Errorf("unsafe recovery %q", want)
			}
		})
	}
}

func TestNoWeatherTimestampDoesNotMeanYearOne(t *testing.T) {
	for _, tc := range []struct {
		kind, body, want string
		failed           bool
	}{
		{"empty", `{}`, "天气", true},
		{"zero", `{"current":{"temperature":0}}`, "0°", false},
		{"alert", `{"current":{"temperature":null},"alerts":[{"title":"寒潮预警"}]}`, "寒潮预警", false},
		{"fallback", `{"current":{"temperature":-1,"observedAt":"0001-01-01T00:00:00Z"},"fetchedAt":"2026-10-20T01:20:00Z"}`, "09:20", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, tc.body) }))
			defer srv.Close()
			h := Handler{Life: life.NewClient(srv.URL, srv.Client())}
			out, ok := h.HandleOutcome(t.Context(), Input{Text: "高新天气"})
			data, _ := json.Marshal(out.Response)
			if !ok || strings.Contains(string(data), "0001-01-01") || !strings.Contains(string(data), tc.want) {
				t.Fatalf("%s => %s", tc.kind, data)
			}
			if tc.failed && (out.Status != CapabilityOutcomeFailed || out.Response.Image != nil || out.Response.Data != nil) {
				t.Errorf("invalid weather must not be a successful report: %+v", out)
			}
			if !tc.failed && (out.Status != CapabilityOutcomeSuccess || out.Response.Image == nil) {
				t.Errorf("lost available weather: %+v", out)
			}
		})
	}
}

func TestBlankCampusKeepsTheOtherReport(t *testing.T) {
	for _, key := range []string{"ustc-main", "ustc-gaoxin"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("locationKey") == key {
				_, _ = fmt.Fprint(w, "{}")
				return
			}
			_, _ = fmt.Fprint(w, `{"current":{"temperature":0,"condition":{"text":"晴"}},"alerts":[{"title":"预警"}]}`)
		}))
		h := Handler{Life: life.NewClient(srv.URL, srv.Client())}
		out, ok := h.HandleOutcome(t.Context(), Input{Text: "天气"})
		srv.Close()
		raw, _ := json.Marshal(out.Response)
		for _, want := range []string{"0°", "预警", "unavailableLocations", "暂时查不到天气", key} {
			if !ok || out.Status != CapabilityOutcomeSuccess || !strings.Contains(string(raw), want) || strings.Contains(string(raw), "0001-01-01") {
				t.Errorf("missing %s for %s", want, key)
			}
		}
	}
}

func TestTargetReadErrorKeepsControlFlowAndRejectsUnrelatedFailures(t *testing.T) {
	ctx := t.Context()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	cause := life.HTTPError{StatusCode: http.StatusNotFound, Body: "private-response", Path: "/private"}
	if err := targetReadError(canceled, cause); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation lost")
	}
	for _, err := range []error{
		nil, context.Canceled, targetReadError(ctx, context.Canceled), targetReadError(ctx, life.HTTPError{StatusCode: http.StatusUnauthorized}), errors.New("storage failed"), cause,
	} {
		if msg, ok := CapabilityPreflightFailure(CapabilityTodo, err); ok {
			t.Fatalf("unexpected user response %q for %v", msg, err)
		}
	}
	for id, want := range map[CapabilityID]string{CapabilityTodo: "全部待办", CapabilityHomework: "全部作业", CapabilityReminder: "我的提醒", CapabilitySubscription: "班级代码"} {
		msg, ok := CapabilityPreflightFailure(id, targetReadError(ctx, cause))
		if !ok || !strings.Contains(msg, want) || !strings.Contains(msg, "未执行") || strings.Contains(msg, "private") {
			t.Fatalf("lookup error for %q = %q", id, msg)
		}
	}
}
