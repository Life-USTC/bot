package botapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestCatalogCodesDistinguishIdenticalTitlesOnCards(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/courses" || r.URL.Query().Get("search") != "解析几何" {
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"data":[
			{"code":"001006","namePrimary":"解析几何"},
			{"code":"001351","namePrimary":"解析几何"},
			{"code":"Math01B","namePrimary":"解析几何"}
		]}`))
	}))
	defer server.Close()
	handler := commands.Handler{Life: life.NewClient(server.URL, server.Client())}
	reply, ok := handler.HandleResponse(t.Context(), commands.Input{Text: "课程 搜索 解析几何"})
	if !ok {
		t.Fatal("course search was not handled")
	}
	content, err := (&Coordinator{}).presentationContent(t.Context(), reply)
	if err != nil || len(content.Parts) != 1 || content.Parts[0].Attachment == nil {
		t.Fatalf("expected one card, got %#v, err = %v", content, err)
	}
	card, err := responses.DecodeImageIntent(content.Parts[0].Attachment.RenderPayload)
	if err != nil {
		t.Fatal(err)
	}
	if card.AltText != reply.Text || content.Parts[0].Attachment.AltText != reply.Text || !strings.Contains(reply.Text, "001006        \t解析几何") {
		t.Fatalf("aligned reply or alternative text changed: %#v", card)
	}
	if !strings.Contains(card.RichText, "001006 解析几何") || strings.Contains(card.RichText, "\t") {
		t.Fatalf("expected compact code and title on the card: %q", card.RichText)
	}
	for _, text := range []string{reply.Text, card.AltText, card.RichText} {
		for _, code := range []string{"001006", "001351", "Math01B"} {
			if strings.Count(text, code) != 1 {
				t.Errorf("expected literal code %q once in %q", code, text)
			}
		}
	}
}

func TestPresentationKeepsOnlyExplicitLLMText(t *testing.T) {
	coordinator := &Coordinator{}
	content, err := coordinator.presentationContentFor(context.Background(), commands.Response{Parts: []commands.Response{
		{Text: "宿主错误", Kind: "agent_error"},
		{Text: "这是模型回答", Kind: "agent", TextOrigin: commands.ResponseTextOriginLLM},
	}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Parts) != 2 || content.Parts[0].Attachment == nil || content.Parts[0].Text != "" || content.Parts[1].Text != "这是模型回答" || content.Parts[1].Attachment != nil {
		t.Fatalf("content = %#v", content)
	}
}

func TestPresentationPrefersSpecializedImageOverSyntheticCaption(t *testing.T) {
	coordinator := &Coordinator{}
	content, err := coordinator.presentationContentFor(context.Background(), commands.Response{
		Text: "不应重复发送", Kind: "bus", Image: responses.NewTextImage("bus", "校车", "图卡内容"),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Parts) != 1 || content.Parts[0].Attachment == nil || content.Parts[0].Text != "" {
		t.Fatalf("content = %#v", content)
	}
}

func TestPresentationSendsURLBearingHostTextAsPlainText(t *testing.T) {
	coordinator := &Coordinator{}
	content, err := coordinator.presentationContentFor(context.Background(), commands.Response{
		Text: "需要登录 Life @ USTC：\nhttps://life-ustc.tiankaima.dev/oauth/device?code=H9WH-487Q&step=approve",
		Kind: commands.ResponseKindAuthWait,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(content.Parts) != 1 || content.Parts[0].Text == "" || content.Parts[0].Attachment != nil {
		t.Fatalf("content = %#v", content)
	}
}

func TestPresentationSendsCopyableCatalogActionsAsHostText(t *testing.T) {
	coordinator := &Coordinator{}
	response := commands.Response{
		Text: "老师 查看 910019", Kind: "teacher_search", TextOrigin: commands.ResponseTextOriginHostAction,
	}
	job := store.ConversationJob{Invocation: store.ConversationJobInvocation{Name: "teacher_search"}}
	chat := message.Conversation{Platform: "napcat", Type: "group", ID: "100"}
	outbounds, _, err := coordinator.responseOutbounds(t.Context(), job, message.Inbound{Conversation: chat}, response, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(outbounds) != 1 || outbounds[0].TextPolicy != message.TextPolicyLLM || len(outbounds[0].Content.Parts) != 1 {
		t.Fatalf("outbounds = %+v", outbounds)
	}
	if part := outbounds[0].Content.Parts[0]; part.Text != response.Text || part.Attachment != nil {
		t.Fatalf("copyable host action = %+v", part)
	}
}

func TestURLBearingCommandResponseKeepsClickableText(t *testing.T) {
	coordinator := &Coordinator{}
	job := store.ConversationJob{Invocation: store.ConversationJobInvocation{Name: "subscription"}}
	outbounds, _, err := coordinator.responseOutbounds(context.Background(), job, message.Inbound{Conversation: message.Conversation{Platform: "napcat", Type: "private", ID: "42"}}, commands.Response{Text: "日历订阅链接：\nhttps://life-ustc.example/ical/feed.ics", Kind: "subscription"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(outbounds) != 1 || outbounds[0].TextPolicy != message.TextPolicyLLM ||
		len(outbounds[0].Content.Parts) != 1 || !strings.Contains(outbounds[0].Content.Parts[0].Text, "https://life-ustc.example/ical/feed.ics") {
		t.Fatalf("outbounds = %#v", outbounds)
	}
}

func TestImageOnlyOutboundPolicyIsExplicitlyMarked(t *testing.T) {
	coordinator := &Coordinator{}
	outbounds, _, err := coordinator.responseOutbounds(context.Background(), store.ConversationJob{}, message.Inbound{Conversation: message.Conversation{Platform: "napcat", Type: "private", ID: "42"}}, commands.Response{Text: "宿主提示", Kind: "error"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(outbounds) != 1 || outbounds[0].TextPolicy != message.TextPolicyImageOnly || outbounds[0].Content.Parts[0].Text != "" {
		t.Fatalf("outbounds = %#v", outbounds)
	}
}

func TestFlattenResponsePartsPreservesLeadingFields(t *testing.T) {
	image := responses.NewTextImage("bus", "校车", "校车图卡")
	parts := flattenResponseParts(commands.Response{
		Text: "前置说明", Image: image, Kind: "agent",
		Parts: []commands.Response{{Text: "后续回答", TextOrigin: commands.ResponseTextOriginLLM}},
	})
	if len(parts) != 2 || parts[0].Text != "前置说明" || parts[0].Image != image || parts[1].Text != "后续回答" {
		t.Fatalf("parts = %#v", parts)
	}
}
