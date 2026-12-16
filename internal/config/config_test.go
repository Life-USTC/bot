package config

import (
	"strings"
	"testing"
	"time"
)

func TestFromEnvParsesHealthAddress(t *testing.T) {
	t.Setenv("BOT_HEALTH_ADDR", " 0.0.0.0:8080 ")

	cfg := FromEnv()
	if cfg.HealthAddr != "0.0.0.0:8080" {
		t.Fatalf("HealthAddr = %q, want 0.0.0.0:8080", cfg.HealthAddr)
	}
}

func TestFromEnvParsesHTTPClientTimeout(t *testing.T) {
	t.Setenv("BOT_HTTP_TIMEOUT_SECONDS", "30")

	cfg := FromEnv()
	if cfg.HTTPClientTimeout != 30*time.Second {
		t.Fatalf("HTTPClientTimeout = %s, want 30s", cfg.HTTPClientTimeout)
	}
}

func TestFromEnvParsesPublicCommandCacheConfig(t *testing.T) {
	t.Setenv("BOT_BUILD_VERSION", " revision-123 ")
	t.Setenv("BOT_PUBLIC_COMMAND_CACHE_TTL_SECONDS", "120")

	cfg := FromEnv()
	if cfg.BuildVersion != "revision-123" {
		t.Fatalf("BuildVersion = %q", cfg.BuildVersion)
	}
	if cfg.PublicCommandCacheTTL != 2*time.Minute {
		t.Fatalf("PublicCommandCacheTTL = %s, want 2m", cfg.PublicCommandCacheTTL)
	}
}

func TestFromEnvFallsBackForInvalidPublicCommandCacheTTL(t *testing.T) {
	for _, value := range []string{"bad", "0", "-1"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("BOT_PUBLIC_COMMAND_CACHE_TTL_SECONDS", value)

			cfg := FromEnv()
			if cfg.PublicCommandCacheTTL != 5*time.Minute {
				t.Fatalf("PublicCommandCacheTTL = %s, want 5m", cfg.PublicCommandCacheTTL)
			}
		})
	}
}

func TestFromEnvFallsBackForInvalidHTTPClientTimeout(t *testing.T) {
	for _, value := range []string{"bad", "0", "-1"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("BOT_HTTP_TIMEOUT_SECONDS", value)

			cfg := FromEnv()
			if cfg.HTTPClientTimeout != 60*time.Second {
				t.Fatalf("HTTPClientTimeout = %s, want 60s", cfg.HTTPClientTimeout)
			}
		})
	}
}

func TestFromEnvTrimsOptionalStrings(t *testing.T) {
	t.Setenv("NAPCAT_ACCESS_TOKEN", " napcat-token ")
	t.Setenv("NAPCAT_WS_URL", " ws://127.0.0.1:3001 ")
	t.Setenv("QQ_BOT_APPID", " appid ")
	t.Setenv("QQ_BOT_APPSECRET", " secret ")
	t.Setenv("QQ_BOT_TOKEN", " qq-token ")
	t.Setenv("QQ_BOT_ID", " bot-id ")
	t.Setenv("QQ_BOT_GATEWAY_URL", " wss://gateway.example/ws ")
	t.Setenv("OPENAI_API_KEY", " api-key ")
	t.Setenv("OPENAI_BASE_URL", " https://llm.example/v1 ")

	cfg := FromEnv()
	if cfg.NapCatAccessToken != "napcat-token" {
		t.Fatalf("NapCatAccessToken = %q", cfg.NapCatAccessToken)
	}
	if cfg.NapCatWSURL != "ws://127.0.0.1:3001" {
		t.Fatalf("NapCatWSURL = %q", cfg.NapCatWSURL)
	}
	if cfg.QQBotAppID != "appid" {
		t.Fatalf("QQBotAppID = %q", cfg.QQBotAppID)
	}
	if cfg.QQBotAppSecret != "secret" {
		t.Fatalf("QQBotAppSecret = %q", cfg.QQBotAppSecret)
	}
	if cfg.QQBotToken != "qq-token" {
		t.Fatalf("QQBotToken = %q", cfg.QQBotToken)
	}
	if cfg.QQBotID != "bot-id" {
		t.Fatalf("QQBotID = %q", cfg.QQBotID)
	}
	if cfg.QQBotGatewayURL != "wss://gateway.example/ws" {
		t.Fatalf("QQBotGatewayURL = %q", cfg.QQBotGatewayURL)
	}
	if cfg.LLMAPIKey != "api-key" {
		t.Fatalf("LLMAPIKey = %q", cfg.LLMAPIKey)
	}
	if cfg.LLMBaseURL != "https://llm.example/v1" {
		t.Fatalf("LLMBaseURL = %q", cfg.LLMBaseURL)
	}
}

func TestFromEnvParsesFeedbackTargets(t *testing.T) {
	t.Setenv("BOT_FEEDBACK_ADMIN_PLATFORM", " napcat ")
	t.Setenv("BOT_FEEDBACK_ADMIN_USERS", " 42, 43;44 ")
	t.Setenv("BOT_FEEDBACK_ADMIN_GROUPS", " 100 101 ")

	cfg := FromEnv()
	if cfg.FeedbackAdminPlatform != "napcat" {
		t.Fatalf("FeedbackAdminPlatform = %q", cfg.FeedbackAdminPlatform)
	}
	if strings.Join(cfg.FeedbackAdminUsers, ",") != "42,43,44" {
		t.Fatalf("FeedbackAdminUsers = %#v", cfg.FeedbackAdminUsers)
	}
	if strings.Join(cfg.FeedbackAdminGroups, ",") != "100,101" {
		t.Fatalf("FeedbackAdminGroups = %#v", cfg.FeedbackAdminGroups)
	}
}

func TestFromEnvParsesPremiumModelConfig(t *testing.T) {
	t.Setenv("PREMIUM_MODEL_API_KEY", " premium-key ")
	t.Setenv("PREMIUM_MODEL_BASE_URL", " https://compatible.example/v1/// ")
	t.Setenv("PREMIUM_MODEL", " premium-model ")

	cfg := FromEnv()
	if cfg.PremiumAPIKey != "premium-key" {
		t.Fatalf("PremiumAPIKey = %q", cfg.PremiumAPIKey)
	}
	if cfg.PremiumBaseURL != "https://compatible.example/v1" {
		t.Fatalf("PremiumBaseURL = %q", cfg.PremiumBaseURL)
	}
	if cfg.PremiumModel != "premium-model" {
		t.Fatalf("PremiumModel = %q", cfg.PremiumModel)
	}
}

func TestFromEnvUsesPremiumModelDefaults(t *testing.T) {
	cfg := FromEnv()
	if cfg.PremiumBaseURL != "https://api.moonshot.cn/v1" || cfg.PremiumModel != "kimi-k3" {
		t.Fatalf("premium defaults = base %q model %q", cfg.PremiumBaseURL, cfg.PremiumModel)
	}
}

func TestFromEnvParsesRenderEndpoint(t *testing.T) {
	t.Setenv("BOT_RENDER_ENDPOINT", " http://renderd:9123/render ")

	cfg := FromEnv()
	if cfg.RenderEndpoint != "http://renderd:9123/render" {
		t.Fatalf("RenderEndpoint = %q", cfg.RenderEndpoint)
	}
}

func TestFromEnvTrimsNapCatAPIURLTrailingSlash(t *testing.T) {
	t.Setenv("NAPCAT_API_URL", " http://127.0.0.1:3000/// ")

	cfg := FromEnv()
	if cfg.NapCatAPIURL != "http://127.0.0.1:3000" {
		t.Fatalf("NapCatAPIURL = %q", cfg.NapCatAPIURL)
	}
}

func TestFromEnvTrimsLifeServerTrailingSlash(t *testing.T) {
	t.Setenv("LIFE_USTC_SERVER", " http://life.example/// ")

	cfg := FromEnv()
	if cfg.LifeServer != "http://life.example" {
		t.Fatalf("LifeServer = %q", cfg.LifeServer)
	}
}

func TestFromEnvFallsBackForEmptyLifeServerAfterTrim(t *testing.T) {
	t.Setenv("LIFE_USTC_SERVER", " / ")

	cfg := FromEnv()
	if cfg.LifeServer != "http://localhost:3000" {
		t.Fatalf("LifeServer = %q", cfg.LifeServer)
	}
}

func TestFromEnvKeepsEmptyNapCatAPIURLDisabled(t *testing.T) {
	t.Setenv("NAPCAT_API_URL", " / ")

	cfg := FromEnv()
	if cfg.NapCatAPIURL != "" {
		t.Fatalf("NapCatAPIURL = %q", cfg.NapCatAPIURL)
	}
}

func TestFromEnvParsesQQBotConfig(t *testing.T) {
	t.Setenv("QQ_BOT_APPID", "appid")
	t.Setenv("QQ_BOT_APPSECRET", "secret")
	t.Setenv("QQ_BOT_API_BASE_URL", " https://sandbox.api.sgroup.qq.com/// ")
	t.Setenv("QQ_BOT_TOKEN_URL", " https://bots.qq.com/token ")
	t.Setenv("QQ_BOT_WEBHOOK_ADDR", " 127.0.0.1:9999 ")
	t.Setenv("QQ_BOT_WEBHOOK_PATH", " callback ")
	t.Setenv("QQ_BOT_INTENTS", "33554432")

	cfg := FromEnv()
	if !cfg.EnableQQBot {
		t.Fatal("EnableQQBot = false, want true with credentials")
	}
	if !cfg.EnableQQBotGateway {
		t.Fatal("EnableQQBotGateway = false, want true by default")
	}
	if !cfg.EnableQQBotWebhook {
		t.Fatal("EnableQQBotWebhook = false, want true with app secret")
	}
	if cfg.QQBotAPIBaseURL != "https://sandbox.api.sgroup.qq.com" {
		t.Fatalf("QQBotAPIBaseURL = %q", cfg.QQBotAPIBaseURL)
	}
	if cfg.QQBotTokenURL != "https://bots.qq.com/token" {
		t.Fatalf("QQBotTokenURL = %q", cfg.QQBotTokenURL)
	}
	if cfg.QQBotWebhookAddr != "127.0.0.1:9999" {
		t.Fatalf("QQBotWebhookAddr = %q", cfg.QQBotWebhookAddr)
	}
	if cfg.QQBotWebhookPath != "/callback" {
		t.Fatalf("QQBotWebhookPath = %q", cfg.QQBotWebhookPath)
	}
	if cfg.QQBotIntents != 33554432 {
		t.Fatalf("QQBotIntents = %d", cfg.QQBotIntents)
	}
}

func TestFromEnvQQBotCanBeDisabled(t *testing.T) {
	t.Setenv("QQ_BOT_APPID", "appid")
	t.Setenv("QQ_BOT_APPSECRET", "secret")
	t.Setenv("BOT_ENABLE_QQ_BOT", "false")

	cfg := FromEnv()
	if cfg.EnableQQBot {
		t.Fatal("EnableQQBot = true, want false")
	}
}

func TestFromEnvNormalizesNapCatReversePath(t *testing.T) {
	t.Setenv("NAPCAT_REVERSE_PATH", " ws ")

	cfg := FromEnv()
	if cfg.NapCatReversePath != "/ws" {
		t.Fatalf("NapCatReversePath = %q", cfg.NapCatReversePath)
	}
}

func TestFromEnvKeepsAbsoluteNapCatReversePath(t *testing.T) {
	t.Setenv("NAPCAT_REVERSE_PATH", " /custom ")

	cfg := FromEnv()
	if cfg.NapCatReversePath != "/custom" {
		t.Fatalf("NapCatReversePath = %q", cfg.NapCatReversePath)
	}
}

func TestFromEnvParsesAttachmentCredentials(t *testing.T) {
	t.Setenv("PREMIUM_MODEL_API_KEY", "premium-key")
	t.Setenv("PREMIUM_MODEL_BASE_URL", "https://chat.example/v1")
	t.Setenv("KIMI_FILE_API_KEY", " file-key ")
	t.Setenv("KIMI_FILE_BASE_URL", " https://api.moonshot.cn/v1/// ")

	cfg := FromEnv()
	if cfg.AttachmentAPIKey != "file-key" {
		t.Fatalf("AttachmentAPIKey = %q", cfg.AttachmentAPIKey)
	}
	if cfg.AttachmentBaseURL != "https://api.moonshot.cn/v1" {
		t.Fatalf("AttachmentBaseURL = %q", cfg.AttachmentBaseURL)
	}
	if cfg.PremiumAPIKey != "premium-key" || cfg.PremiumBaseURL != "https://chat.example/v1" {
		t.Fatalf("premium credentials were overwritten: %q %q", cfg.PremiumAPIKey, cfg.PremiumBaseURL)
	}
}

func TestFromEnvAttachmentCredentialsDefaultToPremium(t *testing.T) {
	t.Setenv("PREMIUM_MODEL_API_KEY", "premium-key")
	t.Setenv("PREMIUM_MODEL_BASE_URL", "https://api.moonshot.cn/v1")
	t.Setenv("KIMI_FILE_API_KEY", "")
	t.Setenv("KIMI_FILE_BASE_URL", "")

	cfg := FromEnv()
	if cfg.AttachmentAPIKey != "premium-key" {
		t.Fatalf("AttachmentAPIKey = %q, want premium fallback", cfg.AttachmentAPIKey)
	}
	if cfg.AttachmentBaseURL != "https://api.moonshot.cn/v1" {
		t.Fatalf("AttachmentBaseURL = %q, want premium fallback", cfg.AttachmentBaseURL)
	}
}

func TestHeartbeatAdminsRequireOptedInPrivateOneBotUsers(t *testing.T) {
	t.Setenv("BOT_FEEDBACK_ADMIN_PLATFORM", " NapCat ")
	t.Setenv("BOT_FEEDBACK_ADMIN_USERS", "12345, 12345;23456 invalid 0 -1 +1234 012345 99999999999999999999")
	t.Setenv("BOT_FEEDBACK_ADMIN_GROUPS", "34567")
	t.Setenv("BOT_ENABLE_NAPCAT_BRIDGE", "true")
	for _, flag := range []string{"", "false", "invalid"} {
		t.Setenv("BOT_ENABLE_ADMIN_HEARTBEAT", flag)
		if got := FromEnv().HeartbeatAdmins(); len(got) != 0 {
			t.Fatalf("heartbeat setting %q unexpectedly enabled: %v", flag, got)
		}
	}
	t.Setenv("BOT_ENABLE_ADMIN_HEARTBEAT", "true")
	if got := FromEnv().HeartbeatAdmins(); strings.Join(got, ",") != "12345,23456" {
		t.Fatalf("private admin IDs = %v", got)
	}
	for key, value := range map[string]string{
		"BOT_FEEDBACK_ADMIN_USERS":    "",
		"BOT_FEEDBACK_ADMIN_PLATFORM": "qqbot",
		"BOT_ENABLE_NAPCAT_BRIDGE":    "false",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			if got := FromEnv().HeartbeatAdmins(); len(got) != 0 {
				t.Fatalf("unexpected recipients: %v", got)
			}
		})
	}
}
