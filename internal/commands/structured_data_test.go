package commands

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/toolresult"
)

func TestResponseModelResultUsesSharedEnvelopeAndStructuredData(t *testing.T) {
	observedAt := time.Date(2026, 9, 14, 8, 30, 0, 0, time.FixedZone("CST", 8*60*60))
	data := map[string]any{
		"operation": "weather",
		"locations": map[string]any{"ustc-main": map[string]any{"temperature": 24.4}},
	}
	response := Response{Text: "天气：\n本部：24° 阴", Data: data}
	encoded := response.ModelResult("weather", "success", observedAt)

	var result toolresult.Result
	if err := json.Unmarshal([]byte(encoded), &result); err != nil {
		t.Fatalf("model result JSON = %q: %v", encoded, err)
	}
	if result.Source != "bot" || result.Operation != "weather" || result.Status != "succeeded" {
		t.Fatalf("shared envelope = %#v", result)
	}
	if result.Error != nil {
		t.Fatalf("successful result has error: %#v", result.Error)
	}
	if result.ObservedAt.UTC() != observedAt.UTC() {
		t.Fatalf("observed_at = %s, want %s", result.ObservedAt, observedAt.UTC())
	}
	if resultData, ok := result.Result.(map[string]any); !ok || resultData["operation"] != "weather" {
		t.Fatalf("structured result = %#v", result.Result)
	}
	if strings.Contains(encoded, response.Text) || strings.Contains(encoded, "## ") || strings.Contains(encoded, "| 命令 |") {
		t.Fatalf("presentation leaked into model result: %q", encoded)
	}

	failed := Response{Text: "后端失败的展示文本", Data: data}.ModelResult("weather", "failed", observedAt)
	var failedResult toolresult.Result
	if err := json.Unmarshal([]byte(failed), &failedResult); err != nil {
		t.Fatalf("failed model result JSON = %q: %v", failed, err)
	}
	if failedResult.Error == nil || failedResult.Error.Message != "后端失败的展示文本" {
		t.Fatalf("failed envelope error = %#v", failedResult.Error)
	}
	if failedResult.Result == nil {
		t.Fatal("failed envelope discarded structured data")
	}
}

func TestHelpResponseDataIsStructuredAndSeparateFromRenderedText(t *testing.T) {
	response, ok := (Handler{}).HandleResponse(t.Context(), Input{
		Text:     "帮助",
		Identity: store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"},
	})
	if !ok || response.Text == "" || response.Data == nil {
		t.Fatalf("help response = %#v, handled = %v", response, ok)
	}
	encoded, err := json.Marshal(response.Data)
	if err != nil {
		t.Fatal(err)
	}
	data := string(encoded)
	for _, forbidden := range []string{"Bot 帮助：", "## ", "| 命令 |", "├", "└"} {
		if strings.Contains(data, forbidden) {
			t.Fatalf("help presentation leaked into Data (%q): %s", forbidden, data)
		}
	}
	var document map[string]any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	if document["type"] != "command_help" {
		t.Fatalf("help Data type = %#v", document["type"])
	}
	if commands, ok := document["commands"].([]any); !ok || len(commands) == 0 {
		t.Fatalf("help Data commands = %#v", document["commands"])
	}
}

func TestHelpOverviewAndManualRespectSharedAudience(t *testing.T) {
	sharedOverview := HelpOverview(true)
	for _, want := range []string{"校园查询：", "天气\t查看本部与高新校区的天气", "课程\t搜索课程和查看课程详情"} {
		if !strings.Contains(sharedOverview, want) {
			t.Fatalf("shared overview missing %q: %s", want, sharedOverview)
		}
	}
	for _, private := range []string{"\n待办（td）\t", "\n课表\t", "\n通知\t", "\n账户\t"} {
		if strings.Contains(sharedOverview, private) {
			t.Fatalf("shared overview exposes private command %q: %s", private, sharedOverview)
		}
	}

	manual := CommandManual(true)
	if !strings.Contains(manual, "weather") || strings.Contains(manual, "todo") || strings.Contains(manual, "schedule") {
		t.Fatalf("shared command manual audience filtering failed: %s", manual)
	}
}

func TestHelpCardsRespectConversationAudience(t *testing.T) {
	for _, tc := range []struct {
		query, want, excluded string
	}{
		{"帮助", "帮助 校车", "帮助 课表"},
		{"帮助 校车", "校车 西区 高新区", "校车 偏好"},
		{"校车 帮助", "校车 西区 高新区", "校车 我的路线"},
		{"帮助 快捷", "校车（xc）", "今日课表"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			in := Input{Text: tc.query, Identity: store.Identity{ConversationType: "group"}}
			outcome, handled := (Handler{}).HandleOutcome(t.Context(), in)
			resp := outcome.Response
			if !handled || outcome.Status != CapabilityOutcomeSuccess || resp.Image == nil {
				t.Fatalf("expected a public help card, got %#v", outcome)
			}
			for _, text := range []string{resp.Text, resp.Image.RichText, resp.Image.AltText} {
				if !strings.Contains(text, tc.want) || strings.Contains(text, tc.excluded) || strings.Contains(text, "并设置偏好") {
					t.Errorf("wrong audience for %q: %s", tc.query, text)
				}
			}
			data := resp.Data.(map[string]any)
			docs := data["commands"].([]CapabilityDocumentation)
			if data["shared"] != true || len(docs) == 0 {
				t.Fatalf("shared command metadata missing for %q", tc.query)
			}
			for _, doc := range docs {
				for _, example := range append(doc.Examples, doc.Shortcuts...) {
					if example.DataScope != DataScopePublic {
						t.Errorf("private example returned with shared help: %s", example.Command)
					}
				}
			}
		})
	}

	in := Input{Text: "帮助 校车", Identity: store.Identity{ConversationType: "private"}}
	resp, ok := (Handler{}).HandleResponse(t.Context(), in)
	if !ok || resp.Image == nil || !strings.Contains(resp.Image.RichText, "校车 我的路线") || !strings.Contains(resp.Image.RichText, "校车 偏好") {
		t.Fatal("personal route instructions missing in private conversation")
	}
}

func TestInvalidInputHelpRespectsConversationAudience(t *testing.T) {
	for _, scope := range []string{"group", "private"} {
		in := Input{Text: "bus_routes impossible", Identity: store.Identity{ConversationType: scope}}
		outcome, ok := (Handler{}).HandleOutcome(t.Context(), in)
		card := outcome.Response.Image
		if !ok || outcome.Status != CapabilityOutcomeInvalidInput || card == nil ||
			!strings.Contains(card.RichText, "校车 西区 高新区") {
			t.Fatalf("%s route guidance = %s (%q)", scope, outcome.Status, outcome.Response.Text)
		}
		for _, text := range []string{card.RichText, card.AltText, outcome.Response.Text} {
			if strings.Contains(text, "校车 我的路线") != (scope == "private") {
				t.Errorf("wrong route examples for %s conversation", scope)
			}
		}
	}
}

func TestHelpReplacesUnavailableTopicsWithGuidance(t *testing.T) {
	for _, query := range []string{"帮助 课表", "课表 帮助", "帮助 不存在的功能"} {
		in := Input{Text: query, Identity: store.Identity{ConversationType: "group"}}
		outcome, ok := (Handler{}).HandleOutcome(t.Context(), in)
		resp := outcome.Response
		if !ok || resp.Image != nil || strings.Contains(resp.Text, "命令\t说明") {
			t.Fatalf("unexpected help card for %q: %#v", query, resp)
		}
		if strings.Contains(query, "课表") && (outcome.Status != CapabilityOutcomeForbidden || !strings.Contains(resp.Text, "请私聊 Presto 发送「帮助 课表」")) {
			t.Fatalf("missing private handoff: %#v", outcome)
		}
		docs := resp.Data.(map[string]any)["commands"].([]CapabilityDocumentation)
		if len(docs) != 0 {
			t.Errorf("unavailable topic returned %d unrelated commands", len(docs))
		}
	}
}

func BenchmarkSharedHelp(b *testing.B) {
	h := Handler{}
	for _, text := range []string{"帮助", "帮助 校车"} {
		b.Run(text, func(b *testing.B) {
			in := Input{Text: text, Identity: store.Identity{ConversationType: "group"}}
			b.ReportAllocs()
			for b.Loop() {
				if _, ok := h.HandleResponse(b.Context(), in); !ok {
					b.Fatal("help not handled")
				}
			}
		})
	}
}
