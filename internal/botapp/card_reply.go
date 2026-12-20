package botapp

import (
	"encoding/json"
	"strings"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
)

type numberedItem struct {
	Number int    `json:"number"`
	ID     string `json:"id"`
}

// Only copy information needed for the next action. Read the structured
// result, never numbers, links or user-provided text in an image or quote.
func privateResponseContext(userID string, inv commands.Invocation, response commands.Response) *message.ResponseContext {
	switch inv.ID() {
	case commands.CapabilityTodo, commands.CapabilityHomework, commands.CapabilityNotify, commands.CapabilitySchedule, commands.CapabilityCalendar, commands.CapabilityNextClass, commands.CapabilityExam:
	default:
		return nil
	}
	for _, part := range flattenResponseParts(response) {
		if part.Kind != string(inv.ID()) || part.Data == nil {
			continue
		}
		ref := &message.PrivateReply{UserID: userID, Capability: string(inv.ID())}
		switch inv.ID() {
		case commands.CapabilityTodo, commands.CapabilityHomework, commands.CapabilityNotify, commands.CapabilityExam:
			if !bindPage(ref, inv, part.Data) {
				continue
			}
		}
		return &message.ResponseContext{Private: ref}
	}
	return nil
}

func bindPage(ref *message.PrivateReply, inv commands.Invocation, data any) bool {
	// Restored responses contain JSON values instead of the original Go types.
	encoded, err := json.Marshal(data)
	if err != nil {
		return false
	}
	var result struct {
		Operation             string
		Items                 []numberedItem
		Page, PageSize, Total int
		Result                struct {
			Data       []numberedItem
			Pagination struct{ Page, TotalPages int }
		}
	}
	if json.Unmarshal(encoded, &result) != nil {
		return false
	}
	current := result.Page
	var pages int
	switch inv.ID() {
	case commands.CapabilityNotify:
		if result.Operation != "workspace_notification_list" {
			return false
		}
		current, pages = result.Result.Pagination.Page, result.Result.Pagination.TotalPages
		result.Items = result.Result.Data
		for i := range result.Items {
			result.Items[i].Number = i + 1
		}
	default:
		operation := "list"
		if inv.ID() == commands.CapabilityExam {
			operation = "exams"
		}
		if result.Operation != operation {
			return false
		}
		if result.PageSize > 0 && result.Total > 0 {
			pages = 1 + (result.Total-1)/result.PageSize
		}
	}
	ref.IDs = make(map[int]string, len(result.Items))
	seen := make(map[string]bool, len(result.Items))
	for _, item := range result.Items {
		if item.Number < 1 || item.ID == "" || strings.TrimSpace(item.ID) != item.ID || strings.ContainsAny(item.ID, "\r\n\t") || ref.IDs[item.Number] != "" || seen[item.ID] {
			return false
		}
		ref.IDs[item.Number] = item.ID
		seen[item.ID] = true
	}
	if current > 1 && current <= pages {
		ref.Previous = commands.ReplyPageArgs(inv, current-1)
	}
	if current > 0 && current < pages {
		ref.Next = commands.ReplyPageArgs(inv, current+1)
	}
	return true
}
