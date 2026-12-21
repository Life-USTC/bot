package agent

import (
	"encoding/json"
	"testing"

	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

func TestCampusSearchRanksHomeworkActionAboveNestedOutputFields(t *testing.T) {
	// Shared response envelopes include homework and createdAt even for tools
	// whose actions have nothing to do with creating homework.
	output := json.RawMessage(`{"type":"object","properties":{"data":{"type":"object","properties":{"homework":{"type":"object","properties":{"createdAt":{"type":"string"}}}}}}}`)
	input := json.RawMessage(`{"type":"object","properties":{"sectionJwId":{"type":"string"},"title":{"type":"string"}},"required":["sectionJwId","title"]}`)
	ordinaryWrite := false
	create := mcpgo.Tool{
		Name: "community_section_homework_create", Title: "Create section homework",
		Description:    "Create a homework item for a section.",
		RawInputSchema: input, RawOutputSchema: output,
		Annotations: mcpgo.ToolAnnotation{ReadOnlyHint: &ordinaryWrite, DestructiveHint: &ordinaryWrite},
	}
	session := &lazyMCPSession{tools: map[string]mcpgo.Tool{create.Name: create}}
	session.once.Do(func() {})
	for _, name := range []string{"community_comment_create", "community_comment_get", "community_comment_list", "community_description_get", "community_description_set"} {
		session.tools[name] = mcpgo.Tool{Name: name, RawOutputSchema: output}
	}
	for _, query := range []string{"create homework", "手动创建作业", "新增课程作业"} {
		t.Run(query, func(t *testing.T) {
			result, err := session.search(t.Context(), campusToolSearchInput{Query: query})
			if err != nil {
				t.Fatal(err)
			}
			var docs []campusToolDocumentation
			if err := json.Unmarshal([]byte(result), &docs); err != nil {
				t.Fatal(err)
			}
			if len(docs) == 0 || docs[0].Name != create.Name {
				names := make([]string, len(docs))
				for i, doc := range docs {
					names[i] = doc.Name
				}
				t.Fatalf("homework creation must rank first, got %v", names)
			}
			if string(docs[0].InputSchema) != string(input) || string(docs[0].OutputSchema) != string(output) || docs[0].Effect != campusEffectWrite {
				t.Fatalf("discovery changed the tool contract: %+v", docs[0])
			}
		})
	}
	// Parameter-only searches still find the tool's complete input contract.
	result, err := session.search(t.Context(), campusToolSearchInput{Query: "sectionJwId"})
	if err != nil {
		t.Fatal(err)
	}
	var docs []campusToolDocumentation
	if err := json.Unmarshal([]byte(result), &docs); err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Name != create.Name {
		t.Fatalf("parameter search lost homework creation: %+v", docs)
	}
}

func TestPrivateWorkspaceDiscoveryInChinese(t *testing.T) {
	cases := map[string]string{
		"我收藏了哪些教室":  "workspace_saved_item_list",
		"有没有收藏":     "workspace_saved_item_get",
		"取消收藏":      "workspace_saved_item_set",
		"我关注了哪些关键词": "workspace_notice_keyword_list",
		"取消关注关键词":   "workspace_notice_keyword_set",
		"把二课消息标为已读": "workspace_young_notification_read",
	}
	tools := map[string]mcpgo.Tool{}
	for _, name := range cases {
		tools[name] = mcpgo.NewTool(name)
	}
	for _, name := range []string{"workspace_young_notification_list", "workspace_notification_read", "workspace_link_pin_set", "workspace_subscription_import", "catalog_rooms_map"} {
		tools[name] = mcpgo.NewTool(name)
	}
	s := &lazyMCPSession{tools: chatTools(tools)}
	s.once.Do(func() {})
	for q, want := range cases {
		result, err := s.search(t.Context(), campusToolSearchInput{Query: q})
		var docs []campusToolDocumentation
		if err != nil || json.Unmarshal([]byte(result), &docs) != nil || len(docs) == 0 || docs[0].Name != want {
			t.Errorf("%s: want %s, got %s err=%v", q, want, result, err)
		}
	}
}

func TestGenericFavoritesCannotChangeSubscriptions(t *testing.T) {
	for _, kind := range []string{"event", "organizer", "section", "future"} {
		if validateFavoriteChange("workspace_saved_item_set", map[string]any{"type": kind}) == nil {
			t.Error(kind)
		}
	}
	for _, kind := range []string{"room", "publication", "course", "teacher"} {
		if err := validateFavoriteChange("workspace_saved_item_set", map[string]any{"type": kind}); err != nil {
			t.Error(err)
		}
	}
}
