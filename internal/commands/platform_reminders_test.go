package commands

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/google/uuid"
)

type reminderStep struct {
	route    string
	response string
	check    func(map[string]any)
}

func reminderHandler(t *testing.T, steps ...reminderStep) Handler {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		route := r.Method + " " + r.URL.Path
		if i >= len(steps) || route != steps[i].route || r.Header.Get("Authorization") != "Bearer access" {
			t.Errorf("unexpected reminder request %d %s", i+1, route)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
			return
		}
		step := steps[i]
		if route == preferencesPut && r.Header.Get("X-Life-Activity") != "" {
			t.Errorf("manual preference update carried activity hint %q", r.Header.Get("X-Life-Activity"))
		}
		if strings.HasPrefix(r.URL.Path, "/api/workspace/reminders") {
			const extended = "application/vnd.life-ustc.reminders+json"
			if r.Header.Get("Accept") != extended || (r.Method == "POST" || r.Method == "PUT") && r.Header.Get("Content-Type") != extended {
				t.Errorf("missing reminder media type on %s", route)
			}
		}
		if strings.HasSuffix(route, "/reminders") && r.Method == "GET" && (r.URL.Query().Get("page") != "1" || r.URL.Query().Get("pageSize") != "100") {
			t.Errorf("invalid page %s", r.URL.RawQuery)
		}
		if step.check != nil {
			input := map[string]any{}
			if r.Method == "DELETE" {
				input["version"] = r.URL.Query().Get("version")
			} else if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			step.check(input)
		}
		w.Header().Set("Content-Type", "application/json")
		if step.response == "invalid" {
			http.Error(w, `{"error":"Invalid five-field cron expression"}`, http.StatusBadRequest)
			return
		}
		if step.response == "conflict" {
			http.Error(w, `{"error":"changed"}`, http.StatusConflict)
			return
		}
		_, _ = w.Write([]byte(step.response))
	}))
	t.Cleanup(func() {
		server.Close()
		if n := calls.Load(); int(n) != len(steps) {
			t.Errorf("got %d of %d calls", n, len(steps))
		}
	})
	return testAuthedHandlerWithCredential(t, server, testIdentity(), store.Credential{ClientID: "device", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL, Scope: auth.RequestedScope()})
}

func checkReminderCommand(t *testing.T, h Handler, command string, wants ...string) string {
	t.Helper()
	text, ok := h.Handle(t.Context(), Input{Identity: testIdentity(), Text: command, Origin: InvocationOriginDirectCommand})
	if !ok {
		t.Fatalf("unhandled %s", command)
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("%s missing %q in %s", command, want, text)
		}
	}
	return text
}

const (
	reminderPost   = "POST /api/workspace/reminders"
	reminderGet    = "GET /api/workspace/reminders"
	reminderPut    = "PUT /api/workspace/reminders/42"
	weatherGet     = "GET /api/workspace/weather-reminders"
	weatherPut     = "PUT /api/workspace/weather-reminders"
	emptyWeather   = `{"version":0,"dailyEnabled":false,"dailyQQ":false,"dailyTime":"07:00","dailyCampus":"both","rainEnabled":false,"rainQQ":false,"rainCampus":"ustc-main"}`
	preferencesGet = "GET /api/workspace/notification-preferences"
	preferencesPut = "PUT /api/workspace/notification-preferences"
)

func reminderPage(row string) string {
	return fmt.Sprintf(`{"data":[%s],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`, row)
}

func TestPlatformReminderCommandsManageTheSameRuleAsTheWeb(t *testing.T) {
	first := `{"id":42,"version":1,"text":"写周报","timeOfDay":"09:30","frequency":"weekly","weekday":5,"timezone":"Europe/Paris","endDate":"2099-12-31","paused":false,"nextAt":"2030-01-04T08:30:00Z"}`
	second := `{"id":42,"version":2,"text":"整理记录","timeOfDay":"12:00","frequency":"daily","weekday":null,"timezone":"Europe/Paris","endDate":"2099-12-31","paused":false,"nextAt":"2030-01-04T11:00:00Z"}`
	paused := strings.NewReplacer(`"version":2`, `"version":3`, `"paused":false`, `"paused":true`, `"2030-01-04T11:00:00Z"`, "null").Replace(second)
	resumed := strings.Replace(second, `"version":2`, `"version":4`, 1)
	h := reminderHandler(t,
		reminderStep{reminderPost, first, func(m map[string]any) {
			if _, err := uuid.Parse(fmt.Sprint(m["requestId"])); err != nil || m["weekday"] != float64(5) || m["version"] != nil {
				t.Errorf("draft %+v", m)
			}
		}},
		reminderStep{reminderGet, reminderPage(first), nil},
		reminderStep{reminderGet, reminderPage(first), nil},
		reminderStep{reminderPut, second, func(m map[string]any) {
			if m["timezone"] != "Europe/Paris" || m["endDate"] != "2099-12-31" || m["weekday"] != nil || m["version"] != float64(1) {
				t.Errorf("edit %+v", m)
			}
		}},
		reminderStep{reminderGet, reminderPage(second), nil},
		reminderStep{reminderPut, paused, nil},
		reminderStep{reminderGet, reminderPage(paused), nil},
		reminderStep{reminderPut, resumed, nil},
		reminderStep{reminderGet, reminderPage(resumed), nil},
		reminderStep{"DELETE /api/workspace/reminders/42", `{"success":true,"id":42}`, func(m map[string]any) {
			if m["version"] != "4" {
				t.Errorf("delete %+v", m)
			}
		}},
	)
	checkReminderCommand(t, h, "周期提醒 添加 每周 周五 09:30 写周报 时区=Europe/Paris 截止=2099-12-31", "平台周期提醒", "#42 写周报", "开周期提醒")
	checkReminderCommand(t, h, "周期提醒", "网页消息中心", "每周五", "09:30", "Europe/Paris")
	checkReminderCommand(t, h, "周期提醒 修改 42 每天 12:00 整理记录", "#42 整理记录", "每天", "2099-12-31")
	checkReminderCommand(t, h, "周期提醒 暂停 42", "已暂停")
	checkReminderCommand(t, h, "周期提醒 恢复 42", "下次")
	checkReminderCommand(t, h, "周期提醒 删除 42", "已删除平台周期提醒 #42")
	if rows, err := h.Store.RecurringReminders(t.Context(), testIdentity()); err != nil || len(rows) > 0 {
		t.Fatalf("unexpected local copy %v %v", rows, err)
	}
}

func TestQQChangesOnlyItsOwnChannelAndRejectsStaleWrites(t *testing.T) {
	read := func(p string) reminderStep {
		return reminderStep{preferencesGet, `{"channels":[{"channel":"inbox","categories":["todo"],"version":1,"changesSince":null},` + p + `]}`, nil}
	}
	p1 := `{"channel":"qq","version":1,"categories":["exam"],"changesSince":null}`
	p2 := `{"channel":"qq","version":2,"categories":["exam","recurring"],"changesSince":null}`
	p3 := `{"channel":"qq","version":3,"categories":[],"changesSince":null}`
	h := reminderHandler(t, read(p1), reminderStep{weatherGet, emptyWeather, nil}, read(p1), reminderStep{preferencesPut, p2, func(m map[string]any) {
		if m["channel"] != "qq" || m["version"] != float64(1) || fmt.Sprint(m["categories"]) != "[exam recurring]" || m["legacyChangesSince"] != nil {
			t.Errorf("settings %+v", m)
		}
	}}, read(p2), reminderStep{preferencesPut, "conflict", nil}, read(p2), reminderStep{weatherGet, emptyWeather, nil}, reminderStep{preferencesPut, p3, func(m map[string]any) {
		if m["categories"] == nil || fmt.Sprint(m["categories"]) != "[]" {
			t.Errorf("mute %+v", m)
		}
	}})
	checkReminderCommand(t, h, "通知", "考试提醒：开", "待办提醒：关", "平台周期提醒：关")
	checkReminderCommand(t, h, "通知 周期 开", "已开启 QQ 周期提醒")
	checkReminderCommand(t, h, "通知 考试 关", "已在其他地方更改")
	if s, err := h.Store.NotificationSettings(t.Context(), testIdentity()); err != nil || s.PreferenceVersion != 2 || !s.ExamsEnabled || !s.RecurringEnabled {
		t.Fatalf("conflict overwrote cache: %+v %v", s, err)
	}
	checkReminderCommand(t, h, "通知 关", "已关闭全部 QQ 通知", "站内提醒和周期规则保留")
}

func TestMuteQQDoesNotClaimUnconfirmedChangesOrDisableInbox(t *testing.T) {
	const pref = `{"channels":[{"channel":"qq","version":3,"categories":["exam","recurring"],"changesSince":null}]}`
	const before = `{"version":5,"dailyEnabled":true,"dailyQQ":true,"dailyTime":"07:30","dailyCampus":"both","rainEnabled":true,"rainQQ":true,"rainCampus":"ustc-gaoxin"}`
	const muted = `{"version":6,"dailyEnabled":true,"dailyQQ":false,"dailyTime":"07:30","dailyCampus":"both","rainEnabled":true,"rainQQ":false,"rainCampus":"ustc-gaoxin"}`
	for _, test := range []struct {
		name, read, saved, want string
	}{
		{"missing switch", strings.Replace(before, `"rainQQ":true,`, "", 1), "", "无法确认平台通知设置"},
		{"null switch", strings.Replace(before, `"rainQQ":true`, `"rainQQ":null`, 1), "", "无法确认平台通知设置"},
		{"invalid time", strings.Replace(before, "07:30", "24:30", 1), "", "无法确认平台通知设置"},
		{"weather changed on web", before, "conflict", "已在其他地方更改"},
		{"incomplete receipt", before, strings.Replace(muted, `"rainQQ":false,`, "", 1), "无法确认平台通知设置"},
		{"unexpected receipt version", before, strings.Replace(muted, `"version":6`, `"version":5`, 1), "无法确认平台通知设置"},
		{"different receipt campus", before, strings.Replace(muted, "ustc-gaoxin", "ustc-main", 1), "无法确认平台通知设置"},
		{"other categories changed on web", before, muted, "天气已停止同步到 QQ，其他通知未确认关闭"},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps := []reminderStep{{preferencesGet, pref, nil}, {weatherGet, test.read, nil}}
			if test.saved != "" {
				steps = append(steps, reminderStep{weatherPut, test.saved, func(m map[string]any) {
					if m["version"] != float64(5) || m["dailyEnabled"] != true || m["dailyQQ"] != false || m["dailyTime"] != "07:30" ||
						m["dailyCampus"] != "both" || m["rainEnabled"] != true || m["rainQQ"] != false || m["rainCampus"] != "ustc-gaoxin" {
						t.Errorf("mute changed platform rules: %+v", m)
					}
				}})
			}
			if test.saved == muted {
				steps = append(steps, reminderStep{preferencesPut, "conflict", nil})
			}
			h := reminderHandler(t, steps...)
			if text := checkReminderCommand(t, h, "通知 关", test.want); strings.Contains(text, "已关闭全部") {
				t.Fatalf("unconfirmed success: %s", text)
			}
			if s, err := h.Store.NotificationSettings(t.Context(), testIdentity()); err != nil || s.PreferenceVersion != 3 || !s.ExamsEnabled || !s.RecurringEnabled {
				t.Fatalf("unconfirmed settings cached: %+v %v", s, err)
			}
		})
	}
}

// Seed a v15 record independently of the command path. The Bot no longer
// has any API for creating or editing a local schedule.
func seedRetiredReminder(t *testing.T, h *Handler) *sql.DB {
	t.Helper()
	ctx, id := t.Context(), testIdentity()
	cred, err := h.Store.Credential(ctx, id)
	if err != nil || cred == nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/legacy.db"
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.SaveCredential(ctx, id, *cred); err != nil {
		t.Fatal(err)
	}
	uid, err := db.EnsureUser(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	h.Store, h.Auth.Store = db, db
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if _, err = raw.ExecContext(ctx, `INSERT INTO recurring_reminders
 (id,user_id,platform,external_user_id,conversation_type,conversation_id,text,frequency,weekday,time_of_day,timezone,end_date,paused,revision)
 VALUES(1,?,?,?,?,?,'喝水','daily',0,'09:00','Asia/Shanghai','',0,1)`, uid, id.Platform, id.UserID, id.ConversationType, id.ConversationID); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestLocalTransferRequiresAnExplicitCommandAndMatchingReceipt(t *testing.T) {
	saved := `{"id":42,"version":1,"text":"喝水","timeOfDay":"09:00","frequency":"daily","weekday":null,"timezone":"Asia/Shanghai","endDate":null,"paused":false,"nextAt":"2030-01-04T01:00:00Z"}`
	var key atomic.Value
	check := func(m map[string]any) {
		id, err := uuid.Parse(fmt.Sprint(m["requestId"]))
		if err != nil || id == uuid.Nil || m["text"] != "喝水" {
			t.Errorf("transfer %v %v", m, err)
		}
		if prior := key.Swap(id); prior != nil && prior != id {
			t.Errorf("retry changed request id: %v -> %v", prior, id)
		}
	}
	h := reminderHandler(t, reminderStep{reminderPost, "{", check}, reminderStep{reminderPost, strings.Replace(saved, `"paused":false,`, "", 1), check}, reminderStep{reminderPost, strings.Replace(saved, "喝水", "记录", 1), check}, reminderStep{reminderPost, saved, check})
	seedRetiredReminder(t, &h)
	checkReminderCommand(t, h, "旧提醒", "已停发", "#1 喝水", "待迁移", "迁移提醒1")
	for range 3 {
		checkReminderCommand(t, h, "周期提醒 同步 1", "失败")
		checkReminderCommand(t, h, "周期提醒 本地 列表", "#1 喝水")
	}
	checkReminderCommand(t, h, "迁移提醒1", "#42 喝水", "已移除本地提醒 #1")
	checkReminderCommand(t, h, "周期提醒 本地 列表", "暂无待迁移的旧提醒")
	checkReminderCommand(t, h, "周期提醒 同步 1")
	if got, ok := ParseInvocation("周期提醒 同步 1"); !ok || got.Policy().Exposure != ExposureHostOnly || got.Policy().Effect != EffectDestructive {
		t.Fatalf("sync policy %+v", got.Policy())
	}
}

func TestTransferAcknowledgementKeepsNewerLocalEdit(t *testing.T) {
	var raw *sql.DB
	h := reminderHandler(t, reminderStep{reminderPost, `{"id":42,"version":1,"text":"喝水","timeOfDay":"09:00","frequency":"daily","weekday":null,"timezone":"Asia/Shanghai","endDate":null,"paused":false,"nextAt":"2030-01-04T01:00:00Z"}`,
		func(map[string]any) {
			if _, err := raw.ExecContext(t.Context(), "UPDATE recurring_reminders SET time_of_day='10:00',text='复习',revision=2 WHERE id=1"); err != nil {
				t.Error(err)
			}
		}})
	raw = seedRetiredReminder(t, &h)
	checkReminderCommand(t, h, "周期提醒 同步 1", "已保存平台提醒 #42", "本地规则有变化")
	checkReminderCommand(t, h, "周期提醒 本地 列表", "#1 复习", "10:00")
}

func TestPlatformReminderReceiptsDoNotFollowNewLoginsOrRevisions(t *testing.T) {
	row := `{"id":42,"version":1,"text":"喝水","timeOfDay":"09:00","frequency":"daily","weekday":null,"timezone":"Asia/Shanghai","endDate":null,"paused":false,"nextAt":"2030-01-04T01:00:00Z"}`
	h := reminderHandler(t, reminderStep{reminderGet, reminderPage(row), nil}, reminderStep{reminderGet, reminderPage(strings.Replace(row, `"version":1`, `"version":2`, 1)), nil}, reminderStep{reminderGet, reminderPage(row), nil})
	ctx := t.Context()
	id := testIdentity()
	pre, err := h.DescribeInvocation(ctx, Input{Identity: id}, CapabilityReminder, []string{"delete", "42"})
	if err != nil || pre.Receipt == nil || pre.Receipt.ReminderStore != "platform" || !strings.Contains(pre.Receipt.Subject, "喝水") {
		t.Fatalf("preflight %+v %v", pre, err)
	}
	attempt := func() {
		msg, ok := h.Handle(ctx, Input{Identity: id, Text: "周期提醒 删除 42", PreparedReceipt: pre.Receipt})
		if !ok || !strings.Contains(msg, "重新查看") {
			t.Fatalf("stale command returned %q", msg)
		}
	}
	attempt()
	if err = h.Store.SaveCredential(ctx, id, store.Credential{ClientID: "new-device", AccessToken: "access", Resource: h.Auth.Server, Scope: auth.RequestedScope(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	attempt()
	group := id
	group.ConversationType, group.ConversationID = "group", "456"
	for _, cmd := range []string{"周期提醒", "周期提醒 删除 42", "周期提醒 同步 42", "通知 周期 开"} {
		if msg, _ := h.Handle(ctx, Input{Identity: group, Text: cmd}); strings.Contains(msg, "喝水") {
			t.Fatalf("shared conversation exposed %s", msg)
		}
	}
}

func TestCronReminderPreservesTheWholeExpressionAcrossChannels(t *testing.T) {
	const original = `{"id":42,"version":1,"text":"晨会","timeOfDay":"08:30","frequency":"cron","cronExpression":"30 8 * * 1-5","weekday":null,"timezone":"Europe/Paris","endDate":"2099-12-31","paused":false,"nextAt":"2030-01-04T07:30:00Z"}`
	second := strings.NewReplacer(`"version":1`, `"version":2`, "30 8 * * 1-5", "0 9,17 * * MON-FRI", "08:30", "09:00", "07:30:00Z", "08:00:00Z", "晨会", "记录数据").Replace(original)
	paused := strings.NewReplacer(`"version":2`, `"version":3`, `"paused":false`, `"paused":true`, `"2030-01-04T08:00:00Z"`, "null").Replace(second)
	resumed := strings.Replace(second, `"version":2`, `"version":4`, 1)
	check := func(expression string, version int, paused bool) func(map[string]any) {
		return func(m map[string]any) {
			_, clock := m["timeOfDay"]
			day, explicit := m["weekday"]
			if clock || !explicit || day != nil || m["frequency"] != "cron" || m["cronExpression"] != expression || m["timezone"] != "Europe/Paris" || m["endDate"] != "2099-12-31" || m["paused"] != paused {
				t.Errorf("wrong cron fields: %v", m)
			}
			if version == 0 {
				if _, err := uuid.Parse(fmt.Sprint(m["requestId"])); err != nil {
					t.Errorf("missing creation key: %v", m)
				}
			} else if m["version"] != float64(version) {
				t.Errorf("stale version: %v", m)
			}
		}
	}
	const edited = "0 9,17 * * MON-FRI"
	h := reminderHandler(t,
		reminderStep{reminderPost, original, check("30 8 * * 1-5", 0, false)},
		reminderStep{reminderGet, reminderPage(original), nil},
		reminderStep{reminderPut, second, check(edited, 1, false)},
		reminderStep{reminderGet, reminderPage(second), nil},
		reminderStep{reminderPut, paused, check(edited, 2, true)},
		reminderStep{reminderGet, reminderPage(paused), nil},
		reminderStep{reminderPut, resumed, check(edited, 3, false)},
		reminderStep{reminderGet, reminderPage(resumed), nil},
		reminderStep{reminderGet, reminderPage(resumed), nil},
		reminderStep{reminderGet, reminderPage(resumed), nil},
		reminderStep{"DELETE /api/workspace/reminders/42", `{"success":true,"id":42}`, nil},
	)
	checkReminderCommand(t, h, "cron 30 8 * * 1-5 晨会 时区=Europe/Paris 截止=2099-12-31", "#42 晨会", "Cron 30 8 * * 1-5", "下次 2030-01-04 08:30")
	checkReminderCommand(t, h, "周期提醒 修改 42 cron "+edited+" 记录数据", edited, "Europe/Paris", "2099-12-31")
	checkReminderCommand(t, h, "暂停提醒42", "已暂停", edited)
	checkReminderCommand(t, h, "恢复提醒42", "下次", edited)
	checkReminderCommand(t, h, "我的提醒", "记录数据", edited, "Europe/Paris")
	desc, err := h.DescribeInvocation(t.Context(), Input{Identity: testIdentity()}, CapabilityReminder, []string{"delete", "42"})
	if err != nil || desc.Receipt == nil || !strings.Contains(desc.Receipt.Subject, edited) || desc.Receipt.ReminderRevision != 4 {
		t.Fatalf("delete confirmation: %+v %v", desc.Receipt, err)
	}
	checkReminderCommand(t, h, "删除提醒42", "已删除平台周期提醒 #42")
	if rows, err := h.Store.RecurringReminders(t.Context(), testIdentity()); err != nil || len(rows) != 0 {
		t.Fatal("cron persisted as a local schedule")
	}
}

func TestPlatformCronValidationDoesNotCreateALocalRule(t *testing.T) {
	h := reminderHandler(t, reminderStep{reminderPost, "invalid", nil})
	out, ok := h.HandleOutcome(t.Context(), Input{Identity: testIdentity(), Text: "cron 0 9 31 2 * 晨会"})
	if !ok || out.Status != CapabilityOutcomeInvalidInput || out.Response.Image != nil || !strings.Contains(out.Response.Text, "cron 30 8 * * 1-5 晨会") {
		t.Fatalf("bad correction: %+v", out)
	}
	if reminders, err := h.Store.RecurringReminders(t.Context(), testIdentity()); err != nil || len(reminders) != 0 {
		t.Fatal("unexpected fallback")
	}
}
