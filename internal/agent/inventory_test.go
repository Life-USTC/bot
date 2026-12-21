package agent

import (
	"strings"
	"testing"
	"time"

	mcpgo "github.com/mark3labs/mcp-go/mcp"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestCachedAndFreshCampusToolsKeepOnlyChatOperations(t *testing.T) {
	blocked := []string{
		"workspace_todo_export", "catalog_future_read", "workspace_future_write", "community_user_get",
		"graphql_operation_run", "workspace_subscription_remove",
		"workspace_todo_list_extra", "WORKSPACE_TODO_LIST",
		"catalog_course_get", "catalog_section_calendar_feed_get", "catalog_teacher_search",
		"catalog_section_match_preview", "catalog_schedule_list", "catalog_young_event_list",
		"catalog_young_organizer_get", "community_comment_create", "community_section_homework_list",
		"workspace_young_event_subscription_set", "workspace_young_organizer_subscription_get",
		"workspace_subscription_kind_update", "workspace_subscription_add",
	}
	kept := []string{"workspace_saved_item_list", "workspace_saved_item_get", "workspace_saved_item_set", "workspace_notice_keyword_list", "workspace_notice_keyword_set", "workspace_young_notification_read",
		"workspace_todo_list", "workspace_todo_create", "workspace_todo_update", "workspace_todo_delete",
		"workspace_schedule_next", "workspace_notification_list", "workspace_notification_read", "catalog_rooms_map", "catalog_weather_get", "catalog_bus_route_search",
		"workspace_schedule_list", "workspace_subscription_import", "workspace_young_event_subscription_list",
		"workspace_young_organizer_subscription_list", "workspace_young_notification_list", "workspace_homework_list"}
	var tools []mcpgo.Tool
	for _, name := range append(blocked, kept...) {
		tool := mcpgo.NewTool(name)
		if name == "workspace_schedule_list" || name == "workspace_subscription_import" {
			tool.Description = "Use catalog_section_match_preview or catalog_schedule_list first."
		}
		tools = append(tools, tool)
	}
	fresh, err := campusValidatedTools(tools)
	if err != nil {
		t.Fatal(err)
	}
	for _, listed := range []map[string]mcpgo.Tool{fresh, campusToolsByName(tools)} {
		for _, name := range blocked {
			if _, present := listed[name]; present {
				t.Errorf("%s was not filtered", name)
			}
		}
		for _, name := range kept {
			tool, present := listed[name]
			if !present || strings.Contains(tool.Description, "catalog_section_") || strings.Contains(tool.Description, "catalog_schedule_list") {
				t.Errorf("unexpected %s description %q, present=%v", name, tool.Description, present)
			}
		}
	}
}

func TestMissingPrivateToolOnlyPromptsForRelevantGrant(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := db.SaveCredential(t.Context(), ident, store.Credential{ClientID: "test", AccessToken: "test", ExpiresAt: time.Now().Add(time.Hour), Scope: "workspace.saved-item:read"}); err != nil {
		t.Fatal(err)
	}
	session := newLazyMCPSession(&Service{auth: &auth.Manager{Store: db}}, ident, 0)
	session.once.Do(func() {})
	for name, needLogin := range map[string]bool{"workspace_saved_item_list": false, "workspace_saved_item_set": true, "workspace_notice_keyword_list": true, "catalog_rooms_map": false} {
		_, err := session.call(t.Context(), campusToolCallInput{Name: name, Arguments: map[string]any{"type": "room"}})
		if err == nil || strings.Contains(err.Error(), "登录") != needLogin {
			t.Errorf("%s: %v", name, err)
		}
	}
}
