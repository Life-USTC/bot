package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/notify"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

func organizerFavorites(args []string) bool {
	return firstArgIn(args, "主办方", "organizer", "组织", "关注")
}

func youngSubscriptionArgsAcceptable(args []string) bool {
	if organizerFavorites(args) || firstArgIn(args, "活动", "event", "报名") {
		args = args[1:]
	}
	return len(args) == 0 || len(args) == 1 && (firstArgIsHelp(args) || firstArgIn(args, "列表", "list"))
}

func (h Handler) youngSubscriptions(ctx context.Context, ident store.Identity, args []string) string {
	token, authErr := h.accessToken(ctx, ident)
	if authErr != nil {
		return h.loginFailure(authErr)
	}
	title := "活动"
	var names []string
	if organizerFavorites(args) {
		title = "主办方"
		states, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) ([]life.YoungOrganizerSubscription, error) {
			return h.Life.ListAllYoungOrganizerSubscriptions(ctx, token)
		})
		if err != nil {
			return h.commandError("关注的主办方查不到：", err)
		}
		for _, state := range states {
			name := ""
			if state.Organizer != nil {
				name = state.Organizer.Name
			}
			names = append(names, textutil.FirstNonEmpty(name, "未命名主办方"))
		}
	} else {
		states, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) ([]life.YoungEventSubscription, error) {
			return h.Life.ListAllYoungEventSubscriptions(ctx, token)
		})
		if err != nil {
			return h.commandError("跟踪的活动查不到：", err)
		}
		for _, state := range states {
			name := ""
			if state.Event != nil {
				name = state.Event.Name
			}
			names = append(names, textutil.FirstNonEmpty(name, "未命名活动"))
		}
	}
	page, verb := trackedPage, "跟踪"
	if organizerFavorites(args) {
		page, verb = followedPage, "关注"
	}
	link := h.Life.WebURL(page)
	h.markData(map[string]any{"type": "favorites", "kind": title, "names": names, "url": link})
	if len(names) == 0 {
		return "还没有" + verb + "的" + title + "。\n" + link
	}
	lines := []string{fmt.Sprintf("%s的%s（%d）", verb, title, len(names))}
	for i, name := range names[:min(len(names), 10)] {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, name))
	}
	return strings.Join(append(lines, link), "\n")
}

func (h Handler) youngNotifications(ctx context.Context, ident store.Identity, args []string) string {
	reply, _ := notify.GuildNoticeText(h.Life, ident, h.youngNotificationReply(ctx, ident, args))
	return reply
}

func (h Handler) youngNotificationReply(ctx context.Context, ident store.Identity, args []string) string {
	if !store.IsDirectConversation(ident) {
		return h.forbidden("请在私聊里查看或设置通知。")
	}
	token, authErr := h.accessToken(ctx, ident)
	if authErr != nil {
		return h.loginFailure(authErr)
	}
	var unread *bool
	if len(args) > 0 && (normToken(args[0]) == "未读" || normToken(args[0]) == "unread") {
		value := true
		unread = &value
	}
	notifications, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) ([]life.YoungNotification, error) {
		return h.Life.ListAllYoungNotifications(ctx, token, unread)
	})
	if err != nil {
		return h.commandError("第二课堂通知查不到：", err)
	}
	h.markData(map[string]any{"operation": "notification_list", "data": notifications})
	if len(notifications) == 0 {
		return "暂无第二课堂通知。"
	}
	lines := []string{"第二课堂通知："}
	for i, item := range notifications {
		status := "已读"
		if item.ReadAt == "" {
			status = "未读"
		}
		lines = append(lines, fmt.Sprintf("%d. [%s] %s · %s", i+1, status, textutil.FirstNonEmpty(item.Title, item.Kind), item.CreatedAt))
		if item.Body != "" {
			lines = append(lines, "   "+item.Body)
		}
		if item.YoungID != "" {
			if link := h.Life.YoungEventURL(item.YoungID); link != "" {
				lines = append(lines, "   活动链接："+link)
			}
		}
		if item.OrganizerID != "" {
			if link := h.Life.YoungOrganizerURL(item.OrganizerID); link != "" {
				lines = append(lines, "   主办方链接："+link)
			}
		}
	}
	lines = append(lines, h.Life.WebURL("/workspace/notifications"))
	return strings.Join(lines, "\n")
}

func youngNotificationArgsAcceptable(args []string) bool {
	return len(args) == 0 || len(args) == 1 && (firstArgIsHelp(args) || firstArgIn(args, "未读", "unread"))
}
