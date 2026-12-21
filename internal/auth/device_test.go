package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
	servercore "github.com/Life-USTC/client-core/server"
	"golang.org/x/oauth2"
)

var authTestNow = time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)

func fixedClock(now time.Time) func() time.Time {
	return func() time.Time { return now }
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("read failed")
}

func TestManagerWithoutStoreReturnsConfiguredError(t *testing.T) {
	ctx := context.Background()
	manager := Manager{}
	ident := store.Identity{Platform: "napcat", UserID: "42"}

	if _, err := manager.BeginDeviceLogin(ctx, ident); !errors.Is(err, ErrStoreNotConfigured) {
		t.Fatalf("BeginDeviceLogin error = %v", err)
	}
	if _, err := manager.PollDeviceLogin(ctx, ident); !errors.Is(err, ErrStoreNotConfigured) {
		t.Fatalf("PollDeviceLogin error = %v", err)
	}
	if _, err := manager.AccessToken(ctx, ident); !errors.Is(err, ErrStoreNotConfigured) {
		t.Fatalf("AccessToken error = %v", err)
	}
	if err := manager.Logout(ctx, ident); !errors.Is(err, ErrStoreNotConfigured) {
		t.Fatalf("Logout error = %v", err)
	}
	if _, err := manager.Refresh(ctx, ident); !errors.Is(err, ErrStoreNotConfigured) {
		t.Fatalf("Refresh error = %v", err)
	}
	_, token, err := WithRefreshToken(ctx, &manager, ident, "old", func(string) (string, error) {
		return "", life.HTTPError{StatusCode: http.StatusUnauthorized}
	})
	if !errors.Is(err, ErrRefreshUnavailable) || token != "old" {
		t.Fatalf("WithRefreshToken token = %q, err = %v", token, err)
	}
}

func TestOAuthScopeContractIncludesAuditedMCPAndCalendarCapabilities(t *testing.T) {
	want := []string{
		"openid",
		"profile",
		"offline_access",
		"workspace.calendar-feed:read",
		"account.client-activity:read",
		"account.profile:read",
		"workspace.bus-preferences:read",
		"workspace.bus-preferences:write",
		"workspace.calendar:read",
		"workspace.exam:read",
		"workspace.homework:read",
		"workspace.homework:write",
		"workspace.link-pin:read",
		"workspace.link-pin:write",
		"workspace.notice-keyword:read",
		"workspace.notice-keyword:write",
		"workspace.notification-preference:read",
		"workspace.notification-preference:write",
		"workspace.notification:read",
		"workspace.notification:write",
		"workspace.overview:read",
		"workspace.reminder:read",
		"workspace.reminder:write",
		"workspace.saved-item:read",
		"workspace.saved-item:write",
		"workspace.schedule:read",
		"workspace.subscription:read",
		"workspace.subscription:write",
		"workspace.todo:read",
		"workspace.todo:write",
		"workspace.upload:read",
		"workspace.upload:write",
		"workspace.young-notification:read",
		"workspace.young-notification:write",
		"workspace.young-subscription:read",
	}
	if got := strings.Fields(oauthScope); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("OAuth scopes = %#v, want %#v", got, want)
	}
}

func TestHasCurrentScopes(t *testing.T) {
	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	manager := Manager{Store: db, Now: fixedClock(authTestNow)}

	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: authTestNow.Add(time.Hour),
		Scope: strings.ReplaceAll(oauthScope, "workspace.calendar-feed:read", ""),
	}); err != nil {
		t.Fatal(err)
	}
	if current, err := manager.HasCurrentScopes(ctx, ident); err != nil || current {
		t.Fatalf("stale scope result = %v, err = %v", current, err)
	}

	cred, err := db.Credential(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	// Accounts with an older, broader grant stay usable.
	cred.Scope = oauthScope + " community.comment:read catalog.teacher:read email"
	if err := db.SaveCredential(ctx, ident, *cred); err != nil {
		t.Fatal(err)
	}
	if current, err := manager.HasCurrentScopes(ctx, ident); err != nil || !current {
		t.Fatalf("current scope result = %v, err = %v", current, err)
	}

	cred.ExpiresAt = authTestNow
	if err := db.SaveCredential(ctx, ident, *cred); err != nil {
		t.Fatal(err)
	}
	if current, err := manager.HasCurrentScopes(ctx, ident); err != nil || current {
		t.Fatalf("expired scope result = %v, err = %v", current, err)
	}
}

func TestDeviceLoginFlow(t *testing.T) {
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"device_authorization_endpoint": serverURL + "/device",
			"token_endpoint":                serverURL + "/token",
			"registration_endpoint":         serverURL + "/register",
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("content-type = %q", r.Header.Get("Content-Type"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["client_name"] != "life-ustc-onebot" || body["token_endpoint_auth_method"] != "none" {
			t.Fatalf("registration body = %#v", body)
		}
		if _, ok := body["redirect_uris"]; ok {
			t.Fatalf("device client registration contains redirect_uris: %#v", body)
		}
		if _, ok := body["response_types"]; ok {
			t.Fatalf("device client registration contains response_types: %#v", body)
		}
		grantTypes, ok := body["grant_types"].([]any)
		if !ok || len(grantTypes) != 2 || grantTypes[0] != "urn:ietf:params:oauth:grant-type:device_code" || grantTypes[1] != "refresh_token" {
			t.Fatalf("registration grant_types = %#v", body["grant_types"])
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "client"})
	})
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		wantResources := []string{serverURL, serverURL + "/api/mcp"}
		if got := r.Form["resource"]; strings.Join(got, " ") != strings.Join(wantResources, " ") {
			t.Fatalf("device resources = %#v, want %#v", got, wantResources)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               "device",
			"user_code":                 "USER-CODE",
			"verification_uri":          serverURL + "/verify",
			"verification_uri_complete": serverURL + "/verify?user_code=USER-CODE",
			"expires_in":                600,
			"interval":                  5,
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("device_code") != "device" {
			t.Fatalf("device_code = %q", r.Form.Get("device_code"))
		}
		wantResources := []string{serverURL, serverURL + "/api/mcp"}
		if got := r.Form["resource"]; strings.Join(got, " ") != strings.Join(wantResources, " ") {
			t.Fatalf("token resources = %#v, want %#v", got, wantResources)
		}
		w.Header().Set("Content-Type", "application/json")
		idToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": "client",
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access",
			"refresh_token": "refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"scope":         oauthScope,
			"id_token":      idToken,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := store.Identity{Platform: "napcat", UserID: "42"}
	now := authTestNow
	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s, Now: fixedClock(now)}
	started := time.Now()
	session, err := manager.BeginDeviceLogin(context.Background(), ident)
	if err != nil {
		t.Fatal(err)
	}
	if session.UserCode != "USER-CODE" {
		t.Fatalf("session = %#v", session)
	}
	if want := server.URL + " " + server.URL + "/api/mcp"; session.Resources != want {
		t.Fatalf("session resources = %q, want %q", session.Resources, want)
	}
	lifetime := session.ExpiresAt.Sub(now)
	if lifetime > 600*time.Second || lifetime < 600*time.Second-time.Since(started) {
		t.Fatalf("remaining lifetime = %s, want 600 seconds less the request time", lifetime)
	}
	result, err := manager.PollDeviceLogin(context.Background(), ident)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Authorized {
		t.Fatalf("result = %#v", result)
	}
	token, err := manager.AccessToken(context.Background(), ident)
	if err != nil {
		t.Fatal(err)
	}
	if token != "access" {
		t.Fatalf("token = %q", token)
	}
	cred, err := s.Credential(context.Background(), ident)
	if err != nil {
		t.Fatal(err)
	}
	if want := server.URL + " " + server.URL + "/api/mcp"; cred == nil || cred.Resource != want {
		t.Fatalf("credential resource = %#v, want %q", cred, want)
	}
}

func TestBeginDeviceLoginUsesContextForDeviceRequest(t *testing.T) {
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"device_authorization_endpoint": serverURL + "/device",
			"registration_endpoint":         serverURL + "/register",
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "client"})
	})
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(200 * time.Millisecond):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "device",
				"user_code":        "USER-CODE",
				"verification_uri": serverURL + "/verify",
				"expires_in":       600,
			})
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = manager.BeginDeviceLogin(ctx, store.Identity{Platform: "napcat", UserID: "42"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("BeginDeviceLogin error = %v, want context deadline", err)
	}
	if elapsed := time.Since(started); elapsed > 150*time.Millisecond {
		t.Fatalf("BeginDeviceLogin ignored context, elapsed = %s", elapsed)
	}
}

func TestBeginDeviceLoginTrimsServerURL(t *testing.T) {
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"device_authorization_endpoint": serverURL + "/device",
			"registration_endpoint":         serverURL + "/register",
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "client"})
	})
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":      "device",
			"user_code":        "USER-CODE",
			"verification_uri": serverURL + "/verify",
			"expires_in":       600,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	manager := Manager{Server: " " + server.URL + "/// ", HTTPClient: server.Client(), Store: s}
	if _, err := manager.BeginDeviceLogin(context.Background(), store.Identity{Platform: "napcat", UserID: "42"}); err != nil {
		t.Fatal(err)
	}
}

func TestPollDeviceLoginExpiresSessionUsingManagerClock(t *testing.T) {
	for _, elapsed := range []time.Duration{0, time.Second} {
		t.Run(elapsed.String(), func(t *testing.T) {
			checkExpiredSession(t, authTestNow.Add(-elapsed))
		})
	}
}

func checkExpiredSession(t *testing.T, deadline time.Time) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	now := authTestNow
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveLoginSession(ctx, ident, store.LoginSession{
		DeviceCode:      "device",
		UserCode:        "USER-CODE",
		ClientID:        "client",
		ExpiresAt:       deadline,
		IntervalSeconds: 5,
		Status:          "pending",
	}); err != nil {
		t.Fatal(err)
	}

	manager := Manager{Store: s, Now: fixedClock(now)}
	result, err := manager.PollDeviceLogin(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "验证码已过期。发「登录」重新获取。" {
		t.Fatalf("result = %#v", result)
	}
	session, err := s.ActiveLoginSession(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if session != nil {
		t.Fatalf("session still active = %#v", session)
	}
}

func TestPollDeviceLoginInvalidGrantEndsSession(t *testing.T) {
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             "invalid_grant",
			"error_description": "The device grant is no longer valid.",
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveLoginSession(ctx, ident, store.LoginSession{
		DeviceCode:      "device",
		UserCode:        "USER-CODE",
		ClientID:        "client",
		ExpiresAt:       authTestNow.Add(time.Minute),
		IntervalSeconds: 5,
		Status:          "pending",
	}); err != nil {
		t.Fatal(err)
	}

	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s, Now: fixedClock(authTestNow)}
	result, err := manager.PollDeviceLogin(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "登录已失效。发「登录」重新授权。" {
		t.Fatalf("result = %#v", result)
	}
	active, err := s.ActiveLoginSession(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if active != nil {
		t.Fatalf("session still active = %#v", active)
	}
}

func TestBeginDeviceLoginRejectsIncompleteDeviceResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
		want string
	}{
		{
			name: "missing device code",
			body: map[string]any{
				"user_code":        "USER-CODE",
				"verification_uri": "https://example.test/verify",
				"expires_in":       600,
			},
			want: "device_code",
		},
		{
			name: "missing verification uri",
			body: map[string]any{
				"device_code": "device",
				"user_code":   "USER-CODE",
				"expires_in":  600,
			},
			want: "verification_uri",
		},
		{
			name: "missing expiry",
			body: map[string]any{
				"device_code":      "device",
				"user_code":        "USER-CODE",
				"verification_uri": "https://example.test/verify",
			},
			want: "expires_in",
		},
		{
			name: "expired",
			body: map[string]any{
				"device_code": "device", "user_code": "USER-CODE",
				"verification_uri": "https://example.test/verify", "expires_in": -1,
			},
			want: "expired",
		},
		{
			name: "blank user code",
			body: map[string]any{
				"device_code": "device", "user_code": "  ",
				"verification_uri": "https://example.test/verify", "expires_in": 600,
			},
			want: "user_code",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var serverURL string
			mux := http.NewServeMux()
			mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{
					"device_authorization_endpoint": serverURL + "/device",
					"registration_endpoint":         serverURL + "/register",
				})
			})
			mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "client"})
			})
			mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(tc.body)
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			serverURL = server.URL

			s, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()

			ctx := context.Background()
			ident := store.Identity{Platform: "napcat", UserID: "42"}
			manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s}
			_, err = manager.BeginDeviceLogin(ctx, ident)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			session, err := s.ActiveLoginSession(ctx, ident)
			if err != nil {
				t.Fatal(err)
			}
			if session != nil {
				t.Fatalf("session = %#v", session)
			}
		})
	}
}

func TestBeginDeviceLoginOmitsErrorBody(t *testing.T) {
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"device_authorization_endpoint": serverURL + "/device",
			"registration_endpoint":         serverURL + "/register",
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "client"})
	})
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("  device failed\n"))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s}
	_, err = manager.BeginDeviceLogin(context.Background(), store.Identity{Platform: "napcat", UserID: "42"})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "device failed") || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("error = %q", err.Error())
	}
}

func TestResourceTrimsIssuerAndServer(t *testing.T) {
	manager := Manager{Server: " https://life.example/server/ "}
	if got := manager.resource(metadata{Issuer: " https://life.example/issuer/ "}); got != "https://life.example/issuer" {
		t.Fatalf("issuer resource = %q", got)
	}
	if got := manager.resource(metadata{}); got != "https://life.example/server" {
		t.Fatalf("server resource = %q", got)
	}
}

func TestResponseBodyTextReportsReadError(t *testing.T) {
	resp := &http.Response{Body: io.NopCloser(errReader{})}

	if got := servercore.ReadResponseExcerpt(resp); !strings.Contains(got, "read response body: read failed") {
		t.Fatalf("responseBodyText = %q", got)
	}
}

func TestBodyTextTruncatesByRune(t *testing.T) {
	got := servercore.ResponseExcerpt([]byte(strings.Repeat("错", 201)))
	if !utf8.ValidString(got) {
		t.Fatalf("bodyText returned invalid UTF-8: %q", got)
	}
	if utf8.RuneCountInString(got) != 200 {
		t.Fatalf("rune count = %d", utf8.RuneCountInString(got))
	}
	if got != strings.Repeat("错", 200) {
		t.Fatalf("bodyText = %q", got)
	}
}

func TestDiscoverReportsHTTPFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("metadata unavailable"))
	}))
	defer server.Close()

	manager := Manager{Server: server.URL}
	_, err := manager.discover(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	message := err.Error()
	for _, want := range []string{"/.well-known/openid-configuration", "502", "metadata unavailable"} {
		if !strings.Contains(message, want) {
			t.Fatalf("discover error = %q, want %q", message, want)
		}
	}
}

func TestDiscoverCachesMetadataAndFallsBackWhenStaleFetchFails(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                        "https://life.example",
				"device_authorization_endpoint": "https://life.example/device",
				"token_endpoint":                "https://life.example/token",
				"registration_endpoint":         "https://life.example/register",
			})
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("down"))
	}))
	defer server.Close()

	now := time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)
	manager := Manager{Server: server.URL, Now: func() time.Time { return now }}
	meta, err := manager.discover(context.Background())
	if err != nil || meta.TokenEndpoint != "https://life.example/token" {
		t.Fatalf("first discover = %#v err=%v", meta, err)
	}
	meta, err = manager.discover(context.Background())
	if err != nil || meta.TokenEndpoint != "https://life.example/token" {
		t.Fatalf("cached discover = %#v err=%v", meta, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected cache hit, calls=%d", calls.Load())
	}

	now = now.Add(oidcMetadataTTL + time.Minute)
	meta, err = manager.discover(context.Background())
	if err != nil || meta.TokenEndpoint != "https://life.example/token" {
		t.Fatalf("stale fallback = %#v err=%v", meta, err)
	}
	if calls.Load() < 2 {
		t.Fatalf("expected refresh attempt after TTL, calls=%d", calls.Load())
	}
}

func TestPollDeviceLoginRejectsInvalidErrorJSON(t *testing.T) {
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`not json`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	now := authTestNow
	if err := s.SaveLoginSession(ctx, ident, store.LoginSession{
		DeviceCode:      "device",
		UserCode:        "USER-CODE",
		ClientID:        "client",
		ExpiresAt:       now.Add(time.Minute),
		IntervalSeconds: 5,
		Status:          "pending",
	}); err != nil {
		t.Fatal(err)
	}

	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s, Now: fixedClock(now)}
	_, err = manager.PollDeviceLogin(ctx, ident)
	if err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("error = %v", err)
	}
}

func TestPollDeviceLoginReturnsBodyReadError(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	now := authTestNow
	if err := s.SaveLoginSession(ctx, ident, store.LoginSession{
		DeviceCode:      "device",
		UserCode:        "USER-CODE",
		ClientID:        "client",
		ExpiresAt:       now.Add(time.Minute),
		IntervalSeconds: 5,
		Status:          "pending",
	}); err != nil {
		t.Fatal(err)
	}

	manager := Manager{
		Server: "https://life.test",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/token" {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(errReader{})}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(`{
					"token_endpoint":"https://life.test/token"
				}`)),
			}, nil
		})},
		Store: s,
		Now:   fixedClock(now),
	}
	_, err = manager.PollDeviceLogin(ctx, ident)
	if err == nil || !strings.Contains(err.Error(), "token poll response read failed") {
		t.Fatalf("error = %v", err)
	}
}

func TestVerifiedTokenToCredentialAcceptsStringExpiresIn(t *testing.T) {
	now := authTestNow
	cred, err := verifiedTokenToCredential("client", "resource", &VerifiedToken{
		AccessToken: "access",
		ExpiresIn:   120,
	}, "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if want := now.Add(120 * time.Second); !cred.ExpiresAt.Equal(want) {
		t.Fatalf("expires_at = %s, want %s", cred.ExpiresAt, want)
	}
}

func TestVerifiedTokenToCredentialDefaultsExpiresIn(t *testing.T) {
	now := authTestNow
	cred, err := verifiedTokenToCredential("client", "resource", &VerifiedToken{
		AccessToken: "access",
	}, "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if want := now.Add(time.Hour); !cred.ExpiresAt.Equal(want) {
		t.Fatalf("expires_at = %s, want %s", cred.ExpiresAt, want)
	}
}

func TestVerifiedTokenToCredentialTrimsTokenStrings(t *testing.T) {
	cred, err := verifiedTokenToCredential("client", "resource", &VerifiedToken{
		AccessToken:  " access ",
		RefreshToken: "   ",
		TokenType:    " Bearer ",
		Scope:        "   ",
	}, "fallback-refresh", "fallback-scope", authTestNow)
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessToken != "access" {
		t.Fatalf("access_token = %q", cred.AccessToken)
	}
	if cred.RefreshToken != "fallback-refresh" {
		t.Fatalf("refresh_token = %q", cred.RefreshToken)
	}
	if cred.TokenType != "Bearer" {
		t.Fatalf("token_type = %q", cred.TokenType)
	}
	if cred.Scope != "fallback-scope" {
		t.Fatalf("scope = %q", cred.Scope)
	}
}

func TestVerifiedTokenToCredentialRequiresAccessToken(t *testing.T) {
	_, err := verifiedTokenToCredential("client", "resource", &VerifiedToken{}, "", "", authTestNow)
	if err == nil || !strings.Contains(err.Error(), "missing access_token") {
		t.Fatalf("error = %v", err)
	}
}

func TestAccessTokenRefreshThresholdUsesManagerClock(t *testing.T) {
	var serverURL string
	refreshRequests := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshRequests++
		w.Header().Set("Content-Type", "application/json")
		idToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": "client",
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "new-access",
			"refresh_token": "new-refresh",
			"expires_in":    3600,
			"id_token":      idToken,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	now := authTestNow
	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s, Now: fixedClock(now)}
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    now.Add(2 * time.Minute),
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	token, err := manager.AccessToken(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if token != "old-access" || refreshRequests != 0 {
		t.Fatalf("token = %q, refreshRequests = %d", token, refreshRequests)
	}
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    now.Add(30 * time.Second),
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	token, err = manager.AccessToken(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if token != "new-access" || refreshRequests != 1 {
		t.Fatalf("token = %q, refreshRequests = %d", token, refreshRequests)
	}
}

func TestConcurrentAccessTokenRefreshIsShared(t *testing.T) {
	var serverURL string
	var refreshRequests atomic.Int32
	tokenStarted := make(chan struct{})
	releaseToken := make(chan struct{})
	var startedOnce sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshRequests.Add(1)
		startedOnce.Do(func() { close(tokenStarted) })
		<-releaseToken
		idToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": "client",
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "new-access",
			"refresh_token": "new-refresh",
			"expires_in":    3600,
			"id_token":      idToken,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    authTestNow,
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	manager := Manager{
		Server: server.URL, HTTPClient: server.Client(), Store: s,
		Now: fixedClock(authTestNow),
	}

	results := make(chan string, 2)
	failures := make(chan error, 2)
	requestToken := func() {
		token, err := manager.AccessToken(ctx, ident)
		results <- token
		failures <- err
	}
	go requestToken()
	<-tokenStarted
	go requestToken()

	time.Sleep(50 * time.Millisecond)
	close(releaseToken)
	for range 2 {
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
		if token := <-results; token != "new-access" {
			t.Fatalf("token = %q", token)
		}
	}
	if got := refreshRequests.Load(); got != 1 {
		t.Fatalf("refresh requests = %d, want 1", got)
	}
}

func TestConcurrentRESTAndMCPRefreshIsShared(t *testing.T) {
	var serverURL string
	var refreshRequests atomic.Int32
	tokenStarted := make(chan struct{})
	releaseToken := make(chan struct{})
	requestedResources := make(chan []string, 2)
	var startedOnce sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer": serverURL, "token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshRequests.Add(1)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		requestedResources <- append([]string(nil), r.Form["resource"]...)
		startedOnce.Do(func() { close(tokenStarted) })
		<-releaseToken
		accessToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": []string{serverURL, serverURL + "/api/mcp"},
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		idToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": "client",
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  accessToken,
			"refresh_token": "new-refresh",
			"expires_in":    3600,
			"id_token":      idToken,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	resources := server.URL + " " + server.URL + "/api/mcp"
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    authTestNow,
		Resource:     resources,
	}); err != nil {
		t.Fatal(err)
	}
	manager := Manager{
		Server: server.URL, HTTPClient: server.Client(), Store: db,
		Now: fixedClock(authTestNow),
	}

	type result struct {
		token string
		err   error
	}
	results := make(chan result, 2)
	go func() {
		token, err := manager.AccessToken(ctx, ident)
		results <- result{token: token, err: err}
	}()
	<-tokenStarted
	go func() {
		token, err := manager.MCPAccessToken(ctx, ident)
		results <- result{token: token, err: err}
	}()

	time.Sleep(50 * time.Millisecond)
	close(releaseToken)
	for range 2 {
		result := <-results
		if result.err != nil {
			t.Fatal(result.err)
		}
		if !tokenAudienceMatches(result.token, server.URL) ||
			!tokenAudienceMatches(result.token, server.URL+"/api/mcp") {
			t.Fatalf("refreshed token audience = %v", tokenAudienceValues(result.token))
		}
	}
	if got := refreshRequests.Load(); got != 1 {
		t.Fatalf("refresh requests = %d, want 1", got)
	}
	if got := <-requestedResources; strings.Join(got, " ") != resources {
		t.Fatalf("refresh resources = %q, want %q", got, resources)
	}
}

func TestAccessTokenRemovesCredentialRejectedAsInvalidGrant(t *testing.T) {
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             "invalid_grant",
			"error_description": "The refresh token no longer has an active user grant.",
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    authTestNow,
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}
	manager := Manager{
		Server: server.URL, HTTPClient: server.Client(), Store: s,
		Now: fixedClock(authTestNow),
	}

	if _, err := manager.AccessToken(ctx, ident); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("AccessToken error = %v", err)
	}
	credential, err := s.Credential(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if credential != nil {
		t.Fatalf("credential = %#v, want nil", credential)
	}
}

func TestAccessTokenRetriesRefreshAfterTransientFailure(t *testing.T) {
	var serverURL string
	var refreshRequests atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer": serverURL, "token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		if refreshRequests.Add(1) == 1 {
			// The server rotated the refresh token but the response was lost;
			// the retry recovers the rotated response via the replay window.
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		accessToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": []string{serverURL, serverURL + "/api/mcp"},
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		idToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": "client",
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  accessToken,
			"refresh_token": "new-refresh",
			"expires_in":    3600,
			"id_token":      idToken,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		ExpiresAt:    authTestNow,
		Resource:     server.URL + " " + server.URL + "/api/mcp",
	}); err != nil {
		t.Fatal(err)
	}
	manager := Manager{
		Server: server.URL, HTTPClient: server.Client(), Store: db,
		Now: fixedClock(authTestNow),
	}

	token, err := manager.AccessToken(ctx, ident)
	if err != nil {
		t.Fatalf("AccessToken error = %v", err)
	}
	if token == "" || token == "old-access" {
		t.Fatalf("token = %q, want refreshed token", token)
	}
	if got := refreshRequests.Load(); got != 2 {
		t.Fatalf("refresh requests = %d, want 2", got)
	}
	credential, err := db.Credential(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if credential == nil || credential.RefreshToken != "new-refresh" {
		t.Fatalf("credential = %#v, want saved refreshed credential", credential)
	}
}

func TestRefreshRequiresAConfirmedRejectionToInvalidateCredentials(t *testing.T) {
	manager := Manager{}
	for _, code := range []string{"invalid_target", "invalid_scope", "unauthorized_client", "invalid_grant"} {
		for _, status := range []int{0, 400, 401, 429, 500, 503} {
			rejection := &oauth2.RetrieveError{ErrorCode: code, ErrorDescription: "private read failed"}
			if status != 0 {
				rejection.Response = &http.Response{StatusCode: status}
			}
			err := manager.mapRefreshError(rejection)
			denied := status == 400 || status == 401
			if err == nil || strings.Contains(err.Error(), "private") ||
				errors.Is(err, ErrNotLoggedIn) != (denied && code == "invalid_grant") ||
				errors.Is(err, ErrReauthorizationRequired) != (denied && code != "invalid_grant") {
				t.Errorf("HTTP %d %s classified as %v", status, code, err)
			}
		}
	}
}

func TestMCPRefreshOutageKeepsLoginForRetry(t *testing.T) {
	var grants atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/token" {
			_ = json.NewEncoder(w).Encode(map[string]string{"token_endpoint": "http://" + r.Host + "/token"})
			return
		}
		if grants.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"private"}`))
			return
		}
		if r.PostFormValue("refresh_token") != "saved" {
			t.Error("retry did not use the saved grant")
		}
		_, _ = w.Write([]byte(`{"access_token":"renewed","refresh_token":"rotated","expires_in":3600,"token_type":"Bearer"}`))
	}))
	defer server.Close()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := t.Context()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: "old", RefreshToken: "saved", ExpiresAt: authTestNow,
		Resource: server.URL + " " + server.URL + "/api/mcp",
	}); err != nil {
		t.Fatal(err)
	}
	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: db, Now: fixedClock(authTestNow)}
	if _, err := manager.MCPAccessToken(ctx, ident); err == nil || !strings.Contains(err.Error(), "HTTP 429") ||
		strings.Contains(err.Error(), "private") || grants.Load() != 1 {
		t.Fatalf("expected a redacted rate limit without immediate retry, got %v (%d exchanges)", err, grants.Load())
	}
	if token, err := manager.MCPAccessToken(ctx, ident); err != nil || token != "renewed" || grants.Load() != 2 {
		t.Fatalf("expected later renewal, got %v (%d exchanges)", err, grants.Load())
	}
	if saved, err := db.Credential(ctx, ident); err != nil || saved == nil || saved.RefreshToken != "rotated" {
		t.Fatalf("updated login unavailable: %v", err)
	}
}

func TestRefreshReturnsBodyReadError(t *testing.T) {
	manager := Manager{
		Server: "https://life.test",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/token" {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(errReader{})}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(`{
					"token_endpoint":"https://life.test/token"
				}`)),
			}, nil
		})},
		Now: fixedClock(authTestNow),
	}
	_, err := manager.refresh(context.Background(), store.Credential{
		ClientID:     "client",
		RefreshToken: "refresh",
	}, []string{"https://life.test"})
	if err == nil || !strings.Contains(err.Error(), "refresh response read failed") {
		t.Fatalf("error = %v", err)
	}
}

func TestWithRefreshStopsAtACanceledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := WithRefreshVoid(ctx, &Manager{}, store.Identity{}, "old", func(string) error {
		calls++
		cancel()
		return life.HTTPError{StatusCode: http.StatusUnauthorized}
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("got %v after %d attempts", err, calls)
	}
}

func TestWithRefreshTokenReturnsTheLastTokenUsed(t *testing.T) {
	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			t.Fatalf("content-type = %q", r.Header.Get("Content-Type"))
		}
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "refresh_token" {
			t.Fatalf("grant_type = %q", r.Form.Get("grant_type"))
		}
		if r.Form.Get("refresh_token") != "refresh" {
			t.Fatalf("refresh_token = %q", r.Form.Get("refresh_token"))
		}
		wantResources := []string{serverURL, serverURL + "/api/mcp"}
		if got := r.Form["resource"]; strings.Join(got, " ") != strings.Join(wantResources, " ") {
			t.Fatalf("refresh resources = %#v, want %#v", got, wantResources)
		}
		w.Header().Set("Content-Type", "application/json")
		idToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": "client",
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "new-access",
			"refresh_token": "new-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"scope":         oauthScope,
			"id_token":      idToken,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	now := authTestNow
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		TokenType:    "Bearer",
		ExpiresAt:    now.Add(time.Hour),
		Resource:     server.URL + " " + server.URL + "/api/mcp",
	}); err != nil {
		t.Fatal(err)
	}

	manager := Manager{Server: server.URL, HTTPClient: server.Client(), Store: s, Now: fixedClock(now)}
	fetch := func(status int) func(string) (string, error) {
		return func(token string) (string, error) {
			if token == "old-access" {
				return "", life.HTTPError{StatusCode: status}
			}
			return "ok", nil
		}
	}
	_, token, err := WithRefreshToken(ctx, &manager, ident, "old-access", fetch(http.StatusInternalServerError))
	if err == nil || token != "old-access" {
		t.Fatalf("non-401 refresh = %q, %v", token, err)
	}
	result, token, err := WithRefreshToken(ctx, &manager, ident, "old-access", fetch(http.StatusUnauthorized))
	if err != nil || token != "new-access" || result != "ok" {
		t.Fatalf("refresh = %q, %q, %v", token, result, err)
	}
	cred, err := s.Credential(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if cred == nil || cred.AccessToken != "new-access" || cred.RefreshToken != "new-refresh" {
		t.Fatalf("credential = %#v", cred)
	}
	if want := server.URL + " " + server.URL + "/api/mcp"; cred.Resource != want {
		t.Fatalf("credential resource = %q, want %q", cred.Resource, want)
	}
	if want := now.Add(time.Hour); !cred.ExpiresAt.Equal(want) {
		t.Fatalf("expires_at = %s, want %s", cred.ExpiresAt, want)
	}
}

func TestMCPAccessTokenRequiresPreviouslyApprovedResource(t *testing.T) {
	ctx := context.Background()
	var serverURL string
	tokenRequests := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer": serverURL, "token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		tokenRequests++
		http.Error(w, "must not refresh", http.StatusInternalServerError)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42"}
	accessToken := mustSignIDToken(t, map[string]any{
		"iss": serverURL, "aud": serverURL, "exp": authTestNow.Add(time.Hour).Unix(), "sub": "user-1",
	})
	if err := db.SaveCredential(ctx, ident, store.Credential{
		ClientID: "client", AccessToken: accessToken, RefreshToken: "refresh", ExpiresAt: authTestNow.Add(time.Hour), Resource: serverURL, Scope: oauthScope,
	}); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{Server: serverURL, HTTPClient: server.Client(), Store: db, Now: fixedClock(authTestNow)}
	if _, err := manager.MCPAccessToken(ctx, ident); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("MCPAccessToken error = %v, want ErrReauthorizationRequired", err)
	}
	if tokenRequests != 0 {
		t.Fatalf("token requests = %d, want 0", tokenRequests)
	}
	if credential, err := db.Credential(ctx, ident); err != nil || credential == nil || credential.AccessToken != accessToken {
		t.Fatalf("REST grant was lost: %v", err)
	}
	if got, err := manager.AccessToken(ctx, ident); err != nil || got != accessToken {
		t.Fatalf("REST grant unusable: %v", err)
	}
	if current, err := manager.HasCurrentGrant(ctx, ident); err != nil || current {
		t.Fatalf("explicit login must offer the missing audience: current=%v err=%v", current, err)
	}
}

func TestWithRefreshRetriesUnauthorized(t *testing.T) {
	ctx := context.Background()
	var serverURL string
	refreshRequests := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshRequests++
		w.Header().Set("Content-Type", "application/json")
		idToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": "client",
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "new-access",
			"refresh_token": "new-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"id_token":      idToken,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := store.Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		TokenType:    "Bearer",
		ExpiresAt:    authTestNow.Add(time.Hour),
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}

	calls := []string{}
	manager := &Manager{Server: server.URL, HTTPClient: server.Client(), Store: s, Now: fixedClock(authTestNow)}
	got, err := WithRefresh(ctx, manager, ident, "old-access", func(token string) (string, error) {
		calls = append(calls, token)
		if token == "old-access" {
			return "", life.HTTPError{StatusCode: http.StatusUnauthorized}
		}
		return "ok:" + token, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "ok:new-access" || refreshRequests != 1 || strings.Join(calls, ",") != "old-access,new-access" {
		t.Fatalf("got = %q, refreshRequests = %d, calls = %#v", got, refreshRequests, calls)
	}
}

func TestWithRefreshVoidRetriesUnauthorized(t *testing.T) {
	ctx := context.Background()
	var serverURL string
	refreshRequests := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token_endpoint": serverURL + "/token",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		refreshRequests++
		w.Header().Set("Content-Type", "application/json")
		idToken := mustSignIDToken(t, map[string]any{
			"iss": serverURL,
			"aud": "client",
			"exp": authTestNow.Add(time.Hour).Unix(),
			"sub": "user-1",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "new-access",
			"refresh_token": "new-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"id_token":      idToken,
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	s, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := store.Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveCredential(ctx, ident, store.Credential{
		ClientID:     "client",
		AccessToken:  "old-access",
		RefreshToken: "refresh",
		TokenType:    "Bearer",
		ExpiresAt:    authTestNow.Add(time.Hour),
		Resource:     server.URL,
	}); err != nil {
		t.Fatal(err)
	}

	calls := []string{}
	manager := &Manager{Server: server.URL, HTTPClient: server.Client(), Store: s, Now: fixedClock(authTestNow)}
	err = WithRefreshVoid(ctx, manager, ident, "old-access", func(token string) error {
		calls = append(calls, token)
		if token == "old-access" {
			return life.HTTPError{StatusCode: http.StatusUnauthorized}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshRequests != 1 || strings.Join(calls, ",") != "old-access,new-access" {
		t.Fatalf("refreshRequests = %d, calls = %#v", refreshRequests, calls)
	}
}

func TestRefreshCannotReplaceCredentialAfterLogoutOrNewLogin(t *testing.T) {
	for _, test := range []struct {
		name       string
		loginAgain bool
		rejected   bool
	}{
		{name: "success after logout"},
		{name: "success after new login", loginAgain: true},
		{name: "rejection after new login", loginAgain: true, rejected: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var startedOnce, releaseOnce sync.Once
			var serverURL string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path != "/token" {
					_ = json.NewEncoder(w).Encode(map[string]string{"token_endpoint": serverURL + "/token"})
					return
				}
				startedOnce.Do(func() { close(started) })
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				if test.rejected {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
					return
				}
				idToken := mustSignIDToken(t, map[string]any{
					"iss": serverURL, "aud": "client", "exp": authTestNow.Add(time.Hour).Unix(), "sub": "user-1",
				})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "from-refresh", "refresh_token": "from-refresh", "expires_in": 3600, "id_token": idToken,
				})
			}))
			defer server.Close()
			defer releaseOnce.Do(func() { close(release) })
			serverURL = server.URL
			db, err := store.Open(t.TempDir() + "/bot.db")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ident := store.Identity{Platform: "napcat", UserID: "42"}
			previous := store.Credential{
				ClientID: "client", AccessToken: "previous", RefreshToken: "old-refresh", ExpiresAt: authTestNow, Resource: server.URL,
			}
			if err := db.SaveCredential(ctx, ident, previous); err != nil {
				t.Fatal(err)
			}
			manager := Manager{Server: serverURL, HTTPClient: server.Client(), Store: db, Now: fixedClock(authTestNow)}
			done := make(chan error, 1)
			go func() {
				_, err := manager.Refresh(ctx, ident)
				done <- err
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("refresh ended before request: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if err := manager.Logout(ctx, ident); err != nil {
				t.Fatal(err)
			}
			if test.loginAgain {
				previous.AccessToken = "from-login"
				if err := db.SaveCredential(ctx, ident, previous); err != nil {
					t.Fatal(err)
				}
			}
			releaseOnce.Do(func() { close(release) })
			if err := <-done; !errors.Is(err, store.ErrCredentialChanged) {
				t.Fatalf("stale refresh returned %v", err)
			}
			credential, err := db.Credential(ctx, ident)
			if err != nil {
				t.Fatal(err)
			}
			if test.loginAgain && (credential == nil || credential.AccessToken != "from-login") {
				t.Fatal("stale refresh affected the new login")
			}
			if !test.loginAgain && credential != nil {
				t.Fatal("stale refresh restored the removed credential")
			}
		})
	}
}
