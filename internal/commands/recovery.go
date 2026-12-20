package commands

import (
	"errors"
	"net/http"

	"github.com/Life-USTC/Bot/internal/life"
)

// Only suggest a read that can verify the affected resource. Never echo
// arguments from the failed request or ask users to repeat a possible write.
func verificationCommand(inv Invocation) string {
	switch inv.ID() {
	case CapabilityTodo:
		return "全部待办"
	case CapabilityHomework:
		return "全部作业"
	case CapabilitySubscription:
		return "我的班级"
	case CapabilityNotify:
		if firstArgIs(inv.Args, "weather") {
			return "天气提醒"
		}
		if firstArgIs(inv.Args, "read") {
			return "消息"
		}
		return "通知"
	case CapabilityReminder:
		return "我的提醒"
	case CapabilityBus:
		return "校车 偏好"
	case CapabilityLogin, CapabilityLogout:
		return "登录状态"
	default:
		return ""
	}
}

// A lookup can fail before any write, including at a later item in a batch.
// Tell the user what to check without exposing the raw request or response.
func targetReadFailure(id CapabilityID, err error) string {
	label := map[CapabilityID]string{
		CapabilityTodo: "待办", CapabilityHomework: "作业",
		CapabilitySubscription: "我的班级", CapabilityReminder: "周期提醒",
	}[id]
	prefix := label + "修改未执行。\n"
	var response life.HTTPError
	if errors.As(err, &response) && (response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone) {
		if id == CapabilitySubscription {
			return prefix + "没有找到教学班，请在网页核对学期和班级代码。"
		}
		if query := verificationCommand(Invocation{Name: string(id)}); query != "" {
			return prefix + "没有找到对应内容。发「" + query + "」核对序号。"
		}
	}
	return prefix + friendlyError(err)
}
