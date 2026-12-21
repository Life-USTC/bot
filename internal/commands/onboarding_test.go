package commands

import (
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestPrivateGuideFollowsLocalLoginState(t *testing.T) {
	if p := ParseCommand("你都能帮我做什么？"); p.Valid() {
		t.Fatalf("guide question routed to %s instead of conversation", p.Invocation.CanonicalCommand())
	}
	ctx, id := t.Context(), testIdentity()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	now := time.Now()
	h := Handler{Store: db, Auth: &auth.Manager{Store: db, Now: func() time.Time { return now }}}
	guide := func(user store.Identity) string {
		t.Helper()
		out, ok := h.HandleResponse(ctx, Input{Text: "帮助", Identity: user})
		if !ok || out.Image != nil || !strings.Contains(out.Text, "你都能帮我做什么？") || strings.Contains(out.Text, "帮助 快捷") || strings.Contains(out.Text, "DEMO") {
			t.Fatalf("unexpected help: %+v", out)
		}
		return out.Text
	}
	guest := guide(id)
	for _, want := range []string{"发语音", "不用登录", "下一班车", "那返程呢", "明天课表"} {
		if !strings.Contains(guest, want) {
			t.Errorf("missing %q", want)
		}
	}
	if session, err := db.ActiveLoginSession(ctx, id); err != nil || session != nil {
		t.Fatal("help started login", err)
	}
	if err := db.SaveLoginSession(ctx, id, store.LoginSession{DeviceCode: "DEMO-device", UserCode: "DEMO-code", ClientID: "client", VerificationURI: "https://example.test/DEMO", ExpiresAt: now.Add(time.Minute), Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	if s := guide(id); !strings.Contains(s, "网页确认") {
		t.Fatal(s)
	}
	other := id
	other.UserID, other.ConversationID = "43", "43"
	if guide(other) != guest {
		t.Fatal("login state leaked across users")
	}
	now = now.Add(2 * time.Minute)
	if guide(id) != guest {
		t.Fatal("expired login still shown")
	}
	var previous string
	for _, scope := range []string{"profile", auth.RequestedScope()} {
		if err := db.SaveCredential(ctx, id, store.Credential{ClientID: "client", AccessToken: "access", ExpiresAt: now.Add(time.Hour), Scope: scope}); err != nil {
			t.Fatal(err)
		}
		s := guide(id)
		if !strings.Contains(s, "天气提醒") || strings.Contains(s, "登录") || strings.Contains(s, "授权") {
			t.Fatal(s)
		}
		if previous != "" && s != previous {
			t.Fatalf("guide changed with scopes: %q vs %q", previous, s)
		}
		previous = s
	}
}

func TestLoginGuideUsesWebCodeAndLocalDeadline(t *testing.T) {
	s := store.LoginSession{DeviceCode: "private", UserCode: "1234", VerificationURI: "https://example.test/login", ExpiresAt: time.Date(2026, 12, 1, 1, 32, 0, 0, time.UTC)}
	for _, link := range []string{"", "https://example.test/complete"} {
		s.VerificationURIComplete = link
		body := LoginResumeInstructions(s)
		if !strings.Contains(body, "09:32") || !strings.Contains(body, "1234") || strings.Contains(body, "private") || !strings.Contains(body, "无需重发") || strings.Contains(body, "如网页要求") != (link != "") {
			t.Fatal(body)
		}
	}
}
