package commands

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/client-core/server/openapi"
)

// A position or explicit ID selects a single item.
// Ordinary titles and the "待办 查看" list shortcut keep their original behavior.
func todoDetailArgs(args []string) bool {
	if !hasArgs(args) {
		return false
	}
	action := normToken(args[0])
	if len(args) == 1 {
		return action == "get"
	}
	if action != "get" && action != "查看" {
		return false
	}
	if len(args) == 2 && targetNumberPattern.MatchString(args[1]) {
		return true
	}
	prefix, _ := splitTodoDetailReference(args[1])
	return strings.EqualFold(prefix, "id")
}

func splitTodoDetailReference(ref string) (prefix, id string) {
	separator := strings.IndexAny(ref, ":：=＝")
	if separator < 0 {
		return ref, ""
	}
	mark, width := utf8.DecodeRuneInString(ref[separator:])
	if mark == '=' || mark == '＝' {
		// Recognize the reference as a lookup attempt and return usage.
		return ref[:separator], ""
	}
	return ref[:separator], ref[separator+width:]
}

func (h Handler) todoDetail(ctx context.Context, ident store.Identity, args []string) string {
	const usage = "发送「待办」查看序号，再发「待办1」查看第一条。"
	if len(args) != 1 {
		return h.invalidInput(usage)
	}
	ref := args[0]
	if targetNumberPattern.MatchString(ref) {
		token, err := h.accessToken(ctx, ident)
		if err != nil {
			return h.loginFailure(err)
		}
		items, err := h.todoTargets(ctx, ident, token)
		if err != nil {
			return h.todoReadError(err)
		}
		item, ok := resolveTodo(items, ref)
		id := lifedata.FirstString(item, "id")
		if !ok || id == "" {
			return h.notFound("没找到这个序号。发送「待办」查看最新列表。")
		}
		ref = "id:" + id
	}
	prefix, id := splitTodoDetailReference(ref)
	id = strings.TrimSpace(id)
	if !strings.EqualFold(prefix, "id") || id == "" || id == "." || id == ".." ||
		strings.ContainsAny(id, ",，、") || strings.ContainsFunc(id, unicode.IsControl) {
		return h.invalidInput(usage)
	}
	// List lookup may have refreshed the credential. Use the current one.
	token, authErr := h.accessToken(ctx, ident)
	if authErr != nil {
		return h.loginFailure(authErr)
	}
	item, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) (openapi.TodoItemSchema, error) {
		return h.Life.TodoDetail(ctx, token, id)
	})
	if err != nil {
		if status, ok := errors.AsType[life.HTTPError](err); ok && status.StatusCode == http.StatusNotFound {
			return h.notFound("找不到这条待办。请核对当前账号和完整 ID。")
		}
		return h.commandError("待办详情查不到：", err)
	}
	h.markData(map[string]any{"operation": "detail", "item": item})

	status := "未完成"
	if item.Completed {
		status = "已完成"
	}
	priorities := map[openapi.TodoItemSchemaPriority]string{
		openapi.TodoItemSchemaPriorityLow:    "低",
		openapi.TodoItemSchemaPriorityMedium: "普通",
		openapi.TodoItemSchemaPriorityHigh:   "高",
	}
	deadline := "截止：未设置"
	if item.DueAt != nil {
		deadline = "截止（北京时间）：\n" + item.DueAt.In(lifedata.ChinaLocation()).Format("2006-01-02 15:04")
	}
	lines := []string{listCell(item.Title), "状态：" + status, "优先级：" + priorities[item.Priority], deadline}
	if item.Content != nil && strings.TrimSpace(*item.Content) != "" {
		lines = append(lines, "", "备注：", strings.TrimSpace(*item.Content))
	}
	reply := strings.Join(lines, "\n")
	// Keep long or multiline notes readable through the existing text path.
	if len(reply) > 1800 || strings.Count(reply, "\n") >= 32 {
		return h.copyableAction(reply)
	}
	return reply
}
