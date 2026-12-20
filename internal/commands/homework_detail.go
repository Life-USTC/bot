package commands

import (
	"context"
	"strings"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

// Keep the full list's numbering, including hidden completed entries. Quoted
// cards supply an exact ID, so a reorder cannot change which assignment opens.
func (h Handler) homeworkDetail(ctx context.Context, ident store.Identity, token, target string) string {
	items, err := h.homeworks(ctx, ident, token)
	if err != nil {
		return h.commandError("作业查不到：", err)
	}
	item, ok := resolveHomework(items, target)
	if !ok {
		return h.notFound("没找到这条作业。发「全部作业」核对最新列表。")
	}

	title := listCell(lifedata.FirstString(item, "title"))
	if title == "" {
		title = "未命名作业"
	}
	course := listCell(lifedata.HomeworkCourseLabel(item))
	status := lifedata.HomeworkStatusLabel(item)
	if lifedata.HomeworkCompleted(item) {
		status = "已完成"
	} else if status == "" {
		status = "未完成"
	}
	due := lifedata.FirstString(item, "submissionDueAt")
	deadline := "未设置"
	if parsed, ok := lifedata.ParseAPITime(due); ok {
		deadline = parsed.In(lifedata.ChinaLocation()).Format("2006-01-02 15:04")
	} else if due != "" {
		deadline = "时间待核对"
	}
	body := strings.TrimSpace(lifedata.NestedString(item, "description", "content"))
	h.markData(map[string]any{"operation": "detail", "item": map[string]any{
		"title": title, "course": course, "status": status, "submissionDueAt": due, "description": body,
	}})

	lines := []string{"作业详情：", title}
	if course != "" {
		lines = append(lines, "课程："+course)
	}
	lines = append(lines, "状态："+status, "截止："+deadline)
	if body != "" {
		lines = append(lines, "", "作业要求：", body)
	}
	reply := strings.Join(lines, "\n")
	if message.ContainsURL(reply) || len(reply) > 1800 || strings.Count(reply, "\n") >= 32 {
		return h.copyableAction(reply)
	}
	return reply
}
