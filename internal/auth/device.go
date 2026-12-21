package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Life-USTC/Bot/internal/chataccess"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
	servercore "github.com/Life-USTC/client-core/server"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"
)

const (
	calendarFeedScope  = "workspace.calendar-feed:read"
	expiredCodeMessage = "验证码已过期。发「登录」重新获取。"
)

// OIDC sign-in, offline reminders and private calendar URLs also serve
// commands outside MCP. The tools cover the remaining workspace permissions.
var oauthScope = strings.Join(append([]string{
	"openid", "profile", "offline_access", calendarFeedScope,
}, chataccess.ToolScopes()...), " ")

// RequestedScope is the grant advertised by the current device client.
// An explicit login can request it without discarding an older usable token.
func RequestedScope() string {
	return oauthScope
}

type Manager struct {
	Server     string
	HTTPClient *http.Client
	Store      *store.Store
	Now        func() time.Time
	refreshes  singleflight.Group
	discovers  singleflight.Group

	metaMu    sync.Mutex
	metaCache *metadata
	metaAt    time.Time
}

const oidcMetadataTTL = 30 * time.Minute

type tokenPurpose string

const (
	purposeREST tokenPurpose = "rest"
	purposeMCP  tokenPurpose = "mcp"
)

type metadata struct {
	Issuer                      string `json:"issuer"`
	DeviceAuthorizationEndpoint string `json:"device_authorization_endpoint"`
	TokenEndpoint               string `json:"token_endpoint"`
	RegistrationEndpoint        string `json:"registration_endpoint"`
}

type PollResult struct {
	Pending    bool
	SlowDown   bool
	Authorized bool
	Status     store.LoginStatus
	Message    string
}

func (m *Manager) BeginDeviceLogin(ctx context.Context, ident store.Identity) (*store.LoginSession, error) {
	authStore, err := m.requireStore()
	if err != nil {
		return nil, err
	}
	meta, err := m.discover(ctx)
	if err != nil {
		return nil, err
	}
	if meta.DeviceAuthorizationEndpoint == "" {
		return nil, errors.New("server does not support OAuth device authorization")
	}
	if meta.RegistrationEndpoint == "" {
		return nil, errors.New("server does not advertise OAuth dynamic client registration")
	}
	clientID, err := m.registerClient(ctx, meta.RegistrationEndpoint)
	if err != nil {
		return nil, err
	}

	resources := m.resources(meta)
	res, err := m.deviceAuth(ctx, meta.DeviceAuthorizationEndpoint, clientID, resources)
	if err != nil {
		return nil, fmt.Errorf("device authorization request failed: %w", servercore.RedactOAuthRejection(err))
	}
	now := m.now()
	remaining, err := servercore.OAuthDeviceAuthorizationLifetime(res, time.Now())
	if err != nil {
		return nil, err
	}

	interval := int(res.Interval)
	if interval <= 0 {
		interval = 5
	}

	session := &store.LoginSession{
		DeviceCode:              res.DeviceCode,
		UserCode:                strings.TrimSpace(res.UserCode),
		VerificationURI:         strings.TrimSpace(res.VerificationURI),
		VerificationURIComplete: strings.TrimSpace(res.VerificationURIComplete),
		ClientID:                clientID,
		ExpiresAt:               now.Add(remaining),
		IntervalSeconds:         interval,
		Status:                  "pending",
		Resources:               joinResources(resources),
	}
	if err := authStore.SaveLoginSession(ctx, ident, *session); err != nil {
		return nil, err
	}
	return session, nil
}

// CanResumeDeviceLogin checks whether the user can still act on a pending
// session. The poller also needs to see expired rows to finish their transition.
func (m *Manager) CanResumeDeviceLogin(session *store.LoginSession) bool {
	return session != nil && session.ExpiresAt.After(m.now()) &&
		strings.TrimSpace(session.UserCode) != "" &&
		textutil.FirstNonEmpty(session.VerificationURIComplete, session.VerificationURI) != ""
}

func splitResources(resource string) []string {
	parts := strings.Fields(resource)
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if _, ok := seen[part]; ok {
			continue
		}
		seen[part] = struct{}{}
		out = append(out, part)
	}
	return out
}

func joinResources(resources []string) string {
	return strings.Join(splitResources(strings.Join(resources, " ")), " ")
}

func normalizeResourceURL(value string) string {
	return textutil.TrimTrailingSlash(value)
}

func resourceURLsMatch(left, right string) bool {
	return normalizeResourceURL(left) == normalizeResourceURL(right)
}

func tokenAudienceValues(accessToken string) []string {
	aud, ok := accessTokenAudienceClaim(accessToken)
	if !ok {
		return nil
	}
	return audienceValues(aud)
}

func tokenAudienceMatches(accessToken, resource string) bool {
	audiences := tokenAudienceValues(accessToken)
	if len(audiences) == 0 {
		return true
	}
	resource = normalizeResourceURL(resource)
	for _, audience := range audiences {
		if resourceURLsMatch(audience, resource) {
			return true
		}
	}
	return false
}

func (m *Manager) targetResource(meta metadata, purpose tokenPurpose) string {
	if purpose == purposeMCP {
		return m.mcpResource()
	}
	return m.resource(meta)
}

func approvedRefreshResource(approved []string, resource string) (string, bool) {
	for _, candidate := range approved {
		if resourceURLsMatch(candidate, resource) {
			return normalizeResourceURL(candidate), true
		}
	}
	return "", false
}

func (m *Manager) PollDeviceLogin(ctx context.Context, ident store.Identity) (PollResult, error) {
	return m.pollDeviceLogin(ctx, ident, false)
}

// PollDeviceLoginAndNotify is for the background poller. Terminal results are
// atomically published to the durable outbox with the login transition.
func (m *Manager) PollDeviceLoginAndNotify(ctx context.Context, ident store.Identity) (PollResult, error) {
	return m.pollDeviceLogin(ctx, ident, true)
}

func (m *Manager) pollDeviceLogin(ctx context.Context, ident store.Identity, notify bool) (PollResult, error) {
	authStore, err := m.requireStore()
	if err != nil {
		return PollResult{}, err
	}
	session, err := authStore.ActiveLoginSession(ctx, ident)
	if err != nil {
		return PollResult{}, err
	}
	if session == nil {
		if notify {
			// Another poll already handled this session.
			return PollResult{}, nil
		}
		return m.savedLoginStatus(ctx, ident)
	}
	if !session.ExpiresAt.After(m.now()) {
		return m.finishLogin(ctx, ident, *session, store.LoginStatusExpired, nil, expiredCodeMessage, notify)
	}

	meta, err := m.discover(ctx)
	if err != nil {
		return PollResult{}, err
	}

	// DeviceAccessToken uses real time for its internal deadline; convert the
	// manager-clock-relative expiration to a real future time.
	remaining := session.ExpiresAt.Sub(m.now())
	if remaining <= 0 {
		return m.finishLogin(ctx, ident, *session, store.LoginStatusExpired, nil, expiredCodeMessage, notify)
	}
	pollTimeout := time.Duration(session.IntervalSeconds)*time.Second + 2*time.Second
	if pollTimeout <= 0 {
		pollTimeout = 7 * time.Second
	}
	pollCtx, cancel := context.WithTimeout(m.oidcContext(ctx), pollTimeout)
	defer cancel()

	resources := splitResources(session.Resources)
	if len(resources) == 0 {
		resources = []string{m.resource(meta)}
	}
	tok, err := m.deviceAccessToken(pollCtx, meta.TokenEndpoint, session.ClientID, session.DeviceCode, resources)
	if err != nil {
		return m.mapPollError(ctx, ident, *session, err, notify)
	}

	issuer := m.expectedIssuer(meta)
	audience := session.ClientID
	vt := newVerifiedToken(tok)
	if err := vt.ValidateIDToken(issuer, audience, m.now()); err != nil {
		return PollResult{}, err
	}

	cred, err := verifiedTokenToCredential(session.ClientID, joinResources(resources), vt, "", oauthScope, m.now())
	if err != nil {
		return PollResult{}, err
	}
	return m.finishLogin(ctx, ident, *session, store.LoginStatusApproved, &cred, "登录完成。", notify)
}

// A completed device session is removed from the pending set. A manual
// status request should then describe the saved grant, not start a new flow.
func (m *Manager) savedLoginStatus(ctx context.Context, ident store.Identity) (PollResult, error) {
	cred, err := m.Store.Credential(ctx, ident)
	if err != nil {
		return PollResult{}, err
	}
	if cred == nil {
		return PollResult{Message: "尚未登录。发「登录」开始授权。"}, nil
	}
	expired := PollResult{Status: store.LoginStatusExpired, Message: "登录已失效。发「登录」重新授权。"}
	if cred.RefreshToken == "" && !cred.ExpiresAt.After(m.now()) {
		return expired, nil
	}
	// Reuse the same refresh and revocation policy as a workspace read.
	token, err := m.AccessToken(ctx, ident)
	if NeedsLogin(err) || (err == nil && token == "") {
		return expired, nil
	}
	if err != nil {
		return PollResult{}, err
	}
	current, err := m.HasCurrentGrant(ctx, ident)
	if err != nil {
		if NeedsLogin(err) {
			return expired, nil
		}
		return PollResult{}, err
	}
	message := "已登录 Life @ USTC。"
	if !current {
		message = "已登录，部分功能需要补充授权。发「登录」更新权限。"
	}
	return PollResult{Authorized: true, Status: store.LoginStatusApproved, Message: message}, nil
}

func (m *Manager) finishLogin(
	ctx context.Context,
	ident store.Identity,
	session store.LoginSession,
	status store.LoginStatus,
	credential *store.Credential,
	resultMessage string,
	notify bool,
) (PollResult, error) {
	// Only the existing private login reply should mention dormant notes.
	// A failed hint lookup must not invalidate a successful device grant.
	if status == store.LoginStatusApproved && store.IsDirectConversation(ident) {
		if count, err := m.Store.LegacyReminderCount(ctx, ident); err == nil && count > 0 {
			resultMessage += "旧提醒已停发，发「旧提醒」查看。"
		}
	}
	transition := store.LoginTransition{Status: status, Credential: credential}
	if notify && store.HasConversationTarget(ident) {
		sum := sha256.Sum256([]byte(session.DeviceCode))
		outbound := message.Outbound{
			Kind: "login_result", TextPolicy: message.TextPolicyStatus,
			Target: message.Conversation{
				Platform: ident.Platform,
				Type:     ident.ConversationType,
				ID:       ident.ConversationID,
			},
			Content: message.Content{Parts: []message.ContentPart{{Text: resultMessage}}},
			DedupeKey: fmt.Sprintf(
				"login:%s:%s:%s:%x:%s",
				strings.ToLower(strings.TrimSpace(ident.Platform)),
				strings.ToLower(strings.TrimSpace(ident.ConversationType)),
				strings.TrimSpace(ident.ConversationID),
				sum[:12],
				status,
			),
		}
		transition.Outbound = &outbound
	}
	transitioned, err := m.Store.TransitionLoginSession(ctx, ident, session.DeviceCode, transition)
	if err != nil {
		return PollResult{}, err
	}
	if !transitioned {
		return PollResult{Message: "登录状态已由系统处理，请留意最新消息。"}, nil
	}
	return PollResult{
		Authorized: status == store.LoginStatusApproved,
		Status:     status,
		Message:    resultMessage,
	}, nil
}

func (m *Manager) AccessToken(ctx context.Context, ident store.Identity) (string, error) {
	return m.accessTokenForResource(ctx, ident, purposeREST)
}

func (m *Manager) MCPAccessToken(ctx context.Context, ident store.Identity) (string, error) {
	return m.accessTokenForResource(ctx, ident, purposeMCP)
}

// HasCurrentScopes reports whether the stored OAuth grant includes every scope
// requested by this Bot version. It lets callers distinguish a stale grant that
// needs one reauthorization from a current grant that the server has rejected
// for another reason.
func (m *Manager) HasCurrentScopes(ctx context.Context, ident store.Identity) (bool, error) {
	return m.hasScopes(ctx, ident, oauthScope, false)
}

// HasCurrentGrant also checks the private Agent audience for an explicit
// login or status request. REST jobs may resume without that audience.
func (m *Manager) HasCurrentGrant(ctx context.Context, ident store.Identity) (bool, error) {
	return m.hasScopes(ctx, ident, oauthScope, true)
}

// HasToolGrant avoids asking users to replace a working grant merely
// because a different feature was added to the login request.
func (m *Manager) HasToolGrant(ctx context.Context, ident store.Identity, name string) (bool, error) {
	return m.hasScopes(ctx, ident, strings.Join(chataccess.RequiredScopes(name), " "), true)
}

// HasCalendarFeedScope checks the permission that controls whether the server
// includes a private URL on an existing subscription.
func (m *Manager) HasCalendarFeedScope(ctx context.Context, ident store.Identity) (bool, error) {
	return m.hasScopes(ctx, ident, calendarFeedScope, false)
}

func (m *Manager) hasScopes(ctx context.Context, ident store.Identity, scopes string, requireMCP bool) (bool, error) {
	authStore, err := m.requireStore()
	if err != nil {
		return false, err
	}
	cred, err := authStore.Credential(ctx, ident)
	if err != nil {
		return false, err
	}
	if cred == nil {
		return false, ErrNotLoggedIn
	}
	if !cred.ExpiresAt.After(m.now()) || (requireMCP && !m.hasMCPResource(*cred)) {
		return false, nil
	}
	granted := make(map[string]struct{})
	for _, scope := range strings.Fields(cred.Scope) {
		granted[scope] = struct{}{}
	}
	for _, required := range strings.Fields(scopes) {
		if _, ok := granted[required]; !ok {
			return false, nil
		}
	}
	return true, nil
}

// A REST-only grant can keep serving commands and reminders. Detect an
// explicitly missing audience before using an opaque token or joining a
// concurrent REST refresh. Older grants may lack stored resource metadata.
func (m *Manager) hasMCPResource(cred store.Credential) bool {
	resources := splitResources(cred.Resource)
	if len(resources) == 0 {
		return tokenAudienceMatches(cred.AccessToken, m.mcpResource())
	}
	_, approved := approvedRefreshResource(resources, m.mcpResource())
	return approved
}

func (m *Manager) accessTokenForResource(
	ctx context.Context,
	ident store.Identity,
	purpose tokenPurpose,
) (string, error) {
	authStore, err := m.requireStore()
	if err != nil {
		return "", err
	}
	cred, err := authStore.Credential(ctx, ident)
	if err != nil {
		return "", err
	}
	if cred == nil {
		return "", ErrNotLoggedIn
	}

	if purpose == purposeMCP && !m.hasMCPResource(*cred) {
		return "", ErrReauthorizationRequired
	}
	if cred.ExpiresAt.Sub(m.now()) > time.Minute &&
		len(tokenAudienceValues(cred.AccessToken)) == 0 {
		return cred.AccessToken, nil
	}

	meta, err := m.discover(ctx)
	if err != nil {
		return "", err
	}
	targetResource := m.targetResource(meta, purpose)

	if cred.ExpiresAt.Sub(m.now()) > time.Minute &&
		tokenAudienceMatches(cred.AccessToken, targetResource) {
		return cred.AccessToken, nil
	}
	if cred.RefreshToken == "" {
		return "", ErrNotLoggedIn
	}
	return m.refreshStoredCredential(ctx, ident, purpose)
}

func (m *Manager) Logout(ctx context.Context, ident store.Identity) error {
	authStore, err := m.requireStore()
	if err != nil {
		return err
	}
	return authStore.DeleteCredential(ctx, ident)
}

var ErrNotLoggedIn = errors.New("not logged in")
var ErrStoreNotConfigured = errors.New("auth store not configured")
var ErrReauthorizationRequired = errors.New("reauthorization required")

// NeedsLogin only accepts a local credential decision. A failed exchange by
// itself does not establish that the user needs to authorize again.
func NeedsLogin(err error) bool {
	return errors.Is(err, ErrNotLoggedIn) || errors.Is(err, ErrReauthorizationRequired)
}

func (m *Manager) refresh(ctx context.Context, cred store.Credential, resources []string) (store.Credential, error) {
	meta, err := m.discover(ctx)
	if err != nil {
		return store.Credential{}, err
	}
	if len(resources) == 0 {
		resources = []string{m.resource(meta)}
	}
	tok, err := m.refreshTokenRequest(ctx, meta.TokenEndpoint, cred.ClientID, cred.RefreshToken, cred.Scope, resources)
	if err != nil {
		return store.Credential{}, m.mapRefreshError(err)
	}

	issuer := m.expectedIssuer(meta)
	audience := cred.ClientID
	vt := newVerifiedToken(tok)
	if err := vt.ValidateIDToken(issuer, audience, m.now()); err != nil {
		return store.Credential{}, err
	}
	return verifiedTokenToCredential(
		cred.ClientID,
		cred.Resource,
		vt,
		cred.RefreshToken,
		cred.Scope,
		m.now(),
	)
}

func (m *Manager) refreshTokenRequest(ctx context.Context, endpoint, clientID, refreshToken, scope string, resources []string) (*oauth2.Token, error) {
	form := servercore.OAuthRefreshForm(clientID, refreshToken, scope, resources)
	return servercore.OAuthTokenRequest(ctx, m.httpClient(), endpoint, form, m.now)
}

func (m *Manager) deviceAuth(ctx context.Context, endpoint, clientID string, resources []string) (*oauth2.DeviceAuthResponse, error) {
	if endpoint == "" {
		return nil, errors.New("server does not support OAuth device authorization")
	}
	return servercore.OAuthDeviceAuthorization(ctx, m.httpClient(), endpoint, clientID, oauthScope, resources)
}

func (m *Manager) deviceAccessToken(ctx context.Context, endpoint, clientID, deviceCode string, resources []string) (*oauth2.Token, error) {
	return servercore.OAuthDeviceToken(ctx, m.httpClient(), endpoint, clientID, deviceCode, resources, m.now)
}

func (m *Manager) Refresh(ctx context.Context, ident store.Identity) (string, error) {
	return m.refreshStoredCredential(ctx, ident, purposeREST)
}

func (m *Manager) refreshStoredCredential(
	ctx context.Context,
	ident store.Identity,
	purpose tokenPurpose,
) (string, error) {
	// REST and MCP share one rotating refresh token, so serialize them by user.
	value, err, _ := m.refreshes.Do(refreshKey(ident), func() (any, error) {
		return m.refreshCredential(ctx, ident, purpose)
	})
	if err != nil {
		return "", err
	}
	return value.(string), nil
}

func refreshKey(ident store.Identity) string {
	return strings.ToLower(strings.TrimSpace(ident.Platform)) +
		"\x00" +
		strings.TrimSpace(ident.UserID)
}

func (m *Manager) refreshCredential(
	ctx context.Context,
	ident store.Identity,
	purpose tokenPurpose,
) (string, error) {
	authStore, err := m.requireStore()
	if err != nil {
		return "", err
	}
	cred, err := authStore.Credential(ctx, ident)
	if err != nil {
		return "", err
	}
	if cred == nil || cred.RefreshToken == "" {
		return "", ErrNotLoggedIn
	}

	meta, err := m.discover(ctx)
	if err != nil {
		return "", err
	}
	targetResource := m.targetResource(meta, purpose)

	approvedResources := splitResources(cred.Resource)
	_, resourceApproved := approvedRefreshResource(approvedResources, targetResource)
	if !resourceApproved {
		if purpose == purposeMCP {
			return "", fmt.Errorf("%w: %s", ErrReauthorizationRequired, targetResource)
		}
		if deleteErr := authStore.DeleteCredentialIfCurrent(ctx, ident, *cred); deleteErr != nil {
			return "", fmt.Errorf("delete credential missing approved resource: %w", deleteErr)
		}
		return "", ErrNotLoggedIn
	}
	// Keep the replacement access token usable for every approved audience so
	// callers for another purpose can share this refresh result safely.
	refreshed, err := m.refresh(ctx, *cred, approvedResources)
	if err != nil && ctx.Err() == nil && retryRefresh(err) {
		// A response lost after server-side token rotation surfaces here as a
		// transient error, and on the next attempt as invalid_grant. One
		// immediate retry recovers both through the server's rotation replay
		// window instead of forcing a new login.
		refreshed, err = m.refresh(ctx, *cred, approvedResources)
	}
	if err != nil {
		if NeedsLogin(err) {
			if deleteErr := authStore.DeleteCredentialIfCurrent(ctx, ident, *cred); deleteErr != nil {
				return "", fmt.Errorf("delete rejected OAuth credential: %w", deleteErr)
			}
		}
		return "", err
	}
	if err := authStore.ReplaceCredential(ctx, ident, *cred, refreshed); err != nil {
		return "", err
	}
	return refreshed.AccessToken, nil
}

func retryRefresh(err error) bool {
	if errors.Is(err, ErrReauthorizationRequired) {
		return false
	}
	rejection, ok := errors.AsType[*oauth2.RetrieveError](err)
	return !ok || rejection == nil || rejection.Response == nil || rejection.Response.StatusCode != http.StatusTooManyRequests
}

func (m *Manager) requireStore() (*store.Store, error) {
	if m == nil || m.Store == nil {
		return nil, ErrStoreNotConfigured
	}
	return m.Store, nil
}

func (m *Manager) discover(ctx context.Context) (metadata, error) {
	if cached, ok := m.cachedMetadata(false); ok {
		return cached, nil
	}
	value, err, _ := m.discovers.Do(m.serverURL(), func() (any, error) {
		if cached, ok := m.cachedMetadata(false); ok {
			return cached, nil
		}
		result, err := servercore.DiscoverOAuthMetadata[metadata](ctx, m.httpClient(), m.serverURL())
		if err == nil {
			m.storeMetadata(result)
			return result, nil
		}
		if errors.Is(err, servercore.ErrOAuthMetadataUnavailable) {
			if cached, ok := m.cachedMetadata(true); ok {
				return cached, nil
			}
		}
		return metadata{}, err
	})
	if err != nil {
		return metadata{}, err
	}
	return value.(metadata), nil
}

func (m *Manager) cachedMetadata(allowStale bool) (metadata, bool) {
	m.metaMu.Lock()
	defer m.metaMu.Unlock()
	if m.metaCache == nil {
		return metadata{}, false
	}
	if !allowStale && m.now().Sub(m.metaAt) > oidcMetadataTTL {
		return metadata{}, false
	}
	return *m.metaCache, true
}

func (m *Manager) storeMetadata(meta metadata) {
	m.metaMu.Lock()
	defer m.metaMu.Unlock()
	copy := meta
	m.metaCache = &copy
	m.metaAt = m.now()
}

func (m *Manager) now() time.Time {
	if m != nil && m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) registerClient(ctx context.Context, endpoint string) (string, error) {
	type registrationResponse struct {
		ClientID string `json:"client_id"`
	}
	result, err := servercore.RegisterOAuthClient[registrationResponse](ctx, m.httpClient(), endpoint, servercore.OAuthClientRegistration{
		ClientName:              "life-ustc-onebot",
		TokenEndpointAuthMethod: "none",
		GrantTypes:              []string{"urn:ietf:params:oauth:grant-type:device_code", "refresh_token"},
		Scope:                   oauthScope,
	})
	if err != nil {
		return "", err
	}
	if result.ClientID == "" {
		return "", errors.New("client registration response missing client_id")
	}
	return result.ClientID, nil
}

type contextBoundTransport struct {
	base http.RoundTripper
	ctx  context.Context
}

func (t *contextBoundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req.WithContext(t.ctx))
}

func contextBoundHTTPClient(ctx context.Context, client *http.Client) *http.Client {
	return &http.Client{
		Timeout:   client.Timeout,
		Transport: &contextBoundTransport{base: client.Transport, ctx: ctx},
	}
}

func (m *Manager) oidcContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, contextBoundHTTPClient(ctx, m.httpClient()))
}

func (m *Manager) expectedIssuer(meta metadata) string {
	if iss := strings.TrimSpace(meta.Issuer); iss != "" {
		return strings.TrimRight(iss, "/")
	}
	return m.serverURL()
}

func (m *Manager) mapPollError(ctx context.Context, ident store.Identity, session store.LoginSession, err error, notify bool) (PollResult, error) {
	status, err := servercore.ClassifyOAuthDevicePollError(err)
	switch status {
	case servercore.OAuthDevicePollPending:
		return PollResult{Pending: true, Message: "请在授权页确认登录，系统会自动检查结果。"}, nil
	case servercore.OAuthDevicePollSlowDown:
		return PollResult{SlowDown: true, Message: "系统会稍后再查登录结果，无需重复发送。"}, nil
	case servercore.OAuthDevicePollExpired:
		return m.finishLogin(ctx, ident, session, store.LoginStatusExpired, nil, expiredCodeMessage, notify)
	case servercore.OAuthDevicePollInvalid:
		return m.finishLogin(ctx, ident, session, store.LoginStatusInvalid, nil, "登录已失效。发「登录」重新授权。", notify)
	case servercore.OAuthDevicePollDenied:
		return m.finishLogin(ctx, ident, session, store.LoginStatusDenied, nil, "登录已取消。需要时可再发「登录」。", notify)
	default:
		return PollResult{}, err
	}
}

func (m *Manager) mapRefreshError(err error) error {
	if rejected, ok := errors.AsType[*oauth2.RetrieveError](err); ok && rejected != nil {
		// A transient response can carry the same code as a rejected grant.
		if response := rejected.Response; response != nil &&
			(response.StatusCode == http.StatusBadRequest || response.StatusCode == http.StatusUnauthorized) {
			switch rejected.ErrorCode {
			case "invalid_grant":
				return ErrNotLoggedIn
			case "invalid_target", "invalid_scope", "unauthorized_client":
				return fmt.Errorf("%w: %s", ErrReauthorizationRequired, rejected.ErrorCode)
			}
		}
		return servercore.RedactOAuthRejection(err)
	}
	if strings.Contains(err.Error(), "read failed") {
		return fmt.Errorf("refresh response read failed: %w", err)
	}
	return err
}

func (m *Manager) resource(meta metadata) string {
	if issuer := strings.TrimSpace(meta.Issuer); issuer != "" {
		return strings.TrimRight(issuer, "/")
	}
	return m.serverURL()
}

func (m *Manager) resources(meta metadata) []string {
	return splitResources(strings.Join([]string{m.resource(meta), m.mcpResource()}, " "))
}

func (m *Manager) mcpResource() string {
	return m.serverURL() + "/api/mcp"
}

func (m *Manager) serverURL() string {
	return textutil.TrimTrailingSlash(m.Server)
}

func (m *Manager) httpClient() *http.Client {
	if m.HTTPClient != nil {
		return m.HTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}
