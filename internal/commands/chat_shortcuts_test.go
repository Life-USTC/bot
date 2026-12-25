package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/life"
)

func TestEverydayChineseRequestsMatchCanonicalCommands(t *testing.T) {
	for short, long := range map[string]string{
		"东区→西区": "校车 东区 西区", "西区至东区": "校车 西区 东区", "从东区->高新": "校车 东区 高新区", "空教室": "教室", "哪里有空教室？": "教室",
		"关周期提醒": "通知 周期 关", "关考试提醒": "通知 考试 关", "关变更提醒": "通知 变更 关",
		"开本部降雨提醒": "通知 降雨 开 本部", "关降雨提醒": "通知 降雨 关",
		"全部待办第2页": "待办 全部 第2页", "已完成待办第二页": "待办 已完成 第2页", "全部作业第２页": "作业 全部 第2页",
		"开作业提醒": "通知 作业 开", "关作业提醒": "通知 作业 关", "开考试提醒": "通知 考试 开",
		"开待办提醒": "通知 待办 开", "开活动提醒": "通知 活动 开", "开变更提醒": "通知 变更 开", "开周期提醒": "通知 周期 开",

		"怎么用": "帮助", "你能做什么？": "帮助", "登陆": "登录", "登录状态": "账户 登录状态", "我的账号": "我的", "退出登录": "退出",
		"今天有课吗": "课表 今天", "我明天有哪些课程？": "课表 明天", "明天的课": "课表 明天", "下节课": "下一节课", "我下一节课几点": "下一节课", "下节课在哪上": "下一节课",
		"明天日程": "日程 明天", "今天有哪些安排": "日程 今天", "我后天有什么事": "日程 后天", "查日程": "日程",
		"考试安排": "考试", "最近有什么考试": "考试", "我的作业": "作业", "还有什么要交的": "作业", "全部作业": "作业 全部", "作业第2页": "作业 第2页",
		"我的待办": "待办", "待办列表": "待办", "待办已完成": "待办 已完成", "未完成待办": "待办 未完成", "待办第二页": "待办 第2页",
		"待办完成1": "待办 完成 1", "待办 完成1": "待办 完成 1", "td done1": "td done 1", "待办删除１": "待办 删除 1", "恢复待办1": "待办 恢复 1",
		"添加待办 买牛奶": "待办 添加 买牛奶", "待办添加 买牛奶": "待办 添加 买牛奶",
		"完成作业1": "作业 完成 1", "作业 恢复1": "作业 恢复 1", "作业完成1": "作业 完成 1",
		"未读": "通知 未读", "未读通知": "通知 未读", "消息中心": "通知 全部", "通知全部": "通知 全部",
		"通知课表开": "通知 课表 开", "关闭作业提醒": "通知 作业 关", "开课表提醒": "通知 课表 开", "开高新降雨提醒": "通知 降雨 开 高新",
		"提醒列表": "周期提醒", "每天9点提醒我喝水": "周期提醒 添加 每天 09:00 喝水", "每周一9点半提醒我写周报": "周期提醒 添加 每周 周一 09:30 写周报",
		"每天 10:15 提醒我 write notes": "周期提醒 添加 每天 10:15 write notes",
		"暂停提醒1":                    "周期提醒 暂停 1", "我选了哪些课": "已选课程", "我的课程": "已选课程", "日历订阅": "订阅 链接",
		"加入日程 MATH1001.01": "我的班级 添加 MATH1001.01", "移出日程 MATH1001.01": "我的班级 取消 MATH1001.01", "我跟踪的活动": "活动跟踪", "我关注的主办方": "主办方关注",
		"收藏MATH1001.01": "班级收藏 添加 MATH1001.01", "取消收藏 MATH1001.01": "班级收藏 取消 MATH1001.01", "我收藏的活动": "我的活动", "我收藏的主办方": "我的主办方",
		"明天校车 高新区 西区":     "校车 明天 高新区 西区",
		"明天的校车 高新到西区":     "校车 明天 高新区 西区",
		"周五 高新去西区的校车":     "校车 周五 高新区 西区",
		"后天 班车 高新南门 → 西区": "校车 后天 高新南门 西区",
		"明天校车 下一班 高新区 西区": "校车 下一班 明天 高新区 西区",
		"班车": "校车", "下一班": "校车 下一班 我的路线", "我的校车": "校车 我的路线", "明天校车": "校车 明天", "西区到高新的校车": "校车 西区 高新区",
		"校车西区高新": "校车 西区 高新区", "校车 西区到高新": "校车 西区 高新区", "下一班西区到高新": "校车 下一班 西区 高新区", "西区到高新区下一班": "校车 下一班 西区 高新区",
		"今天天气": "天气", "高新天气": "天气 高新", "今天高新区天气怎么样？": "天气 高新区", "当前学期": "学期",
	} {
		t.Run(short, func(t *testing.T) {
			expected, ok := ParseInvocation(long)
			if !ok {
				t.Fatalf("reference %q is invalid", long)
			}
			actual, ok := ParseInvocation(short)
			if !ok || actual.CanonicalCommand() != expected.CanonicalCommand() || actual.Policy() != expected.Policy() {
				t.Errorf("%q got %s (%v) want %s %#v", short, actual.CanonicalCommand(), ok, expected.CanonicalCommand(), expected.Policy())
			}
		})
	}
}

func TestShortcutsDoNotTurnChatIntoActions(t *testing.T) {
	for _, input := range []string{
		"东区→未知", "东区至东区", "空教室怎么预约", "从东区至西区再去高新",
		"别关闭作业提醒", "不要完成待办1", "待办完成1了吗", "每天9点提醒我喝水吗？", "每周一9点提醒我写周报，然后删除待办", "每天9点提醒我喝水\n关闭作业提醒",
		"提醒我明天交作业", "我要从西区到高新，有什么推荐", "校车太挤了", "天气真好", "帮我看明天课表和天气", "我明天上完课后坐什么校车",
		"取消收藏 MATH1001.01 还是不要了", "我在看作业", "下节课不上了", "你能做什么，帮我删掉待办1", "作业好难", "完成1", "撤销1", "已读1",
		"待办 完成1？", "待办 完成1 2", "待办 删除 1?", "待办 完成 1吗", "待办 删除 1 和2", "待办 1 2",
		"待办 改1", "td get 1?", "作业 完成 1吗", "待办完成1?", "待办 查看1?", "帮我看王老师的课",
		"每天8点提醒我上课，9点提醒我交作业", "每天9点提醒我喝水，晚上再提醒我看书",
	} {
		if p := ParseCommand(input); p.Valid() {
			t.Errorf("%q became %s", input, p.Invocation.CanonicalCommand())
		}
	}
}

func TestCompactTodoTargetsCannotBecomeNewTasks(t *testing.T) {
	id := testIdentity()
	for _, tc := range []struct{ input, method, path string }{
		{"待办 完成1", "PATCH", "/api/workspace/todos/todo-201"},
		{"td done1", "PATCH", "/api/workspace/todos/todo-201"},
		{"待办 1", "GET", "/api/workspace/todos/todo-201"},
		{"待办 1？", "GET", "/api/workspace/todos/todo-201"},
		{"待办查看1", "GET", "/api/workspace/todos/todo-201"},
		{"待办 查看 1", "GET", "/api/workspace/todos/todo-201"},
		{"待办 添加 完成1", "POST", "/api/workspace/todos"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			called := make(chan string, 8)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/api/workspace/todos" {
					_, _ = fmt.Fprint(w, `{"todos":[{"id":"todo-201","title":"实验报告","completed":false}]}`)
					return
				}
				called <- r.Method + " " + r.URL.Path
				switch r.Method {
				case "GET":
					_, _ = fmt.Fprint(w, todoDetailFixture)
				case "PATCH":
					var body struct {
						Completed bool `json:"completed"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.Completed {
						t.Errorf("wrong mutation: %#v, %v", body, err)
					}
					_, _ = fmt.Fprint(w, `{"success":true,"todo":{"id":"todo-201","completed":true}}`)
				case "POST":
					_, _ = fmt.Fprint(w, `{"id":"new-task"}`)
				default:
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			h := testAuthedHandler(t, srv, id)
			out, ok := h.HandleOutcome(t.Context(), Input{Text: tc.input, Identity: id})
			srv.Close()
			close(called)
			if !ok || out.Status != CapabilityOutcomeSuccess || len(called) != 1 || <-called != tc.method+" "+tc.path {
				t.Fatalf("%s unexpected effect (%s) %s", tc.input, out.Status, out.Response.Text)
			}
		})
	}
}

func TestShortCorrectionOffersOneUsableNextStep(t *testing.T) {
	for input, required := range map[string]string{
		"待办 完成": "待办完成1", "待办 删除": "待办删除1", "作业 完成": "作业完成1", "校车 下一班 东区": "东区到西区", "天气 南区": "高新天气", "订阅 添加": "MATH1001.01", "课表 随便": "明天课表", "通知 课表 开 garbage": "开课表提醒",
	} {
		t.Run(input, func(t *testing.T) {
			h := Handler{}
			out, ok := h.HandleOutcome(t.Context(), Input{Text: input, Identity: testIdentity()})
			if !ok || out.Status != CapabilityOutcomeInvalidInput || len([]rune(out.Response.Text)) > 90 || !strings.Contains(out.Response.Text, required) {
				t.Errorf("direct got %s %q", out.Status, out.Response.Text)
			}
			if out.Response.Image != nil {
				t.Errorf("unexpected correction card: %q", out.Response.Text)
			}
			inv := ParseCommand(input).Invocation
			saved, err := h.ExecuteCapability(t.Context(), Input{Text: input, Identity: testIdentity(), Origin: InvocationOriginDirectCommand}, inv.ID(), inv.Args)
			if err != nil || saved.Status != out.Status || saved.Response.Text != out.Response.Text {
				t.Errorf("durable got %s %q, err=%v", saved.Status, saved.Response.Text, err)
			}
		})
	}
}

func TestEveryMenuExampleIsSafeToTry(t *testing.T) {
	for _, shared := range []bool{false, true} {
		for _, section := range generatedHelpOverviewSections(shared) {
			for _, row := range section.rows {
				for _, example := range strings.Split(row.description, " · ") {
					inv, ok := ParseInvocation(example)
					if !ok || inv.Policy().Effect != EffectRead || shared && inv.Policy().DataScope != DataScopePublic {
						t.Errorf("shared=%v example=%q parsed=%t policy=%+v", shared, example, ok, inv.Policy())
					}
					if !ok {
						continue
					}
					topic := inv.Capability.Help.Topic
					if inv.ID() == CapabilityHelp {
						topic = helpTopicCommand(inv.Args)
					}
					if topic != row.topic {
						t.Errorf("example %q opens %q, menu promises %q", example, topic, row.topic)
					}
				}
			}
		}
	}
}

func TestPagePromptsRoundTripAsReadsWithTheSameFilters(t *testing.T) {
	for _, opts := range []life.TodoListOptions{
		{}, {Completed: "true"}, {Completed: "false"}, {Completed: "false", Priority: "high"},
		{Completed: "true", Priority: "low", DueBefore: "2026-11-27", DueAfter: "2026-11-12"},
		{Priority: "medium", DueBefore: "2026-11-12T18:00:00+08:00"},
	} {
		text := todoListPageCommand(opts, 3)
		inv, ok := ParseInvocation(text)
		if !ok || inv.ID() != CapabilityTodo || inv.Policy().Effect != EffectRead {
			t.Errorf("%q did not parse as a todo read", text)
			continue
		}
		got, page, list, err := todoListQueryFromArgs(inv.Args)
		if err != nil || !list || page != 3 || got != opts {
			t.Errorf("%q: got=%+v page=%d list=%v err=%v want=%+v", text, got, page, list, err, opts)
		}
	}
	for _, opts := range []homeworkListArgs{
		{page: 2}, {page: 2, all: true}, {page: 2, semesterID: 17}, {page: 2, all: true, semesterJwID: 123456},
	} {
		text := homeworkListPageCommand(opts, 2)
		inv, ok := ParseInvocation(text)
		if !ok || inv.ID() != CapabilityHomework || inv.Policy().Effect != EffectRead {
			t.Errorf("%q did not parse as a homework read", text)
			continue
		}
		if got, err := parseHomeworkListArgs(inv.Args); err != nil || got != opts {
			t.Errorf("%q: got=%+v err=%v want=%+v", text, got, err, opts)
		}
	}
}

func TestPrivateChatPromptsKeepAdvancedSyntaxOutOfHelp(t *testing.T) {
	h := Handler{}
	for _, text := range []string{CommandManual(false), CommandManual(true), calendarSubscriptionHint,
		h.helpFor(false, "订阅"), h.helpFor(false, "通知"), h.helpFor(false, "待办"), h.helpFor(false, "作业")} {
		for _, old := range []string{"班级收藏 链接", "semester_id", "semester_jw_id", "学期 ID", "学期ID", "学期JWID", "td done", "id:<", "通知 课表 开"} {
			if strings.Contains(text, old) {
				t.Errorf("internal or obsolete example %q in prompt", old)
			}
		}
	}
	if !strings.Contains(calendarSubscriptionHint, "「日历链接」") || len([]rune(calendarSubscriptionHint)) > 26 {
		t.Errorf("unexpected calendar hint: %s", calendarSubscriptionHint)
	}
	for _, text := range []string{"日历链接", "班级收藏 链接"} {
		inv, ok := ParseInvocation(text)
		if !ok || inv.ID() != CapabilitySubscription || len(inv.Args) != 1 || inv.Args[0] != "link" || inv.Policy().DataScope != DataScopeUserPrivate || inv.Policy().Effect != EffectRead {
			t.Errorf("invalid calendar shortcut: %q", text)
		}
	}
}

func TestDatedShuttleRequiresCompleteRead(t *testing.T) {
	for _, text := range []string{"明天校车 设置 高新区 西区", "明天校车 高新 西区 删除", "明天校车 高新区 西区 东区", "明天校车 高新 西区 怎么走", "明天校车 高新 西区 然后提醒我", "明天校车 西区 西区"} {
		if ParseCommand(text).Valid() {
			t.Errorf("unexpected shortcut %q", text)
		}
	}
}
