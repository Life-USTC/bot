package napcat

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// ChannelStatus distinguishes the transport Bot can use from QQ login status,
// which is reported by the upstream OneBot implementation.
type ChannelStatus struct {
	ReverseConnected bool   `json:"reverse_connected"`
	HTTPConfigured   bool   `json:"http_configured"`
	Login            string `json:"login"`
}

type channelObservation struct {
	connection *websocket.Conn
	status     ChannelStatus
}

func (s ChannelStatus) Available() bool {
	return (s.ReverseConnected || s.HTTPConfigured) && s.Login != "offline"
}

func (b *Bridge) ChannelStatus() ChannelStatus {
	conn, connected := b.statusConnection()
	status := ChannelStatus{
		ReverseConnected: connected,
		HTTPConfigured:   strings.TrimSpace(b.APIURL) != "",
		Login:            "unknown",
	}
	if observed := b.readiness.Load(); observed != nil && observed.connection == conn {
		status.Login = observed.status.Login
	}
	return status
}

func (b *Bridge) statusConnection() (*websocket.Conn, bool) {
	b.reverseMu.Lock()
	defer b.reverseMu.Unlock()
	return b.reverseConn, len(b.reverseConns) > 0
}

func (b *Bridge) MonitorStatus(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		b.probeStatus(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (b *Bridge) probeStatus(ctx context.Context) {
	conn, _ := b.statusConnection()
	status := b.ChannelStatus()
	if status.ReverseConnected || status.HTTPConfigured {
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		response, err := b.callNapCatAction(probeCtx, "get_status", map[string]any{})
		cancel()
		if ctx.Err() != nil {
			return
		}
		var data struct {
			Online *bool `json:"online"`
		}
		if err == nil && json.Unmarshal(response.Data, &data) == nil && data.Online != nil {
			status.Login = "offline"
			if *data.Online {
				status.Login = "online"
			}
		}
	}
	// Discard a result from a reverse connection that was replaced during the probe.
	if current, _ := b.statusConnection(); current != conn {
		return
	}
	b.Activity.Record(time.Now(), "napcat", "", "channel_sample", status.Login)
	if !status.Available() {
		b.Activity.Record(time.Now(), "napcat", "", "channel_unavailable", "")
	}
	if previous := b.readiness.Swap(&channelObservation{connection: conn, status: status}); previous == nil || previous.status != status {
		b.logf("onebot channel status: available=%t reverse_connected=%t http_configured=%t login=%s",
			status.Available(), status.ReverseConnected, status.HTTPConfigured, status.Login)
	}
}
