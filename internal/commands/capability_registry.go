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
		}, loginPolicy, helpMeta("account", "账户", "登录、退出与查看账户信息", true, []HelpExample{
			example("登录", "打开授权链接"),
			example("登录状态", "查看授权进度"),
		}, []HelpExample{
			example("登录", "开始授权"),
		})),
		descriptor(CapabilityLogout, []string{"logout", "退出"}, CapabilityRequirements{OAuth: true, DataScope: DataScopeUserPrivate}, EffectDestructive, ExposureModel, func(args []string) bool { return !hasArgs(args) || firstArgIsHelp(args) }, nil, func(h Handler, ctx context.Context, ident store.Identity, _ []string) string {
			return h.logout(ctx, ident)
		}, func(inv Invocation) CapabilityPolicy { return privateWritePolicy(inv, EffectDestructive) }, helpMeta("account", "账户", "登录、退出与查看账户信息", false, []HelpExample{
			example("退出", "确认后退出登录"),
		}, []HelpExample{
			example("退出", "确认后退出登录"),
		})),
		descriptor(CapabilityAccount, []string{"account", "账户", "我的"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, func(args []string) bool { return !hasArgs(args) || firstArgIsHelp(args) }, nil, func(h Handler, ctx context.Context, ident store.Identity, _ []string) string { return h.me(ctx, ident) }, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("account", "账户", "登录、退出与查看账户信息", false, []HelpExample{
			example("我的", "查看登录账号"),
		}, []HelpExample{
			example("我的", "查看登录账号"),
		})),
		descriptor(CapabilityTodo, []string{"todo", "待办", "td"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, todoArgsAcceptable, normalizeTodoArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.todo(ctx, ident, args)
		}, todoPolicy, helpMeta("todo", "待办", "查看和管理待办", true, []HelpExample{
			example("待办", "看未完成项和序号"),
			example("待办 写报告", "添加待办"),
			example("待办1", "查看第 1 条的详情"),
			example("待办完成1", "完成第 1 条"),
			example("全部待办", "同时看已完成项"),
			example("待办恢复1", "恢复第 1 条"),
			example("待办删除1", "核对后确认删除"),
			example("待办 修改 1 标题 交报告", "修改标题"),
			example("待办第2页", "查看下一页"),
		}, []HelpExample{
			example("待办（td）", "看未完成的待办"),
		})),
		descriptor(CapabilityHomework, []string{"homework", "作业", "hw"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, homeworkOrTodoInput(homeworkArgsAcceptable), normalizeHomeworkArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.homework(ctx, ident, args)
		}, homeworkPolicy, helpMeta("homework", "作业", "查看和管理作业", true, []HelpExample{
			example("作业", "看未完成的作业"),
			example("作业1", "看第 1 条的要求和截止时间"),
			example("全部作业", "同时看已完成项"),
			example("作业完成1", "标记第 1 条为完成"),
			example("作业恢复1", "恢复第 1 条"),
			example("作业第2页", "查看下一页"),
		}, []HelpExample{
			example("作业（hw）", "看未完成的作业"),
		})),
		descriptor(CapabilityCalendar, []string{"calendar", "日程", "今日"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, allowArgs, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.agenda(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("agenda", "日程", "查看某一天的课程、考试、作业、待办与第二课堂安排", true, []HelpExample{
			example("日程", "查看今天的安排，序号见「全部作业」和「全部待办」"),
			example("明天日程", "明天的安排"),
			example("日程 9-20", "9 月 20 日的安排"),
		}, []HelpExample{
			example("今日", "今天的安排"),
		})),
		descriptor(CapabilitySubscription, []string{"subscription", "我的班级", "班级收藏", "订阅", "课程订阅"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, subscriptionArgsAcceptable, normalizeSubscriptionArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.subscription(ctx, ident, args)
		}, subscriptionPolicy, helpMeta("subscription", "我的班级", "查看已加入日程的班级，添加或移除班级", false, []HelpExample{
			example("我的班级", "看已加入日程的班级和身份"),
			example("加入日程 CONT5103P.01", "按教学班代码加入日程"),
			example("移出日程 CONT5103P.01", "核对后移出日程"),
			example("日历链接", "获取私有日历订阅链接"),
		}, []HelpExample{
			example("日历链接", "获取私有日历订阅链接"),
		})),
		descriptor(CapabilityNotify, []string{"notify", "通知", "提醒"}, CapabilityRequirements{Store: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, notifyArgsAcceptable, normalizeNotifyArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.notify(ctx, ident, args)
		}, notifyPolicy, helpMeta("notifications", "通知", "登录后管理平台提醒，选择哪些通知同步到 QQ", true, []HelpExample{
			example("通知", "查看当前开关"),
			example("未读", "查看未读消息，保留未读状态"),
			example("消息", "查看全部消息"),
			example("未读第2页", "查看未读消息的第 2 页"),
			example("开课表提醒", "开启课前提醒"),
			example("开考试提醒", "考前 24 小时内提醒一次"),
			example("开作业提醒", "开启作业提醒"),
			example("关作业提醒", "只关作业提醒"),
			example("开待办提醒", "提醒未来 24 小时内到期的待办"),
			example("开活动提醒", "提醒跟踪的活动和关注的主办方动态"),
			example("开变更提醒", "接收教务变更"),
			example("天气提醒", "查看每日天气设置"),
			example("开天气提醒", "首次默认 07:00 收双校区天气"),
			example("开高新天气提醒 7:30", "改为每天 07:30 只收高新天气"),
			example("关天气提醒", "停止每日天气，保留降雨提醒"),
			example("开高新降雨提醒", "只在开始下雨和雨停时提醒"),
			example("开周期提醒", "接收平台周期提醒"),
			example("通知 开", "开启课表、考试、作业、活动和待办提醒"),
			example("通知 关", "关闭 QQ 推送，保留站内提醒"),
		}, []HelpExample{
			example("未读", "查看未读消息"),
		})),
		descriptor(CapabilityReminder, []string{"reminder", "周期提醒"}, CapabilityRequirements{Store: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, func(args []string) bool {
			_, err := parseRecurringReminderArgs(args)
			return err == nil
		}, normalizeRecurringReminderArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.recurringReminder(ctx, ident, args)
		}, recurringReminderPolicy, helpMeta("reminder", "周期提醒", "登录后与网页共用每天、每周和 Cron 规则。发「开周期提醒」接收 QQ 推送。", true, []HelpExample{
			example("周期提醒", "查看平台规则和下次提醒时间"),
			example("开周期提醒", "将平台周期提醒同步到 QQ"),
			example("关周期提醒", "仅停止 QQ 推送，保留站内提醒"),
			example("每天9点提醒我喝水", "每天按北京时间提醒"),
			example("每周一9点半提醒我写周报", "每周固定时间提醒"),
			example("周一到周五8点半提醒我晨会", "每周一至周五 08:30"),
			example("cron 30 8 * * 1-5 晨会", "分 时 日 月 星期，不含秒"),
			example("周期提醒 修改 1 每天 10:00 休息", "修改时间和内容"),
			example("暂停提醒1", "暂停提醒"),
			example("恢复提醒1", "恢复提醒"),
			example("删除提醒1", "核对后确认删除"),
		}, nil)),
		descriptor(CapabilityFeedback, []string{"feedback", "反馈"}, CapabilityRequirements{DataScope: DataScopePublic}, EffectWrite, ExposureModel, allowArgs, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.feedback(ctx, ident, args)
		}, feedbackPolicy, helpMeta("feedback", "反馈", "向管理员提交反馈", true, []HelpExample{exampleFor(CapabilityFeedback, "反馈 <你的建议>", "向管理员提交反馈", "请增加这个功能")}, nil)),
		descriptor(CapabilitySemester, []string{"semester", "学期"}, CapabilityRequirements{Life: true, DataScope: DataScopePublic, PublicCache: true}, EffectRead, ExposureModel, semesterInput, nil, func(h Handler, ctx context.Context, _ store.Identity, args []string) string {
			return h.currentSemester(ctx, firstArgIs(args, "week"))
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) }, helpMeta("semester", "学期", "查看学期名称、日期和教学周", false, []HelpExample{
			example("学期", "当前学期和起止日期"),
			example("第几周", "查看当前教学周"),
		}, nil)),
		{
			// Weather builds a structured card image during execution, so it
			// cannot use the text-only public cache; the server API reads from
			// KV and is cheap to call per invocation.
			ID: CapabilityWeather, Forms: []string{"weather", "天气"},
			Requirements: CapabilityRequirements{Life: true, DataScope: DataScopePublic},
			Effect:       EffectRead, Exposure: ExposureModel,
			Input: weatherInput, Execute: weatherExecutor, Present: defaultCapabilityPresenter,
			ResolvePolicy: func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) },
			Help: helpMeta("weather", "天气", "查看本部与高新校区的天气", true, []HelpExample{
				example("天气", "查看本部与高新校区的天气"),
				example("高新天气", "只看高新校区"),
				example("本部天气", "只看本部"),
				example("天气提醒", "查看每日天气设置"),
				example("开天气提醒", "首次默认 07:00 收双校区天气"),
				example("开高新天气提醒 7:30", "可指定本部、高新或双校区"),
				example("关天气提醒", "停止站内和 QQ 每日天气"),
				example("降雨提醒", "查看降雨提醒和所在校区"),
				example("开高新降雨提醒", "高新校区雨起、雨停时提醒"),
				example("关降雨提醒", "停止站内和 QQ 降雨提醒"),
			}, nil),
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
		descriptor(CapabilityYoungSubscription, []string{"young_subscription", "活动跟踪", "主办方关注", "第二课堂收藏", "活动收藏", "主办方收藏", "第二课堂订阅", "活动订阅"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, youngSubscriptionArgsAcceptable, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.youngSubscriptions(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("young_subscription", "活动跟踪", "查看跟踪的活动和关注的主办方", false, []HelpExample{
			example("活动跟踪", "查看跟踪的活动"),
			example("主办方关注", "查看关注的主办方"),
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
				example("校车", "今天的完整时刻表"),
				example("校车 西区 高新区", "查询两个校区间的班次"),
				example("下一班西区到高新", "下一班车的出发和到达时间"),
				example("明天校车", "查看明天的班次"),
				example("校车 周六 周日", "对比周末班次"),
				example("校车 周六 太湖路园区 东区", "指定日期和路线"),
				example("校车 我的路线", "查看常用路线"),
				example("下一班", "常用路线的下一班车"),
				example("校车 偏好", "查看已保存的偏好"),
				example("校车 偏好 路线 东区 西区", "设置常用路线"),
			}, []HelpExample{
				example("校车（xc）", "今天的校车时刻表"),
			}),
		},
		descriptor(CapabilitySchedule, []string{"schedule", "课表", "kb"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, scheduleArgsAcceptable, normalizeScheduleArgs, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.curriculum(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("schedule", "课表", "周课表、单日课表与下一节课", true, []HelpExample{
			example("课表", "本周课表"),
			example("今天课表", "只看今天"),
			example("明天课表", "只看明天"),
			example("下周课表", "查看下周"),
			example("课表 第3周", "指定教学周"),
			example("课表 26秋", "查看整学期"),
		}, []HelpExample{
			example("明天课表", "明天的课"),
		})),
		descriptor(CapabilityNextClass, []string{"nextclass", "下一节课"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, noArgsOrHelp, nil, func(h Handler, ctx context.Context, ident store.Identity, _ []string) string {
			return h.nextClass(ctx, ident)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("schedule", "课表", "周课表、单日课表与下一节课", false, []HelpExample{
			example("下节课", "最近一节课的时间和地点"),
		}, []HelpExample{
			example("下节课", "最近一节课的时间和地点"),
		})),
		descriptor(CapabilityExam, []string{"exam", "考试", "ks"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, examArgsAcceptable, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.exams(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("exam", "考试", "查看已加入日程的班级考试", true, []HelpExample{example("考试", "查看已加入日程的班级考试，每页 30 条"), example("考试 第2页", "查看考试的第 2 页")}, nil)),
		descriptor(CapabilityListSemesters, []string{"list_semesters", "学期列表"}, CapabilityRequirements{Life: true, DataScope: DataScopePublic, PublicCache: true}, EffectRead, ExposureModel, semesterListInput, nil, func(h Handler, ctx context.Context, _ store.Identity, args []string) string {
			return h.listSemesters(ctx, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) }, helpMeta("semester", "学期", "查看当前学期和学期列表", false, []HelpExample{example("学期 列表", "列出最近 20 个学期"), example("学期 列表 10", "可选 1–100 个学期")}, nil)),
		descriptor(CapabilityBusRoutes, []string{"bus_routes", "校车路线"}, CapabilityRequirements{Life: true, DataScope: DataScopePublic, PublicCache: true}, EffectRead, ExposureModel, busRouteArgsAcceptable, nil, func(h Handler, ctx context.Context, _ store.Identity, args []string) string {
			return h.busRoutes(ctx, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopePublic) }, helpMeta("bus", "校车", "查询班次、路线与设置偏好", false, []HelpExample{example("校车 路线", "列出全部校车路线")}, nil)),
		descriptor(CapabilityMySubscribedSections, []string{"my_subscribed_sections", "我的订阅", "选课列表", "已选课程"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, noArgsOrHelp, nil, func(h Handler, ctx context.Context, ident store.Identity, _ []string) string {
			return h.mySubscribedSections(ctx, ident)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("subscription", "我的班级", "查看已加入日程的教学班，核对本学期选了哪些课", false, []HelpExample{example("已选课程", "核对已加入日程的教学班")}, nil)),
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

func semesterInput(args []string) bool {
	return noArgsOrHelp(args) || len(args) == 1 && args[0] == "week"
}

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
