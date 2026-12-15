package commands

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/client-core/server/openapi"
)

// Recognize exact-ID requests and incomplete forms of the same syntax.
// Ordinary titles and the "待办 查看" list shortcut keep their original behavior.
func todoDetailArgs(args []string) bool {
	if len(args) == 1 {
		return firstArgIs(args, "get")
	}
	if len(args) < 2 || !firstArgIn(args, "get", "查看") {
		return false
	}
	ref := normToken(args[1])
	return ref == "id" || strings.HasPrefix(ref, "id:")
}

func (h Handler) todoDetail(ctx context.Context, ident store.Identity, args []string) string {
	const usage = "请提供一个完整的待办 ID。例如：待办 查看 id:<完整ID>"
	if len(args) != 1 {
		return h.invalidInput(usage)
	}
	prefix, id, _ := strings.Cut(args[0], ":")
	id = strings.TrimSpace(id)
	if !strings.EqualFold(prefix, "id") || id == "" || id == "." || id == ".." ||
		strings.ContainsAny(id, ",，、") || strings.ContainsFunc(id, unicode.IsControl) {
		return h.invalidInput(usage)
	}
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
