package life

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Life-USTC/client-core/server/openapi"
)

var errInvalidTodoDetail = errors.New("invalid todo detail")

// TodoDetail reads one task through the same owner-scoped endpoint as the CLI.
func (c *Client) TodoDetail(ctx context.Context, token, id string) (openapi.TodoItemSchema, error) {
	return retryRead(ctx, func() (openapi.TodoItemSchema, error) {
		var item openapi.TodoItemSchema
		resp, err := c.Typed(ctx, token).GetTodo(ctx, id)
		_, err = typedJSONWithStage[openapi.TodoItemSchema](resp, err, "todo detail", &item, requireTodoDetailFields)
		if err == nil && (item.Id != id || strings.TrimSpace(item.Title) == "" || !item.Priority.Valid() ||
			item.CreatedAt.IsZero() || item.UpdatedAt.IsZero()) {
			err = errInvalidTodoDetail
		}
		return item, err
	})
}

func requireTodoDetailFields(body []byte) error {
	var fields struct {
		Completed *bool
		Content   json.RawMessage
		DueAt     json.RawMessage
	}
	if err := json.Unmarshal(body, &fields); err != nil || fields.Completed == nil || fields.Content == nil || fields.DueAt == nil {
		return errInvalidTodoDetail
	}
	return nil
}
