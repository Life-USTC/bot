package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

const testMessage = "能再给我发一下日历的链接吗"

var (
	httpURLPattern  = regexp.MustCompile(`https?://[^\s]+`)
	userCodePattern = regexp.MustCompile(`验证码：([A-Z0-9-]+)`)
)

type options struct {
	botBinary      string
	server         string
	runDir         string
	renderEndpoint string
}

func main() {
	var opts options
	flag.StringVar(&opts.botBinary, "bot", "", "path to the Bot binary")
	flag.StringVar(&opts.server, "server", "http://localhost:3100", "local Life@USTC server origin")
	flag.StringVar(&opts.runDir, "run-dir", "", "directory for Bot state and logs")
	flag.Parse()
	if err := run(opts); err != nil {
		fmt.Fprintln(os.Stderr, "dev E2E failed:", err)
		os.Exit(1)
	}
}

func run(opts options) error {
	if strings.TrimSpace(opts.botBinary) == "" {
		return errors.New("-bot is required")
	}
	serverURL, err := url.Parse(strings.TrimRight(opts.server, "/"))
	if err != nil || serverURL.Scheme == "" || serverURL.Host == "" {
		return fmt.Errorf("invalid -server value %q", opts.server)
	}
	if !isLoopbackHost(serverURL.Hostname()) {
		return fmt.Errorf("-server must use a local loopback host, got %q", serverURL.Hostname())
	}
	if opts.runDir == "" {
		return errors.New("-run-dir is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()

	renderer := newRenderHarness()
	defer renderer.server.Close()
	opts.renderEndpoint = renderer.server.URL
	napcat, err := newNapCatHarness()
	if err != nil {
		return err
	}
	napcat.renderer = renderer
	bot, err := startBot(ctx, opts, napcat.Address())
	if err != nil {
		return err
	}
	defer bot.Stop()
	conn, err := napcat.WaitForConnection(ctx, bot)
	if err != nil {
		return fmt.Errorf("wait for Bot NapCat connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if err := conn.WriteJSON(privateMessageEvent(testMessage)); err != nil {
		return fmt.Errorf("send user message: %w", err)
	}
	loginReply, err := napcat.WaitForPrivateText(ctx, conn, func(text string) bool { return text != "" })
	if err != nil {
		return fmt.Errorf("wait for login instructions: %w", err)
	}
	verificationURL, userCode, err := loginDetails(loginReply)
	if err != nil {
		return err
	}
	fmt.Println("  received resumable device-login instructions")
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	if err := approveDeviceLogin(ctx, client, serverURL, verificationURL, userCode); err != nil {
		return fmt.Errorf("approve local device login: %w", err)
	}
	fmt.Println("  approved the device grant as the seeded dev user")

	calendarReply, err := napcat.WaitForPrivateText(ctx, conn, func(text string) bool {
		// An independent login confirmation can precede the requested link.
		return text != "" && !strings.Contains(text, "登录完成。")
	})
	if err != nil {
		return fmt.Errorf("wait for resumed calendar-link response: %w", err)
	}
	if strings.Contains(strings.ToLower(calendarReply), "caldav") {
		return errors.New("calendar reply still exposes the obsolete CalDAV wording")
	}
	for _, required := range []string{"日历订阅链接：", "iCalendar", "通过 URL", "自动更新", "请勿公开"} {
		if !strings.Contains(calendarReply, required) {
			return fmt.Errorf("calendar reply is missing %q", required)
		}
	}
	calendarURL, err := calendarLink(calendarReply)
	if err != nil {
		return err
	}
	if err := verifyCalendarFeed(ctx, serverURL, calendarURL); err != nil {
		return err
	}
	fmt.Println("  original request resumed without another user command")
	fmt.Println("  private iCalendar URL was delivered and returned a valid VCALENDAR feed")

	if err := napcat.verifyReminderCommands(ctx, conn, life.NewClient(serverURL.String(), client)); err != nil {
		return err
	}
	fmt.Println("  web session verified private reminders and QQ-only mute")

	if err := conn.WriteJSON(groupMessageEvent(2001, "今天校车好挤")); err != nil {
		return fmt.Errorf("send ambient group message: %w", err)
	}
	if err := conn.WriteJSON(groupMessageEvent(2002, "课表")); err != nil {
		return fmt.Errorf("send unaddressed private group command: %w", err)
	}
	if err := conn.WriteJSON(groupMessageEvent(2003, "校车 西区 高新区")); err != nil {
		return fmt.Errorf("send public group query: %w", err)
	}
	publicReply, err := napcat.waitForActionMessage(ctx, conn, "send_group_msg", true, func(message napCatMessage) bool {
		return strings.TrimSpace(message.Text) != ""
	})
	if err != nil {
		return fmt.Errorf("wait for public group response: %w", err)
	}
	if publicReply.ReplyTo != "2003" {
		return fmt.Errorf("unexpected group reply to %q, want public query 2003", publicReply.ReplyTo)
	}
	// The service date and semester appear between the title and route.
	if !strings.Contains(publicReply.Text, "校车 · ") || !strings.Contains(publicReply.Text, "西区 → 高新区") {
		return errors.New("public reply is missing the requested shuttle route")
	}
	if err := conn.WriteJSON(groupMessageEvent(2004, "[CQ:at,qq=10000] 课表")); err != nil {
		return fmt.Errorf("send addressed private group command: %w", err)
	}
	privateRedirect, err := napcat.waitForActionMessage(ctx, conn, "send_group_msg", false, func(message napCatMessage) bool {
		return strings.TrimSpace(message.Text) != ""
	})
	if err != nil {
		return fmt.Errorf("wait for private-chat redirect: %w", err)
	}
	if privateRedirect.ReplyTo != "2004" {
		return fmt.Errorf("private-chat redirect replied to %q, want 2004", privateRedirect.ReplyTo)
	}
	if !strings.Contains(privateRedirect.Text, "此功能只能在私聊使用") {
		return errors.New("addressed private command did not redirect to private chat")
	}
	if err := napcat.waitForQuietGroup(conn); err != nil {
		return fmt.Errorf("check for unexpected group output: %w", err)
	}
	fmt.Println("  ambient and unaddressed private requests were ignored; explicit public query and addressed private redirect succeeded")
	return nil
}

// Exercise the OAuth client via NapCat, then read the same rules using
// the web session that approved the device. No private token leaves the Bot.
func (h *napCatHarness) verifyReminderCommands(ctx context.Context, conn *websocket.Conn, web *life.Client) error {
	eventID := int64(1100)
	send := func(command, expected string, card bool) error {
		eventID++
		event := privateMessageEvent(command)
		event["message_id"] = eventID
		if err := conn.WriteJSON(event); err != nil {
			return err
		}
		got, err := h.waitForActionMessage(ctx, conn, "send_private_msg", card, func(m napCatMessage) bool { return m.Text != "" })
		if err != nil {
			return fmt.Errorf("private reminder command %q: %w", command, err)
		}
		if !strings.Contains(got.Text, expected) {
			return fmt.Errorf("private reminder command %q missing %q", command, expected)
		}
		return nil
	}
	if err := send("开高新天气提醒 7:30", "07:30", false); err != nil {
		return err
	}
	if err := send("开本部降雨提醒", "降雨提醒", false); err != nil {
		return err
	}
	if err := send("每天9点提醒我喝水", "喝水", true); err != nil {
		return err
	}
	const expression = "30 8,17 * * MON-FRI"
	if err := send("cron "+expression+" 实验记录", "Cron "+expression, true); err != nil {
		return err
	}
	if err := send("开周期提醒", "QQ 周期提醒", false); err != nil {
		return err
	}
	for _, muted := range []bool{false, true} {
		if muted {
			if err := send("通知 关", "站内提醒和周期规则保留", false); err != nil {
				return err
			}
		}
		prefs, err := web.QQPreference(ctx, "")
		if err != nil {
			return fmt.Errorf("web QQ preferences: %w", err)
		}
		if slices.Contains(prefs.Categories, "recurring") == muted || (muted && len(prefs.Categories) != 0) {
			return errors.New("web QQ categories disagree with private command")
		}
		w, err := web.WeatherReminders(ctx, "")
		if err != nil {
			return fmt.Errorf("web weather rules: %w", err)
		}
		if !w.DailyEnabled || !w.RainEnabled || w.DailyTime != "07:30" || w.DailyCampus != "ustc-gaoxin" || w.RainCampus != "ustc-main" || w.RainQQ == muted || w.DailyQQ == muted {
			return errors.New("web weather rules disagree with private command")
		}
		rules, err := web.PersonalReminders(ctx, "")
		if err != nil {
			return fmt.Errorf("web personal reminders: %w", err)
		}
		if !slices.ContainsFunc(rules, func(r life.Reminder) bool {
			return r.Text == "喝水" && r.TimeOfDay == "09:00" && r.Frequency == "daily" && !r.Paused && r.NextAt != nil
		}) {
			return errors.New("active daily reminder missing in web session")
		}
		idx := slices.IndexFunc(rules, func(r life.Reminder) bool {
			return r.Text == "实验记录" && r.Frequency == "cron" && r.CronExpression != nil && *r.CronExpression == expression && r.TimeOfDay == "08:30" && !r.Paused && r.NextAt != nil
		})
		if idx < 0 {
			return errors.New("active multi-time cron reminder missing in web session")
		}
		if muted {
			rule := rules[idx]
			updated := "*/20 9-16 * * 1-5"
			rule.CronExpression = &updated
			if _, err := web.SavePersonalReminder(ctx, "", rule, uuid.Nil); err != nil {
				return fmt.Errorf("edit cron from web: %w", err)
			}
			if err := send("周期提醒", "Cron "+updated, true); err != nil {
				return err
			}
		}
	}
	if err := send("天气提醒", "仅站内", false); err != nil {
		return err
	}
	// Change just the web rule. A subsequent QQ read must reflect it.
	prefs, err := web.WeatherReminders(ctx, "")
	if err != nil {
		return err
	}
	prefs.DailyTime = "08:10"
	if _, err := web.SaveWeatherReminders(ctx, "", prefs); err != nil {
		return fmt.Errorf("change web weather time: %w", err)
	}
	return send("天气提醒", "08:10", false)
}

type botProcess struct {
	cmd     *exec.Cmd
	done    chan struct{}
	waitMu  sync.Mutex
	waitErr error
}

func startBot(ctx context.Context, opts options, napcatAddress string) (*botProcess, error) {
	logPath := filepath.Join(opts.runDir, "bot.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, fmt.Errorf("create Bot log: %w", err)
	}
	cmd := exec.CommandContext(ctx, opts.botBinary)
	cmd.Env = environmentWith(map[string]string{
		"LIFE_USTC_SERVER":           strings.TrimRight(opts.server, "/"),
		"BOT_DB_PATH":                filepath.Join(opts.runDir, "bot.db"),
		"BOT_RENDER_ENDPOINT":        opts.renderEndpoint,
		"BOT_BUILD_VERSION":          "dev-e2e",
		"BOT_HEALTH_ADDR":            "127.0.0.1:0",
		"BOT_ENABLE_NAPCAT_BRIDGE":   "true",
		"NAPCAT_WS_URL":              "",
		"NAPCAT_REVERSE_ADDR":        napcatAddress,
		"NAPCAT_REVERSE_PATH":        "/ws",
		"NAPCAT_API_URL":             "",
		"NAPCAT_ACCESS_TOKEN":        "",
		"BOT_ENABLE_QQ_BOT":          "false",
		"BOT_ENABLE_QQ_BOT_GATEWAY":  "false",
		"BOT_ENABLE_QQ_BOT_WEBHOOK":  "false",
		"BOT_ENABLE_AGENT":           "false",
		"BOT_ENABLE_ADMIN_HEARTBEAT": "false",
		"BOT_HTTP_TIMEOUT_SECONDS":   "10",
		// Keep every message on its own immediate job so e2e assertions stay
		// deterministic; the merge window is a production behavior.
		"BOT_CONVERSATION_MERGE_WINDOW_SECONDS": "0",
	})
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start Bot: %w", err)
	}
	process := &botProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		waitErr := cmd.Wait()
		_ = logFile.Close()
		process.waitMu.Lock()
		process.waitErr = waitErr
		process.waitMu.Unlock()
		close(process.done)
	}()
	return process, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func environmentWith(overrides map[string]string) []string {
	keys := make([]string, 0, len(overrides))
	for key := range overrides {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	environment := make([]string, 0, len(os.Environ())+len(overrides))
	for _, entry := range os.Environ() {
		key, _, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		if _, overridden := overrides[key]; !overridden {
			environment = append(environment, entry)
		}
	}
	for _, key := range keys {
		environment = append(environment, key+"="+overrides[key])
	}
	return environment
}

func (p *botProcess) WaitError() error {
	p.waitMu.Lock()
	defer p.waitMu.Unlock()
	return p.waitErr
}

func (p *botProcess) Stop() {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

type napCatHarness struct {
	renderer  *renderHarness
	address   string
	messageID atomic.Int64
}

func newNapCatHarness() (*napCatHarness, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("reserve NapCat reverse port: %w", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return nil, err
	}
	return &napCatHarness{address: address}, nil
}

func (h *napCatHarness) Address() string {
	return h.address
}

func (h *napCatHarness) WaitForConnection(ctx context.Context, bot *botProcess) (*websocket.Conn, error) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	endpoint := "ws://" + h.address + "/ws"
	for {
		conn, _, err := websocket.DefaultDialer.DialContext(ctx, endpoint, nil)
		if err == nil {
			return conn, nil
		}
		select {
		case <-bot.done:
			if processErr := bot.WaitError(); processErr != nil {
				return nil, fmt.Errorf("bot stopped before accepting NapCat: %w", processErr)
			}
			return nil, errors.New("bot stopped before accepting NapCat")
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

type napCatAction struct {
	Action string                     `json:"action"`
	Params map[string]json.RawMessage `json:"params"`
	Echo   json.RawMessage            `json:"echo"`
}

type napCatMessage struct {
	Text    string
	ReplyTo string
	Images  []string
}

func (h *napCatHarness) WaitForPrivateText(ctx context.Context, conn *websocket.Conn, accept func(string) bool) (string, error) {
	message, err := h.waitForActionMessage(ctx, conn, "send_private_msg", false, func(message napCatMessage) bool {
		return accept(message.Text)
	})
	return message.Text, err
}

func (h *napCatHarness) waitForActionMessage(ctx context.Context, conn *websocket.Conn, action string, imageOnly bool, accept func(napCatMessage) bool) (napCatMessage, error) {
	for {
		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetReadDeadline(deadline)
		}
		var frame napCatAction
		if err := conn.ReadJSON(&frame); err != nil {
			return napCatMessage{}, err
		}
		if err := h.acknowledge(conn, frame); err != nil {
			return napCatMessage{}, err
		}
		if frame.Action != action {
			continue
		}
		message := decodeNapCatMessage(frame.Params["message"])
		hasText := strings.TrimSpace(message.Text) != ""
		hasImages := len(message.Images) != 0
		parts := []string{message.Text}
		for _, file := range message.Images {
			text, ok := h.renderer.lookup(file)
			if !ok {
				return napCatMessage{}, errors.New("outbound image was not produced by the render harness")
			}
			parts = append(parts, text)
		}
		// Match semantic content first. A separate login confirmation can
		// arrive while waiting for the resumed request's copyable link.
		message.Text = strings.TrimSpace(strings.Join(parts, "\n"))
		if !accept(message) {
			continue
		}
		if imageOnly && (hasText || !hasImages) {
			return napCatMessage{}, errors.New("host reply must contain images and no text")
		}
		if !imageOnly && (!hasText || hasImages) {
			return napCatMessage{}, errors.New("text reply must contain copyable text and no images")
		}
		return message, nil
	}
}

func (h *napCatHarness) waitForQuietGroup(conn *websocket.Conn) error {
	// Observe two more delivery polling intervals after the known replies.
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	for {
		var frame napCatAction
		if err := conn.ReadJSON(&frame); err != nil {
			var networkError net.Error
			if errors.As(err, &networkError) && networkError.Timeout() {
				return nil
			}
			return err
		}
		if err := h.acknowledge(conn, frame); err != nil {
			return err
		}
		if frame.Action == "send_group_msg" {
			return fmt.Errorf("unexpected group reply to message %q", decodeNapCatMessage(frame.Params["message"]).ReplyTo)
		}
	}
}

func (h *napCatHarness) acknowledge(conn *websocket.Conn, frame napCatAction) error {
	data := any([]any{})
	if frame.Action == "send_private_msg" || frame.Action == "send_group_msg" || frame.Action == "send_msg" {
		data = map[string]any{"message_id": h.messageID.Add(1)}
	}
	return conn.WriteJSON(map[string]any{
		"status": "ok", "retcode": 0, "data": data, "echo": frame.Echo,
	})
}

func decodeNapCatMessage(raw json.RawMessage) napCatMessage {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return napCatMessage{Text: text}
	}
	var segments []struct {
		Type string `json:"type"`
		Data struct {
			Text string `json:"text"`
			ID   string `json:"id"`
			File string `json:"file"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &segments) != nil {
		return napCatMessage{}
	}
	message := napCatMessage{}
	var builder strings.Builder
	for _, segment := range segments {
		switch segment.Type {
		case "reply":
			message.ReplyTo = strings.TrimSpace(segment.Data.ID)
		case "text":
			builder.WriteString(segment.Data.Text)
		case "image":
			message.Images = append(message.Images, segment.Data.File)
		}
	}
	message.Text = builder.String()
	return message
}

func privateMessageEvent(text string) map[string]any {
	return map[string]any{
		"time": time.Now().Unix(), "self_id": 10000, "post_type": "message",
		"message_type": "private", "sub_type": "friend", "message_id": 1001,
		"user_id": 42, "message": text, "raw_message": text, "font": 0,
		"sender": map[string]any{"user_id": 42, "nickname": "Dev User"},
	}
}

func groupMessageEvent(messageID int64, text string) map[string]any {
	return map[string]any{
		"time": time.Now().Unix(), "self_id": 10000, "post_type": "message",
		"message_type": "group", "sub_type": "normal", "message_id": messageID,
		"user_id": 42, "group_id": 100, "message": text, "raw_message": text, "font": 0,
		"sender": map[string]any{"user_id": 42, "nickname": "Dev User"},
	}
}

func loginDetails(reply string) (*url.URL, string, error) {
	var verificationURL *url.URL
	for _, candidate := range httpURLPattern.FindAllString(reply, -1) {
		parsed, err := url.Parse(strings.TrimRight(candidate, "。,.，)）"))
		if err == nil && parsed.Path == "/oauth/device" {
			verificationURL = parsed
			break
		}
	}
	match := userCodePattern.FindStringSubmatch(reply)
	if verificationURL == nil || len(match) != 2 {
		return nil, "", errors.New("login instructions are missing the device authorization URL or code")
	}
	return verificationURL, match[1], nil
}

func approveDeviceLogin(ctx context.Context, client *http.Client, serverURL, verificationURL *url.URL, userCode string) error {
	if verificationURL.Scheme != serverURL.Scheme || verificationURL.Host != serverURL.Host {
		return errors.New("device authorization URL does not belong to the local server")
	}
	callback := verificationURL.RequestURI()
	if _, err := postForm(ctx, client, serverURL.String()+"/account/sign-in", serverURL.String(), url.Values{
		"providerId": {"dev-debug"}, "callbackUrl": {callback},
	}); err != nil {
		return fmt.Errorf("debug sign-in: %w", err)
	}
	sessionRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL.String()+"/api/auth/get-session", nil)
	if err != nil {
		return err
	}
	sessionResponse, err := client.Do(sessionRequest)
	if err != nil {
		return err
	}
	sessionBody, readErr := io.ReadAll(io.LimitReader(sessionResponse.Body, 64<<10))
	_ = sessionResponse.Body.Close()
	if readErr != nil {
		return readErr
	}
	if sessionResponse.StatusCode != http.StatusOK || !strings.Contains(string(sessionBody), `"id"`) {
		return fmt.Errorf("debug session was not established: status=%d", sessionResponse.StatusCode)
	}
	approvalURL := serverURL.String() + "/oauth/device?/approve"
	result, err := postForm(ctx, client, approvalURL, serverURL.String(), url.Values{"userCode": {userCode}})
	if err != nil {
		return err
	}
	var actionResult struct {
		Type     string `json:"type"`
		Location string `json:"location"`
	}
	if json.Unmarshal(result.body, &actionResult) == nil && actionResult.Type == "redirect" {
		location, parseErr := url.Parse(actionResult.Location)
		if parseErr == nil && location.Query().Get("result") == "approved" {
			return nil
		}
	}
	response := result.response
	if response.Request == nil || response.Request.URL == nil {
		return errors.New("device approval response has no final URL")
	}
	if response.Request.URL.Query().Get("result") != "approved" {
		return fmt.Errorf("device approval ended at %s", response.Request.URL.Redacted())
	}
	return nil
}

type formResponse struct {
	response *http.Response
	body     []byte
}

func postForm(ctx context.Context, client *http.Client, endpoint, origin string, form url.Values) (formResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return formResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := client.Do(req)
	if err != nil {
		return formResponse{}, err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return formResponse{}, readErr
	}
	if closeErr != nil {
		return formResponse{}, closeErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return formResponse{}, fmt.Errorf("%s returned %s: %s", endpoint, resp.Status, strings.TrimSpace(string(body)))
	}
	return formResponse{response: resp, body: body}, nil
}

func calendarLink(reply string) (*url.URL, error) {
	for _, candidate := range httpURLPattern.FindAllString(reply, -1) {
		parsed, err := url.Parse(strings.TrimRight(candidate, "。,.，)）"))
		if err == nil && strings.HasSuffix(parsed.Path, ".ics") {
			return parsed, nil
		}
	}
	return nil, errors.New("calendar reply does not contain an iCalendar URL")
}

func verifyCalendarFeed(ctx context.Context, serverURL, calendarURL *url.URL) error {
	if calendarURL.Scheme != serverURL.Scheme || calendarURL.Host != serverURL.Host {
		return errors.New("iCalendar URL does not belong to the local server")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, calendarURL.String(), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("local iCalendar request failed before receiving a response")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("iCalendar feed returned %s", resp.Status)
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/calendar") {
		return fmt.Errorf("iCalendar feed content type = %q", resp.Header.Get("Content-Type"))
	}
	text := string(body)
	if !strings.Contains(text, "BEGIN:VCALENDAR") || !strings.Contains(text, "END:VCALENDAR") {
		return errors.New("iCalendar feed body is not a VCALENDAR document")
	}
	return nil
}

// renderHarness replaces only the rasterizer in the local OAuth E2E. Each
// semantic card receives a distinct valid PNG; actual OneBot output is checked
// against these bytes before its captured content is used for assertions.
type renderHarness struct {
	server *httptest.Server
	mu     sync.Mutex
	cards  map[string]string
	next   uint32
}

func newRenderHarness() *renderHarness {
	h := &renderHarness{cards: make(map[string]string)}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&body); err != nil {
			http.Error(w, "invalid renderer request", http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.next++
		img := image.NewRGBA(image.Rect(0, 0, 1, 1))
		img.SetRGBA(0, 0, color.RGBA{R: uint8(h.next), G: uint8(h.next >> 8), B: uint8(h.next >> 16), A: 255})
		var out bytes.Buffer
		if err := png.Encode(&out, img); err != nil {
			http.Error(w, "encode test image", http.StatusInternalServerError)
			return
		}
		h.cards["base64://"+base64.StdEncoding.EncodeToString(out.Bytes())] = strings.Join(renderStrings(body), "\n")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(out.Bytes())
	}))
	return h
}

func (h *renderHarness) lookup(file string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	text, ok := h.cards[file]
	return text, ok
}

func renderStrings(value any) []string {
	switch value := value.(type) {
	case string:
		return []string{value}
	case []any:
		var result []string
		for _, item := range value {
			result = append(result, renderStrings(item)...)
		}
		return result
	case map[string]any:
		var keys []string
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		var result []string
		for _, key := range keys {
			result = append(result, renderStrings(value[key])...)
		}
		return result
	default:
		return nil
	}
}
