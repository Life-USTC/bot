// Package chataccess lists the remote operations supported by the private Bot.
// Server authorization and the caller's tools/list still restrict this set.
package chataccess

import (
	"maps"
	"slices"
)

// Only explicitly reviewed tools are discoverable or callable. Empty scope
// lists identify public reads. Keep these entries aligned with Server's MCP
// tool-scopes.ts, including multi-feature operations such as schedule_next.
var tools = map[string][]string{
	"catalog_bus_timetable_get":  {},
	"catalog_bus_route_list":     {},
	"catalog_bus_route_get":      {},
	"catalog_bus_route_search":   {},
	"catalog_bus_departure_next": {},
	"catalog_link_list":          {},
	"catalog_weather_get":        {},
	"catalog_rooms_map":          {},
	"catalog_semester_list":      {},
	"catalog_semester_current":   {},

	"account_profile_get":                         {"account.profile:read"},
	"account_client_activity_list":                {"account.client-activity:read"},
	"workspace_todo_list":                         {"workspace.todo:read"},
	"workspace_todo_create":                       {"workspace.todo:write"},
	"workspace_todo_update":                       {"workspace.todo:write"},
	"workspace_todo_delete":                       {"workspace.todo:write"},
	"workspace_homework_list":                     {"workspace.homework:read"},
	"workspace_homework_completion_set":           {"workspace.homework:write"},
	"workspace_young_event_subscription_list":     {"workspace.young-subscription:read"},
	"workspace_young_organizer_subscription_list": {"workspace.young-subscription:read"},
	"workspace_young_notification_list":           {"workspace.young-notification:read"},
	"workspace_saved_item_list":                   {"workspace.saved-item:read"},
	"workspace_saved_item_get":                    {"workspace.saved-item:read"},
	"workspace_saved_item_set":                    {"workspace.saved-item:write"},
	"workspace_notice_keyword_list":               {"workspace.notice-keyword:read"},
	"workspace_notice_keyword_set":                {"workspace.notice-keyword:write"},
	"workspace_young_notification_read":           {"workspace.young-notification:write"},
	"workspace_notification_list":                 {"workspace.notification:read"},
	"workspace_notification_read":                 {"workspace.notification:write"},
	"workspace_notification_preferences_get":      {"workspace.notification-preference:read"},
	"workspace_notification_preference_set":       {"workspace.notification-preference:write"},
	"workspace_weather_reminders_get":             {"workspace.notification-preference:read"},
	"workspace_weather_reminders_set":             {"workspace.notification-preference:write"},
	"workspace_reminder_list":                     {"workspace.reminder:read"},
	"workspace_reminder_create":                   {"workspace.reminder:write"},
	"workspace_reminder_update":                   {"workspace.reminder:write"},
	"workspace_reminder_delete":                   {"workspace.reminder:write"},
	"workspace_calendar_feed_get":                 {"workspace.subscription:read"},
	"workspace_calendar_event_list":               {"workspace.calendar:read"},
	"workspace_calendar_timeline_get":             {"workspace.calendar:read"},
	"workspace_subscription_list":                 {"workspace.subscription:read"},
	"workspace_subscription_import":               {"workspace.subscription:write"},
	"workspace_bus_preferences_get":               {"workspace.bus-preferences:read"},
	"workspace_bus_preferences_set":               {"workspace.bus-preferences:write"},
	"workspace_snapshot_get":                      {"workspace.overview:read"},
	"workspace_deadline_list":                     {"workspace.overview:read"},
	"workspace_overview_get":                      {"workspace.overview:read"},
	"workspace_schedule_next":                     {"workspace.overview:read", "workspace.schedule:read"},
	"workspace_schedule_list":                     {"workspace.schedule:read"},
	"workspace_exam_list":                         {"workspace.exam:read"},
	"workspace_link_pin_list":                     {"workspace.link-pin:read"},
	"workspace_link_pin_set":                      {"workspace.link-pin:write"},
	"workspace_upload_list":                       {"workspace.upload:read"},
	"workspace_upload_rename":                     {"workspace.upload:write"},
	"workspace_upload_delete":                     {"workspace.upload:write"},
}

// Allows reports whether a server tool is supported in chat.
func Allows(name string) bool {
	_, ok := tools[name]
	return ok
}

// RequiredScopes returns only the grants used by this individual tool.
func RequiredScopes(name string) []string { return slices.Clone(tools[name]) }

// ToolScopes returns a stable, deduplicated set for device authorization.
func ToolScopes() []string {
	unique := make(map[string]struct{})
	for _, scopes := range tools {
		for _, scope := range scopes {
			unique[scope] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(unique))
}
