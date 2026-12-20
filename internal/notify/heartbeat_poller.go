package notify

import (
	"context"
	"log"
	"time"

	"github.com/Life-USTC/Bot/internal/store"
)

// HeartbeatPoller probes the admin delivery route independently of user notifications.
type HeartbeatPoller struct {
	Store           *store.Store
	Interval        time.Duration
	Now             func() time.Time
	Logger          *log.Logger
	HeartbeatAdmins []string
	lastHeartbeat   time.Time
}

func (p *HeartbeatPoller) Run(ctx context.Context) {
	if p.Store == nil || len(p.HeartbeatAdmins) == 0 {
		return
	}
	interval := p.Interval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	p.tick(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.tick(ctx)
		}
	}
}

func (p *HeartbeatPoller) tick(ctx context.Context) {
	if p.Store == nil || len(p.HeartbeatAdmins) == 0 {
		return
	}
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	p.enqueueAdminHeartbeat(ctx, now)
}
