package commands

import (
	"context"
	"strings"

	"github.com/Life-USTC/Bot/internal/store"
)

const (
	guestGuide  = "你好，我是 Presto。打字或发语音都行。\n\n不用登录就能问「从西区去高新，下一班车几点？」\n还可以接着问「那返程呢？」\n\n想看自己的课表？发「明天课表」，按提示登录后我会接着查。"
	guideFooter = "\n\n也可以直接问我「你都能帮我做什么？」"
)

// Help must not start OAuth, refresh a token, or fetch personal data.
func (h Handler) privateGuide(ctx context.Context, ident store.Identity) string {
	if h.Auth == nil || h.Auth.Store == nil {
		return HelpOverview(false)
	}
	session, err := h.Auth.Store.ActiveLoginSession(ctx, ident)
	if err == nil && h.Auth.CanResumeDeviceLogin(session) {
		return "登录还差一步。请打开上条登录链接，在网页确认。\n找不到链接可以再发「登录」，不用把验证码发给我。\n\n现在也可以问「高新明天会下雨吗？」" + guideFooter
	}
	if current, err := h.Auth.HasCurrentGrant(ctx, ident); err == nil {
		lines := []string{"可以直接打字或发语音。比如问我：", "", "「明天上午有课吗？」", "接着问「那后天呢？」", "", "「哪些作业和待办快到期了？」", "「每天早上八点给我发天气提醒」"}
		if !current {
			lines = append(lines, "如果提示权限不足，发「登录」补充授权。")
		}
		return strings.Join(lines, "\n") + guideFooter
	}
	return HelpOverview(false)
}

func (h Handler) classSetup(reason string) string {
	hint := reason + "\n在网页收藏对应学期的教学班，再发「课表」查看。"
	if h.Life != nil {
		hint += "\n" + h.Life.WebURL(sectionsPage)
	}
	return h.copyableAction(hint)
}
