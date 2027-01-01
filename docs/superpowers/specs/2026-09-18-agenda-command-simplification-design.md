# 日程命令简化设计

2026-09-18。用户已确认以 1/16 的概率追加日历链接，并删除 `ddl` 别名。

## 背景

当时与日程和日历有关的能力有四项（`calendar`、`overview`、`upcoming_deadlines` 和订阅链接），另有一条自然语言路由（`calendar_link`）。多个入口提供相近的功能。

- `calendar` 接收 `calendar`、`日程`、`今日` 和 `ddl`。实现 `personalCalendar` 位于 `internal/commands/young_community.go`，因共用第二课堂的解析器而接受个人日程用不上的“活动”和“报名”时间基准。
- `overview`（概览）与 `upcoming_deadlines`（近期截止）共用 `formatDashboard`，结果大致相同。
- 直接发送 `日程` 只显示帮助。
- 自然语言路由 `calendar_link` 与 `calendar` 命令彼此独立，名称容易混淆。

仓库还留有 `HasRemovedCommandPrefix`，用于静默忽略旧 `/life` 前缀，以及四个针对已移除功能的测试。

服务端的 `/api/workspace/calendar/events` 已聚合课程（`schedule`）、考试（`exam`）、作业截止（`homework_due`）、待办截止（`todo_due`）和第二课堂（`young_event`）。Bot 调用一次即可取到以上日程。服务端实现见 `server/src/features/calendar/server/personal-calendar-page.ts`。

## 目标

1. 日程命令只保留 `日程 [日期]` 和 `日程 链接` 两种用法。
2. `日程` 回复以 1/16 概率在尾部追加用户的 iCalendar 订阅链接。
3. 删除已删除功能的测试与防御代码。

## 命令面（私聊，全部 user_private）

- `日程`、`日程 今天`、`日程 明天`、`日程 后天`、`日程 9-20`、`日程 2026-09-20`、`日程 9月20日`。调用一次 `ListAllPersonalCalendarEvents(date, date)`，依次展示课程、考试、作业截止、待办截止和第二课堂，并给出时间与地点。省略空组。当天没有日程时回复“暂无安排”。
  - 日期沿用 `parseScheduleDateToken` 解析。省略日期时查询今天。
  - 保留 `日程`、`calendar` 和 `今日` 三种命令写法，删除 `ddl`。
  - 删除从第二课堂借用的“日/周/月/活动/报名”参数。
- `日程 链接` 返回现有 iCalendar 订阅链接。保留 `订阅 链接` 以及“给我日历链接”等自然语言问法。

## 随机追加日历链接

- 私聊且当天至少有一项安排时才尝试追加链接。
- 概率由 `agendaCalendarLinkProbability = 1.0 / 16` 定义。测试注入确定性的随机源，覆盖追加和省略链接两种情况。
- 在日程末尾追加“日历订阅链接：<当前用户的 calendarUrl>”。沿用 `subscriptionCalendarLink` 的取数逻辑，从 `CurrentSubscription` 读取 `subscription.calendarUrl`。没有链接或登录已失效时，仍正常回复日程。

## 删除清单

### 命令与实现

- 删除 `overview` 和 `upcoming_deadlines` 能力及对应的命令写法与帮助条目，包括 `日程 概览` 和 `日程 截止`。
- 删除 `myDashboard`、`upcomingDeadlines` 和仅由这两个函数调用的 `formatDashboard`。用位于 `commands.go` 或新文件 `agenda.go` 的实现替换 `young_community.go` 中的 `personalCalendar`。移除 Bot 对 `GetMyDashboard` 和 `GetUpcomingDeadlines` 的调用，服务端接口继续供其他客户端使用。
- 删除指向 `calendar` 的 `ddl` 别名，保留 `今日`。

### 防御代码和测试

- 删除 `HasRemovedCommandPrefix` 及其在 `internal/commands/commands.go` 和 `internal/routing/router.go` 中的调用。此后私聊中的 `/life xxx` 会交给智能助手，群聊中未 @ Bot 时仍静默忽略。
- 删除 `internal/routing/router_test.go` 的 `TestRemovedLifePrefixNeverFallsThroughToAgentOrNaturalRoutes`、`internal/commands/commands_test.go` 的 `TestLifePrefixIsRejected` 与 `TestRemovedLifePrefixIsNotHandledOrLogged`、`internal/commands/capability_registry_test.go` 的 `TestRemovedCommandFormsAreNotAccepted`。

## 兼容性

- `RestoreInvocation` 将队列中尚未过期的 `overview` 和 `upcoming_deadlines` 任务恢复为 `calendar`。丢弃旧参数，查询今日日程。
- 智能助手的命令手册与 `search_bot_commands` 都由注册表生成，会随能力描述符更新。
- `Invocation.NaturalRoute` 继续使用内部标识 `calendar_link`。

## 不变约束（群内规则）

- 日程命令都是 `user_private`，只在私聊中响应。
- 群聊中的公共命令须精确匹配。自然语言路由仅在用户 @ Bot 或回复 Bot 后触发。现有路由测试继续覆盖这些规则。

## 测试

- 更新 `日程` 的测试，覆盖日期写法、五类事件齐全或部分为空、没有安排、追加和省略链接、`日程 链接`。追加链接的两个分支使用注入的随机源。
- 删除上述四个针对已移除功能的测试。
- 用现有路由测试验证群聊的触发规则。
