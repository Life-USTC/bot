package life

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Life-USTC/client-core/server/openapi"
)

var ErrUnconfirmedTodoWrite = errors.New("could not confirm todo change")

func (c *Client) patchTodo(ctx context.Context, token, id string, body openapi.UpdateTodoJSONRequestBody) (map[string]any, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("todo id is required")
	}
	var out struct {
		Success bool           `json:"success"`
		Todo    map[string]any `json:"todo"`
	}
	resp, err := c.Typed(ctx, token).UpdateTodo(ctx, id, body)
	stage, err := typedJSONWithStage[openapi.TodoUpdateResponseSchema](resp, err, "update todo", &out, requireTodoState)
	if err := writeResponseError(resp, stage, err, ErrUnconfirmedTodoWrite); err != nil {
		return nil, err
	}
	if !out.Success || out.Todo["id"] != id || (body.Completed != nil && out.Todo["completed"] != *body.Completed) {
		return nil, ErrUnconfirmedTodoWrite
	}
	return out.Todo, nil
}

// The generated boolean alone cannot distinguish a confirmed reopen from
// a missing or null completed field.
func requireTodoState(body []byte) error {
	var state struct {
		Todo struct {
			Completed *bool `json:"completed"`
		} `json:"todo"`
	}
	if json.Unmarshal(body, &state) != nil || state.Todo.Completed == nil {
		return ErrUnconfirmedTodoWrite
	}
	return nil
}
