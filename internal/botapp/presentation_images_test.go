package botapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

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

func TestTeacherSearchKeepsEveryCopyableCommandWithinTransportReplyLimits(t *testing.T) {
	for _, departmentWords := range []int{1, 20} {
		t.Run(fmt.Sprintf("department-%d", departmentWords), func(t *testing.T) {
			department := strings.Repeat("演示系", departmentWords)
			teachers := make([]map[string]any, 100)
			for i := range teachers {
				teachers[i] = map[string]any{
					"id": 910000 + i, "code": fmt.Sprintf("C%04d", i), "namePrimary": fmt.Sprintf("张老师%03d", i),
					"department": map[string]any{"namePrimary": department},
				}
			}
			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/catalog/teachers" || r.URL.Query().Get("pageSize") != "100" || r.Header.Get("Authorization") != "" {
					t.Errorf("unexpected teacher search %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{"data": teachers}); err != nil {
					t.Errorf("write teacher fixture: %v", err)
				}
			}))
			defer server.Close()
			handler := commands.Handler{Life: life.NewClient(server.URL, server.Client())}
			response, handled := handler.HandleResponse(t.Context(), commands.Input{Text: "老师 搜索 张 数量 100"})
			if !handled || reads.Load() != 1 || response.TextOrigin != commands.ResponseTextOriginHostAction {
				t.Fatalf("teacher search handled=%t, reads=%d, origin=%s", handled, reads.Load(), response.TextOrigin)
			}
			if got, want := strings.Contains(response.Text, department), departmentWords == 1; got != want {
				t.Fatalf("department included=%t, want %t", got, want)
			}
			for _, platform := range []string{"qqbot", "napcat"} {
				t.Run(platform, func(t *testing.T) {
					job := store.ConversationJob{ID: 53, Revision: 7, Invocation: store.ConversationJobInvocation{Name: "teacher_search"}}
					chat := message.Conversation{Platform: platform, Type: "group", ID: "100"}
					incoming := message.Inbound{Conversation: chat, Source: message.ReplyRef{MessageID: "source-m"}}
					outbounds, next, err := (&Coordinator{}).responseOutbounds(t.Context(), job, incoming, response, 0)
					if err != nil || len(outbounds) < 2 || len(outbounds) > 5 || next != len(outbounds) {
						t.Fatalf("reply count=%d, next=%d, err=%v", len(outbounds), next, err)
					}
					index := 0
					for batch, outbound := range outbounds {
						if outbound.ReplyTo == nil || outbound.ReplyTo.Sequence != batch+1 || outbound.ReplyTo.MessageID != "source-m" ||
							outbound.DedupeKey != fmt.Sprintf("conversation-job:53:revision:7:part:%d", batch) {
							t.Fatalf("batch %d routing or deduplication: %#v", batch, outbound)
						}
						if len(outbound.Content.Parts) != 1 || outbound.Content.Parts[0].Attachment != nil {
							t.Fatalf("batch %d must be one plain text part", batch)
						}
						text := outbound.Content.ExplicitTextContent()
						rows := strings.Split(text, "\n- ")
						if len(text) > 1900 || len(rows) < 2 || !utf8.ValidString(text) {
							t.Fatalf("batch %d bytes=%d rows=%d UTF-8=%t", batch, len(text), len(rows)-1, utf8.ValidString(text))
						}
						for _, row := range rows[1:] {
							if !strings.Contains(row, fmt.Sprintf("张老师%03d", index)) ||
								!strings.Contains(row, fmt.Sprintf("C%04d", index)) ||
								!strings.HasSuffix(row, fmt.Sprintf("\n  老师 查看 %d", 910000+index)) {
								t.Fatalf("row %d has the wrong label or command: %q", index, row)
							}
							index++
						}
					}
					if index != 100 {
						t.Fatalf("saw %d complete teacher rows", index)
					}
				})
			}
		})
	}
}

func TestURLBearingCommandResponseKeepsClickableText(t *testing.T) {
	coordinator := &Coordinator{}
	job := store.ConversationJob{Invocation: store.ConversationJobInvocation{Name: "subscription"}}
	outbounds, _, err := coordinator.responseOutbounds(context.Background(), job, message.Inbound{Conversation: message.Conversation{Platform: "napcat", Type: "private", ID: "42"}}, commands.Response{Text: "日历订阅链接：\nhttps://life-ustc.example/ical/feed.ics", Kind: "subscription"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(outbounds) != 1 || outbounds[0].TextPolicy != message.TextPolicyLink ||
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
