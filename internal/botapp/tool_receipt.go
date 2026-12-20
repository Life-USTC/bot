package botapp

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Only summarize a known operation when every supplied argument can be
// represented. A new field or nested value falls back to the full redacted
// invocation, never a partial description of what is about to change.
func friendlyToolReceipt(name, arguments, status string) (string, bool) {
	var action string
	switch name {
	case "workspace_todo_create":
		action = "添加待办"
	case "workspace_todo_update":
		action = "修改待办"
	case "workspace_todo_delete":
		action = "删除待办"
	case "workspace_todo_list":
		action = "查看待办"
	case "workspace_schedule_list":
		action = "查看课表"
	case "workspace_schedule_next":
		action = "查看下节课"
	case "workspace_exam_list":
		action = "查看考试"
	case "workspace_homework_list":
		action = "查看作业"
	case "catalog_rooms_map":
		action = "查教室位置"
	case "catalog_weather_get":
		action = "查天气"
	case "catalog_bus_departure_next":
		action = "查下一班车"
	case "get_current_time":
		action = "查看时间"
	case "search_bot_commands":
		action = "查看命令用法"
	default:
		return "", false
	}
	var params map[string]json.RawMessage
	if arguments != "" && json.Unmarshal([]byte(arguments), &params) != nil {
		return "", false
	}
	lines := []string{action + "（" + status + "）"}
	for _, field := range []struct{ key, label string }{
		{"id", "编号"}, {"title", "标题"}, {"content", "内容"}, {"priority", "优先级"}, {"dueAt", "截止时间"}, {"completed", "状态"},
		{"code", "代码"}, {"room", "教室"}, {"campus", "校区"}, {"date", "日期"}, {"timezone", "时区"}, {"query", "关键词"},
		{"includeCompleted", "含已完成"}, {"limit", "条数"}, {"mode", "模式"},
	} {
		raw, ok := params[field.key]
		if !ok {
			continue
		}
		delete(params, field.key)
		value := string(raw)
		switch value[0] {
		case '{', '[':
			return "", false
		case '"':
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return "", false
			}
			if s == "" || strings.TrimSpace(s) != s || strings.ContainsAny(s, "\r\n\t") {
				s = strconv.Quote(s)
			}
			if field.key == "priority" {
				switch s {
				case "low":
					s = "低"
				case "medium":
					s = "中"
				case "high":
					s = "高"
				}
			}
			value = s
		case 'n':
			if name == "workspace_todo_update" && (field.key == "content" || field.key == "dueAt") {
				value = "清空"
			} else {
				return "", false
			}
		case 't':
			value = "是"
			if field.key == "completed" {
				value = "已完成"
			}
		case 'f':
			value = "否"
			if field.key == "completed" {
				value = "未完成"
			}
		}
		lines = append(lines, field.label+" "+value)
	}
	if len(params) != 0 {
		return "", false
	}
	return strings.Join(lines, "\n"), true
}
