package commands

import (
	"strings"
	"testing"
)

func TestRoleChangeIsNotAvailableAsAStructuredWrite(t *testing.T) {
	out, err := (Handler{}).ExecuteCapability(t.Context(), Input{Identity: testIdentity()}, CapabilitySubscription, []string{"kind", "12345", "auditor"})
	if err != nil || out.Status != CapabilityOutcomeInvalidInput {
		t.Fatalf("legacy role change = %+v, %v", out, err)
	}
}

func TestSubscribedSectionKeepsImportedLabelsInsideOneRow(t *testing.T) {
	row := formatSubscribedSection(map[string]any{
		"code": "CS101.02", "jwId": 9401, "kind": "auditor",
		"course": map[string]any{"namePrimary": "计算机\t程序\r\n设计"},
	})
	if strings.Count(row, "\t") != 1 || !strings.HasSuffix(row, "\t计算机 程序 设计（旁听）") {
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
			for _, want := range []string{"MATH1000.01", "（助教）", "（旁听）"} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s is missing %q in %q", query, want, text)
				}
			}
			if strings.Count(text, "2026年秋季学期") != 1 || strings.Count(text, "（身份未确认）") != 2 ||
				strings.Contains(text, "（普通）") || strings.Contains(text, "JW ID") ||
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
