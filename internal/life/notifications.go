package life

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/Life-USTC/client-core/server/openapi"
)

// A campus notification keeps its original inbox ID. SourceID identifies
// the underlying reminder when switching from the individual legacy APIs.
type WorkspaceNotification struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	Href        string     `json:"href"`
	SourceID    string     `json:"sourceId"`
	YoungID     string     `json:"youngId"`
	OrganizerID string     `json:"organizerId"`
	Location    string     `json:"location"`
	RoomCode    string     `json:"roomCode"`
	StartsAt    *time.Time `json:"startsAt"`
	EndsAt      *time.Time `json:"endsAt"`
	CreatedAt   time.Time  `json:"createdAt"`
	ReadAt      *time.Time `json:"readAt"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	CoveredAt   *time.Time `json:"coveredAt"`
}

type WorkspaceNotificationPage struct {
	Data       []WorkspaceNotification `json:"data"`
	Pagination YoungEventPagination    `json:"pagination"`
}

// ListWorkspaceNotifications reads the same pages as the signed-in inbox.
// Delivery also includes covered countdowns for readers who opted out of changes.
func (c *Client) ListWorkspaceNotifications(ctx context.Context, token string, page, size int, unread, delivery bool) (WorkspaceNotificationPage, error) {
	var result WorkspaceNotificationPage
	if page < 1 || page > 100000 || size < 1 || size > 100 {
		return result, errors.New("invalid notification page")
	}
	params := openapi.GetApiWorkspaceNotificationsParams{Page: int64Ptr(int64(page)), PageSize: int64Ptr(int64(size))}
	if delivery {
		enabled := openapi.GetApiWorkspaceNotificationsParamsDeliveryTrue
		params.Delivery = &enabled
	} else if unread {
		enabled := openapi.GetApiWorkspaceNotificationsParamsUnreadTrue
		params.Unread = &enabled
	}
	resp, err := c.Typed(ctx, token).GetApiWorkspaceNotifications(ctx, &params)
	if _, err = typedJSONWithStage[openapi.WorkspaceNotificationListSchema](resp, err, "GetApiWorkspaceNotifications", &result, requirePaginationCounts); err != nil {
		return WorkspaceNotificationPage{}, err
	}
	p := result.Pagination
	if result.Data == nil || p.Page != page || p.PageSize != size || p.Total < 0 || p.TotalPages != max(1, (p.Total+size-1)/size) || len(result.Data) != min(size, max(0, p.Total-(page-1)*size)) {
		return WorkspaceNotificationPage{}, errors.New("incomplete notification page")
	}
	for _, item := range result.Data {
		if strings.TrimSpace(item.ID) == "" || item.CreatedAt.IsZero() || item.Kind == "" || ((unread || delivery) && item.ReadAt != nil) {
			return WorkspaceNotificationPage{}, errors.New("invalid notification record")
		}
	}
	return result, nil
}

// Reconcile an outbox only after reading the whole delivery window. A
// changing or partial pagination result must never revoke a pending reminder.
func (c *Client) DeliveryNotifications(ctx context.Context, token string) ([]WorkspaceNotification, error) {
	const size = 100
	var notices []WorkspaceNotification
	seen := make(map[string]bool)
	total := -1
	for page := 1; ; page++ {
		result, err := c.ListWorkspaceNotifications(ctx, token, page, size, true, true)
		if err != nil {
			return nil, err
		}
		if total >= 0 && total != result.Pagination.Total {
			return nil, errors.New("notification count changed during pagination")
		}
		total = result.Pagination.Total
		for _, item := range result.Data {
			if seen[item.ID] {
				return nil, errors.New("notification page shifted during pagination")
			}
			seen[item.ID] = true
			notices = append(notices, item)
		}
		if page >= result.Pagination.TotalPages {
			return notices, nil
		}
	}
}

// A successful write must acknowledge the exact ID requested. The caller
// cannot infer read state from HTTP 200 or an empty generated model.
func (c *Client) MarkWorkspaceNotificationRead(ctx context.Context, token, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("notification id is required")
	}
	resp, err := c.Typed(ctx, token).PostApiWorkspaceNotificationsIdRead(ctx, id)
	var result openapi.WorkspaceNotificationReadSchema
	if err = typedJSON[openapi.WorkspaceNotificationReadSchema](resp, err, "PostApiWorkspaceNotificationsIdRead", &result); err != nil {
		return err
	}
	return verifyNotificationReceipt(id, result.Id, result.Success)
}

var ErrNotificationReadUnconfirmed = errors.New("notification read receipt is unconfirmed")

func verifyNotificationReceipt(want, got string, success bool) error {
	if !success || got != want {
		return ErrNotificationReadUnconfirmed
	}
	return nil
}

// Never turn a notification path into an off-site link.
func (c *Client) NotificationURL(href string) string {
	ref, err := url.Parse(href)
	if err != nil || ref.IsAbs() || ref.Host != "" || strings.ContainsAny(ref.Path, "\\\r\n") ||
		(!strings.HasPrefix(ref.Path, "/catalog/") && !strings.HasPrefix(ref.Path, "/workspace/")) {
		return c.server + "/workspace/notifications"
	}
	return c.server + ref.String()
}
