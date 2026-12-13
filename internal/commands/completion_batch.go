package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
)

func (h Handler) setCompletionBatch(ctx context.Context, ident store.Identity, token string, kind CapabilityID, rows []map[string]any, targets []string, completed bool) string {
	// A homework lookup may have recorded the whole list. Never present it as
	// the result of a write, even if validation fails before the request.
	h.markData(nil)
	send, check := h.Life.SetTodoCompletions, "td all"
	if kind == CapabilityHomework {
		send, check = h.Life.SetHomeworkCompletions, "作业 all"
	} else if kind != CapabilityTodo {
		return h.invalidInput("仅支持批量修改待办或作业。")
	}
	items := make([]life.CompletionItem, 0, len(targets))
	titles := make([]string, 0, len(targets))
	missing := []string{}
	for _, target := range targets {
		id, explicit := todoTargetID(target)
		if explicit && id == "" {
			return h.invalidInput("id: 后需要填写完整 ID，本次未提交。")
		}
		title := ""
		// Only Todo permits direct writes by ID without a list lookup.
		if !explicit || kind != CapabilityTodo {
			row, ok := resolveByTarget(rows, target)
			if !ok {
				missing = append(missing, target)
				continue
			}
			id = lifedata.FirstString(row, "id")
			title = lifedata.FirstString(row, "title")
			if id == "" {
				return h.failed("有条目缺少 ID，本次未提交。")
			}
		}
		if strings.TrimSpace(title) == "" {
			title = id
		}
		items = append(items, life.CompletionItem{ID: id, Completed: completed})
		titles = append(titles, title)
	}
	if len(items) == 0 {
		return h.notFound("没有找到唯一匹配的条目。发「" + check + "」核对编号。")
	}
	if len(items) > life.MaxCompletionBatch {
		return h.invalidInput(fmt.Sprintf("一次最多修改 %d 条，请分批提交。", life.MaxCompletionBatch))
	}
	results, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) ([]life.CompletionResult, error) {
		return send(ctx, token, items)
	})
	switch {
	case errors.Is(err, life.ErrInvalidCompletionBatch):
		return h.invalidInput("有重复或无效的 ID，本次未提交。请核对每个目标只出现一次。")
	case errors.Is(err, life.ErrUnconfirmedCompletionBatch), mutationResultUnknown(err):
		h.markOutcome(CapabilityOutcomeUnknown)
		return "无法确认本次修改。请先发「" + check + "」核对结果，系统不会自动重试。"
	case err != nil:
		return h.commandError("批量更新失败：", err)
	}
	return h.completionReport(kind, completed, results, titles, missing)
}

func (h Handler) completionReport(kind CapabilityID, completed bool, results []life.CompletionResult, titles, missing []string) string {
	idField, noun, action := "TodoID", "", "恢复"
	if kind == CapabilityHomework {
		idField, noun, action = "HomeworkID", "作业", "取消完成"
	}
	if completed {
		action = "完成"
	}
	items := make([]map[string]any, 0, len(results))
	done := make([]string, 0, len(results))
	var failures []string
	for i, result := range results {
		if result.Success {
			items = append(items, map[string]any{idField: result.ID, "Completed": completed})
			done = append(done, titles[i])
			continue
		}
		reason := "未找到"
		switch result.ErrorCode {
		case "deleted":
			reason = "已删除"
		case "forbidden":
			reason = "无权限"
		}
		failures = append(failures, "- "+titles[i]+"（"+reason+"）")
	}
	h.markData(map[string]any{
		"operation": "set_completion",
		"completed": completed,
		"items":     items,
		"targets":   done,
		"missing":   missing,
		"results":   results,
	})
	var lines []string
	if len(done) > 0 {
		lines = append(lines, fmt.Sprintf("已%s %d 条%s：", action, len(done), noun))
		for _, title := range done {
			lines = append(lines, "- "+title)
		}
	}
	if len(failures) > 0 {
		lines = append(lines, fmt.Sprintf("更新失败 %d 条%s：", len(failures), noun))
		lines = append(lines, failures...)
	}
	if len(missing) > 0 {
		lines = append(lines, "未匹配："+strings.Join(missing, ", "))
	}
	if len(missing) > 0 || len(failures) > 0 {
		h.markOutcome(CapabilityOutcomeFailed)
	}
	return strings.Join(lines, "\n")
}
