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
	"github.com/Life-USTC/Bot/internal/textutil"
	"github.com/Life-USTC/Bot/internal/weather"
)

var (
	errCapabilityTargetRead             = errors.New("could not read mutation targets")
	errCapabilityReceiptTargetNotFound  = errors.New("capability receipt target not found")
	errCapabilityReceiptTargetAmbiguous = errors.New("capability receipt target is ambiguous")
	errCapabilityReceiptIncomplete      = errors.New("capability receipt target details are incomplete")
	errCapabilityReceiptInconsistent    = errors.New("capability receipt target conflicts with selected semester")
	errCapabilityReceiptUnavailable     = errors.New("capability receipt unavailable")
	errCapabilityInvalidInput           = errors.New("capability invocation invalid input")
	errCapabilityMutationMustExpand     = errors.New("capability mutation requires expansion")
	errCapabilityPersonalTarget         = errors.New("capability personal target is not unique or is missing")
	errCapabilityForbidden              = errors.New("capability invocation forbidden")
)

const (
	ReceiptActionSubscribe   = "订阅"
	ReceiptActionUnsubscribe = "取消"
	ReceiptResourceSection   = "课程"
)

// CapabilityInvocationDescription is the host preflight contract for a
// mutation confirmation. It freezes the normalized invocation and its
// user-visible subject before any side effect occurs.
type CapabilityInvocationDescription struct {
	Invocation Invocation               `json:"invocation"`
	Receipt    *store.CapabilityReceipt `json:"receipt,omitempty"`
}

// DescribeInvocation validates and describes a normalized capability without
// executing its mutation. Subscription targets are resolved through the
// public catalog so receipts contain authoritative course, teacher and
// semester fields before a confirmation prompt is shown.
func (h Handler) DescribeInvocation(ctx context.Context, input Input, id CapabilityID, args []string) (CapabilityInvocationDescription, error) {
	invocation, ok := NewInvocation(id, args)
	if !ok {
		return CapabilityInvocationDescription{}, fmt.Errorf("%w for capability %q", errCapabilityInvalidInput, id)
	}
	description := CapabilityInvocationDescription{Invocation: invocation}
	if store.IsSharedConversation(input.Identity) && !sharedCommandAllowed(invocation) {
		return description, errCapabilityForbidden
	}
	if invocation.ID() == CapabilityNotify && invocation.Policy().Effect != EffectRead && firstArgIn(invocation.Args, "weather", "rain", "off") {
		args := invocation.Args
		enable := len(args) > 1 && args[1] == "on"
		binding, err := h.readWeather(ctx, input.Identity, true, enable)
		if err != nil {
			return description, err
		}
		settings := binding.settings
		if args[0] == "weather" && enable {
			change, _ := parseDailyWeather(args)
			change.apply(&settings)
			invocation.Args = []string{"weather", "on", dailyCampus(settings), settings.DailyTime}
		}
		if args[0] == "rain" && enable && len(args) == 2 {
			invocation.Args = []string{"rain", "on", weather.Name(string(settings.RainCampus))}
		}
		receipt := ReceiptForInvocation(invocation)
		receipt.WeatherClientID = binding.user.clientID
		receipt.WeatherVersion = settings.Version
		return CapabilityInvocationDescription{Invocation: invocation, Receipt: &receipt}, nil
	}
	if invocation.ID() == CapabilityReminder && invocation.Policy().Effect != EffectRead {
		if h.Store == nil {
			return description, errCapabilityReceiptUnavailable
		}
		query, err := parseRecurringReminderArgs(invocation.Args)
		if err != nil {
			return description, err
		}
		binding, err := h.reminderTarget(ctx, input.Identity, query)
		if err != nil {
			return description, err
		}
		receipt := ReceiptForInvocation(invocation)
		receipt.ReminderStore = "local"
		receipt.ReminderClientID = binding.clientID
		if binding.clientID != "" && query.Action != "sync" {
			receipt.ReminderStore = "platform"
		}
		if query.ID != 0 {
			var rule store.RecurringReminder
			if receipt.ReminderStore == "platform" {
				token, authErr := h.accessToken(ctx, input.Identity)
				if authErr != nil {
					return description, authErr
				}
				rule, _, err = h.loadPlatformRule(ctx, binding, token, query.ID)
			} else {
				rule, err = h.Store.RecurringReminder(ctx, input.Identity, query.ID)
			}
			if errors.Is(err, store.ErrRecurringReminderNotFound) {
				return description, errCapabilityPersonalTarget
			}
			if err != nil {
				return description, err
			}
			receipt.ReminderID = rule.ID
			receipt.ReminderRevision = rule.Revision
			receipt.Subject = fmt.Sprintf("#%d %s", rule.ID, rule.Text)
			if query.Action == "edit" && query.Spec.Frequency == "cron" {
				zone := query.Spec.Timezone
				if zone == "" {
					zone = rule.Timezone
				}
				receipt.Subject += " → " + query.Spec.Text + " · Cron " + query.Spec.CronExpression + " · " + zone
			} else if rule.Frequency == "cron" {
				receipt.Subject += " · Cron " + rule.CronExpression + " · " + rule.Timezone
			}
		}
		if receipt.ReminderStore == "platform" {
			receipt.Subject = "平台 " + receipt.Subject
		} else {
			receipt.Subject = "本地 " + receipt.Subject
		}
		description.Receipt = &receipt
		return description, nil
	}
	if personalMutationNeedsTarget(invocation) {
		resolved, receipt, err := h.resolvePersonalMutation(ctx, input.Identity, invocation)
		return CapabilityInvocationDescription{Invocation: resolved, Receipt: receipt}, err
	}
	resolved, receipt, err := h.resolveInvocationReceipt(ctx, invocation)
	if err != nil {
		return description, err
	}
	description.Invocation = resolved
	description.Receipt = receipt
	return description, nil
}

// Only mark failed reads of remote targets. A canceled turn, lost lease,
// store failure or request for authentication must retain its usual handling.
func targetReadError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || requiresAuthorization(err) {
		return err
	}
	return fmt.Errorf("%w: %w", errCapabilityTargetRead, err)
}

// CapabilityPreflightFailure is shared by direct commands and the Agent.
// No mutation in the current command has been prepared or sent at this point.
func CapabilityPreflightFailure(id CapabilityID, err error) (string, bool) {
	switch {
	case errors.Is(err, auth.ErrRefreshUnavailable):
		return friendlyError(err), true
	case errors.Is(err, errWeatherGrant):
		return errWeatherGrant.Error(), true
	case errors.Is(err, errLocalRetired):
		return errLocalRetired.Error(), true
	case errors.Is(err, errReminderGrant):
		return "提醒修改未执行。发「登录」授权管理平台提醒。", true
	case errors.Is(err, errReminderLoginChanged):
		return "提醒修改未执行。登录账号已更改，请发「我的提醒」核对。", true
	case errors.Is(err, errLimitedTodoTargets):
		return "待办列表未读全，修改未执行。请到网页核对完整列表。", true
	case errors.Is(err, life.ErrMissingTodoList), errors.Is(err, life.ErrInconsistentTodoList):
		return "待办列表不完整，修改未执行。请稍后发「待办」核对。", true
	case errors.Is(err, errCapabilityTargetRead):
		return targetReadFailure(id, err), true
	case errors.Is(err, errCapabilityQuotedTaskTarget):
		label := "待办"
		if id == CapabilityHomework {
			label = "作业"
		}
		return "引用的列表里没有这个序号。请发「" + label + "」，再回复对应的列表。没有修改" + label + "。", true
	case errors.Is(err, errCapabilityPersonalTarget):
		return "没有找到唯一的操作目标，因此没有执行。请重新查看列表，核对序号后再试。", true
	case errors.Is(err, errCapabilityReceiptTargetNotFound):
		return "没找到这个教学班，日程没有变化。请在网页核对学期和教学班代码后重试。", true
	case errors.Is(err, errCapabilityReceiptTargetAmbiguous):
		return "这个教学班代码在所选学期对应多个结果，因此没有执行任何操作。请核对学期和教学班代码。", true
	case errors.Is(err, errCapabilityReceiptIncomplete):
		return "没有取得完整的课程名称、教师和学期信息，因此没有执行任何操作。请稍后重试；如果问题持续，请联系管理员核对教学班数据。", true
	case errors.Is(err, errCapabilityReceiptInconsistent):
		return "无法确认教学班属于所选学期，因此没有执行任何操作。请核对学期和教学班代码。", true
	case errors.Is(err, errCapabilityInvalidInput), errors.Is(err, errCapabilityMutationMustExpand):
		return invalidCapabilityUsageResponse(id).Text, true
	case errors.Is(err, errCapabilityForbidden):
		return "此功能只能在私聊使用。", true
	default:
		return "", false
	}
}

// ExpandMutationInvocations splits a normalized mutation into independent
// invocations suitable for one-at-a-time confirmation and execution. The
// helper is deterministic and keeps each resulting invocation bound to the
// registry's normal validation.
func ExpandMutationInvocations(invocation Invocation) []Invocation {
	invocation, ok := withDescriptor(invocation)
	if !ok {
		return nil
	}
	if invocation.Policy().Effect == EffectRead {
		return []Invocation{invocation}
	}

	switch invocation.ID() {
	case CapabilitySubscription:
		if !firstArgIn(invocation.Args, "import", "remove") {
			return []Invocation{invocation}
		}
		codes, semesterID := subscriptionMutationTargets(invocation.Args[1:])
		if len(codes) == 0 {
			return nil
		}
		if len(codes) == 1 {
			return []Invocation{invocation}
		}
		out := make([]Invocation, 0, len(codes))
		for _, code := range codes {
			if expanded, ok := NewInvocation(CapabilitySubscription, subscriptionTargetArgs(invocation.Args[0], code, semesterID)); ok {
				expanded.Raw = invocation.Raw
				expanded.NaturalRoute = invocation.NaturalRoute
				out = append(out, expanded)
			}
		}
		return out
	case CapabilityTodo:
		if !firstArgIn(invocation.Args, "done", "undo", "delete") || len(invocation.Args) < 2 {
			return []Invocation{invocation}
		}
		return splitMutationTargets(invocation, 1)
	case CapabilityHomework:
		if !firstArgIn(invocation.Args, "done", "undo") || len(invocation.Args) < 2 {
			return []Invocation{invocation}
		}
		return splitMutationTargets(invocation, 1)
	default:
		return []Invocation{invocation}
	}
}

func subscriptionMutationTargets(args []string) ([]string, int64) {
	targetArgs, semesterID, ok := splitSubscriptionMutationArgs(args)
	if !ok {
		return nil, 0
	}
	return extractSectionCodes(joinedArgs(targetArgs)), semesterID
}

func subscriptionTargetArgs(action, code string, semesterID int64) []string {
	args := []string{action, code}
	if semesterID > 0 {
		args = append(args, subscriptionSemesterIDArg, strconv.FormatInt(semesterID, 10))
	}
	return args
}

func splitMutationTargets(invocation Invocation, targetIndex int) []Invocation {
	if targetIndex < 0 || targetIndex >= len(invocation.Args) {
		return []Invocation{invocation}
	}
	targets := splitTodoTargets(strings.Join(invocation.Args[targetIndex:], " "))
	if len(targets) <= 1 {
		return []Invocation{invocation}
	}
	out := make([]Invocation, 0, len(targets))
	for _, target := range targets {
		args := append([]string{}, invocation.Args[:targetIndex]...)
		args = append(args, target)
		if expanded, ok := NewInvocation(invocation.ID(), args); ok {
			expanded.Raw = invocation.Raw
			expanded.NaturalRoute = invocation.NaturalRoute
			out = append(out, expanded)
		}
	}
	return out
}

func (h Handler) resolveInvocationReceipt(ctx context.Context, invocation Invocation) (Invocation, *store.CapabilityReceipt, error) {
	if invocation.ID() != CapabilitySubscription || !firstArgIn(invocation.Args, "import", "remove") {
		return invocation, receiptPointer(ReceiptForInvocation(invocation)), nil
	}
	codes, semesterID := subscriptionMutationTargets(invocation.Args[1:])
	if len(codes) == 0 {
		return invocation, nil, errCapabilityInvalidInput
	}
	if len(codes) != 1 {
		return invocation, nil, errCapabilityMutationMustExpand
	}
	if h.Life == nil {
		return invocation, nil, errCapabilityReceiptUnavailable
	}

	// Resolve the current term only when the request did not select one.
	// A prepared invocation always keeps the same internal semester ID.
	var semester map[string]any
	if semesterID == 0 {
		var err error
		semester, err = h.Life.CurrentSemester(ctx)
		if err != nil {
			return invocation, nil, targetReadError(ctx, err)
		}
		var ok bool
		semesterID, ok = subscriptionID(lifedata.FirstString(semester, "id"))
		if !ok {
			return invocation, nil, errCapabilityReceiptIncomplete
		}
	}
	code := codes[0]
	sections, err := h.Life.SectionCandidates(ctx, code, semesterID)
	if err != nil {
		return invocation, nil, targetReadError(ctx, err)
	}
	section, ambiguous := matchingSectionCode(sections, code)
	if ambiguous {
		return invocation, nil, fmt.Errorf("%w: %s", errCapabilityReceiptTargetAmbiguous, code)
	}
	if section == nil {
		return invocation, nil, fmt.Errorf("%w: %s", errCapabilityReceiptTargetNotFound, code)
	}
	sectionID, ok := subscriptionID(lifedata.FirstString(section, "id"))
	if !ok {
		return invocation, nil, errCapabilityReceiptIncomplete
	}
	// A legacy current-term response may only identify the term in the
	// separate semester read. Explicit selections need proof on the row.
	if !sectionMatchesSemesterID(section, semesterID) || (semester == nil && !academicSectionInSemester(section, semesterID)) {
		return invocation, nil, fmt.Errorf("%w: %s", errCapabilityReceiptInconsistent, code)
	}
	action := ReceiptActionSubscribe
	if firstArgIs(invocation.Args, "remove") {
		action = ReceiptActionUnsubscribe
	}
	receipt, err := sectionReceipt(action, section, semester)
	if err != nil {
		return invocation, nil, err
	}
	receipt.SectionID = sectionID
	invocation.Args = subscriptionTargetArgs(invocation.Args[0], code, semesterID)
	return invocation, receipt, nil
}

func matchingSectionCode(sections []map[string]any, code string) (map[string]any, bool) {
	var match map[string]any
	for _, section := range sections {
		if strings.EqualFold(strings.TrimSpace(sectionCode(section)), code) {
			if match != nil {
				return nil, true
			}
			match = section
		}
	}
	return match, false
}

func sectionMatchesSemesterID(section map[string]any, semesterID int64) bool {
	if semesterID <= 0 {
		return false
	}
	ids := []int64{int64(lifedata.FirstInt(section, "semesterId"))}
	if semester, ok := section["semester"].(map[string]any); ok {
		ids = append(ids, int64(lifedata.FirstInt(semester, "id")))
	}
	for _, id := range ids {
		if id > 0 && id != semesterID {
			return false
		}
	}
	return true
}

func sectionReceipt(action string, section, currentSemester map[string]any) (*store.CapabilityReceipt, error) {
	teacher := lifedata.NestedString(section, "teacher", "namePrimary", "nameCn", "name")
	if teacher == "" {
		teacher = lifedata.NestedString(section, "instructor", "namePrimary", "nameCn", "name")
	}
	if teacher == "" {
		teachers := lifedata.MapSlice(section["teachers"])
		if len(teachers) > 0 {
			teacher = lifedata.FirstString(teachers[0], "namePrimary", "nameCn", "name")
		}
	}
	if teacher == "" {
		teacher = lifedata.FirstString(section, "teacherName", "teacherNamePrimary", "teacherNameCn", "teacher_name")
	}
	course := lifedata.NestedString(section, "course", "namePrimary", "nameCn", "name")
	if course == "" {
		course = lifedata.NestedString(section, "courseInfo", "namePrimary", "nameCn", "name")
	}
	if course == "" {
		course = lifedata.FirstString(section, "courseName", "courseNamePrimary", "courseNameCn", "course_name")
	}
	semester := lifedata.NestedString(section, "semester", "namePrimary", "nameCn", "name")
	if semester == "" {
		semester = lifedata.NestedString(section, "term", "namePrimary", "nameCn", "name")
	}
	if semester == "" {
		semester = lifedata.FirstString(section, "semesterName", "semesterNamePrimary", "semesterNameCn", "semester_name")
	}
	if semester == "" {
		semester = lifedata.FirstString(currentSemester, "namePrimary", "nameCn", "name")
	}
	if course == "" || teacher == "" || semester == "" {
		return nil, fmt.Errorf("%w: course=%t teacher=%t semester=%t", errCapabilityReceiptIncomplete, course != "", teacher != "", semester != "")
	}
	subject := course + "（" + teacher + "，" + semester + "）"
	return &store.CapabilityReceipt{Action: action, Resource: ReceiptResourceSection, Subject: subject}, nil
}

// ReceiptForInvocation returns the stable, host-owned label used for user
// confirmations and execution receipts. Meta capabilities deliberately return
// an empty receipt. Subscription mutations are replaced with catalog-derived
// course, teacher, and semester details by DescribeInvocation.
func ReceiptForInvocation(invocation Invocation) store.CapabilityReceipt {
	invocation, ok := withDescriptor(invocation)
	if !ok {
		return store.CapabilityReceipt{}
	}
	args := strings.TrimSpace(strings.Join(invocation.Args, " "))
	if args == "" {
		args = "全部"
	}
	query := func(resource string) store.CapabilityReceipt {
		return store.CapabilityReceipt{Action: "查询", Resource: resource, Subject: args}
	}
	mutation := func(action, resource string, skip int) store.CapabilityReceipt {
		subject := strings.TrimSpace(strings.Join(invocation.Args[min(skip, len(invocation.Args)):], " "))
		if subject == "" {
			subject = args
		}
		return store.CapabilityReceipt{Action: action, Resource: resource, Subject: subject}
	}

	switch invocation.ID() {
	case CapabilityHelp:
		return store.CapabilityReceipt{}
	case CapabilityLogin:
		if invocation.Policy().Effect == EffectRead {
			return query("登录状态")
		}
		return store.CapabilityReceipt{Action: "登录", Resource: "账户", Subject: "当前账户"}
	case CapabilityLogout:
		return store.CapabilityReceipt{Action: "退出", Resource: "账户", Subject: "当前账户"}
	case CapabilityAccount:
		return query("账户")
	case CapabilityTodo:
		if invocation.Policy().Effect == EffectRead {
			return query("待办")
		}
		action := "更新"
		if firstArgIs(invocation.Args, "delete") {
			action = "删除"
		} else if firstArgIs(invocation.Args, "done") {
			action = "完成"
		} else if firstArgIs(invocation.Args, "undo") {
			action = "恢复"
		} else if firstArgIs(invocation.Args, "add") {
			action = "添加"
		}
		return mutation(action, "待办", 1)
	case CapabilityHomework:
		if invocation.Policy().Effect == EffectRead {
			return query("作业")
		}
		action := "完成"
		if firstArgIs(invocation.Args, "undo") {
			action = "恢复"
		}
		return mutation(action, "作业", 1)
	case CapabilitySubscription:
		if invocation.Policy().Effect == EffectRead {
			return query("课程")
		}
		if firstArgIs(invocation.Args, "remove") {
			return mutation(ReceiptActionUnsubscribe, ReceiptResourceSection, 1)
		}
		return mutation(ReceiptActionSubscribe, ReceiptResourceSection, 1)
	case CapabilityNotify:
		if firstArgIs(invocation.Args, "read") {
			return store.CapabilityReceipt{Action: "标为已读", Resource: "消息", Subject: "指定消息"}
		}
		if invocation.Policy().Effect == EffectRead {
			return query("提醒")
		}
		target := "提醒"
		if len(invocation.Args) > 0 {
			switch invocation.Args[0] {
			case "recurring":
				target = "QQ 平台周期提醒"
			case "changes":
				target = "教务变更"
			case "exams":
				target = "考试"
			case "young":
				target = "活动与主办方"
			case "todos":
				target = "待办"
			case "weather":
				target = "每日天气"
				change, _ := parseDailyWeather(invocation.Args)
				if change.hasCampus {
					target += " · " + weather.Name(change.campus)
				}
				if change.clock != "" {
					target += " " + change.clock
				}
			case "rain":
				target = "降雨提醒"
				if len(invocation.Args) > 2 {
					target += " · " + invocation.Args[2]
				}
			case "off":
				target = "关闭全部 QQ 通知，保留站内提醒"
			case "on":
				target = "开启课前、考试、作业、活动和待办提醒"
			case "homework":
				target = "作业"
			case "classes":
				target = "课表"
			}
		}
		state := ""
		if len(invocation.Args) > 1 {
			switch invocation.Args[1] {
			case "on":
				state = "开"
			case "off":
				state = "关"
			}
		}
		if state != "" {
			if firstArgIn(invocation.Args, "rain", "weather") {
				target += "（站内和 QQ）"
			}
			target += "：" + state
		}
		return store.CapabilityReceipt{Action: "设置", Resource: "提醒", Subject: target}
	case CapabilityReminder:
		if invocation.Policy().Effect == EffectRead {
			return query("周期提醒")
		}
		parsed, _ := parseRecurringReminderArgs(invocation.Args)
		action := map[string]string{"add": "添加", "edit": "修改", "pause": "暂停", "resume": "恢复", "delete": "删除", "sync": "移至平台"}[parsed.Action]
		if parsed.Action == "add" {
			target := parsed.Spec.Text
			if parsed.Spec.Frequency == "cron" {
				zone := parsed.Spec.Timezone
				if zone == "" {
					zone = "Asia/Shanghai"
				}
				target += " · Cron " + parsed.Spec.CronExpression + " · " + zone
			}
			return store.CapabilityReceipt{Action: action, Resource: "周期提醒", Subject: target}
		}
		return mutation(action, "周期提醒", 1)
	case CapabilityFeedback:
		if invocation.Policy().Effect == EffectRead {
			return store.CapabilityReceipt{}
		}
		return mutation("提交", "反馈", 0)
	case CapabilitySemester, CapabilityListSemesters:
		return query("学期")
	case CapabilityMySubscribedSections:
		return query("我的班级")
	case CapabilityBus, CapabilityBusRoutes:
		if invocation.Policy().Effect != EffectRead {
			return mutation("设置", "校车偏好", 0)
		}
		return query("校车")
	case CapabilitySchedule, CapabilityNextClass:
		return query("课表")
	case CapabilityExam:
		return query("考试")
	case CapabilityCalendar:
		return query("日程")
	default:
		return store.CapabilityReceipt{}
	}
}

func receiptPointer(receipt store.CapabilityReceipt) *store.CapabilityReceipt {
	if strings.TrimSpace(receipt.Action) == "" || strings.TrimSpace(receipt.Resource) == "" || strings.TrimSpace(receipt.Subject) == "" {
		return nil
	}
	return &receipt
}

func sectionCode(section map[string]any) string {
	return lifedata.FirstString(section, "code", "sectionCode", "section_code")
}

func personalMutationNeedsTarget(invocation Invocation) bool {
	if len(invocation.Args) < 2 {
		return false
	}
	switch invocation.ID() {
	case CapabilityTodo:
		return firstArgIn(invocation.Args, "done", "undo", "delete", "update")
	case CapabilityHomework:
		return firstArgIn(invocation.Args, "done", "undo")
	}
	return false
}

func (h Handler) resolvePersonalMutation(ctx context.Context, ident store.Identity, invocation Invocation) (Invocation, *store.CapabilityReceipt, error) {
	// Completion and deletion accept a whole title. Only an update uses
	// arguments after the target for separate field edits.
	if !firstArgIs(invocation.Args, "update") {
		target := joinedArgs(invocation.Args[1:])
		if len(splitTodoTargets(target)) > 1 {
			return invocation, nil, errCapabilityMutationMustExpand
		}
		invocation.Args = []string{invocation.Args[0], target}
	}
	token, err := h.accessToken(ctx, ident)
	if err != nil {
		return invocation, nil, err
	}
	if h.Life == nil {
		return invocation, nil, errCapabilityReceiptUnavailable
	}
	if invocation.ID() == CapabilityTodo && len(invocation.Args) >= 2 {
		if id, explicit := todoTargetID(invocation.Args[1]); explicit {
			if id == "" {
				return invocation, nil, errCapabilityPersonalTarget
			}
			receipt := ReceiptForInvocation(invocation)
			receipt.Subject = id
			return invocation, &receipt, nil
		}
	}
	var items []map[string]any
	if invocation.ID() == CapabilityTodo {
		items, err = h.todoTargets(ctx, ident, token)
	} else {
		items, err = h.homeworks(ctx, ident, token)
		items = homeworkTargets(items, firstArgIs(invocation.Args, "done"))
	}
	if err != nil {
		return invocation, nil, targetReadError(ctx, err)
	}
	target, ok := resolveByTarget(items, invocation.Args[1])
	if !ok || lifedata.FirstString(target, "id") == "" {
		return invocation, nil, errCapabilityPersonalTarget
	}
	id := lifedata.FirstString(target, "id")
	position := textutil.PlainDigits(strings.TrimSpace(invocation.Args[1]))
	invocation.Args = append([]string(nil), invocation.Args...)
	invocation.Args[1] = "id:" + id
	receipt := ReceiptForInvocation(invocation)
	receipt.Subject = lifedata.FirstString(target, "title")
	if receipt.Subject == "" {
		receipt.Subject = id
	} else if targetNumberPattern.MatchString(position) {
		// Keep the exact ID in the prepared arguments. Show the position the
		// user chose and a cue for otherwise indistinguishable list items.
		if invocation.ID() == CapabilityTodo {
			for _, other := range items {
				if lifedata.FirstString(other, "id") != id && lifedata.FirstString(other, "title") == receipt.Subject {
					if note := todoNoteCue(lifedata.FirstString(target, "content")); note != "" {
						receipt.Subject += " · " + note
					}
					break
				}
			}
		}
		receipt.Subject = "第 " + position + " 条 · " + receipt.Subject
	}
	return invocation, &receipt, nil
}

func academicSectionInSemester(section map[string]any, semesterID int64) bool {
	id := int64(lifedata.FirstInt(section, "semesterId"))
	if nested, ok := section["semester"].(map[string]any); ok {
		nestedID := int64(lifedata.FirstInt(nested, "id"))
		if id > 0 && nestedID > 0 && id != nestedID {
			return false
		}
		if nestedID > 0 {
			id = nestedID
		}
	}
	return id > 0 && id == semesterID
}
