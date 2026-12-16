package notify

import (
	"context"
	"fmt"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/message"
)

const heartbeatFreshness = 10 * time.Minute

// Anchor the six-hour schedule to Beijing midnight. time.Truncate would
// align it to UTC. Only the current slot can be recovered after a restart.
func (p *RecurringPoller) enqueueAdminHeartbeat(ctx context.Context, now time.Time) {
	if len(p.HeartbeatAdmins) == 0 {
		return
	}
	local := now.In(lifedata.ChinaLocation())
	slot := time.Date(local.Year(), local.Month(), local.Day(), local.Hour()/6*6, 0, 0, 0, local.Location())
	expires := slot.Add(heartbeatFreshness)
	if !now.Before(expires) || slot.Equal(p.lastHeartbeat) {
		return
	}

	const layout = "2006-01-02 15:04"
	text := fmt.Sprintf("Life@USTC Bot 心跳\n本次心跳 %s\n下次心跳 %s\n以上均为北京时间",
		slot.Format(layout), slot.Add(6*time.Hour).Format(layout))
	complete := true
	for _, user := range p.HeartbeatAdmins {
		_, _, err := p.Store.Enqueue(ctx, message.Outbound{
			Kind: "admin.heartbeat", TextPolicy: message.TextPolicyImageOnly,
			Target:    message.Conversation{Platform: "napcat", Type: "private", ID: user},
			Content:   message.Content{Parts: []message.ContentPart{{Text: text}}},
			DedupeKey: fmt.Sprintf("admin.heartbeat:napcat:private:%s:%d", user, slot.Unix()),
			ExpiresAt: expires,
		})
		if err != nil {
			complete = false
			if p.Logger != nil {
				p.Logger.Printf("enqueue admin heartbeat failed: %v", err)
			}
		}
	}
	// The outbox key handles restarts and partial failures. Avoid repeating
	// successful database work on every 30-second poll.
	if complete {
		p.lastHeartbeat = slot
	}
}
