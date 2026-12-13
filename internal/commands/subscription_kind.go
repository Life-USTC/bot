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
	"github.com/Life-USTC/Bot/internal/store"
)

func normalizeSubscriptionKind(value string) string {
	switch normToken(value) {
	case "普通", lifedata.SubscriptionKindRegular:
		return lifedata.SubscriptionKindRegular
	case "助教", lifedata.SubscriptionKindTeachingAssistant:
		return lifedata.SubscriptionKindTeachingAssistant
	case "旁听", lifedata.SubscriptionKindAuditor:
		return lifedata.SubscriptionKindAuditor
	default:
		return ""
	}
}

func parseSubscriptionKind(args []string) (int64, string, bool) {
	if len(args) != 2 {
		return 0, "", false
	}
	id, ok := subscriptionJWID(args[0])
	kind := normalizeSubscriptionKind(args[1])
	return id, kind, ok && kind != ""
}

func subscriptionJWID(raw string) (int64, bool) {
	id, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 31)
	return int64(id), err == nil && id > 0
}

// The private list groups by semester and doubles as the role readback.
// A missing role must stay distinct from a confirmed regular membership.
func formatSubscribedSection(section map[string]any) string {
	course := lifedata.CourseLabel(lifedata.NestedString(section, "course", "namePrimary", "nameCn", "name"), section)
	if kind := lifedata.MembershipKind(section); kind != lifedata.SubscriptionKindRegular && lifedata.SubscriptionKindLabel(kind) == "" {
		course += "（身份未确认）"
	}
	line := formatCodeLabelLine(listCell(lifedata.FirstString(section, "code")), listCell(course))
	if id, ok := subscriptionJWID(lifedata.FirstString(section, "jwId")); ok {
		line += " · JW ID " + strconv.FormatInt(id, 10)
	}
	return line
}

func (h Handler) setSubscriptionKind(ctx context.Context, ident store.Identity, args []string) string {
	jwID, kind, ok := parseSubscriptionKind(args)
	if !ok {
		return h.invalidInput("用法：订阅 身份 <JW ID> <普通|助教|旁听>。JW ID 可在订阅列表查看。")
	}
	token, authErr := h.accessToken(ctx, ident)
	if authErr != nil {
		return h.loginFailure(authErr)
	}
	result, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) (map[string]any, error) {
		return h.Life.SetSubscriptionKind(ctx, token, jwID, kind)
	})
	if errors.Is(err, life.ErrUnconfirmedSubscriptionKind) || mutationResultUnknown(err) {
		return h.unconfirmedChange("订阅")
	}
	if err != nil {
		return h.commandError("订阅身份更新失败：", err)
	}
	h.markData(map[string]any{
		"operation": "set_kind",
		"jw_id":     jwID,
		"kind":      kind,
		"result":    compactSubscriptionKindResult(result),
	})
	label := lifedata.SubscriptionKindLabel(kind)
	if label == "" {
		label = "普通"
	}
	return fmt.Sprintf("已将教学班 JW ID %d 的订阅身份设为%s。", jwID, label)
}
