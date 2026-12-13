package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/textutil"
)

func TestImportedTaskLabelsKeepNumbersAndTargets(t *testing.T) {
	const first = "期末复习\r\n2.\t\t第一章 | 例题"
	const second = "附录\u2028补交\n\n已完成：\n3.\t更正公式"
	const course = "英语\t阅读\r\n与写作 | B"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s while listing or previewing", r.Method)
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/api/workspace/todos":
			_ = json.NewEncoder(w).Encode(map[string]any{"todos": []map[string]any{
				{"id": "a", "title": first, "completed": false, "priority": "low"},
				{"id": "b", "title": second, "completed": false, "priority": "high"},
			}})
		case "/api/workspace/homeworks":
			section := map[string]any{"course": map[string]any{"namePrimary": course}}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"id": "a", "title": first, "section": section, "completionRequired": true, "submissionDueAt": "2026-09-04T01:00:00Z"},
				{"id": "b", "title": second, "section": section, "completionRequired": true, "submissionDueAt": "2026-09-04T02:00:00Z"},
			}, "pagination": map[string]int{"page": 1, "totalPages": 1}})
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ident := testIdentity()
	h := testAuthedHandler(t, server, ident)
	for _, tc := range []struct {
		query, topic string
		count        int
	}{
		{"作业 全部", "作业", 2}, {"待办 全部", "待办", 2}, {"td high", "待办", 1},
	} {
		t.Run(tc.query, func(t *testing.T) {
			reply, ok := h.HandleResponse(t.Context(), Input{Text: tc.query, Identity: ident})
			data, _ := reply.Data.(map[string]any)
			items, _ := data["items"].([]map[string]any)
			if !ok || reply.Image == nil || len(items) != tc.count {
				t.Fatalf("expected %d items with a card, got %q", tc.count, reply.Text)
			}
			last := items[len(items)-1]
			if last["number"] != 2 || last["id"] != "b" || last["title"] != second {
				t.Fatalf("changed source task: %#v", last)
			}
			for _, text := range []string{reply.Text, reply.Image.AltText} {
				plain := textutil.PlainMonospace(text)
				if strings.Count(plain, "\n2.") != 1 || strings.Contains(plain, "\n3.") || strings.Contains(plain, "\n已完成：") ||
					!strings.Contains(plain, "附录 补交 已完成： 3. 更正公式") ||
					(tc.count == 2 && !strings.Contains(plain, "期末复习 2. 第一章 | 例题")) {
					t.Errorf("title changed the list structure: %q", plain)
				}
			}
			card := reply.Image.RichText
			if strings.Count(card, "\n| 2 |") != 1 || strings.Contains(card, "## 已完成") ||
				!strings.Contains(card, "附录 补交 已完成： 3. 更正公式 |") ||
				(tc.count == 2 && !strings.Contains(card, "期末复习 2. 第一章 ｜ 例题 |")) ||
				(tc.topic == "作业" && strings.Count(card, "| 英语 阅读 与写作 ｜ B |") != 2) {
				t.Errorf("label changed card cells: %q", card)
			}
			input := Input{Identity: ident, Text: tc.topic + " 完成 2"}
			inv := ParseCommand(input.Text).Invocation
			desc, err := h.DescribeInvocation(t.Context(), input, inv.ID(), inv.Args)
			if err != nil || desc.Receipt == nil || len(desc.Invocation.Args) != 2 || desc.Invocation.Args[1] != "id:b" {
				t.Fatalf("unexpected preview target: %v, %v", desc.Invocation.Args, err)
			}
		})
	}
}
