package life

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Life-USTC/client-core/server/openapi"
)

// One limit read covers pages 1 and 2. Bound a command to eight additional
// pages, even if a server reports an arbitrarily large total.
const (
	todoPageSize    = 100
	maxCommandTodos = 1000
)

var ErrInconsistentTodoList = errors.New("inconsistent todo list")

type todoCounts struct {
	Incomplete int `json:"incomplete"`
	Completed  int `json:"completed"`
}

type todoSummary struct {
	Counts todoCounts       `json:"counts"`
	Todos  []map[string]any `json:"todos"`
}

type todoPage struct {
	Data       []map[string]any `json:"data"`
	Pagination struct {
		Page       int `json:"page"`
		PageSize   int `json:"pageSize"`
		Total      int `json:"total"`
		TotalPages int `json:"totalPages"`
	} `json:"pagination"`
	Meta struct {
		Counts todoCounts `json:"counts"`
	} `json:"meta"`
}

// Retry just one read. Preserve the stage of its last attempt for diagnostics.
func retryTodoRead[T any](ctx context.Context, read func(*T) (ReadStage, error)) (T, ReadStage, error) {
	var stage ReadStage
	result, err := retryRead(ctx, func() (T, error) {
		var out T
		var err error
		stage, err = read(&out)
		return out, err
	})
	if ctx.Err() != nil {
		// Cancellation can occur between attempts.
		stage = ReadUnspecified
	}
	return result, stage, err
}

func (c *Client) readTodoPage(ctx context.Context, token string, params openapi.ListTodosParams, page int) (todoPage, ReadStage, error) {
	params.Page = int64Ptr(int64(page))
	params.PageSize = int64Ptr(todoPageSize)
	return retryTodoRead(ctx, func(out *todoPage) (ReadStage, error) {
		resp, err := c.Typed(ctx, token).ListTodos(ctx, &params)
		return typedJSONWithStage[openapi.TodosListResponseSchema1](resp, err, "todos", out)
	})
}

// TodosDueBetween reads the complete reminder window. A full summary covers
// the first two pages. Only pagination reports the total for this window.
func (c *Client) TodosDueBetween(ctx context.Context, token string, from, to time.Time) ([]map[string]any, error) {
	opts := TodoListOptions{Completed: "false", DueAfter: from.Format(time.RFC3339), DueBefore: to.Format(time.RFC3339)}
	result, err := c.TodosWithOptions(ctx, token, opts)
	if err != nil || len(result.Todos) < TodoListLimit {
		return result.Todos, err
	}
	if len(result.Todos) > TodoListLimit {
		return nil, ErrInconsistentTodoList
	}
	seen := make(map[string]bool, len(result.Todos))
	validRows := func(rows []map[string]any) bool {
		for _, row := range rows {
			id, _ := row["id"].(string)
			if id == "" || strings.TrimSpace(id) != id || seen[id] || row["completed"] != false {
				return false
			}
			seen[id] = true
		}
		return true
	}
	if !validRows(result.Todos) {
		return nil, ErrInconsistentTodoList
	}
	const firstPage = TodoListLimit/todoPageSize + 1
	const maxPages = 100
	params := todoListParams(opts)
	var total int
	for page := firstPage; ; page++ {
		next, _, err := c.readTodoPage(ctx, token, params, page)
		if err != nil {
			return nil, err
		}
		p := next.Pagination
		if page == firstPage {
			total = p.Total
		}
		if p.Page != page || p.PageSize != todoPageSize || p.Total != total ||
			total < len(result.Todos) || total > maxPages*todoPageSize || p.TotalPages != 1+(total-1)/todoPageSize ||
			next.Data == nil || len(next.Data) != min(todoPageSize, total-len(result.Todos)) || !validRows(next.Data) {
			return nil, ErrInconsistentTodoList
		}
		result.Todos = append(result.Todos, next.Data...)
		if len(result.Todos) == total {
			return result.Todos, nil
		}
	}
}

// CommandTodos reads the canonical order used for displayed task numbers.
// Counts describe the whole account, so filtered reminder reads must not use
// them to decide whether to continue.
func (c *Client) CommandTodos(ctx context.Context, token string) (TodoListResult, error) {
	result, err := c.TodosWithOptions(ctx, token, TodoListOptions{})
	if err != nil {
		return result, err
	}
	counts := result.counts
	total := counts.Incomplete + counts.Completed
	n := len(result.Todos)
	invalid := TodoListResult{FailedAt: ReadValidation}
	if counts.Incomplete < 0 || counts.Completed < 0 || n > TodoListLimit ||
		(total != 0 && n != min(total, TodoListLimit)) {
		return invalid, ErrInconsistentTodoList
	}
	// Legacy servers may omit counts. At the limit a complete response and
	// a truncated one are indistinguishable.
	result.Limited = (total == 0 && n == TodoListLimit) || total > maxCommandTodos
	seen := make(map[string]bool, n)
	validRows := func(rows []map[string]any) bool {
		for _, row := range rows {
			id, _ := row["id"].(string)
			if id == "" || strings.TrimSpace(id) != id || seen[id] {
				return false
			}
			// The server orders pending tasks before completed tasks.
			if total > 0 && row["completed"] != (len(seen) >= counts.Incomplete) {
				return false
			}
			seen[id] = true
		}
		return true
	}
	if !validRows(result.Todos) {
		return invalid, ErrInconsistentTodoList
	}
	for page := TodoListLimit/todoPageSize + 1; len(result.Todos) < min(total, maxCommandTodos); page++ {
		next, stage, err := c.readTodoPage(ctx, token, openapi.ListTodosParams{}, page)
		if err != nil {
			return TodoListResult{FailedAt: stage}, err
		}
		p := next.Pagination
		if p.Page != page || p.PageSize != todoPageSize || p.Total != total ||
			p.TotalPages != 1+(total-1)/todoPageSize || next.Meta.Counts != counts ||
			len(next.Data) != min(todoPageSize, total-len(result.Todos)) || !validRows(next.Data) {
			return invalid, ErrInconsistentTodoList
		}
		result.Todos = append(result.Todos, next.Data...)
	}
	return result, nil
}
