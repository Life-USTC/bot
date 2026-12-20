package life

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/retry"
	clientpagination "github.com/Life-USTC/client-core/pagination"
	"github.com/Life-USTC/client-core/server/openapi"
)

// Favorites only display the saved name. The web page owns the details.
type youngFavorite struct {
	Name string `json:"name"`
}

type YoungEventPagination struct {
	Page       int `json:"page"`
	PageSize   int `json:"pageSize"`
	Total      int `json:"total"`
	TotalPages int `json:"totalPages"`
}

func youngPageHasNext(page int, pagination YoungEventPagination, dataLen, pageSize int) bool {
	if dataLen == 0 {
		return false
	}
	if pagination.TotalPages > 0 {
		return page < pagination.TotalPages
	}
	if pagination.Total > 0 {
		return page*pageSize < pagination.Total
	}
	return dataLen >= pageSize
}

// Encode opaque IDs as one segment, including colons, literal plus and percent.
func (c *Client) youngDirectoryRecord(path, id string) string {
	id = strings.TrimSpace(id)
	if id == "" || id == "." || id == ".." {
		return ""
	}
	return strings.TrimRight(c.server, "/") + path + strings.ReplaceAll(url.QueryEscape(id), "+", "%20")
}

// YoungEventURL builds the public Life web link for an event.
func (c *Client) YoungEventURL(youngID string) string {
	return c.youngDirectoryRecord("/catalog/young-events/", youngID)
}

// YoungOrganizerURL builds the public Life web link for an organizer.
func (c *Client) YoungOrganizerURL(organizerID string) string {
	return c.youngDirectoryRecord("/catalog/young-organizers/", organizerID)
}

type YoungEventSubscription struct {
	Event *youngFavorite `json:"event,omitempty"`
}

type YoungEventSubscriptionPage struct {
	Data       []YoungEventSubscription `json:"data"`
	Pagination YoungEventPagination     `json:"pagination"`
}

func (c *Client) listYoungEventSubscriptions(ctx context.Context, token string, page, pageSize int) (YoungEventSubscriptionPage, error) {
	var out YoungEventSubscriptionPage
	resp, err := c.Typed(ctx, token).GetApiWorkspaceYoungEventSubscriptions(ctx, &openapi.GetApiWorkspaceYoungEventSubscriptionsParams{Page: int64Ptr(int64(normalizedPage(page))), PageSize: int64Ptr(int64(normalizedPageSize(pageSize)))})
	err = typedJSON[openapi.YoungEventSubscriptionListSchema](resp, err, "GetApiWorkspaceYoungEventSubscriptions", &out)
	return out, err
}

func (c *Client) ListAllYoungEventSubscriptions(ctx context.Context, token string) ([]YoungEventSubscription, error) {
	page, pageSize := 1, 100
	var all []YoungEventSubscription
	for {
		result, err := c.listYoungEventSubscriptions(ctx, token, page, pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, result.Data...)
		if !youngPageHasNext(page, result.Pagination, len(result.Data), pageSize) {
			return all, nil
		}
		page++
	}
}

type YoungOrganizerSubscription struct {
	Organizer *youngFavorite `json:"organizer,omitempty"`
}

type YoungOrganizerSubscriptionPage struct {
	Data       []YoungOrganizerSubscription `json:"data"`
	Pagination YoungEventPagination         `json:"pagination"`
}

func (c *Client) listYoungOrganizerSubscriptions(ctx context.Context, token string, page, pageSize int) (YoungOrganizerSubscriptionPage, error) {
	var out YoungOrganizerSubscriptionPage
	resp, err := c.Typed(ctx, token).GetApiWorkspaceYoungOrganizerSubscriptions(ctx, &openapi.GetApiWorkspaceYoungOrganizerSubscriptionsParams{Page: int64Ptr(int64(normalizedPage(page))), PageSize: int64Ptr(int64(normalizedPageSize(pageSize)))})
	err = typedJSON[openapi.YoungOrganizerSubscriptionListSchema](resp, err, "GetApiWorkspaceYoungOrganizerSubscriptions", &out)
	return out, err
}

func (c *Client) ListAllYoungOrganizerSubscriptions(ctx context.Context, token string) ([]YoungOrganizerSubscription, error) {
	page, pageSize := 1, 100
	var all []YoungOrganizerSubscription
	for {
		result, err := c.listYoungOrganizerSubscriptions(ctx, token, page, pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, result.Data...)
		if !youngPageHasNext(page, result.Pagination, len(result.Data), pageSize) {
			return all, nil
		}
		page++
	}
}

type YoungNotification struct {
	ID          string `json:"id"`
	YoungID     string `json:"youngId,omitempty"`
	OrganizerID string `json:"organizerId,omitempty"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	CreatedAt   string `json:"createdAt"`
	ReadAt      string `json:"readAt,omitempty"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
}

type YoungNotificationPage struct {
	Data       []YoungNotification  `json:"data"`
	Pagination YoungEventPagination `json:"pagination"`
}

func (c *Client) ListYoungNotifications(ctx context.Context, token string, page, pageSize int, unread *bool) (YoungNotificationPage, error) {
	params := openapi.GetApiWorkspaceYoungNotificationsParams{Page: int64Ptr(int64(normalizedPage(page))), PageSize: int64Ptr(int64(normalizedPageSize(pageSize)))}
	if unread != nil {
		value := openapi.GetApiWorkspaceYoungNotificationsParamsUnread(strconv.FormatBool(*unread))
		params.Unread = &value
	}
	var out YoungNotificationPage
	resp, err := c.Typed(ctx, token).GetApiWorkspaceYoungNotifications(ctx, &params)
	err = typedJSON[openapi.YoungNotificationListSchema](resp, err, "GetApiWorkspaceYoungNotifications", &out)
	return out, err
}

func (c *Client) ListAllYoungNotifications(ctx context.Context, token string, unread *bool) ([]YoungNotification, error) {
	page, pageSize := 1, 100
	var all []YoungNotification
	for {
		result, err := c.ListYoungNotifications(ctx, token, page, pageSize, unread)
		if err != nil {
			return nil, err
		}
		all = append(all, result.Data...)
		if !youngPageHasNext(page, result.Pagination, len(result.Data), pageSize) {
			break
		}
		page++
	}
	return all, nil
}

type PersonalCalendarEvent struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	At       string `json:"at"`
	EndsAt   string `json:"endsAt"`
	Title    string `json:"title"`
	Location string `json:"location"`
	URL      string `json:"url"`
	YoungID  string `json:"youngId,omitempty"`
	// A false value marks At as a day anchor. Older responses omit the flag.
	HasTime          *bool  `json:"hasTime,omitempty"`
	SectionCode      string `json:"sectionCode,omitempty"`
	SubscriptionKind string `json:"subscriptionKind,omitempty"`
}

type PersonalCalendarEventPage struct {
	Data       []PersonalCalendarEvent `json:"data"`
	Pagination YoungEventPagination    `json:"pagination"`
}

// Reject missing or null counts before the generated model can turn them
// into the same result as a valid empty calendar or notification page.
func requirePaginationCounts(body []byte) error {
	var fields struct {
		Pagination struct {
			Total      *int `json:"total"`
			TotalPages *int `json:"totalPages"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	if fields.Pagination.Total == nil || fields.Pagination.TotalPages == nil {
		return errors.New("missing pagination counts")
	}
	return nil
}

func (c *Client) ListPersonalCalendarEvents(ctx context.Context, token, dateFrom, dateTo string, page, pageSize int) (PersonalCalendarEventPage, error) {
	// Keep every attempt within the original request timeout for this page.
	if timeout := c.httpClient.Timeout; timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	params := &openapi.GetApiWorkspaceCalendarEventsParams{
		Page:     int64Ptr(int64(normalizedPage(page))),
		PageSize: int64Ptr(int64(normalizedPageSize(pageSize))),
		DateFrom: stringPtr(strings.TrimSpace(dateFrom)),
		DateTo:   stringPtr(strings.TrimSpace(dateTo)),
	}
	client := c.Typed(ctx, token)
	return retryReadAfter(ctx, func() (PersonalCalendarEventPage, time.Time, error) {
		var out PersonalCalendarEventPage
		resp, err := client.GetApiWorkspaceCalendarEvents(ctx, params)
		now := time.Now()
		_, err = typedJSONWithStage[openapi.PersonalCalendarPageSchema](resp, err, "GetApiWorkspaceCalendarEvents", &out, requirePaginationCounts)
		if err != nil {
			if delay, ok := retry.AfterDelay(resp, now); ok {
				return out, now.Add(delay), err
			}
		}
		return out, time.Time{}, err
	})
}

const calendarPageSize = 100

func validCalendarPagination(p YoungEventPagination) bool {
	// Keep a smaller server page size, within the calendar route's limits.
	if p.PageSize < 1 || p.PageSize > calendarPageSize || p.Total < 0 || p.Total > 100_000*p.PageSize {
		return false
	}
	if p.Total == 0 {
		return p.TotalPages == 0 || p.TotalPages == 1
	}
	return p.TotalPages == 1+(p.Total-1)/p.PageSize
}

func (c *Client) ListAllPersonalCalendarEvents(ctx context.Context, token, dateFrom, dateTo string) ([]PersonalCalendarEvent, error) {
	var all []PersonalCalendarEvent
	var expected YoungEventPagination
	seen := make(map[string]bool)
	progress := clientpagination.NewProgress(1)
	for progress.NextPage() != 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page := progress.NextPage()
		result, err := c.ListPersonalCalendarEvents(ctx, token, dateFrom, dateTo, page, calendarPageSize)
		if err != nil {
			return nil, err
		}
		if page == 1 {
			expected = result.Pagination
			if !validCalendarPagination(expected) {
				return nil, errors.New("invalid calendar pagination")
			}
		}
		expected.Page = page
		want := min(expected.PageSize, expected.Total-progress.ReceivedCount())
		if result.Pagination != expected || result.Data == nil || len(result.Data) != want {
			return nil, errors.New("incomplete calendar page")
		}
		for _, event := range result.Data {
			if strings.TrimSpace(event.ID) == "" || seen[event.ID] {
				return nil, errors.New("missing or repeated calendar event ID")
			}
			seen[event.ID] = true
		}
		all = append(all, result.Data...)
		progress = progress.AfterPage(len(result.Data), page < expected.TotalPages)
	}
	return all, nil
}

func normalizedPage(page int) int {
	if page < 1 {
		return 1
	}
	return page
}

func normalizedPageSize(pageSize int) int {
	if pageSize < 1 {
		return 100
	}
	if pageSize > 100 {
		return 100
	}
	return pageSize
}
