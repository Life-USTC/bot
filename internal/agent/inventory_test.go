package agent

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mcpgo "github.com/mark3labs/mcp-go/mcp"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestAsksForCapabilityInventoryRequiresBothCompleteAndCapabilityIntent(t *testing.T) {
	for _, text := range []string{
		"简单列举一下你所有能操控的工具、MCP等",
		"你再确认一下你能调用的所有能力都有哪些",
		"不是啊，为什么一些能力不是 MCP 提供的呢，而是什么平台基础工具，你再确认一下你能调用的所有能力都有哪些，我就是开发，看起来有什么配置出错了",
		"列出完整命令清单",
	} {
		if !asksForCapabilityInventory(text) {
			t.Errorf("asksForCapabilityInventory(%q) = false", text)
		}
	}
	for _, text := range []string{
		"列出前 3 个第二课堂活动",
		"这个工具怎么用",
		"列出工具的使用方法",
		"所有第二课堂活动",
		"关闭所有提醒功能",
		"把全部课程订阅功能取消掉",
		"删除所有待办工具",
		"更新全部设置功能",
		"执行所有可用工具",
	} {
		if asksForCapabilityInventory(text) {
			t.Errorf("asksForCapabilityInventory(%q) = true", text)
		}
	}
}

func TestCapabilityInventoryIsHostGeneratedFromActualRegistries(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ident := store.Identity{Platform: "napcat", UserID: "inventory", ConversationType: "private", ConversationID: "inventory"}
	if err := db.SaveCredential(context.Background(), ident, store.Credential{
		ClientID: "client", AccessToken: "access", RefreshToken: "refresh", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	job, created, err := db.EnqueueConversationJob(t.Context(), store.ConversationJobEnqueue{
		Identity: ident, SourceEventID: "inventory", Input: store.ConversationJobInput{Text: "简单列举一下你所有能操控的工具、MCP等"},
		ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil || !created {
		t.Fatalf("enqueue inventory: created=%v err=%v", created, err)
	}
	mcpURL, mcpHTTPClient, closeMCP, _ := newAgentMCPTestServer(t)
	t.Cleanup(closeMCP)
	var modelRequests atomic.Int32
	modelServer := newAgentTestServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		modelRequests.Add(1)
	}))
	t.Cleanup(modelServer.Close)
	authManager := &auth.Manager{Store: db}
	svc, err := New(t.Context(), Config{
		Enabled: true, APIKey: "test-key", BaseURL: modelServer.URL, Model: "test-model",
		MCPBaseURL: mcpURL, AuthManager: authManager,
	}, commands.Handler{Store: db, Auth: authManager}, mcpHTTPClient)
	if err != nil {
		t.Fatal(err)
	}
	result := svc.Run(t.Context(), claimAgentInput(t, db, ident, Input{
		Text: "简单列举一下你所有能操控的工具、MCP等", Identity: ident, JobID: job.ID,
	}))
	if !result.Handled || result.State != RunStateCompleted {
		t.Fatalf("inventory result = %#v", result)
	}
	response := result.Response
	for _, expected := range []string{"search_bot_commands", "run_bot_command", "weather", "catalog_rooms_map"} {
		if !strings.Contains(response.Text, expected) {
			t.Errorf("inventory omitted %q: %s", expected, response.Text)
		}
	}
	if strings.Contains(response.Text, "catalog_young_") || strings.Contains(response.Text, "course_search") {
		t.Errorf("inventory advertised web-only tools: %s", response.Text)
	}
	if !strings.Contains(response.Text, "workspace_todo_delete") {
		t.Fatalf("inventory omitted dynamic MCP mutation: %s", response.Text)
	}
	if modelRequests.Load() != 0 {
		t.Fatalf("deterministic inventory made %d model requests", modelRequests.Load())
	}
	events, err := db.RecentConversationEvents(t.Context(), ident, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Type != store.ConversationEventUser || events[1].Type != store.ConversationEventAssistant || events[1].Content != response.Text {
		t.Fatalf("inventory events = %#v", events)
	}
}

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
