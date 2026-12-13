package commands

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func (h Handler) listTodos(ctx context.Context, ident store.Identity, token string, opts life.TodoListOptions, requestedPage int) string {
	filter, err := todoCommandFilter(opts)
	if err != nil {
		return h.invalidInput(err.Error())
	}
	result, err := h.readCommandTodos(ctx, ident, token)
	if err != nil {
		return h.todoReadError(err)
	}
	// Filter the canonical order locally so every displayed number still
	// identifies the same task in a follow-up command.
	numbered := filter.numbered(result.Todos)
	command := func(page int) string {
		return todoListPageCommand(opts, page)
	}
	// Share the exact page selection with the structured response. Only
	// displayed tasks should enter a conversation's model history.
	items := make([]map[string]any, 0, min(len(numbered), fullListPageSize))
	reply, ok := formatListPage("待办：", len(numbered), requestedPage, command, func(i int) string {
		entry := numbered[i]
		item := maps.Clone(entry.todo)
		item["number"] = entry.number
		items = append(items, item)
		return formatNumberedLine(entry.number, formatTodo(entry.todo))
	})
	var warning string
	if result.Limited {
		warning = fmt.Sprintf("已达到读取上限（%d 条）。请到网页查看完整列表，修改时请用 id:<完整ID>。", len(result.Todos))
	}
	if !ok && result.Limited {
		return h.invalidInput("已读取的记录中没有这一页。" + warning)
	}
	if !ok {
		return h.invalidInput(listPageOutOfRange("待办", len(numbered), command))
	}
	h.markData(map[string]any{
		"operation": "list",
		"items":     items,
		"filter":    opts,
		"page":      requestedPage,
		"pageSize":  fullListPageSize,
		"total":     len(numbered),
		"limited":   result.Limited,
	})
	if len(numbered) == 0 {
		reply = "没有待办。"
		if result.Limited {
			reply = "在已读取的记录中，没有待办符合条件。"
		}
	}
	if result.Limited {
		reply += "\n" + warning
	}
	return reply
}

func (h Handler) readCommandTodos(ctx context.Context, ident store.Identity, token string) (life.TodoListResult, error) {
	result, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) (life.TodoListResult, error) {
		return h.Life.CommandTodos(ctx, token)
	})
	if err != nil {
		h.logTodoReadFailure(err, result.FailedAt)
	}
	return result, err
}

var errLimitedTodoTargets = errors.New("incomplete todo target list")

// A title that appears unique in a partial list can match another task
// later. Use the same completeness check for confirmation and execution.
func (h Handler) todoTargets(ctx context.Context, ident store.Identity, token string) ([]map[string]any, error) {
	result, err := h.readCommandTodos(ctx, ident, token)
	if err != nil {
		return nil, err
	}
	if result.Limited {
		return nil, errLimitedTodoTargets
	}
	return result.Todos, nil
}

func (h Handler) todoReadError(err error) string {
	if errors.Is(err, errLimitedTodoTargets) {
		return h.failed("待办列表未读全，没有修改任何待办。请用 id:<完整ID> 指定待办。")
	}
	if h.execution != nil && h.execution.effect != EffectRead && !requiresAuthorization(err) {
		return h.failed("待办列表读取失败，没有修改任何待办。请稍后发送「td all」核对编号。")
	}
	if errors.Is(err, life.ErrMissingTodoList) || errors.Is(err, life.ErrInconsistentTodoList) {
		return h.failed("待办列表数据不完整。请稍后发送「td」重新查看。")
	}
	return h.commandError("待办查不到：", err)
}
