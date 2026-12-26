package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/store"
)

// Explicit, single-turn opt-in. Never forward conversation history, account
// credentials, quoted messages or attachments to the public information agent.
func (s *Service) campusQuestion(in Input) (string, bool) {
	if s.campusSecret == "" || !store.IsDirectConversation(in.Identity) || in.ReplyContext != nil || in.HadAttachments || len(in.ImageURLs)+len(in.Media)+len(in.Forwarded) > 0 {
		return "", false
	}
	q, ok := strings.CutPrefix(strings.TrimSpace(in.Text), "校园问答 ")
	q = strings.TrimSpace(q)
	if s.remoteOnly && !ok {
		return strings.TrimSpace(in.Text), strings.TrimSpace(in.Text) != ""
	}
	return q, ok && q != ""
}

const unavailable = "校园问答暂时不可用，请稍后重试。"

func validCampusServer(endpoint string) bool {
	base, err := url.Parse(endpoint)
	return err == nil && base.Scheme == "https" && base.Host != "" && base.User == nil && base.RawQuery == "" && base.Fragment == ""
}
func (s *Service) askCampus(ctx context.Context, q string) string {
	base, err := url.Parse(s.campusServer)
	if err != nil || !validCampusServer(s.campusServer) {
		return unavailable
	}
	body, err := json.Marshal(map[string]string{"question": q})
	if err != nil || len(body) > 8192 {
		return unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.JoinPath("_internal/agent").String(), bytes.NewReader(body))
	if err != nil {
		return unavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Campus-Agent-Key", s.campusSecret)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if s.httpClient != nil {
		client.Transport = s.httpClient.Transport
	}
	res, err := client.Do(req)
	if err != nil {
		return unavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return unavailable
	}
	var result struct {
		Answer  string
		Sources []string
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 32769))
	if err != nil || len(raw) > 32768 || json.Unmarshal(raw, &result) != nil || strings.TrimSpace(result.Answer) == "" {
		return unavailable
	}
	text := result.Answer
	for _, path := range result.Sources {
		if strings.HasPrefix(path, "/news/") || strings.HasPrefix(path, "/catalog/young-events/") {
			text += "\n" + base.JoinPath(path).String()
		}
	}
	return text
}

// RemoteOnly keeps recognized commands on the deterministic command path.
func (s *Service) RemoteOnly() bool { return s != nil && s.remoteOnly }
