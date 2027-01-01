# 日程命令简化实施计划

> 执行此计划时，须使用 `superpowers:subagent-driven-development`（推荐）或 `superpowers:executing-plans` 逐项实施。用复选框（`- [ ]`）记录进度。

**目标**　日程命令只保留 `日程 [日期]` 与 `日程 链接`。日程回复以 1/16 的概率在末尾追加 iCalendar 订阅链接。删除为已移除功能保留的防御代码与测试。

**实现思路**　在 `internal/commands/agenda.go` 中聚合单日日程。调用一次 `ListAllPersonalCalendarEvents(date, date)`，按五类事件分组展示。将 `calendar` 的能力描述符接到新实现并删除 `ddl` 别名。删除 `overview` 和 `upcoming_deadlines` 的整条调用链，`RestoreInvocation` 将持久化任务中的旧 ID 映射到 `calendar`。

**技术栈**　Go。Bot 子仓库的工作目录为 `/home/tiankaima/Source/Life-USTC/Bot`。测试使用 `httptest` 模拟服务端，并沿用 `testAuthedHandler`。

**设计文档**　见 `docs/superpowers/specs/2026-09-18-agenda-command-simplification-design.md`。用户已确认以 1/16 的概率追加链接，并删除 `ddl` 别名。

## 全局约束

- 改动限于 `Bot/` 子仓库。服务端继续提供 `/api/workspace/overview` 等现有接口。
- 日程命令的范围均为 `DataScopeUserPrivate`，只在私聊中响应。群聊中的公共命令须精确匹配。
- 群内未 @ 的 `/life xxx` 删除防御代码后落到既有忽略路径，群规则不受影响。
- 自然语言路由标识 `calendar_link` 保持不变。
- 每项任务结束时，在 `Bot/` 中运行 `go build ./... && go test ./internal/...`。全部通过后单独提交。
- 保留 `agent/lazy_mcp.go:366` 中的 `add("截止", "截止时间", "ddl")`。这是智能助手的工具搜索关键词。

---

### 任务一 删除旧 /life 前缀的拦截和测试

**文件**

- 修改 `internal/commands/commands.go`（删除 `HasRemovedCommandPrefix` 及其调用点 :301，修正反馈命令的帮助文案 :1195）
- 修改 `internal/routing/router.go:37-40`（删调用点）
- 测试 `internal/commands/commands_test.go`（删 `TestLifePrefixIsRejected` :3708、`TestRemovedLifePrefixIsNotHandledOrLogged` :3925）
- 测试 `internal/routing/router_test.go`（删 `TestRemovedLifePrefixNeverFallsThroughToAgentOrNaturalRoutes` :126-143）
- 测试 `internal/commands/capability_registry_test.go`（删 `TestRemovedCommandFormsAreNotAccepted` :117-123）

**接口**

- 依赖无新增。
- 只删除代码并修正一行文案。

- [ ] **步骤一 删除四个针对已移除功能的测试**

完整删除以下测试函数。

- `internal/routing/router_test.go:126-143` `TestRemovedLifePrefixNeverFallsThroughToAgentOrNaturalRoutes`
- `internal/commands/commands_test.go:3708-3718` `TestLifePrefixIsRejected`
- `internal/commands/commands_test.go:3925` 起 `TestRemovedLifePrefixIsNotHandledOrLogged`（函数到下一个 `func Test` 前结束）
- `internal/commands/capability_registry_test.go:117-123` 的 `TestRemovedCommandFormsAreNotAccepted`（位于文件末尾，删后检查有无残留）

- [ ] **步骤二 验证剩余测试**

运行 `cd Bot && go test ./internal/routing/ ./internal/commands/ 2>&1 | tail -5`

预期通过。删除的测试各自独立，其余测试应照常通过。

- [ ] **步骤三 删除防御代码**

在 `internal/commands/commands.go` 中删除以下两处代码。
- `parseResultSingle` 中的调用（:301-303）

```go
	if HasRemovedCommandPrefix(raw) {
		return ParseResult{Status: ParseStatusUnknown}
	}
```

- 整个函数（:364-371）

```go
// HasRemovedCommandPrefix identifies command paths that no longer exist. The
// router uses the same boundary as the parser so rejected slash commands can
// never fall through to natural-language handling or the Agent.
func HasRemovedCommandPrefix(text string) bool {
	raw := strings.TrimSpace(stripCQCodes(text))
	fields := strings.Fields(raw)
	return len(fields) > 0 && strings.HasPrefix(strings.ToLower(fields[0]), "/life")
}
```

在 `internal/routing/router.go` 中删除 `Decide` 开头的调用（:38-40）。

```go
	if commands.HasRemovedCommandPrefix(inbound.Text) {
		return Decision{Action: ActionIgnore}
	}
```

- [ ] **步骤四 修正反馈命令的帮助文案**

`fb` 未登记为命令。修正 `internal/commands/commands.go:1195` 中的现有文案。

```go
			"fb 这里写你的建议",
```

改为以下内容。

```go
			"反馈 这里写你的建议",
```

- [ ] **步骤五 构建工程并测试受影响的包**

运行 `cd Bot && go build ./... && go test ./internal/routing/ ./internal/commands/`

预期通过。

- [ ] **步骤六 提交改动**

```bash
cd Bot && git add -A && git commit -m "commands: drop removed-command prefix guard and its tests"
```

---

### 任务二 实现新日程命令并更新 calendar 的能力描述符

**文件**

- 新建 `internal/commands/agenda.go`
- 新建 `internal/commands/agenda_test.go`
- 修改 `internal/commands/capability_registry.go:459-461` 中的 `calendar` 描述符。移除 `ddl` 别名，将执行函数改为 `h.agenda`，并重写 `helpMeta`。
- 修改 `internal/commands/commands.go:480-490` 中 `case "日程"` 的层级命令解析。
- 修改 `internal/commands/young_community.go:21-67`。删除 `personalCalendar`，保留 :69-74 的 `formatCalendarInstant` 供 `agenda.go` 调用。
- 修改 `internal/commands/response.go:153-155`（将 `calendar` 的图片标题从“今日安排”改为“日程”）
- 修改 `internal/responses/output.go:40-41`（为 `calendar` 单独设置文本卡标题“日程”，此前与课表共用“课表”）
- 测试 `internal/commands/commands_test.go:264` 与 `:969`（帮助文案断言）、`:3618-3621`（层级解析断言）
- 测试 `internal/commands/young_community_test.go:108-126`（删除 `TestPersonalCalendarUsesCompleteRESTAndKeepsYoungType`，同等行为由 `agenda_test.go` 新用例覆盖）

**接口**

- 依赖 `parseScheduleDateToken(value string, base time.Time) (time.Time, bool)`（`commands.go:834`）、`formatCalendarInstant`（`young_community.go:69`）、`h.accessToken`、`h.loginRequired`、`h.invalidInput`、`h.commandError`、`h.markData` 和 `auth.WithRefresh`。日历调用 `h.Life.ListAllPersonalCalendarEvents(ctx, token, dateFrom, dateTo)` 返回 `[]life.PersonalCalendarEvent`，含 `ID`、`Type`、`At`、`EndsAt`、`Title`、`Location`、`URL` 和 `YoungID`（`life/young_community.go:399`）。订阅调用 `h.Life.CurrentSubscription(ctx, token)` 返回 `map[string]any`，用 `lifedata.NestedString(data, "subscription", "calendarUrl")` 取链接。展示用到 `formatNumberedLine(i int, text string) string`、`textutil.FirstNonEmpty`、`textutil.MonospaceDigits`、`lifedata.ChinaLocation()` 和 `chinaNow()`。
- 提供 `func (h Handler) agenda(ctx context.Context, ident store.Identity, args []string) string`（`calendar` 的执行函数）、`func agendaDate(args []string, now time.Time) (time.Time, bool)` 和 `func formatAgenda(date time.Time, events []life.PersonalCalendarEvent) string`。用 `var agendaRandFloat = rand.Float64` 注入测试随机源，概率定义为 `const agendaCalendarLinkProbability = 1.0 / 16`。

- [ ] **步骤一 添加实现前预期失败的测试**

在 `internal/commands/agenda_test.go` 中加入以下内容。

```go
package commands

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
)

func withAgendaRand(t *testing.T, value float64) {
	t.Helper()
	old := agendaRandFloat
	agendaRandFloat = func() float64 { return value }
	t.Cleanup(func() { agendaRandFloat = old })
}

func TestAgendaDateParsesSupportedForms(t *testing.T) {
	base := time.Date(2026, 9, 18, 10, 0, 0, 0, lifedata.ChinaLocation())
	tests := []struct {
		args []string
		want string
		ok   bool
	}{
		{nil, "2026-09-18", true},
		{[]string{"今天"}, "2026-09-18", true},
		{[]string{"今日"}, "2026-09-18", true},
		{[]string{"明天"}, "2026-09-19", true},
		{[]string{"后天"}, "2026-09-20", true},
		{[]string{"9-20"}, "2026-09-20", true},
		{[]string{"9月20日"}, "2026-09-20", true},
		{[]string{"2026-09-20"}, "2026-09-20", true},
		{[]string{"概览"}, "", false},
		{[]string{"9-20", "多余"}, "", false},
	}
	for _, test := range tests {
		got, ok := agendaDate(test.args, base)
		if ok != test.ok {
			t.Fatalf("agendaDate(%v) ok = %v, want %v", test.args, ok, test.ok)
		}
		if ok && got.Format("2006-01-02") != test.want {
			t.Fatalf("agendaDate(%v) = %s, want %s", test.args, got.Format("2006-01-02"), test.want)
		}
	}
}

func TestAgendaGroupsAllEventTypes(t *testing.T) {
	withAgendaRand(t, 0.99) // 不触发链接追加
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/calendar/events" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("dateFrom") == "" || q.Get("dateFrom") != q.Get("dateTo") || q.Get("pageSize") != "100" {
			t.Fatalf("query = %s", q.Encode())
		}
		_, _ = w.Write([]byte(`{"data":[
			{"id":"s1","type":"schedule","at":"2026-09-18T09:50:00+08:00","endsAt":"2026-09-18T11:25:00+08:00","title":"计算机导论","location":"3A101"},
			{"id":"e1","type":"exam","at":"2026-09-18T14:30:00+08:00","endsAt":"2026-09-18T16:30:00+08:00","title":"数学分析","location":"GT-B112"},
			{"id":"h1","type":"homework_due","at":"2026-09-18T23:59:00+08:00","title":"作业一"},
			{"id":"t1","type":"todo_due","at":"2026-09-18T18:00:00+08:00","title":"写报告"},
			{"id":"y1","type":"young_event","at":"2026-09-18T10:00:00+08:00","title":"讲座","location":"东区"}
		],"pagination":{"page":1,"pageSize":100,"total":5,"totalPages":1}}`))
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "日程 今天", Identity: ident})
	if !ok {
		t.Fatalf("not handled: %q", reply)
	}
	for _, want := range []string{"课程 (1)：", "计算机导论", "09:50", "3A101", "考试 (1)：", "数学分析", "作业截止 (1)：", "作业一", "待办截止 (1)：", "写报告", "第二课堂 (1)：", "讲座", "东区"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q: %q", want, reply)
		}
	}
	if strings.Contains(reply, "youngId") || strings.Contains(reply, "日历订阅链接") {
		t.Fatalf("unexpected content: %q", reply)
	}
	// 分组顺序：课程在考试前，考试在作业截止前
	if strings.Index(reply, "课程 (1)：") > strings.Index(reply, "考试 (1)：") ||
		strings.Index(reply, "考试 (1)：") > strings.Index(reply, "作业截止 (1)：") {
		t.Fatalf("group order wrong: %q", reply)
	}
}

func TestAgendaEmptyDay(t *testing.T) {
	withAgendaRand(t, 0) // 即使掷中也不应追加链接
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/calendar/events" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"data":[],"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":0}}`))
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "日程", Identity: ident})
	if !ok || !strings.Contains(reply, "暂无安排") || strings.Contains(reply, "日历订阅链接") {
		t.Fatalf("reply = %q, ok = %v", reply, ok)
	}
}

func TestAgendaAppendsCalendarLinkWhenDiceHits(t *testing.T) {
	withAgendaRand(t, 0) // 必中（0 < 1/16）
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspace/calendar/events":
			_, _ = w.Write([]byte(`{"data":[{"id":"t1","type":"todo_due","at":"2026-09-18T18:00:00+08:00","title":"写报告"}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`))
		case "/api/workspace/subscriptions/current":
			_, _ = w.Write([]byte(`{"subscription":{"calendarUrl":"https://life.example/ical/test.ics"}}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "日程", Identity: ident})
	if !ok || !strings.Contains(reply, "写报告") || !strings.Contains(reply, "日历订阅链接：https://life.example/ical/test.ics") {
		t.Fatalf("reply = %q, ok = %v", reply, ok)
	}
}

func TestAgendaLinkCommandShowsSubscriptionLink(t *testing.T) {
	ctx := context.Background()
	ident := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/subscriptions/current" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"subscription":{"calendarUrl":"https://life.example/ical/test.ics"}}`))
	}))
	defer server.Close()

	handler := testAuthedHandler(t, server, ident)
	reply, ok := handler.Handle(ctx, Input{Text: "日程 链接", Identity: ident})
	if !ok || !strings.Contains(reply, "https://life.example/ical/test.ics") {
		t.Fatalf("reply = %q, ok = %v", reply, ok)
	}
}
```

- [ ] **步骤二 确认测试暂时无法编译**

运行 `cd Bot && go test ./internal/commands/ -run TestAgenda -v 2>&1 | tail -5`

预期出现编译错误，`agendaRandFloat` 和 `agendaDate` 尚未定义。

- [ ] **步骤三 实现日程命令**

在 `internal/commands/agenda.go` 中加入以下实现。

```go
package commands

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
)

const agendaCalendarLinkProbability = 1.0 / 16

var agendaRandFloat = rand.Float64

func (h Handler) agenda(ctx context.Context, ident store.Identity, args []string) string {
	date, ok := agendaDate(args, chinaNow())
	if !ok {
		return h.invalidInput("日期格式看不懂，试试：日程 / 日程 明天 / 日程 9-20 / 日程 2026-09-20")
	}
	token, ok := h.accessToken(ctx, ident)
	if !ok {
		return h.loginRequired()
	}
	dateString := date.In(lifedata.ChinaLocation()).Format("2006-01-02")
	events, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) ([]life.PersonalCalendarEvent, error) {
		return h.Life.ListAllPersonalCalendarEvents(ctx, token, dateString, dateString)
	})
	if err != nil {
		return h.commandError("日程查不到：", err)
	}
	h.markData(map[string]any{"operation": "personal_calendar", "date": dateString, "events": events})
	reply := formatAgenda(date, events)
	if len(events) > 0 && agendaRandFloat() < agendaCalendarLinkProbability {
		if url := h.agendaCalendarURL(ctx, ident); url != "" {
			reply += "\n\n日历订阅链接：" + url
		}
	}
	return reply
}

// agendaCalendarURL 静默取当前用户的 iCalendar 链接；任何失败都不影响主回复。
func (h Handler) agendaCalendarURL(ctx context.Context, ident store.Identity) string {
	token, ok := h.accessToken(ctx, ident)
	if !ok {
		return ""
	}
	data, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) (map[string]any, error) {
		return h.Life.CurrentSubscription(ctx, token)
	})
	if err != nil {
		return ""
	}
	return lifedata.NestedString(data, "subscription", "calendarUrl")
}

func agendaDate(args []string, now time.Time) (time.Time, bool) {
	loc := lifedata.ChinaLocation()
	now = now.In(loc)
	if len(args) == 0 {
		return now, true
	}
	if len(args) != 1 {
		return time.Time{}, false
	}
	switch commandToken(args[0]) {
	case "今天", "今日", "today":
		return now, true
	case "明天", "明日", "tomorrow":
		return now.AddDate(0, 0, 1), true
	case "后天":
		return now.AddDate(0, 0, 2), true
	}
	return parseScheduleDateToken(args[0], now)
}

var agendaGroupOrder = []struct {
	Type  string
	Label string
}{
	{"schedule", "课程"},
	{"exam", "考试"},
	{"homework_due", "作业截止"},
	{"todo_due", "待办截止"},
	{"young_event", "第二课堂"},
}

func formatAgenda(date time.Time, events []life.PersonalCalendarEvent) string {
	title := textutil.MonospaceDigits(date.In(lifedata.ChinaLocation()).Format("01-02")) + " 日程："
	if len(events) == 0 {
		return title + "\n暂无安排。"
	}
	grouped := make(map[string][]life.PersonalCalendarEvent, len(agendaGroupOrder))
	var extra []life.PersonalCalendarEvent
	for _, event := range events {
		known := false
		for _, group := range agendaGroupOrder {
			if event.Type == group.Type {
				known = true
				break
			}
		}
		if known {
			grouped[event.Type] = append(grouped[event.Type], event)
		} else {
			extra = append(extra, event)
		}
	}
	lines := []string{title}
	appendGroup := func(label string, items []life.PersonalCalendarEvent) {
		if len(items) == 0 {
			return
		}
		lines = append(lines, "", fmt.Sprintf("%s (%d)：", label, len(items)))
		for i, event := range items {
			lines = append(lines, formatNumberedLine(i+1, formatAgendaEvent(event)))
		}
	}
	for _, group := range agendaGroupOrder {
		appendGroup(group.Label, grouped[group.Type])
	}
	appendGroup("其他", extra)
	return strings.Join(lines, "\n")
}

func formatAgendaEvent(event life.PersonalCalendarEvent) string {
	title := textutil.FirstNonEmpty(event.Title, "未命名安排")
	line := title
	if event.At != "" {
		line = formatAgendaInstant(event.At) + " " + line
	}
	if event.EndsAt != "" {
		line += " ~ " + formatAgendaInstant(event.EndsAt)
	}
	if event.Location != "" {
		line += " · " + event.Location
	}
	return line
}

func formatAgendaInstant(value string) string {
	if parsed, ok := lifedata.ParseAPITime(value); ok {
		return parsed.In(lifedata.ChinaLocation()).Format("15:04")
	}
	return strings.TrimSpace(value)
}
```

- [ ] **步骤四 更新能力注册和层级解析并移除旧实现**

用下列代码替换 `internal/commands/capability_registry.go:459-461` 中的 `calendar` 描述符。移除 `ddl` 别名，将执行函数改为 `h.agenda`，并重写帮助文案。

```go
		descriptor(CapabilityCalendar, []string{"calendar", "日程", "今日"}, CapabilityRequirements{Life: true, OAuth: true, DataScope: DataScopeUserPrivate}, EffectRead, ExposureModel, allowArgs, nil, func(h Handler, ctx context.Context, ident store.Identity, args []string) string {
			return h.agenda(ctx, ident, args)
		}, func(inv Invocation) CapabilityPolicy { return readPolicy(inv, DataScopeUserPrivate) }, helpMeta("agenda", "日程", "查看某一天的课程、考试、作业、待办与第二课堂安排", true, []HelpExample{example("日程", "查看今天的全部安排"), example("日程 明天", "查看明天的安排"), example("日程 9-20", "查看指定日期的安排"), example("日程 链接", "获取 iCalendar 日历订阅链接")}, []HelpExample{example("今日", "相当于“日程”")})),
```

用下列代码替换 `internal/commands/commands.go:480-490` 中的 `case "日程"` 分支。

```go
	case "日程":
		switch action {
		case "链接", "日历":
			return "subscription", []string{"link"}, true
		}
		return "calendar", args, true
```

直接发送 `日程` 会以空参数调用 `calendar`，查询当天安排。`日程 帮助` 已由前面的 `isHelpToken` 分支转发给 `help("日程")`，`helpTopicAliases` 已有 `"日程": "agenda"` 映射。

`internal/commands/young_community.go` 删除 :21-67 的 `personalCalendar`。先搜索 :69-74 的 `formatCalendarInstant` 的调用点。按当时的设计，`agenda.go` 不使用它，`youngCalendar` 仍在使用。若确认无人调用，可一并删除。

`internal/commands/response.go:153-155`：`imageTitle(plainText, "今日安排")` → `imageTitle(plainText, "日程")`。

更新 `internal/commands/../responses/output.go:40-41` 的卡片标题。原代码如下。

```go
	case "schedule", "nextclass", "calendar":
		return "课表"
```

将两类命令分开处理。

```go
	case "schedule", "nextclass":
		return "课表"
	case "calendar":
		return "日程"
```

- [ ] **步骤五 更新受影响的旧断言**

`internal/commands/commands_test.go:264`：
`"日程\t今日安排、综合概览与近期截止"` → `"日程\t查看某一天的课程、考试、作业、待办与第二课堂安排"`

`internal/commands/commands_test.go:969`：
`"| 日程 | 今日安排、综合概览与近期截止 |"` → `"| 日程 | 查看某一天的课程、考试、作业、待办与第二课堂安排 |"`

用下列断言替换 `internal/commands/commands_test.go:3618-3621` 中 `TestCanonicalCommandHierarchy` 的四行。

```go
		{text: "日程", name: "calendar"},
		{text: "日程 今日", name: "calendar", args: "今日"},
		{text: "日程 明天", name: "calendar", args: "明天"},
		{text: "日程 链接", name: "subscription", args: "link"},
```

`internal/commands/young_community_test.go`：删 `TestPersonalCalendarUsesCompleteRESTAndKeepsYoungType`（:108-126，已由 `TestAgendaGroupsAllEventTypes` 覆盖）。

- [ ] **步骤六 运行 commands 和 responses 的测试**

运行 `cd Bot && go test ./internal/commands/ ./internal/responses/`

预期通过。`概览` 或 `近期截止` 的相关用例如果此时失败，会在任务三移除。其余用例必须全部通过，有意外失败时先修复。

`TestHandleDashboard`、`TestHandleUpcomingDeadlines` 和 `TestHandleOverviewCombinesPersonalData` 仍应通过，因为旧实现尚未删除。这三项失败时应检查共用函数。

- [ ] **步骤七 提交改动**

```bash
cd Bot && git add -A && git commit -m "commands: replace personal calendar with grouped day agenda"
```

---

### 任务三 移除 overview 和 upcoming_deadlines 并兼容旧任务

**文件**

- 修改 `internal/commands/capability_registry.go:49-50` 和 `:611-625`，删除常量与两个描述符，并为 :245-255 的 `RestoreInvocation` 增加旧 ID 映射。
- 修改 `internal/commands/commands.go`，删除 `overview` :2098-2135、`formatOverview` :2137-2151、`appendOverviewSection` :2153-2166、`dueSoonHomeworks` :2168-2181、`myDashboard` :4337-4350、`upcomingDeadlines` :4352-4371、`formatDashboard` :4373-4407、`appendListOverflow` :4409-4415，以及 `dashboardItemSlice` 和 `dashboardItemTotal` :4323-4335。
- 修改 `internal/commands/capability_invocation.go:441-444`，删除回执分支。
- 修改 `internal/commands/response.go:156-161`（删 `overview`/`upcoming_deadlines` 图片分支）
- 修改 `internal/responses/render.go:874-893`（删 `overview`/`dashboard`/`deadlines` 主题分支）
- 修改 `internal/responses/output.go:48-49`（删 `"overview"` 标题分支）
- 修改 `internal/life/client.go:321-347`（删 `GetMyDashboard`/`GetUpcomingDeadlines`/`GetUpcomingDeadlinesAt`）
- 修改 `internal/botapp/coordinator.go:493`，由名称和参数重建持久化命令以供校验。
- 更新 `internal/commands/commands_test.go`。删除 `TestHandleOverviewCombinesPersonalData` :2500、`TestFormatDashboard` :4285、`TestFormatDashboardUsesTotalsAndPointsToFullLists` :4322、`TestFormatOverviewPointsToCompleteList` :4343、`TestCalendarSubscriptionHintAppearsForScheduleResults` :4359、`TestHandleDashboard` :4373 和 `TestHandleUpcomingDeadlines` :4391。将 `TestRichTextImageMarksSectionHeadings` :1219 的类型从 `"overview"` 改为 `"calendar"`。
- 测试 `internal/commands/capability_registry_test.go:50`（`len(seen) < 35` → `< 33`）并新增 `RestoreInvocation` 旧 ID 映射测试

**接口**

- 依赖任务二的 `agenda`。恢复后的旧任务从这里执行。
- 更新 `RestoreInvocation(id CapabilityID, args []string) (Invocation, bool)`，将 `"overview"` 和 `"upcoming_deadlines"` 映射到 `calendar` 的描述符。`Invocation.Name` 保留持久化名称，`Args` 清空。

- [ ] **步骤一 添加旧 ID 恢复映射的失败测试**

在 `internal/commands/capability_registry_test.go` 末尾追加用例。

```go
func TestRestoreInvocationMapsRemovedAgendaCapabilities(t *testing.T) {
	for _, legacy := range []string{"overview", "upcoming_deadlines"} {
		invocation, ok := RestoreInvocation(CapabilityID(legacy), []string{"14"})
		if !ok {
			t.Fatalf("RestoreInvocation(%q) not restored", legacy)
		}
		if invocation.ID() != CapabilityCalendar {
			t.Fatalf("RestoreInvocation(%q) ID = %q, want %q", legacy, invocation.ID(), CapabilityCalendar)
		}
		if invocation.Name != legacy {
			t.Fatalf("RestoreInvocation(%q) Name = %q, want persisted name", legacy, invocation.Name)
		}
		if len(invocation.Args) != 0 {
			t.Fatalf("RestoreInvocation(%q) Args = %#v, want dropped", legacy, invocation.Args)
		}
	}
	if _, ok := RestoreInvocation("no_such_capability", nil); ok {
		t.Fatal("unknown capability unexpectedly restored")
	}
}
```

运行 `cd Bot && go test ./internal/commands/ -run TestRestoreInvocationMaps -v`

预期失败。映射尚未实现，恢复后的 ID 仍是 `overview`。

- [ ] **步骤二 实现旧 ID 映射并修正协调器的校验**

用下列代码替换 `internal/commands/capability_registry.go` 中的 `RestoreInvocation`（:245-255）。

```go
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
```

将 `Name` 从 `string(descriptor.ID)` 改为 `string(id)`，保留持久化名称。用 `grep` 确认 `RestoreInvocation` 只有 `botapp/coordinator.go:488` 一处调用，且其余代码不依赖 `Name == ID`。

`internal/botapp/coordinator.go:493` 的旧校验如下。

```go
		if strings.TrimSpace(job.Invocation.Command) != invocation.CanonicalCommand() {
```

根据持久化名称和参数重建命令，以兼容旧 ID。保存时 `Command` 由 `Name + " " + args` 拼接，见 `coordinator.go:333-337`。

```go
		persisted := strings.TrimSpace(strings.TrimSpace(job.Invocation.Name) + " " + strings.Join(job.Invocation.Args, " "))
		if strings.TrimSpace(job.Invocation.Command) != persisted {
```

- [ ] **步骤三 删除能力常量与描述符**

从 `internal/commands/capability_registry.go` 中删除以下内容。
- 删 :49-50 两行常量 `CapabilityOverview` / `CapabilityUpcomingDeadlines`
- 删除 :611-625 的 `CapabilityOverview` 与 `CapabilityUpcomingDeadlines` 描述符，到 :626 的 `}` 为止，保留右花括号。

`internal/commands/capability_invocation.go:441-444` 的现有分支如下。

```go
	case CapabilityCalendar, CapabilityOverview:
		return query("日程")
	case CapabilityUpcomingDeadlines:
		return query("截止事项")
```

替换为以下代码。

```go
	case CapabilityCalendar:
		return query("日程")
```

- [ ] **步骤四 删除处理函数、格式化函数、客户端方法及图片主题分支**

从 `internal/commands/commands.go` 中删除下列函数。核对当前行号，从文件末尾向上删除可避免影响尚待处理的行号。
- `formatDashboard`（:4373-4407）和 `appendListOverflow`（:4409-4415）。先用 `grep` 核对调用点，当时已知只有 `appendOverviewSection` 和 `formatDashboard` 使用 `appendListOverflow`。
- `myDashboard`（:4337-4350）、`upcomingDeadlines`（:4352-4371）
- `dashboardItemSlice`/`dashboardItemTotal`（:4323-3335）
- `overview`（:2098-2135）、`formatOverview`（:2137-2151）、`appendOverviewSection`（:2153-2166）、`dueSoonHomeworks`（:2168-2181）

课表与考试命令仍使用 `withCalendarSubscriptionHint`（`commands.go:2857/2997/3194/3278/4232`）、`schedulesForDay`、`pendingTodos`、`homeworks`、`subscriptionExams` 和 `upcomingSubscriptionExams`，应保留。删除后运行 `go build ./...`，逐一处理残留引用。

`internal/commands/response.go`：删 :156-161 的 `case "overview":` 与 `case "upcoming_deadlines":` 两个分支。

从 `internal/responses/render.go` 删除 `case "overview":`（:874-878）、`case "dashboard":`（:879-883）和 `case "deadlines":`（:889-893）的主题分支。`internal/responses/richtext_test.go:120` 的 `NewRichTextImage("dashboard", ...)` 只使用普通类型字符串，无主题断言，可以保留。

`internal/responses/output.go`：删 :48-49 `case "overview": return "概览"`。

从 `internal/life/client.go` 删除 `GetMyDashboard`（:321-327）、`GetUpcomingDeadlines`（:329-331）和 `GetUpcomingDeadlinesAt`（:333-347）。用 `grep` 搜索 `GetMyDashboard|GetUpcomingDeadlines` 并确认没有残留引用。若 `int64Ptr` 也无人调用，一并删除。

- [ ] **步骤五 更新旧测试**

从 `internal/commands/commands_test.go` 删除以下测试函数。
- `TestHandleOverviewCombinesPersonalData`（:2500-2537）
- `TestFormatDashboard`（:4285-4320）
- `TestFormatDashboardUsesTotalsAndPointsToFullLists`（:4322-4341）
- `TestFormatOverviewPointsToCompleteList`（:4343-4357）
- `TestCalendarSubscriptionHintAppearsForScheduleResults`（:4359-4371，验证 `formatOverview` 的提示。`withCalendarSubscriptionHint` 另有课表和考试命令的现有测试。）
- `TestHandleDashboard`（:4373-4389）
- `TestHandleUpcomingDeadlines`（:4391-4411）

在 `TestRichTextImageMarksSectionHeadings`（:1219）中，将 `richTextImage("overview", ...)` 改为 `richTextImage("calendar", ...)`，继续验证通用小节标题的 Markdown 转换。

由于删除了两项能力，将 `internal/commands/capability_registry_test.go:50` 中的 `len(seen) < 35` 改为 `len(seen) < 33`。

- [ ] **步骤六 全量构建与测试**

运行 `cd Bot && gofmt -l internal/ && go build ./... && go test ./...`

预期 `gofmt` 无输出，构建和测试全部通过。

- [ ] **步骤七 提交改动**

```bash
cd Bot && git add -A && git commit -m "commands: remove overview and upcoming_deadlines capabilities"
```

---

### 任务四 完成最终验证

**文件**　此任务无需修改文件。

- [ ] **步骤一 运行全量检查**

运行 `cd Bot && gofmt -l . && go vet ./... && go build ./... && go test ./...`

预期全部通过。

- [ ] **步骤二 检查删除清单有无残留**

运行以下命令。

```bash
cd Bot && grep -rn "HasRemovedCommandPrefix\|myDashboard\|upcomingDeadlines\|formatDashboard\|formatOverview\|personalCalendar\|GetMyDashboard\|GetUpcomingDeadlines\|CapabilityOverview\|CapabilityUpcomingDeadlines" internal/ || echo "clean"
grep -rn '"ddl"' internal/commands/ || echo "no ddl form"
```

预期分别输出 `clean` 和 `no ddl form`。`agent/lazy_mcp.go:366` 中的 `ddl` 是工具关键词，位于 `internal/commands/` 之外，应保留。

- [ ] **步骤三 对照设计验收**

逐项核对 `docs/superpowers/specs/2026-09-18-agenda-command-simplification-design.md`。
- `日程 [日期]` 按五类分组展示 ✓（任务二）
- `日程 链接` 可取到订阅链接 ✓（任务二）
- 以 1/16 的概率追加链接，取不到链接时仍返回日程 ✓（任务二）
- 删除命令别名 `ddl` ✓（任务二）
- 删除四个针对已移除功能的测试及 `HasRemovedCommandPrefix` ✓（任务一）
- 删除 `overview` 和 `upcoming_deadlines` 的整条调用链 ✓（任务三）
- `RestoreInvocation` 可映射旧任务的能力 ID ✓（任务三）
- 群聊规则照常生效，路由的其余测试仍通过 ✓（任务一和任务三）

- [ ] **步骤四 汇报改动和测试结果**

向用户汇总改动和测试结果。工作树干净时可用 `./scripts/deploy-mac.sh` 部署，部署时机由用户决定。
