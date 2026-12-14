package botapp

import (
	"encoding/json"
	"strings"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
)

func todoListResponseContext(userID string, response commands.Response) *message.ResponseContext {
	for _, part := range flattenResponseParts(response) {
		if part.Kind != string(commands.CapabilityTodo) || part.Data == nil {
			continue
		}
		data, err := json.Marshal(part.Data)
		if err != nil {
			continue
		}
		var list struct {
			Operation string `json:"operation"`
			Items     []struct {
				Number int    `json:"number"`
				ID     string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(data, &list); err != nil || list.Operation != "list" {
			continue
		}
		ids := make(map[int]string, len(list.Items))
		for _, item := range list.Items {
			if item.Number < 1 || item.ID == "" || strings.TrimSpace(item.ID) != item.ID || ids[item.Number] != "" {
				return nil
			}
			ids[item.Number] = item.ID
		}
		return &message.ResponseContext{TodoList: &message.TodoListReference{UserID: userID, IDs: ids}}
	}
	return nil
}
