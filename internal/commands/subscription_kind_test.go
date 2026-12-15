package commands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/store"
)

func TestSubscriptionKindCommandAndPolicy(t *testing.T) {
	for _, tc := range []struct{ input, kind string }{
		{"订阅 身份 12345 助教", "teaching_assistant"},
		{"订阅 身份 12345 旁听", "auditor"},
		{"subscription kind 12345 regular", "regular"},
	} {
		parsed := ParseCommand(tc.input)
		if parsed.Status != ParseStatusValid || strings.Join(parsed.Invocation.Args, " ") != "kind 12345 "+tc.kind {
			t.Fatalf("parse %q = %#v", tc.input, parsed)
		}
		policy := parsed.Invocation.Policy()
		if policy.Effect != EffectWrite || policy.DataScope != DataScopeUserPrivate {
			t.Fatalf("policy = %#v", policy)
		}
	}
	for _, input := range []string{
		"订阅 身份 0 助教", "订阅 身份 -1 助教", "订阅 身份 MATH1001.01 助教",
		"订阅 身份 12345 管理员", "订阅 身份 12345", "订阅 身份 12345 普通 extra",
		"订阅 身份 2147483648 助教", "subscription kind +9401 auditor",
	} {
		if parsed := ParseCommand(input); parsed.Status != ParseStatusInvalid {
			t.Fatalf("invalid input %q = %#v", input, parsed)
		}
	}
	group := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "group", ConversationID: "9"}
	outcome, err := (Handler{}).ExecuteCapability(context.Background(), Input{Identity: group}, CapabilitySubscription, []string{"kind", "12345", "auditor"})
	if err != nil || outcome.Status != CapabilityOutcomeForbidden {
		t.Fatalf("group write = %#v, %v", outcome, err)
	}
}

func TestSubscriptionKindUsesExistingMembershipPatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   CapabilityOutcomeStatus
	}{
		{"saved", 200, `{"sectionJwId":12345,"kind":"teaching_assistant"}`, CapabilityOutcomeSuccess},
		{"wrong role", 200, `{"sectionJwId":12345,"kind":"auditor"}`, CapabilityOutcomeUnknown},
		{"wrong section", 200, `{"sectionJwId":9401,"kind":"teaching_assistant"}`, CapabilityOutcomeUnknown},
		{"wrong ID field", 200, `{"jwId":12345,"kind":"teaching_assistant"}`, CapabilityOutcomeUnknown},
		{"empty object", 200, `{}`, CapabilityOutcomeUnknown},
		{"partial body", 200, `{"kind":`, CapabilityOutcomeUnknown},
		{"no receipt", 204, "", CapabilityOutcomeUnknown},
		{"timeout", 408, `{"error":"fixture-private"}`, CapabilityOutcomeUnknown},
		{"unavailable", 503, `{"error":"fixture-private"}`, CapabilityOutcomeUnknown},
		{"not subscribed", 404, `{"error":"Not subscribed"}`, CapabilityOutcomeFailed},
		{"forbidden", 403, `{"error":"fixture-private"}`, CapabilityOutcomeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPatch || r.URL.Path != "/api/workspace/subscriptions/12345" || r.Header.Get("Authorization") != "Bearer access" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["kind"] != "teaching_assistant" {
					t.Errorf("body = %#v, err = %v", body, err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			ident := testIdentity()
			h := testAuthedHandler(t, server, ident)
			outcome, handled := h.HandleOutcome(t.Context(), Input{Identity: ident, Text: "订阅 身份 12345 助教"})
			if !handled || calls != 1 || outcome.Status != tc.want {
				t.Fatalf("outcome=%#v handled=%v calls=%d", outcome, handled, calls)
			}
			text := outcome.Response.Text
			if strings.Contains(text, "fixture-private") {
				t.Fatalf("response included server error text: %q", text)
			}
			if tc.want == CapabilityOutcomeSuccess {
				if !strings.Contains(text, "JW ID 12345 的收藏身份设为助教") || outcome.Response.Data == nil {
					t.Fatalf("missing confirmed role: %+v", outcome.Response)
				}
				return
			}
			if strings.Contains(text, "已将") || outcome.Response.Data != nil {
				t.Fatalf("reported an unconfirmed change: %+v", outcome.Response)
			}
			if tc.want == CapabilityOutcomeUnknown && (!strings.Contains(text, "「班级收藏」") || !strings.Contains(text, "不会自动重试")) {
				t.Fatalf("missing readback guidance: %q", text)
			}
		})
	}
}

func TestSubscriptionKindCapabilityValidatesTheTargetBeforeAccess(t *testing.T) {
	if id, role, ok := parseSubscriptionKind([]string{"2147483647", "普通"}); !ok || id != 2147483647 || role != "regular" {
		t.Fatalf("max JW ID = %d, role = %q, valid = %t", id, role, ok)
	}
	ident := testIdentity()
	for _, id := range []string{"+3", "2147483648", "0123.01"} {
		out, err := (Handler{}).ExecuteCapability(t.Context(), Input{Identity: ident}, CapabilitySubscription, []string{"kind", id, "auditor"})
		if err != nil || out.Status != CapabilityOutcomeInvalidInput {
			t.Fatalf("%q = %+v, %v", id, out, err)
		}
	}
}

func TestSubscribedSectionKeepsImportedLabelsInsideOneRow(t *testing.T) {
	row := formatSubscribedSection(map[string]any{
		"code": "CS101.02", "jwId": 9401, "kind": "auditor",
		"course": map[string]any{"namePrimary": "计算机\t程序\r\n设计"},
	})
	if strings.Count(row, "\t") != 1 || !strings.HasSuffix(row, "\t计算机 程序 设计（旁听） · JW ID 9401") {
		t.Fatalf("unexpected subscription row %q", row)
	}
}

func TestSubscriptionRoleReadbackShowsTheListAndKeepsHelpExplicit(t *testing.T) {
	body := subscriptionFixtureBody(5)
	sections := body["subscription"].(map[string]any)["sections"].([]any)
	sections[1].(map[string]any)["kind"] = "auditor"
	sections[2].(map[string]any)["kind"] = "teaching_assistant"
	delete(sections[3].(map[string]any), "kind")
	delete(sections[3].(map[string]any), "jwId")
	sections[4].(map[string]any)["kind"] = "unknown"
	ident := testIdentity()
	h := testAuthedHandler(t, subscriptionFixtureServer(t, body), ident)
	for _, query := range []string{"订阅", "订阅 列表", "subscription"} {
		out, handled := h.HandleOutcome(t.Context(), Input{Identity: ident, Text: query})
		card := out.Response.Image
		if !handled || out.Status != CapabilityOutcomeSuccess || card == nil || card.Kind != "subscription" || card.AltText != out.Response.Text {
			t.Fatalf("%s did not produce a subscription card with a text fallback", query)
		}
		for _, text := range []string{card.RichText, card.AltText} {
			for _, want := range []string{"MATH1000.01", "JW ID 200000", "（助教）", "（旁听）"} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s is missing %q in %q", query, want, text)
				}
			}
			if strings.Count(text, "2026年秋季学期") != 1 || strings.Count(text, "（身份未确认）") != 2 ||
				strings.Contains(text, "（普通）") || strings.Contains(text, "JW ID 0") ||
				strings.Contains(text, "班级收藏 帮助") || strings.Contains(text, subscriptionFixtureCalendarURL) {
				t.Fatalf("unexpected %s list: %q", query, text)
			}
		}
	}
	out, handled := h.HandleOutcome(t.Context(), Input{Identity: ident, Text: "订阅 帮助"})
	if !handled || out.Response.Image == nil || out.Response.Image.Kind != "help" || strings.Contains(out.Response.Image.RichText, "MATH1000.01") {
		t.Fatal("explicit help did not return the help card")
	}
}
