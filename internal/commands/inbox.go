package commands

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/notify"
	"github.com/Life-USTC/Bot/internal/store"
)

func (h Handler) inbox(ctx context.Context, ident store.Identity, args []string) string {
	if h.Life == nil {
		return h.failed("消息中心暂时不可用。")
	}
	page := 1
	mark := args[0] == "read"
	if mark && (len(args) != 2 || strings.TrimSpace(args[1]) == "") {
		return h.invalidInput("发「未读」查看消息，再回复该列表发「已读1」。")
	}
	if !mark && len(args) > 1 {
		var err error
		page, err = strconv.Atoi(args[1])
		if err != nil || page < 1 || page > 100000 {
			return h.invalidInput("请输入有效的页码。")
		}
	}
	token, err := h.accessToken(ctx, ident)
	if err != nil {
		return h.loginFailure(err)
	}
	credential, err := h.Store.Credential(ctx, ident)
	if err != nil {
		return h.commandError("无法确认消息中心权限", err)
	}
	if mark {
		if credential == nil || !notify.CanMarkWorkspaceNotificationRead(credential.Scope) {
			return h.failed("当前登录缺少消息中心写权限。请发送“登录”重新授权。")
		}
		id := strings.TrimSpace(args[1])
		if err := auth.WithRefreshVoid(ctx, h.Auth, ident, token, func(current string) error {
			return h.Life.MarkWorkspaceNotificationRead(ctx, current, id)
		}); err != nil {
			return h.notificationReadFailure(err)
		}
		h.cancelReadNotification(ctx, ident, id)
		h.markData(map[string]any{"operation": "workspace_notification_read", "id": id, "success": true})
		return "这条消息已标为已读。"
	}
	if credential == nil || !notify.HasWorkspaceNotifications(credential.Scope) {
		return h.failed("当前登录缺少消息中心读权限。请发送“登录”重新授权。")
	}
	unread := args[0] == "unread"
	result, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(current string) (life.WorkspaceNotificationPage, error) {
		return h.Life.ListWorkspaceNotifications(ctx, current, page, 5, unread)
	})
	if errors.Is(err, life.ErrIncompleteNotificationPage) {
		check := "消息"
		if unread {
			check = "未读"
		}
		if page > 1 {
			check += fmt.Sprintf("第%d页", page)
		}
		return h.failed("消息列表不完整。\n请稍后发「" + check + "」重新查看。")
	}
	if err != nil {
		return h.commandError("消息列表未能加载", err)
	}
	h.markData(map[string]any{"operation": "workspace_notification_list", "unread": unread, "result": result})
	if len(result.Data) == 0 {
		if page > 1 {
			return "这一页没有消息。"
		}
		if unread {
			return "没有未读消息。"
		}
		return "消息中心暂无消息。"
	}
	label := "全部"
	if unread {
		label = "未读"
	}
	parts := []string{fmt.Sprintf("消息中心 · %s · 第 %d/%d 页", label, page, result.Pagination.TotalPages)}
	firstUnread := 0
	for i, n := range result.Data {
		state := "未读"
		if n.ReadAt != nil {
			state = "已读"
		} else if firstUnread == 0 {
			firstUnread = i + 1
		}
		text := notify.WorkspaceNoticeText(h.Life, n, 210)
		parts = append(parts, fmt.Sprintf("%d. %s · %s\n%s", i+1, n.CreatedAt.In(lifedata.ChinaLocation()).Format("01-02 15:04"), state, text))
	}
	var hints []string
	if firstUnread > 0 && notify.CanMarkWorkspaceNotificationRead(credential.Scope) {
		hints = append(hints, fmt.Sprintf("回复本条消息发「已读%d」，标记第 %d 条。", firstUnread, firstUnread))
	}
	if hint := replyPageHint(page, result.Pagination.TotalPages); hint != "" {
		hints = append(hints, hint)
	}
	if len(hints) > 0 {
		parts = append(parts, strings.Join(hints, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

func (h Handler) notificationReadFailure(err error) string {
	if errors.Is(err, life.ErrNotificationReadUnconfirmed) {
		h.markOutcome(CapabilityOutcomeUnknown)
		return "未能确认已读状态，系统不会自动重试。\n请先发「消息」核对。"
	}
	return h.commandError("标记通知时出错", err)
}

// The server already committed the read. If the queue is unavailable, the
// next authoritative poll will reconcile it. Never replay a successful write.
func (h Handler) cancelReadNotification(ctx context.Context, ident store.Identity, id string) {
	if h.Store != nil {
		if err := h.Store.WithdrawReadNotification(ctx, ident, id); err != nil {
			h.logf("withdraw acknowledged notification failed: %v", err)
		}
	}
}
