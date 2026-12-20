package commands

import (
	"context"
	"slices"
	"strings"

	"github.com/Life-USTC/Bot/internal/store"
)

// CapabilityID is the stable identifier used by the command, agent, audit and
// confirmation paths. It is deliberately independent from the user-facing
// command forms in a descriptor.
type CapabilityID string

const (
	CapabilityHelp         CapabilityID = "help"
	CapabilityLogin        CapabilityID = "login"
	CapabilityLogout       CapabilityID = "logout"
	CapabilityAccount      CapabilityID = "account"
	CapabilityTodo         CapabilityID = "todo"
	CapabilityHomework     CapabilityID = "homework"
	CapabilityCalendar     CapabilityID = "calendar"
	CapabilitySubscription CapabilityID = "subscription"
	CapabilityNotify       CapabilityID = "notify"
	CapabilityReminder     CapabilityID = "reminder"
	CapabilitySettings     CapabilityID = "settings"
	CapabilityFeedback     CapabilityID = "feedback"
	CapabilityPing         CapabilityID = "ping"
	CapabilityStatus       CapabilityID = "status"
	CapabilitySemester     CapabilityID = "semester"

	CapabilityBus           CapabilityID = "bus"
	CapabilitySchedule      CapabilityID = "schedule"
	CapabilityNextClass     CapabilityID = "nextclass"
	CapabilityExam          CapabilityID = "exam"
	CapabilityListSemesters CapabilityID = "list_semesters"

	CapabilityBusRoutes            CapabilityID = "bus_routes"
	CapabilityMySubscribedSections CapabilityID = "my_subscribed_sections"

	CapabilityWeather CapabilityID = "weather"
	CapabilityRoomMap CapabilityID = "room_map"

	CapabilityYoungSubscription CapabilityID = "young_subscription"
	CapabilityYoungNotification CapabilityID = "young_notification"
)

// CapabilityEffect describes the state transition allowed by an invocation.
type CapabilityEffect string

const (
	EffectRead        CapabilityEffect = "read"
	EffectWrite       CapabilityEffect = "write"
	EffectDestructive CapabilityEffect = "destructive"
)

// DataScope is the privacy boundary of a capability result. Read-only user
// data is still private; only Public capabilities may execute in a shared
// conversation.
type DataScope string

const (
	DataScopePublic      DataScope = "public"
	DataScopeUserPrivate DataScope = "user_private"
)

// ResultExposure controls what an agent may receive from a host command.
type ResultExposure string

const (
	ExposureModel    ResultExposure = "model"
	ExposureHostOnly ResultExposure = "host_only"
)

// CapabilityRequirements contains host dependencies and the audience gate for
// a capability. PublicCache is a host execution optimization, not a policy
// decision, but lives here so the descriptor remains the sole command source.
type CapabilityRequirements struct {
	Life        bool      `json:"life,omitempty"`
	Store       bool      `json:"store,omitempty"`
	OAuth       bool      `json:"oauth,omitempty"`
	DataScope   DataScope `json:"dataScope"`
	PublicCache bool      `json:"publicCache,omitempty"`
}

// CapabilityPolicy is the invocation-level policy. Descriptors provide the
// default values and may resolve argument-sensitive values with ResolvePolicy.
type CapabilityPolicy struct {
	Effect    CapabilityEffect `json:"effect"`
	DataScope DataScope        `json:"dataScope"`
	Exposure  ResultExposure   `json:"exposure"`
}

// HelpMetadata is the complete usage contract owned by a descriptor. Overview
// marks one descriptor per visible top-level family; Shortcuts are rendered in
// the dedicated shortcut topic. Each example also carries its normalized
// capability and arguments for non-text integrations.
type HelpMetadata struct {
	Topic     string
	Title     string
	Summary   string
	Overview  bool
	Examples  []HelpExample
	Shortcuts []HelpExample
}

// Invocation is the normalized result of parsing one command. Name is the
// canonical ID string used by durable conversation/audit storage; Capability
// points at the descriptor that owns all requirements and execution policy.
type Invocation struct {
	Capability   *CapabilityDescriptor `json:"-"`
	Name         string                `json:"name"`
	Args         []string              `json:"args"`
	Raw          string                `json:"raw,omitempty"`
	NaturalRoute string                `json:"naturalRoute,omitempty"`
}

func (i Invocation) Descriptor() *CapabilityDescriptor { return i.Capability }

func (i Invocation) ID() CapabilityID {
	if i.Capability != nil {
		return i.Capability.ID
	}
	return CapabilityID(i.Name)
}

func (i Invocation) CanonicalCommand() string {
	parts := make([]string, 0, len(i.Args)+1)
	parts = append(parts, string(i.ID()))
	parts = append(parts, i.Args...)
	return strings.TrimSpace(strings.Join(parts, " "))
}

// CapabilityInputPolicy validates normalized arguments. A nil policy is not
// valid in the registry; allowArgs is used explicitly for open search inputs.
type CapabilityInputPolicy func([]string) bool

// CapabilityNormalizer translates supported forms to the executor's stable
// argument vocabulary.
type CapabilityNormalizer func([]string) []string

// CapabilityExecutor runs one normalized invocation and returns the typed
// host/domain outcome. Response inside the outcome remains the actual domain
// response and is intentionally separate from the runtime status.
type CapabilityExecutor func(Handler, context.Context, store.Identity, Invocation) CapabilityOutcome

// CapabilityPresenter maps a host response to the agent-facing result. It is
// called after the descriptor policy has been resolved.
type CapabilityPresenter func(Invocation, Response, CapabilityPolicy) CapabilityPresentation

// CapabilityPresentation is the result-exposure decision for a host invocation.
type CapabilityPresentation struct {
	Text            string
	DeliveredByHost bool
	Response        Response
}

// CapabilityDescriptor is the single declarative capability contract. Forms,
// input validation, normalization, execution, presentation, requirements,
// effects, exposure and help all live here.
type CapabilityDescriptor struct {
	ID            CapabilityID
	Forms         []string
	Requirements  CapabilityRequirements
	Effect        CapabilityEffect
	Exposure      ResultExposure
	Input         CapabilityInputPolicy
	Normalize     CapabilityNormalizer
	Execute       CapabilityExecutor
	Present       CapabilityPresenter
	ResolvePolicy func(Invocation) CapabilityPolicy
	Help          HelpMetadata
}

func (d CapabilityDescriptor) Accepts(args []string) bool {
	return d.Input != nil && d.Input(args)
}

func (d CapabilityDescriptor) PolicyFor(inv Invocation) CapabilityPolicy {
	policy := CapabilityPolicy{
		Effect:    d.Effect,
		DataScope: d.Requirements.DataScope,
		Exposure:  d.Exposure,
	}
	if d.ResolvePolicy != nil {
		policy = d.ResolvePolicy(inv)
	}
	return policy
}

func (i Invocation) Policy() CapabilityPolicy {
	inv, ok := withDescriptor(i)
	if !ok {
		return CapabilityPolicy{}
	}
	return inv.Capability.PolicyFor(inv)
}

// RequiresConfirmation is true only for destructive invocations. Read and
// ordinary write operations remain executable without a confirmation gate.
func (p CapabilityPolicy) RequiresConfirmation() bool {
	return p.Effect == EffectDestructive
}

func (d CapabilityDescriptor) RequiresConfirmation(inv Invocation) bool {
	return d.PolicyFor(inv).RequiresConfirmation()
}

func (i Invocation) RequiresConfirmation() bool {
	return i.Policy().RequiresConfirmation()
}

func RequiresConfirmation(inv Invocation) bool {
	return inv.RequiresConfirmation()
}

func withDescriptor(inv Invocation) (Invocation, bool) {
	if inv.Capability != nil {
		return inv, true
	}
	descriptor, ok := descriptorForID(inv.Name)
	if !ok {
		return Invocation{}, false
	}
	inv.Capability = descriptor
	return inv, true
}

// legacyCapabilityIDMap keeps persisted command jobs executable after their
// capability was folded into another one.
var legacyCapabilityIDMap = map[string]CapabilityID{
	"overview":           CapabilityCalendar,
	"upcoming_deadlines": CapabilityCalendar,
}

// RestoreInvocation reconstructs the exact normalized invocation persisted by
// the router. It intentionally does not validate or renormalize arguments;
// Handler owns the final validity and policy checks at execution time.
func RestoreInvocation(id CapabilityID, args []string) (Invocation, bool) {
	// Jobs accepted before the catalog moved to the web may still be queued.
	// Resolve them as read-only links, never replay an obsolete write.
	if fields := append([]string{string(id)}, args...); catalogPage(fields) != "" {
		return NewInvocation(CapabilityHelp, fields)
	}
	descriptor, ok := descriptorForID(string(id))
	if !ok {
		mapped, legacy := legacyCapabilityIDMap[string(id)]
		if !legacy {
			return Invocation{}, false
		}
		descriptor, ok = descriptorForID(string(mapped))
		if !ok {
			return Invocation{}, false
		}
		args = nil
	}
	return Invocation{
		Capability: descriptor,
		Name:       string(id),
		Args:       append([]string(nil), args...),
	}, true
}

func allowArgs([]string) bool { return true }

func textExecutor(run func(Handler, context.Context, store.Identity, []string) string) CapabilityExecutor {
	return func(h Handler, ctx context.Context, ident store.Identity, inv Invocation) CapabilityOutcome {
		if h.execution == nil {
			h.execution = &capabilityExecutionState{}
		}
		return outcomeFromResponse(h, Response{Text: run(h, ctx, ident, inv.Args), Kind: inv.Name})
	}
}

func defaultCapabilityPresenter(inv Invocation, response Response, policy CapabilityPolicy) CapabilityPresentation {
	presentation := CapabilityPresentation{Response: response, Text: response.Text}
	switch policy.Exposure {
	case ExposureHostOnly:
		presentation.Text = ""
		presentation.DeliveredByHost = true
	}
	return presentation
}

func policyFor(inv Invocation, effect CapabilityEffect, scope DataScope, exposure ResultExposure) CapabilityPolicy {
	return CapabilityPolicy{Effect: effect, DataScope: scope, Exposure: exposure}
}

func readPolicy(inv Invocation, scope DataScope) CapabilityPolicy {
	return policyFor(inv, EffectRead, scope, ExposureModel)
}

func privateWritePolicy(inv Invocation, effect CapabilityEffect) CapabilityPolicy {
	return policyFor(inv, effect, DataScopeUserPrivate, ExposureModel)
}

func helpPolicy(inv Invocation) CapabilityPolicy {
	return readPolicy(inv, DataScopePublic)
}

func loginPolicy(inv Invocation) CapabilityPolicy {
	if firstArgIn(inv.Args, "status", "help") {
		return policyFor(inv, EffectRead, DataScopeUserPrivate, ExposureHostOnly)
	}
	return policyFor(inv, EffectWrite, DataScopeUserPrivate, ExposureHostOnly)
}

func subscriptionPolicy(inv Invocation) CapabilityPolicy {
	if firstArgIs(inv.Args, "link") {
		// Private conversations may expose the user's own calendar URL to the
		// model. The URL is already stored in private state; group policy still
		// prevents this capability from being invoked on a shared surface.
		return policyFor(inv, EffectRead, DataScopeUserPrivate, ExposureModel)
	}
	if firstArgIs(inv.Args, "import") {
		return privateWritePolicy(inv, EffectWrite)
	}
	if firstArgIs(inv.Args, "remove") {
		return privateWritePolicy(inv, EffectDestructive)
	}
	return readPolicy(inv, DataScopeUserPrivate)
}

func todoPolicy(inv Invocation) CapabilityPolicy {
	if !todoMutationArgs(inv.Args) {
		return readPolicy(inv, DataScopeUserPrivate)
	}
	return privateWritePolicy(inv, todoMutationEffect(inv.Args))
}

func homeworkPolicy(inv Invocation) CapabilityPolicy {
	if firstArgIn(inv.Args, "done", "undo") {
		return privateWritePolicy(inv, EffectWrite)
	}
	return readPolicy(inv, DataScopeUserPrivate)
}

func notifyPolicy(inv Invocation) CapabilityPolicy {
	if firstArgIs(inv.Args, "read") || len(inv.Args) == 1 && firstArgIn(inv.Args, "on", "off") || len(inv.Args) >= 2 && firstArgIn(inv.Args[1:], "on", "off") {
		return privateWritePolicy(inv, EffectWrite)
	}
	return readPolicy(inv, DataScopeUserPrivate)
}

func feedbackPolicy(inv Invocation) CapabilityPolicy {
	if hasArgs(inv.Args) && !firstArgIs(inv.Args, "help") {
		return policyFor(inv, EffectWrite, DataScopePublic, ExposureModel)
	}
	return readPolicy(inv, DataScopePublic)
}

func busPolicy(inv Invocation) CapabilityPolicy {
	if busPreferenceMutationArgs(inv.Args) {
		return privateWritePolicy(inv, EffectWrite)
	}
	if busPreferenceArgs(inv.Args) || slices.ContainsFunc(inv.Args, isPreferredBusRoute) {
		return readPolicy(inv, DataScopeUserPrivate)
	}
	return readPolicy(inv, DataScopePublic)
}

func todoMutationArgs(args []string) bool {
	if !hasArgs(args) || firstArgIs(args, "help") || todoDetailArgs(args) {
		return false
	}
	_, _, list, _ := todoListQueryFromArgs(args)
	return !list
}

func todoMutationEffect(args []string) CapabilityEffect {
	if firstArgIs(args, "delete") {
		return EffectDestructive
	}
	return EffectWrite
}

func busPreferenceMutationArgs(args []string) bool {
	if len(args) == 0 {
		return false
	}
	first := normToken(args[0])
	if first == "set" || first == "设置" {
		return true
	}
	if _, ok := parseBusShowDeparted(args); ok {
		return true
	}
	if _, ok := parseBusShowSouth(args); ok {
		return true
	}
	// A preference route is a write even when the user uses the natural
	// "偏好 路线 东区 西区" form instead of the explicit "设置" prefix.
	if busPreferenceArgs(args) && len(args) > 1 {
		return true
	}
	return false
}

func descriptor(id CapabilityID, forms []string, requirements CapabilityRequirements, effect CapabilityEffect, exposure ResultExposure, input CapabilityInputPolicy, normalize CapabilityNormalizer, run func(Handler, context.Context, store.Identity, []string) string, resolve func(Invocation) CapabilityPolicy, help HelpMetadata) CapabilityDescriptor {
	return CapabilityDescriptor{
		ID: id, Forms: forms, Requirements: requirements, Effect: effect,
		Exposure: exposure, Input: input, Normalize: normalize,
		Execute: textExecutor(run), Present: defaultCapabilityPresenter,
		ResolvePolicy: resolve, Help: help,
	}
}

func helpMeta(topic, title, summary string, overview bool, examples []HelpExample, shortcuts []HelpExample) HelpMetadata {
	return HelpMetadata{Topic: topic, Title: title, Summary: summary, Overview: overview, Examples: examples, Shortcuts: shortcuts}
}

func example(command, description string) HelpExample {
	return HelpExample{Command: command, Description: description}
}

func exampleFor(capability CapabilityID, command, description string, args ...string) HelpExample {
	return HelpExample{
		Command: command, Description: description, Capability: capability,
		Arguments: append([]string{}, args...),
	}
}

var capabilityDescriptors []CapabilityDescriptor

func init() {
	capabilityDescriptors = []CapabilityDescriptor{
		descriptor(CapabilityHelp, []string{"help", "帮助", "菜单"}, CapabilityRequirements{DataScope: DataScopePublic}, EffectRead, ExposureModel, allowArgs, nil, nil, helpPolicy, helpMeta("help", "帮助", "查看 Bot 所有命令、能力与工具总览及专题用法", false, nil, nil)),
		descriptor(CapabilityLogin, []string{"login", "登录"}, CapabilityRequirements{OAuth: true, DataScope: DataScopeUserPrivate}, EffectWrite, ExposureHostOnly, func(args []string) bool { return !hasArgs(args) || firstArgIsHelp(args) || firstArgIs(args, "status") }, normalizeLoginArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.login(ctx, ident, args)
		}, loginPolicy, helpMeta("account", "账户", "登录、退出与查看账户信息", true, []HelpExample{example("账户 登录", "开始 Life @ USTC 登录"), example("账户 登录状态", "查询当前登录流程")}, []HelpExample{example("登录", "相当于“账户 登录”")})),
		descriptor(CapabilityLogout, []string{"logout", "退出"}, CapabilityRequirements{OAuth: true, DataScope: DataScopeUserPrivate}, EffectDestructive, ExposureModel, func(args []string) bool { return !hasArgs(args) || firstArgIsHelp(args) }, nil, func(h Handler, ctx context.Context, ident store.Identity, _ []string) string {
			return h.logout(ctx, ident)
		}, func(inv Invocation) CapabilityPolicy { return privateWritePolicy(inv, EffectDestructive) }, helpMeta("account", "账户", "登录、退出与查看账户信息", false, []HelpExample{example("账户 退出", "退出并清除登录状态")}, []HelpExample{example("退出", "相当于“账户 退出”")})),
		descriptor(CapabilityAccount, []string{"account", "账户", "我的"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, func(args []string) bool { return !hasArgs(args) || firstArgIsHelp(args) }, nil, func(h Handler, ctx context.Context, ident store.Identity, _ []string) string { return h.me(ctx, ident) }, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("account", "账户", "登录、退出与查看账户信息", false, []HelpExample{example("账户 信息", "查看当前登录用户")}, []HelpExample{example("我的", "相当于“账户 信息")})),
		descriptor(CapabilityTodo, []string{"todo", "待办", "td"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, allowArgs, normalizeTodoArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.todo(ctx, ident, args)
		}, todoPolicy, helpMeta("todo", "待办", "查看和管理待办", true, []HelpExample{
			example("待办", "查看未完成待办，每页 30 条"),
			example("待办 全部", "查看所有待办，核对编号和状态"),
			example("待办 查看 id:<完整ID>", "按完整 ID 查看一条待办，无需读取列表"),
			example("待办 第2页", "查看未完成待办的第 2 页"),
			example("待办 高 截止前 2026-06-10", "查看高优先级待办，含北京时间 6 月 10 日全天"),
			example("待办 添加 写报告", "新增待办"),
			example("待办 添加 第2页", "新增标题为「第2页」的待办"),
			example("待办 完成 1", "完成列表中编号为 1 的待办"),
			example("待办 恢复 1", "恢复列表中编号为 1 的待办"),
			example("待办 删除 1", "删除列表中编号为 1 的待办"),
			example("待办 删除 id:<完整ID>", "按准确 ID 删除；确认前会固定目标"),
			example("待办 更新 1 标题 新标题", "修改待办标题"),
		}, []HelpExample{example("待办（td）", "直接查看未完成待办")})),
		descriptor(CapabilityHomework, []string{"homework", "作业", "hw"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, homeworkOrTodoInput(homeworkArgsAcceptable), normalizeHomeworkArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.homework(ctx, ident, args)
		}, homeworkPolicy, helpMeta("homework", "作业", "查看和管理作业", true, []HelpExample{
			example("作业", "查看未完成作业，每页 30 条"),
			example("作业 全部", "查看所有作业，核对编号和状态"),
			example("作业 列表 第2页", "查看作业的第 2 页"),
			example("作业 完成 1", "完成列表中编号为 1 的作业"),
			example("作业 恢复 1", "恢复列表中编号为 1 的作业"),
		}, []HelpExample{example("作业（hw）", "直接查看未完成作业")})),
		descriptor(CapabilityCalendar, []string{"calendar", "日程", "今日"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, allowArgs, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.agenda(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("agenda", "日程", "查看某一天的课程、考试、作业、待办与第二课堂安排", true, []HelpExample{
			example("日程", "查看今天的安排。用「作业 全部」或「待办 全部」查编号"),
			example("日程 明天", "查看明天的安排"),
			example("日程 9-20", "查看指定日期的安排"),
		}, []HelpExample{example("今日", "相当于“日程”")})),
		descriptor(CapabilitySubscription, []string{"subscription", "班级收藏", "订阅", "课程订阅"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, subscriptionArgsAcceptable, normalizeSubscriptionArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.subscription(ctx, ident, args)
		}, subscriptionPolicy, helpMeta("subscription", "班级收藏", "查看、添加、取消和管理班级收藏", false, []HelpExample{example("班级收藏", "查看已收藏的教学班"), example("班级收藏 添加 CONT5103P.01", "收藏教学班"), example("班级收藏 添加 CONT5103P.01 semester_id 17", "先发「学期 列表」查看学期 ID"), example("班级收藏 取消 CONT5103P.01", "按教学班代码取消收藏"), example("班级收藏 链接", "查看私有日历订阅链接")}, []HelpExample{example("退订教学班 CONT5103P.01", "相当于“班级收藏 取消 CONT5103P.01”")})),
		descriptor(CapabilityNotify, []string{"notify", "通知", "提醒"}, CapabilityRequirements{Store: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, notifyArgsAcceptable, normalizeNotifyArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.notify(ctx, ident, args)
		}, notifyPolicy, helpMeta("notifications", "通知", "私聊查收校园消息，管理教务、活动、待办和降雨提醒", true, []HelpExample{example("通知", "查看通知设置"), example("通知 未读", "查看未读消息，保留未读状态"), example("通知 全部 2", "翻到消息中心第 2 页"), example("通知 已读 <通知编号>", "把指定消息标为已读"), example("通知 变更 开", "接收今后的课程、课表、考试和作业变更"), example("通知 变更 关", "停止教务变更私聊"), example("通知 开", "开启课表、考试、作业、活动和待办提醒"), example("通知 降雨 开 高新", "单独开启高新校区降雨提醒"), example("通知 降雨 关", "关闭降雨提醒"), example("通知 周期 开", "在 QQ 接收平台周期提醒"), example("通知 周期 关", "停止 QQ 推送，保留平台规则"), example("通知 关", "关闭 QQ 提醒并暂停本地周期规则，保留站内规则"), example("通知 课表 开", "开启课前提醒"), example("通知 考试 开", "考前 24 小时内提醒一次，安排和可用考场图合并发送"), example("通知 作业 开", "开启作业提醒"), example("通知 活动 开", "开启收藏活动和主办方提醒"), example("通知 待办 开", "开启待办提醒（仅提醒未来 24 小时内到期且未完成的待办）"), example("通知 作业 关", "关闭作业提醒")}, []HelpExample{example("提醒", "相当于“通知”")})),
		descriptor(CapabilityReminder, []string{"reminder", "周期提醒"}, CapabilityRequirements{Store: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, func(args []string) bool {
			_, err := parseRecurringReminderArgs(args)
			return err == nil
		}, normalizeRecurringReminderArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.recurringReminder(ctx, ident, args)
		}, recurringReminderPolicy, helpMeta("reminder", "周期提醒", "登录后与消息中心共用每日或每周规则。访客提醒保存在本地。", true, []HelpExample{
			example("周期提醒", "列出提醒及下次时间"),

			example("周期提醒 本地 列表", "查看访客规则，在操作前加“本地”单独管理"),
			example("周期提醒 同步 1", "把本地 #1 移至平台，成功后删除本地副本"),
			example("周期提醒 添加 每天 09:00 喝水", "每天按北京时间提醒"),
			example("周期提醒 添加 每周 周一 09:00 写周报 时区=Asia/Shanghai 截止=2099-12-31", "每周固定时刻提醒，截止日期包含当天"),
			example("周期提醒 修改 1 每天 10:00 休息", "修改时间和内容；省略时区或截止会保留原值"),
			example("周期提醒 暂停 1", "暂停并取消尚未发出的提醒"),
			example("周期提醒 恢复 1", "恢复未来的提醒"),
			example("周期提醒 删除 1", "删除提醒规则"),
		}, nil)),
		descriptor(CapabilityFeedback, []string{"feedback", "反馈"}, CapabilityRequirements{DataScope: DataScopePublic}, EffectWrite, ExposureModel, allowArgs, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.feedback(ctx, ident, args)
		}, feedbackPolicy, helpMeta("feedback", "反馈", "向管理员提交反馈", true, []HelpExample{exampleFor(CapabilityFeedback, "反馈 <你的建议>", "向管理员提交反馈", "请增加这个功能")}, nil)),
		descriptor(CapabilitySemester, []string{"semester", "学期"}, CapabilityRequirements{Life: true, DataScope: DataScopePublic, PublicCache: true}, EffectRead, ExposureModel, semesterInput, nil, func(h Handler, ctx context.Context, _ store.Identity, _ []string) string {
			return h.currentSemester(ctx)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) }, helpMeta("semester", "学期", "查看当前学期名称、学期 ID 和日期", false, []HelpExample{example("学期", "查看当前学期和学期 ID"), example("学期 当前", "查看当前学期和日期")}, nil)),
		{
			// Weather builds a structured card image during execution, so it
			// cannot use the text-only public cache; the server API reads from
			// KV and is cheap to call per invocation.
			ID: CapabilityWeather, Forms: []string{"weather", "天气"},
			Requirements: CapabilityRequirements{Life: true, DataScope: DataScopePublic},
			Effect:       EffectRead, Exposure: ExposureModel,
			Input: weatherInput, Execute: weatherExecutor, Present: defaultCapabilityPresenter,
			ResolvePolicy: func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) },
			Help:          helpMeta("weather", "天气", "查看本部与高新校区的天气", true, []HelpExample{example("天气", "查看本部与高新校区的天气"), example("天气 高新", "只看高新校区"), example("天气 高新校区", "高新区、高新园区也可作为校区别名")}, nil),
		},
		{
			ID: CapabilityRoomMap, Forms: []string{"room_map", "room", "教室", "教室地图", "地图"},
			Requirements: CapabilityRequirements{Life: true, DataScope: DataScopePublic},
			Effect:       EffectRead, Exposure: ExposureModel,
			Input: roomMapArgsAcceptable, Normalize: normalizeRoomMapArgs,
			Execute: roomMapExecutor, Present: defaultCapabilityPresenter,
			ResolvePolicy: func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) },
			Help: helpMeta("room", "教室", "查询教室位置和楼层地图", true, []HelpExample{
				example("教室 3A204", "查询教室位置和楼层图"),
				example("5201", "直接发送编号，自动返回教室位置图片"),
			}, []HelpExample{example("教室 3A204", "查询教室位置和楼层图")}),
		},
		descriptor(CapabilityYoungSubscription, []string{"young_subscription", "第二课堂收藏", "活动收藏", "主办方收藏", "第二课堂订阅", "活动订阅"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, youngSubscriptionArgsAcceptable, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.youngSubscriptions(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("young_subscription", "活动收藏", "查看个人收藏的活动和主办方", false, []HelpExample{
			example("活动收藏", "查看收藏的活动"),
			example("主办方收藏", "查看收藏的主办方"),
		}, nil)),
		descriptor(CapabilityYoungNotification, []string{"young_notification", "第二课堂通知", "活动通知"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, youngNotificationArgsAcceptable, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.youngNotifications(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("notifications", "通知", "查看个人活动通知", false, []HelpExample{
			example("活动通知", "查看活动通知"),
			example("活动通知 未读", "只看未读活动通知"),
		}, nil)),
		{
			ID: CapabilityBus, Forms: []string{"bus", "校车", "xc"},
			Requirements: CapabilityRequirements{Life: true, DataScope: DataScopePublic},
			Effect:       EffectRead, Exposure: ExposureModel,
			Input: busCommandArgsAcceptable, Execute: busExecutor, Present: defaultCapabilityPresenter,
			ResolvePolicy: busPolicy,
			Help: helpMeta("bus", "校车", "按日期、服务日或路线查询班次并设置偏好", true, []HelpExample{
				example("校车", "查看今天各路线的完整时刻表"),
				example("校车 西区 高新区", "查看往返时刻表"),
				example("校车 下一班 西区 高新区", "查询指定方向下一班车的日期和时刻"),
				example("校车 周六 周日", "对比周六和周日的班次"),
				example("校车 周六 太湖路园区 东区", "查周六的往返班次"),
				example("校车 2026-09-06 东区 太湖路园区", "查指定日期的班次"),
				example("校车 工作日 东区 西区", "查询周一至周五的时刻"),
				example("校车 高新校区 东区", "也可用“高新区”或“高新园区”"),
				example("校车 我的路线", "查看已保存路线的时刻表"),
				example("校车 偏好", "查看校车偏好"),
				example("校车 偏好 路线 东区 西区", "设置偏好路线"),
			}, []HelpExample{example("校车（xc）", "直接查询今天接下来的校车")}),
		},
		descriptor(CapabilitySchedule, []string{"schedule", "课表", "kb"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, scheduleArgsAcceptable, normalizeScheduleArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.curriculum(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("schedule", "课表", "周课表、单日课表与下一节课", true, []HelpExample{example("课表", "查看本周课表"), example("课表 本周", "查看本周课表"), example("课表 下周", "查看下周课表"), example("课表 第3周", "查看指定教学周"), example("课表 2026 秋季学期", "查看整学期课表与教学周范围"), example("课表 单日 今天", "只查看今天的课表"), example("课表 单日 明天", "只查看明天的课表")}, []HelpExample{example("今日课表（单日课表）", "相当于“课表 单日 今天")})),
		descriptor(CapabilityNextClass, []string{"nextclass", "下一节课"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, noArgsOrHelp, nil, func(h Handler, ctx context.Context, ident store.Identity, _ []string) string {
			return h.nextClass(ctx, ident)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("schedule", "课表", "周课表、单日课表与下一节课", false, []HelpExample{example("课表 下一节", "查看最近一节课")}, []HelpExample{example("下一节课", "相当于“课表 下一节")})),
		descriptor(CapabilityExam, []string{"exam", "考试", "ks"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, examArgsAcceptable, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.exams(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("exam", "考试", "查看收藏班级的考试", true, []HelpExample{example("考试", "查看收藏班级的考试，每页 30 条"), example("考试 第2页", "查看考试的第 2 页")}, nil)),
		descriptor(CapabilityListSemesters, []string{"list_semesters", "学期列表"}, CapabilityRequirements{Life: true, DataScope: DataScopePublic, PublicCache: true}, EffectRead, ExposureModel, semesterListInput, nil, func(h Handler, ctx context.Context, _ store.Identity, args []string) string {
			return h.listSemesters(ctx, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) }, helpMeta("semester", "学期", "查看当前学期和学期列表", false, []HelpExample{example("学期 列表", "列出最近 20 个学期"), example("学期 列表 10", "可选 1–100 个学期")}, nil)),
		descriptor(CapabilityBusRoutes, []string{"bus_routes", "校车路线"}, CapabilityRequirements{Life: true, DataScope: DataScopePublic, PublicCache: true}, EffectRead, ExposureModel, busRouteArgsAcceptable, nil, func(h Handler, ctx context.Context, _ store.Identity, args []string) string {
			return h.busRoutes(ctx, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) }, helpMeta("bus", "校车", "查询班次、路线与设置偏好", false, []HelpExample{example("校车 路线", "列出全部校车路线")}, nil)),
		descriptor(CapabilityMySubscribedSections, []string{"my_subscribed_sections", "我的订阅", "选课列表", "已选课程"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, noArgsOrHelp, nil, func(h Handler, ctx context.Context, ident store.Identity, _ []string) string {
			return h.mySubscribedSections(ctx, ident)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("subscription", "班级收藏", "查看个人已收藏的教学班，核对本学期选了哪些课", false, []HelpExample{example("班级收藏 列表", "查看已收藏的教学班")}, nil)),
	}
	bindCapabilityUsage(capabilityDescriptors)
}

func init() {
	capabilityDescriptors[0].Execute = textExecutor(func(h Handler, _ context.Context, ident store.Identity, args []string) string {
		return h.helpFor(store.IsSharedConversation(ident), args...)
	})
}

func homeworkOrTodoInput(policy func([]string) bool) CapabilityInputPolicy { return policy }

func noArgsOrHelp(args []string) bool { return !hasArgs(args) || firstArgIsHelp(args) }

func semesterInput(args []string) bool { return noArgsOrHelp(args) }

func semesterListInput(args []string) bool {
	if !hasArgs(args) {
		return true
	}
	if firstArgIsHelp(args) {
		return len(args) == 1
	}
	if len(args) != 1 {
		return false
	}
	limit, ok := parseIntArg(args[0])
	return ok && limit <= 100
}

// CapabilityDescriptors returns a copy suitable for inspection by integration
// code. Mutable slices are copied so callers cannot alter parsing policy.
func CapabilityDescriptors() []CapabilityDescriptor {
	result := make([]CapabilityDescriptor, len(capabilityDescriptors))
	for i, descriptor := range capabilityDescriptors {
		result[i] = descriptor
		result[i].Forms = append([]string(nil), descriptor.Forms...)
		result[i].Help.Examples = copyUsageExamples(descriptor.Help.Examples)
		result[i].Help.Shortcuts = copyUsageExamples(descriptor.Help.Shortcuts)
	}
	return result
}

// CapabilityDescriptorFor returns a copy of one descriptor by stable ID.
func CapabilityDescriptorFor(id CapabilityID) (CapabilityDescriptor, bool) {
	for _, descriptor := range capabilityDescriptors {
		if descriptor.ID != id {
			continue
		}
		copy := descriptor
		copy.Forms = append([]string(nil), descriptor.Forms...)
		copy.Help.Examples = copyUsageExamples(descriptor.Help.Examples)
		copy.Help.Shortcuts = copyUsageExamples(descriptor.Help.Shortcuts)
		return copy, true
	}
	return CapabilityDescriptor{}, false
}

// NewInvocation validates structured agent arguments against the same
// descriptor policy used by direct command parsing.
func NewInvocation(id CapabilityID, args []string) (Invocation, bool) {
	return acceptedCommand("", string(id), args)
}

func descriptorForID(name string) (*CapabilityDescriptor, bool) {
	for i := range capabilityDescriptors {
		if capabilityDescriptors[i].ID == CapabilityID(name) {
			return &capabilityDescriptors[i], true
		}
	}
	return nil, false
}

func descriptorForForm(form string) (*CapabilityDescriptor, bool) {
	key := commandToken(form)
	for _, descriptor := range capabilityDescriptors {
		for _, candidate := range descriptor.Forms {
			if key == commandToken(candidate) {
				copy := descriptor
				return &copy, true
			}
		}
	}
	return nil, false
}
