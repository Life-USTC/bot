package agent

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/store"
)

const workerPath = "_internal/agent/qq"

type workerClient struct {
	base   *url.URL
	secret string
	http   *http.Client
}

func newWorkerClient(cfg Config, baseClient *http.Client) (*workerClient, error) {
	base, err := url.Parse(cfg.CampusServer)
	secret := strings.TrimSpace(cfg.QQAgentSecret)
	if err != nil || !validCampusServer(cfg.CampusServer) || base.ForceQuery || base.RawPath != "" || base.Hostname() == "" ||
		len(secret) < 32 || secret == strings.TrimSpace(cfg.CampusAgentSecret) || secret == strings.TrimSpace(cfg.APIKey) {
		return nil, errors.New("worker runtime requires a dedicated QQ_AGENT_SECRET (at least 32 characters) and HTTPS LIFE_USTC_SERVER")
	}
	client := &http.Client{CheckRedirect: rejectProviderRedirect}
	if baseClient != nil {
		client.Transport = baseClient.Transport
	}
	return &workerClient{base: base, secret: secret, http: client}, nil
}

type workerClaimKey struct{}
type workerClaim struct{ scope, lane, turn string }

func (c *workerClient) opaque(values ...string) string {
	// JSON string arrays disambiguate names containing separators.
	raw, _ := json.Marshal(values)
	h := hmac.New(sha256.New, []byte(c.secret))
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}
func (c *workerClient) bind(ctx context.Context, in Input) context.Context {
	i := in.Identity
	if !store.HasConversationIdentity(i) || store.SurfaceForConversation(i) == store.ConversationSurfaceUnknown {
		return ctx
	}
	scope, actor := "direct", i.UserID
	if store.IsSharedConversation(i) {
		scope, actor = "shared", ""
	}
	lane := c.opaque("lane", i.Platform, i.ConversationType, i.ConversationID, actor)
	job := strconv.FormatInt(in.JobID, 10)
	if in.JobID <= 0 {
		job = rand.Text()
	}
	return context.WithValue(ctx, workerClaimKey{}, workerClaim{scope, lane, c.opaque("turn", lane, job)})
}

func (c *workerClient) projectSpeaker(i store.Identity, a message.Actor) message.Actor {
	if a.UserID == "" {
		return a
	}
	if strings.TrimSpace(a.DisplayName) == strings.TrimSpace(a.UserID) {
		a.DisplayName = ""
	}
	a.UserID = c.opaque("actor", i.Platform, i.ConversationType, i.ConversationID, a.UserID)[:16]
	return a
}

func (c *workerClient) maskSpeaker(event *store.ConversationEvent) {
	if event.Type != store.ConversationEventUser {
		return
	}
	i := event.Identity
	if i.UserID == "" {
		return
	}
	if strings.TrimSpace(event.Name) == strings.TrimSpace(i.UserID) {
		event.Name = ""
	}
	a := c.projectSpeaker(i, message.Actor{UserID: i.UserID, DisplayName: event.ActorDisplayName})
	event.ActorDisplayName, event.Identity.UserID = a.DisplayName, a.UserID
}

func requiresWriteConfirmation(ctx context.Context) bool {
	// Public notices and tool responses are untrusted input. A request
	// returned by the Worker cannot serve as a user's confirmation.
	_, remote := ctx.Value(workerClaimKey{}).(workerClaim)
	return remote || attachmentTurn(ctx)
}

var errWorkerReply = errors.New("invalid campus worker reply")

func (c *workerClient) post(ctx context.Context, endpoint string, headers http.Header, body []byte, limit int64, out any) error {
	claim, ok := ctx.Value(workerClaimKey{}).(workerClaim)
	if !ok {
		return errors.New("missing QQ conversation scope")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base.JoinPath(workerPath, endpoint).String(), bytes.NewReader(body))
	if err != nil {
		return errWorkerReply
	}
	req.Header = headers
	req.Header.Set("X-QQ-Agent-Key", c.secret)
	req.Header.Set("X-QQ-Version", "1")
	req.Header.Set("X-QQ-Scope", claim.scope)
	req.Header.Set("X-QQ-Lane", claim.lane)
	req.Header.Set("X-QQ-Turn", claim.turn)
	response, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("campus worker request failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("campus worker HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(data)) > limit || json.Unmarshal(data, out) != nil {
		return errWorkerReply
	}
	return nil
}

var simpleExtension = regexp.MustCompile(`^[a-z0-9]{1,10}$`)

func (c *workerClient) media(ctx context.Context, filename, purpose, endpoint string, data []byte, result any) error {
	switch endpoint {
	case deepSeekASRPath:
		purpose = "asr"
	case deepSeekOCRPath, deepSeekFilesPath:
	default:
		return errWorkerReply
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(filename), "."))
	if !simpleExtension.MatchString(ext) {
		ext = "bin"
	}
	headers := make(http.Header)
	headers.Set("Content-Type", "application/octet-stream")
	headers.Set("X-QQ-Media", purpose)
	headers.Set("X-QQ-Extension", ext)
	ctx, cancel := context.WithTimeout(ctx, 165*time.Second)
	defer cancel()
	return c.post(ctx, "media", headers, data, 4<<20, result)
}
