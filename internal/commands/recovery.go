package commands

// Only suggest a read that can verify the affected resource. Never echo
// arguments from the failed request or ask users to repeat a possible write.
func verificationCommand(inv Invocation) string {
	switch inv.ID() {
	case CapabilityTodo:
		return "全部待办"
	case CapabilityHomework:
		return "全部作业"
	case CapabilitySubscription:
		return "班级收藏"
	case CapabilityNotify:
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
