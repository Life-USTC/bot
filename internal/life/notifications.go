package life

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/Life-USTC/client-core/server/openapi"
)

// A campus notification keeps its original inbox ID. SourceID identifies
// the underlying reminder when switching from the individual legacy APIs.
type WorkspaceNotification struct {
	Weather     []map[string]any `json:"weather,omitempty"`
	ID          string           `json:"id"`
	Kind        string           `json:"kind"`
	Title       string           `json:"title"`
	Body        string           `json:"body"`
	Href        string           `json:"href"`
	ExamJwID    string           `json:"examJwId"`
	SourceID    string           `json:"sourceId"`
	YoungID     string           `json:"youngId"`
	OrganizerID string           `json:"organizerId"`
	Location    string           `json:"location"`
	RoomCode    string           `json:"roomCode"`
	StartsAt    *time.Time       `json:"startsAt"`
	EndsAt      *time.Time       `json:"endsAt"`
	CreatedAt   time.Time        `json:"createdAt"`
	ReadAt      *time.Time       `json:"readAt"`
	ExpiresAt   *time.Time       `json:"expiresAt"`
	CoveredAt   *time.Time       `json:"coveredAt"`
}

type WorkspaceNotificationPage struct {
	Data       []WorkspaceNotification `json:"data"`
	Pagination YoungEventPagination    `json:"pagination"`
}

// ErrIncompleteNotificationPage distinguishes a malformed success response
// from a valid empty inbox, account errors, or a transport outage.
var ErrIncompleteNotificationPage = errors.New("incomplete inbox response")

// ListWorkspaceNotifications reads the same pages as the signed-in inbox.
func (c *Client) ListWorkspaceNotifications(ctx context.Context, token string, page, size int, unread bool) (WorkspaceNotificationPage, error) {
	var result WorkspaceNotificationPage
	if page < 1 || page > 100000 || size < 1 || size > 100 {
		return result, errors.New("invalid notification page")
	}
	params := openapi.GetApiWorkspaceNotificationsParams{Page: int64Ptr(int64(page)), PageSize: int64Ptr(int64(size))}
	if unread {
		enabled := openapi.GetApiWorkspaceNotificationsParamsUnreadTrue
		params.Unread = &enabled
	}
	resp, err := c.Typed(ctx, token).GetApiWorkspaceNotifications(ctx, &params)
	stage, err := typedJSONWithStage[openapi.WorkspaceNotificationListSchema](resp, err, "GetApiWorkspaceNotifications", &result, requirePaginationCounts)
	if err == nil {
		result, err = validateNotificationPage(result, page, size, unread)
		stage = ReadValidation
	}
	if err != nil {
		if stage == ReadDecode || stage == ReadProjection || stage == ReadValidation {
			err = errors.Join(ErrIncompleteNotificationPage, err)
		}
		return WorkspaceNotificationPage{}, err
	}
	return result, nil
}

func validateNotificationPage(result WorkspaceNotificationPage, page, size int, unread bool) (WorkspaceNotificationPage, error) {
	p := result.Pagination
	if result.Data == nil || p.Page != page || p.PageSize != size || p.Total < 0 || p.TotalPages != max(1, (p.Total+size-1)/size) || len(result.Data) != min(size, max(0, p.Total-(page-1)*size)) {
		return WorkspaceNotificationPage{}, errors.New("incomplete notification page")
	}
	for _, item := range result.Data {
		if strings.TrimSpace(item.ID) == "" || item.CreatedAt.IsZero() || item.Kind == "" || (unread && item.ReadAt != nil) {
			return WorkspaceNotificationPage{}, errors.New("invalid notification record")
		}
	}
	return result, nil
}

// QQDeliveries carries only actionable, authorized rows. A nil preference
// means the token does not grant access to the user's channel settings.
type QQDeliveries struct {
	Data           []WorkspaceNotification `json:"data"`
	Preference     *QQPreference           `json:"preference"`
	NextReminderAt *time.Time              `json:"nextReminderAt"`
}

type qqPage struct {
	QQDeliveries
	Pagination YoungEventPagination `json:"pagination"`
}

// The server evaluates both old source grants and unified grants. Reconcile
// queued messages only after every page agrees about settings and totals.
func (c *Client) DeliveryNotifications(ctx context.Context, token string, legacySince time.Time) (QQDeliveries, error) {
	const size = 100
	params := openapi.GetQQNotificationDeliveriesParams{PageSize: int64Ptr(size)}
	if !legacySince.IsZero() {
		params.LegacyChangesSince = &legacySince
	}
	var all QQDeliveries
	seen := make(map[string]bool)
	total := -1
	for page := 1; page <= 100000; page++ {
		params.Page = int64Ptr(int64(page))
		var result qqPage
		resp, err := c.Typed(ctx, token).GetQQNotificationDeliveries(ctx, &params, func(_ context.Context, req *http.Request) error {
			req.Header.Set("Accept", "application/vnd.life-ustc.qq-notifications+json")
			return nil
		})
		if _, err = typedJSONWithStage[openapi.QqWeatherDeliveryPage](resp, err, "GetQQNotificationDeliveries", &result, requirePaginationCounts, validateQQMetadata); err != nil {
			return QQDeliveries{}, err
		}
		if _, err = validateNotificationPage(WorkspaceNotificationPage{Data: result.Data, Pagination: result.Pagination}, page, size, true); err != nil {
			return QQDeliveries{}, err
		}
		if page == 1 {
			total = result.Pagination.Total
			all.Preference = result.Preference
			all.NextReminderAt = result.NextReminderAt
		} else if total != result.Pagination.Total || !reflect.DeepEqual(all.Preference, result.Preference) || !reflect.DeepEqual(all.NextReminderAt, result.NextReminderAt) {
			return QQDeliveries{}, errors.New("delivery window changed during pagination")
		}
		for _, n := range result.Data {
			if seen[n.ID] {
				return QQDeliveries{}, errors.New("notification page shifted during pagination")
			}
			seen[n.ID] = true
			all.Data = append(all.Data, n)
		}
		if page == result.Pagination.TotalPages {
			return all, nil
		}
	}
	return QQDeliveries{}, errors.New("incomplete delivery window")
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
	stage, err := typedJSONWithStage[openapi.WorkspaceNotificationReadSchema](resp, err, "PostApiWorkspaceNotificationsIdRead", &result)
	if err := writeResponseError(resp, stage, err, ErrNotificationReadUnconfirmed); err != nil {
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

func (c *Client) NotificationSettingsURL() string {
	return c.server + "/account/settings/preferences#notifications"
}

func (c *Client) NotificationURL(href string) string {
	return c.WebURL(href)
}

// WebURL resolves an allowed directory or workspace path against the configured Life site.
func (c *Client) WebURL(href string) string {
	ref, err := url.Parse(href)
	if err != nil || ref.IsAbs() || ref.Host != "" || strings.ContainsAny(ref.Path, "\\\r\n") ||
		(href != "/campus/map" && href != "/search?list=saved" && href != "/news?list=saved" && !strings.HasPrefix(ref.Path, "/catalog/") && !strings.HasPrefix(ref.Path, "/workspace/")) {
		return c.server + "/workspace/notifications"
	}
	return c.server + ref.String()
}
