package life

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Life-USTC/client-core/server/openapi"
)

const MaxCompletionBatch = 100

var (
	ErrInvalidCompletionBatch     = errors.New("completion batch requires 1 to 100 distinct, nonempty IDs")
	ErrUnconfirmedCompletionBatch = errors.New("could not verify completion batch results")
)

type CompletionItem struct {
	ID        string
	Completed bool
}

// CompletionResult contains only verified request identifiers and known error codes.
// The server's free-form messages and private task objects never reach the caller.
type CompletionResult struct {
	ID        string `json:"id"`
	Success   bool   `json:"success"`
	ErrorCode string `json:"errorCode,omitempty"`
}

func completionOrder(items []CompletionItem) (map[string]int, error) {
	if len(items) == 0 || len(items) > MaxCompletionBatch {
		return nil, ErrInvalidCompletionBatch
	}
	order := make(map[string]int, len(items))
	for i, item := range items {
		if _, seen := order[item.ID]; seen || item.ID == "" || strings.TrimSpace(item.ID) != item.ID {
			return nil, ErrInvalidCompletionBatch
		}
		order[item.ID] = i
	}
	return order, nil
}

func (c *Client) SetTodoCompletions(ctx context.Context, token string, items []CompletionItem) ([]CompletionResult, error) {
	order, err := completionOrder(items)
	if err != nil {
		return nil, err
	}
	body := openapi.TodoCompletionBatchRequestSchema{}
	for _, item := range items {
		body.Items = append(body.Items, struct {
			Completed bool   `json:"completed"`
			TodoId    string `json:"todoId"`
		}{Completed: item.Completed, TodoId: item.ID})
	}
	var reply completionReply
	resp, err := c.Typed(ctx, token).PatchApiTodosBatch(ctx, body)
	stage, err := typedJSONWithStage[openapi.TodoCompletionBatchResponseSchema](resp, err, "todo completions", &reply)
	return reply.verify(items, order, todoBatch, stage, err)
}

func (c *Client) SetHomeworkCompletions(ctx context.Context, token string, items []CompletionItem) ([]CompletionResult, error) {
	order, err := completionOrder(items)
	if err != nil {
		return nil, err
	}
	body := openapi.HomeworkCompletionBatchRequestSchema{}
	for _, item := range items {
		body.Items = append(body.Items, struct {
			Completed  bool   `json:"completed"`
			HomeworkId string `json:"homeworkId"`
		}{Completed: item.Completed, HomeworkId: item.ID})
	}
	var reply completionReply
	resp, err := c.Typed(ctx, token).PutApiHomeworksCompletions(ctx, body)
	stage, err := typedJSONWithStage[openapi.HomeworkCompletionBatchResponseSchema](resp, err, "homework completions", &reply)
	return reply.verify(items, order, homeworkBatch, stage, err)
}

type completionKind int

const (
	todoBatch completionKind = iota
	homeworkBatch
)

// The generated union retains raw JSON. Pointers distinguish a missing flag
// from an explicit rejection or a confirmed undo.
type completionReply struct {
	Results []completionEntry
}

type completionEntry struct {
	TodoID     string
	HomeworkID string
	Success    *bool
	Completed  *bool
	Todo       *struct {
		ID        string
		Completed *bool
	}
	CompletedAt json.RawMessage
	Error       *struct{ Code string }
}

func (reply completionReply) verify(items []CompletionItem, order map[string]int, kind completionKind, stage ReadStage, err error) ([]CompletionResult, error) {
	if err != nil {
		var httpErr HTTPError
		if stage == ReadDecode || stage == ReadProjection || (stage == ReadBody && !errors.As(err, &httpErr)) {
			return nil, ErrUnconfirmedCompletionBatch
		}
		return nil, err
	}
	if len(reply.Results) != len(items) {
		return nil, ErrUnconfirmedCompletionBatch
	}
	results := make([]CompletionResult, len(items))
	for _, entry := range reply.Results {
		id := entry.TodoID
		if kind == homeworkBatch {
			id = entry.HomeworkID
		}
		i, ok := order[id]
		if !ok || !entry.valid(kind, items[i].Completed) {
			return nil, ErrUnconfirmedCompletionBatch
		}
		delete(order, id)
		result := CompletionResult{ID: id, Success: *entry.Success}
		if entry.Error != nil {
			result.ErrorCode = entry.Error.Code
		}
		results[i] = result
	}
	return results, nil
}

func (e completionEntry) valid(kind completionKind, completed bool) bool {
	if e.Success == nil || e.Completed == nil || *e.Completed != completed {
		return false
	}
	if e.TodoID != "" && e.HomeworkID != "" {
		return false
	}
	if !*e.Success {
		if e.Error == nil || e.Todo != nil || e.CompletedAt != nil {
			return false
		}
		return e.Error.Code == "not_found" ||
			(kind == todoBatch && e.Error.Code == "forbidden") ||
			(kind == homeworkBatch && e.Error.Code == "deleted")
	}
	if e.Error != nil {
		return false
	}
	if kind == todoBatch {
		return e.CompletedAt == nil && e.Todo != nil && e.Todo.ID == e.TodoID &&
			e.Todo.Completed != nil && *e.Todo.Completed == completed
	}
	var at *time.Time
	return e.Todo == nil && json.Unmarshal(e.CompletedAt, &at) == nil && (at != nil) == completed
}
