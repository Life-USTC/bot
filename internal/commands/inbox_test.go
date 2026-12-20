package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/notify"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestInboxCommandsStayPrivateAndNeverAcknowledge(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/notifications" || q.Get("pageSize") != "5" ||
			q.Has("delivery") || r.Header.Get("Authorization") != "Bearer access" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch {
		case q.Get("page") == "1" && q.Get("unread") == "true":
			_, _ = fmt.Fprint(w, `{"data":[{"id":"campus:exam","kind":"exam_changed","title":"线性代数","body":"考场 3A201 → 3A202","href":"/catalog/sections/1#exams","createdAt":"2026-12-20T01:07:00Z"}],"pagination":{"page":1,"pageSize":5,"total":1,"totalPages":1}}`)
		case q.Get("page") == "2" && !q.Has("unread"):
			_, _ = fmt.Fprint(w, `{"data":[{"id":"old-activity","kind":"signup_deadline","title":"天文讲座","body":"signup_deadline","youngId":"star","href":"/catalog/young-events/star","createdAt":"2026-12-20T03:00:00Z","readAt":"2026-12-20T03:30:00Z","startsAt":"2026-12-20T05:00:00Z"}],"pagination":{"page":2,"pageSize":5,"total":6,"totalPages":2}}`)
		default:
			t.Errorf("unexpected inbox query %v", q)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	id := testIdentity()
	credential := store.Credential{ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Scope: notify.WorkspaceReadScope}
	handler := testAuthedHandlerWithCredential(t, server, id, credential)
	for cmd, wants := range map[string][]string{
		"通知 未读":   {"未读", "12-20 09:07", "1. 12-20 09:07", "考试安排变更", "线性代数", "3A201 → 3A202", server.URL + "/catalog/sections/1#exams"},
		"通知 全部 2": {"1. 12-20 11:00", "第 2/2 页", "已读", "天文讲座", "报名截止", "13:00", server.URL + "/catalog/young-events/star"},
	} {
		inv, ok := ParseInvocation(cmd)
		if !ok || inv.Policy().Effect != EffectRead || inv.Policy().DataScope != DataScopeUserPrivate {
			t.Fatalf("invalid read policy for %s", cmd)
		}
		response, ok := handler.HandleResponse(t.Context(), Input{Text: cmd, Identity: id})
		if !ok || response.Data == nil || response.Image != nil {
			t.Fatalf("inbox command unavailable: %q", response.Text)
		}
		if strings.Contains(response.Text, "通知编号") || strings.Contains(response.Text, "campus:exam") || strings.Contains(response.Text, "old-activity") || strings.Contains(response.Text, "已读1") {
			t.Fatalf("read-only reply exposed IDs or suggested a write: %q", response.Text)
		}
		for _, want := range wants {
			if !strings.Contains(response.Text, want) {
				t.Errorf("%s reply missing %q in %q", cmd, want, response.Text)
			}
		}
	}
	group := id
	group.ConversationType = "group"
	if reply, _ := handler.Handle(t.Context(), Input{Text: "通知 未读", Identity: group}); strings.Contains(reply, "线性代数") {
		t.Fatal("inbox reached a shared conversation")
	}
	for _, cmd := range []string{"通知 全部 0", "通知 未读 100001", "通知 未读 2 3", "通知 全部 开"} {
		if _, ok := ParseInvocation(cmd); ok {
			t.Errorf("invalid query accepted: %s", cmd)
		}
	}
	credential.Scope = "workspace.young-notification:read"
	if err := handler.Store.SaveCredential(t.Context(), id, credential); err != nil {
		t.Fatal(err)
	}
	if reply, ok := handler.Handle(t.Context(), Input{Text: "通知 未读", Identity: id}); !ok || !strings.Contains(reply, "重新授权") {
		t.Fatalf("old grant response = %q", reply)
	}
	if calls.Load() != 2 {
		t.Fatalf("received %d reads or writes, expected two private reads", calls.Load())
	}
}

func TestChangeNotificationsRequireSeparateConsent(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	id := testIdentity()
	handler := Handler{Store: db}
	var since time.Time
	for _, check := range []struct {
		text             string
		changes, classes bool
	}{
		{"通知 开", false, true},
		{"通知 变更 开", true, true},
		{"通知 课表 关", true, false},
		{"通知 开", true, true},
		{"通知 变更关", false, true},
		{"通知 教务变更 开", true, true},
		{"通知 关", false, false},
		{"通知 开", false, true},
	} {
		inv, ok := ParseInvocation(check.text)
		if !ok || inv.Policy().Effect != EffectWrite || inv.Policy().DataScope != DataScopeUserPrivate {
			t.Fatalf("invalid toggle policy for %s", check.text)
		}
		response, ok := handler.HandleResponse(t.Context(), Input{Text: check.text, Identity: id})
		if !ok || !strings.Contains(response.Text, "教务变更："+onOffText(check.changes)) {
			t.Fatalf("toggle %s = %q", check.text, response.Text)
		}
		s, err := db.NotificationSettings(t.Context(), id)
		if err != nil || s.ClassesEnabled != check.classes || s.ChangesEnabled != check.changes || s.ChangesSince.IsZero() == check.changes {
			t.Fatalf("invalid settings for %s: %+v %v", check.text, s, err)
		}
		if check.changes && !since.IsZero() && !since.Equal(s.ChangesSince) {
			t.Fatal("unrelated preference reset the consent window")
		}
		since = s.ChangesSince
	}
}

func TestOnlyExplicitAuthorizedReadAcceptsMatchingReceipt(t *testing.T) {
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer access" {
			t.Errorf("invalid receipt request: %s %s", r.Method, r.URL)
		}
		switch r.URL.Path {
		case "/api/workspace/notifications/campus:CaseSensitive/read":
			_, _ = fmt.Fprint(w, `{"id":"campus:CaseSensitive","success":true}`)
		case "/api/workspace/notifications/other/read":
			_, _ = fmt.Fprint(w, `{"id":"mismatch","success":true}`)
		default:
			t.Errorf("unexpected receipt path: %s", r.URL)
		}
	}))
	defer server.Close()
	id := testIdentity()
	credential := store.Credential{ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Scope: notify.WorkspaceReadScope}
	handler := testAuthedHandlerWithCredential(t, server, id, credential)
	const mark = "通知 已读 campus:CaseSensitive"
	inv, ok := ParseInvocation(mark)
	if !ok || inv.Policy().Effect != EffectWrite || inv.Policy().DataScope != DataScopeUserPrivate {
		t.Fatalf("invalid receipt policy for %s", mark)
	}
	if reply, ok := handler.Handle(t.Context(), Input{Text: mark, Identity: id}); !ok || !strings.Contains(reply, "写权限") || writes.Load() != 0 {
		t.Fatalf("read-only grant could mark an item read: %q", reply)
	}
	credential.Scope += " " + notify.WorkspaceWriteScope + " workspace.young-notification:write"
	if err := handler.Store.SaveCredential(t.Context(), id, credential); err != nil {
		t.Fatal(err)
	}
	for _, notice := range []string{"campus:CaseSensitive", "other"} {
		if _, _, err := handler.Store.Enqueue(t.Context(), message.Outbound{
			Kind: "notification.exam", DedupeKey: "test:" + notice, InboxID: notice,
			Target:  message.Conversation{Platform: id.Platform, ID: id.UserID, Type: "private"},
			Content: message.Content{Parts: []message.ContentPart{{Text: "exam"}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for cmd, want := range map[string]string{mark: "这条消息已标为已读", "通知 已读 other": "未能确认", "第二课堂 通知 已读 older": server.URL + "/workspace/notifications"} {
		if reply, ok := handler.Handle(t.Context(), Input{Text: cmd, Identity: id}); !ok || !strings.Contains(reply, want) {
			t.Errorf("command %s got %q, wanted %q", cmd, reply, want)
		}
	}
	claimed, err := handler.Store.ClaimDue(t.Context(), time.Now(), 2)
	if err != nil || len(claimed) != 1 || claimed[0].Message.InboxID != "other" {
		t.Fatalf("expected only unconfirmed notice to remain queued: %+v, %v", claimed, err)
	}
	if writes.Load() != 2 {
		t.Fatalf("expected exactly two explicit writes, got %d", writes.Load())
	}
}

func TestGuildPrivateNotificationControlsKeepInboxLink(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	handler := Handler{Store: db, Life: life.NewClient("https://campus.test", nil)}
	id := store.Identity{Platform: "qqbot", UserID: "author", ConversationType: "guild_private", ConversationID: "private-thread"}
	reply, ok := handler.HandleResponse(t.Context(), Input{Text: "通知", Identity: id})
	if !ok || reply.Image != nil || !strings.Contains(reply.Text, "https://campus.test/workspace/notifications") {
		t.Fatalf("guild settings need a text destination: %+v", reply)
	}
}
