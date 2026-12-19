package life

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/retry"
	clientpagination "github.com/Life-USTC/client-core/pagination"
	"github.com/Life-USTC/client-core/server/openapi"
	clientyoung "github.com/Life-USTC/client-core/young"
)

// YoungOrganizer is the stable public organizer directory record. Event
// lists are intentionally fetched through ListYoungEventsWithQuery instead of
// being embedded here, so an organizer detail response cannot truncate an
// organizer's event history.
type YoungOrganizer struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	NormalizedName string `json:"normalizedName"`
	TotalCount     int    `json:"totalCount"`
	ActiveCount    int    `json:"activeCount"`
	UpcomingCount  int    `json:"upcomingCount"`
	HistoryCount   int    `json:"historyCount"`
}

type YoungOrganizerPage struct {
	Data       []YoungOrganizer     `json:"data"`
	Pagination YoungEventPagination `json:"pagination"`
}

type YoungEventQuery struct {
	Page          int
	PageSize      int
	Search        string
	Category      string
	Module        string
	ActivityLevel string
	Active        *bool
	DateUnknown   *bool
	OrganizerID   string
	DateFrom      string
	DateTo        string
	TimeBasis     string
}

func (query YoungEventQuery) eventQuery() clientyoung.EventQuery {
	return clientyoung.EventQuery{
		Search: query.Search, Category: query.Category, Active: query.Active,
		Module: query.Module, ActivityLevel: query.ActivityLevel,
		DateUnknown: query.DateUnknown, OrganizerID: query.OrganizerID,
		DateFrom: query.DateFrom, DateTo: query.DateTo, TimeBasis: clientyoung.TimeBasis(query.TimeBasis),
	}
}

// ForUnknownDates retains the current filters while replacing the date range.
func (query YoungEventQuery) ForUnknownDates() YoungEventQuery {
	unknown := query.eventQuery().ForUnknownDates()
	query.DateUnknown = unknown.DateUnknown
	query.DateFrom, query.DateTo = unknown.DateFrom, unknown.DateTo
	return query
}

// YoungEventList returns a public page with the final catalog filters. The
// token is accepted for callers that already have one, but public catalog
// commands pass an empty token and do not require OAuth.
func (c *Client) ListYoungEventsWithQuery(ctx context.Context, token string, query YoungEventQuery) (YoungEventPage, error) {
	page := query.Page
	if page < 1 {
		page = 1
	}
	pageSize := query.PageSize
	if pageSize < 1 {
		pageSize = 100
	}
	filters := query.eventQuery().Parameters(nil, nil)
	params := openapi.GetApiCatalogYoungEventsParams{
		Page: int64Ptr(int64(page)), PageSize: int64Ptr(int64(pageSize)),
		Search: stringPtr(filters.Get("search")), Category: stringPtr(filters.Get("category")),
		Module: stringPtr(filters.Get("module")), ActivityLevel: stringPtr(filters.Get("activityLevel")),
		OrganizerId: stringPtr(filters.Get("organizerId")), DateFrom: stringPtr(filters.Get("dateFrom")), DateTo: stringPtr(filters.Get("dateTo")),
	}
	if value := filters.Get("active"); value != "" {
		active := openapi.GetApiCatalogYoungEventsParamsActive(value)
		params.Active = &active
	}
	if value := filters.Get("dateUnknown"); value != "" {
		unknown := openapi.GetApiCatalogYoungEventsParamsDateUnknown(value)
		params.DateUnknown = &unknown
	}
	if value := filters.Get("timeBasis"); value != "" {
		basis := openapi.GetApiCatalogYoungEventsParamsTimeBasis(value)
		params.TimeBasis = &basis
	}
	var out YoungEventPage
	resp, err := c.Typed(ctx, token).GetApiCatalogYoungEvents(ctx, &params)
	err = typedJSON[openapi.PaginatedYoungEventResponseSchema](resp, err, "GetApiCatalogYoungEvents", &out)
	if err != nil {
		return YoungEventPage{}, err
	}

	return out, nil
}

// YoungEventCollection is the complete result of a public event query. The
// catalog repeats the unknown-date count and source freshness metadata on
// every page; retaining them here prevents full-pagination callers from
// dropping that context.
type YoungEventCollection struct {
	Data             []YoungEvent
	Pagination       YoungEventPagination
	UnknownDateCount int
	Source           map[string]any
}

// ListAllYoungEventsWithQuery follows every page. Public calendar and
// organizer commands use this method so a page-size cap cannot hide events.
func (c *Client) ListAllYoungEventsWithQuery(ctx context.Context, token string, query YoungEventQuery) ([]YoungEvent, error) {
	result, err := c.ListAllYoungEventsWithQueryMetadata(ctx, token, query)
	if err != nil {
		return nil, err
	}
	return result.Data, nil
}

// ListAllYoungEventsWithQueryMetadata is the metadata-preserving form of
// ListAllYoungEventsWithQuery used by calendar and organizer views.
func (c *Client) ListAllYoungEventsWithQueryMetadata(ctx context.Context, token string, query YoungEventQuery) (YoungEventCollection, error) {
	query.PageSize = normalizedPageSize(query.PageSize)
	result := YoungEventCollection{}
	progress := clientpagination.NewProgress(1)
	for progress.NextPage() != 0 {
		query.Page = progress.NextPage()
		page, err := c.ListYoungEventsWithQuery(ctx, token, query)
		if err != nil {
			return YoungEventCollection{}, err
		}
		result.Data = append(result.Data, page.Data...)
		if page.Meta.UnknownDateCount > result.UnknownDateCount {
			result.UnknownDateCount = page.Meta.UnknownDateCount
		}
		if result.Source == nil && page.Meta.Source != nil {
			result.Source = page.Meta.Source
		}
		if page.Pagination.Total > result.Pagination.Total {
			result.Pagination.Total = page.Pagination.Total
		}
		if page.Pagination.TotalPages > result.Pagination.TotalPages {
			result.Pagination.TotalPages = page.Pagination.TotalPages
		}
		if page.Pagination.Total > 0 {
			expectedPages := (page.Pagination.Total + query.PageSize - 1) / query.PageSize
			if expectedPages > result.Pagination.TotalPages {
				result.Pagination.TotalPages = expectedPages
			}
		}
		progress = progress.AfterPage(len(page.Data), youngPageHasNext(query.Page, page.Pagination, len(page.Data), query.PageSize))
	}
	result.Pagination.Page = 1
	result.Pagination.PageSize = query.PageSize
	if result.Pagination.Total < progress.ReceivedCount() {
		result.Pagination.Total = progress.ReceivedCount()
	}
	if result.Pagination.TotalPages == 0 && progress.ReceivedCount() > 0 {
		result.Pagination.TotalPages = (progress.ReceivedCount() + query.PageSize - 1) / query.PageSize
	}
	return result, nil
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

func (c *Client) ListYoungOrganizers(ctx context.Context, page, pageSize int, search string) (YoungOrganizerPage, error) {

	var out YoungOrganizerPage
	resp, err := c.Typed(ctx, "").GetApiCatalogYoungOrganizers(ctx, &openapi.GetApiCatalogYoungOrganizersParams{Page: int64Ptr(int64(normalizedPage(page))), PageSize: int64Ptr(int64(normalizedPageSize(pageSize))), Search: stringPtr(strings.TrimSpace(search))})
	err = typedJSON[openapi.PaginatedYoungOrganizerResponseSchema](resp, err, "GetApiCatalogYoungOrganizers", &out)
	return out, err
}

func (c *Client) GetYoungOrganizer(ctx context.Context, organizerID string) (YoungOrganizer, error) {
	organizerID = strings.TrimSpace(organizerID)
	if organizerID == "" {
		return YoungOrganizer{}, errors.New("young organizer id is required")
	}
	var out YoungOrganizer
	resp, err := c.Typed(ctx, "").GetApiCatalogYoungOrganizersOrganizerId(ctx, organizerID)
	err = typedJSON[openapi.YoungOrganizerSummarySchema](resp, err, "GetApiCatalogYoungOrganizersOrganizerId", &out)
	return out, err
}

// YoungOrganizerURL builds the public Life web link for an organizer.
func (c *Client) YoungOrganizerURL(organizerID string) string {
	organizerID = strings.TrimSpace(organizerID)
	if organizerID == "" {
		return ""
	}
	return strings.TrimRight(c.server, "/") + "/catalog/young-events/organizers/" + url.PathEscape(organizerID)
}

type YoungEventSubscription struct {
	YoungID        string      `json:"youngId"`
	Subscribed     bool        `json:"subscribed"`
	RemindSignup   bool        `json:"remindSignup"`
	RemindDeadline bool        `json:"remindDeadline"`
	RemindStart    bool        `json:"remindStart"`
	CreatedAt      string      `json:"createdAt,omitempty"`
	Event          *YoungEvent `json:"event,omitempty"`
}

type YoungEventSubscriptionPage struct {
	Data       []YoungEventSubscription `json:"data"`
	Pagination YoungEventPagination     `json:"pagination"`
}

func (c *Client) ListYoungEventSubscriptions(ctx context.Context, token string, page, pageSize int) (YoungEventSubscriptionPage, error) {

	var out YoungEventSubscriptionPage
	resp, err := c.Typed(ctx, token).GetApiWorkspaceYoungEventSubscriptions(ctx, &openapi.GetApiWorkspaceYoungEventSubscriptionsParams{Page: int64Ptr(int64(normalizedPage(page))), PageSize: int64Ptr(int64(normalizedPageSize(pageSize)))})
	err = typedJSON[openapi.YoungEventSubscriptionListSchema](resp, err, "GetApiWorkspaceYoungEventSubscriptions", &out)
	if err == nil {
		// The list has one row per saved favorite and omits the state flag.
		for i := range out.Data {
			out.Data[i].Subscribed = true
		}
	}
	return out, err
}

func (c *Client) ListAllYoungEventSubscriptions(ctx context.Context, token string) ([]YoungEventSubscription, error) {
	page, pageSize := 1, 100
	var all []YoungEventSubscription
	for {
		result, err := c.ListYoungEventSubscriptions(ctx, token, page, pageSize)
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

func (c *Client) GetYoungEventSubscription(ctx context.Context, token, youngID string) (YoungEventSubscription, error) {
	youngID = strings.TrimSpace(youngID)
	if youngID == "" {
		return YoungEventSubscription{}, errors.New("young event id is required")
	}
	var out YoungEventSubscription
	resp, err := c.Typed(ctx, token).GetApiWorkspaceYoungEventSubscriptionsYoungId(ctx, youngID)
	err = typedJSON[openapi.YoungEventSubscriptionStateSchema](resp, err, "GetApiWorkspaceYoungEventSubscriptionsYoungId", &out)
	return out, err
}

// SetYoungEventSubscriptionWithOptions leaves reminder fields out when their
// pointers are nil. This lets the server apply its documented defaults for a
// newly enabled subscription while still allowing each reminder to be
// changed independently.
func (c *Client) SetYoungEventSubscriptionWithOptions(ctx context.Context, token, youngID string, subscribed bool, remindSignup, remindDeadline, remindStart *bool) (YoungEventSubscription, error) {
	youngID = strings.TrimSpace(youngID)
	if youngID == "" {
		return YoungEventSubscription{}, errors.New("young event id is required")
	}
	var out YoungEventSubscription
	resp, err := c.Typed(ctx, token).PutApiWorkspaceYoungEventSubscriptionsYoungId(ctx, youngID, openapi.PutApiWorkspaceYoungEventSubscriptionsYoungIdJSONRequestBody{Subscribed: subscribed, RemindSignup: remindSignup, RemindDeadline: remindDeadline, RemindStart: remindStart})
	err = typedJSON[openapi.YoungEventSubscriptionStateSchema](resp, err, "PutApiWorkspaceYoungEventSubscriptionsYoungId", &out)
	return out, err
}

type YoungOrganizerSubscription struct {
	OrganizerID string          `json:"organizerId"`
	Subscribed  bool            `json:"subscribed"`
	CreatedAt   string          `json:"createdAt,omitempty"`
	Organizer   *YoungOrganizer `json:"organizer,omitempty"`
}

type YoungOrganizerSubscriptionPage struct {
	Data       []YoungOrganizerSubscription `json:"data"`
	Pagination YoungEventPagination         `json:"pagination"`
}

func (c *Client) ListYoungOrganizerSubscriptions(ctx context.Context, token string, page, pageSize int) (YoungOrganizerSubscriptionPage, error) {

	var out YoungOrganizerSubscriptionPage
	resp, err := c.Typed(ctx, token).GetApiWorkspaceYoungOrganizerSubscriptions(ctx, &openapi.GetApiWorkspaceYoungOrganizerSubscriptionsParams{Page: int64Ptr(int64(normalizedPage(page))), PageSize: int64Ptr(int64(normalizedPageSize(pageSize)))})
	err = typedJSON[openapi.YoungOrganizerSubscriptionListSchema](resp, err, "GetApiWorkspaceYoungOrganizerSubscriptions", &out)
	if err == nil {
		// The list has one row per saved favorite and omits the state flag.
		for i := range out.Data {
			out.Data[i].Subscribed = true
		}
	}
	return out, err
}

func (c *Client) ListAllYoungOrganizerSubscriptions(ctx context.Context, token string) ([]YoungOrganizerSubscription, error) {
	page, pageSize := 1, 100
	var all []YoungOrganizerSubscription
	for {
		result, err := c.ListYoungOrganizerSubscriptions(ctx, token, page, pageSize)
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

func (c *Client) GetYoungOrganizerSubscription(ctx context.Context, token, organizerID string) (YoungOrganizerSubscription, error) {
	organizerID = strings.TrimSpace(organizerID)
	if organizerID == "" {
		return YoungOrganizerSubscription{}, errors.New("young organizer id is required")
	}
	var out YoungOrganizerSubscription
	resp, err := c.Typed(ctx, token).GetApiWorkspaceYoungOrganizerSubscriptionsOrganizerId(ctx, organizerID)
	err = typedJSON[openapi.YoungOrganizerSubscriptionStateSchema](resp, err, "GetApiWorkspaceYoungOrganizerSubscriptionsOrganizerId", &out)
	return out, err
}

func (c *Client) SetYoungOrganizerSubscription(ctx context.Context, token, organizerID string, subscribed bool) (YoungOrganizerSubscription, error) {
	organizerID = strings.TrimSpace(organizerID)
	if organizerID == "" {
		return YoungOrganizerSubscription{}, errors.New("young organizer id is required")
	}
	var out YoungOrganizerSubscription
	resp, err := c.Typed(ctx, token).PutApiWorkspaceYoungOrganizerSubscriptionsOrganizerId(ctx, organizerID, openapi.PutApiWorkspaceYoungOrganizerSubscriptionsOrganizerIdJSONRequestBody{Subscribed: subscribed})
	err = typedJSON[openapi.YoungOrganizerSubscriptionStateSchema](resp, err, "PutApiWorkspaceYoungOrganizerSubscriptionsOrganizerId", &out)
	return out, err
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

func (c *Client) MarkYoungNotificationRead(ctx context.Context, token, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("young notification id is required")
	}
	resp, err := c.Typed(ctx, token).PostApiWorkspaceYoungNotificationsIdRead(ctx, id)
	var result openapi.YoungNotificationReadSchema
	if err = typedJSON[openapi.YoungNotificationReadSchema](resp, err, "PostApiWorkspaceYoungNotificationsIdRead", &result); err != nil {
		return err
	}
	return verifyNotificationReceipt(id, result.Id, result.Success)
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

type YoungCommentPage struct {
	Data       []map[string]any     `json:"data"`
	Pagination YoungEventPagination `json:"pagination"`
}

func (c *Client) ListYoungComments(ctx context.Context, token, youngID string, page, pageSize int) (YoungCommentPage, error) {
	youngID = strings.TrimSpace(youngID)
	if youngID == "" {
		return YoungCommentPage{}, errors.New("young event id is required")
	}
	var out YoungCommentPage
	resp, err := c.Typed(ctx, token).ListComments(ctx, &openapi.ListCommentsParams{TargetType: "young-event", YoungId: &youngID, Page: int64Ptr(int64(normalizedPage(page))), PageSize: int64Ptr(int64(normalizedPageSize(pageSize)))})
	err = typedJSON[openapi.CommentsListResponseSchema](resp, err, "ListComments", &out)
	return out, err
}

func (c *Client) ListAllYoungComments(ctx context.Context, token, youngID string) ([]map[string]any, error) {
	page, pageSize := 1, 100
	var all []map[string]any
	for {
		result, err := c.ListYoungComments(ctx, token, youngID, page, pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, result.Data...)
		if !youngPageHasNext(page, result.Pagination, len(result.Data), pageSize) {
			break
		}
		page++
	}
	for _, root := range all {
		cursor := lifedata.FirstString(root, "repliesNextCursor")
		seen := map[string]bool{}
		for cursor != "" {
			if seen[cursor] {
				return nil, errors.New("repeated comment reply cursor")
			}
			seen[cursor] = true
			var page struct {
				Thread     []map[string]any `json:"thread"`
				NextCursor string           `json:"nextCursor"`
			}
			id := lifedata.FirstString(root, "id")
			resp, err := c.Typed(ctx, token).GetApiCommunityCommentsIdReplies(ctx, id, &openapi.GetApiCommunityCommentsIdRepliesParams{Cursor: &cursor, PageSize: int64Ptr(20)})
			err = typedJSON[openapi.CommentRepliesResponseSchema](resp, err, "GetApiCommunityCommentsIdReplies", &page)
			if err != nil {
				return nil, err
			}
			for _, node := range page.Thread {
				mergeYoungCommentNode(root, node)
			}
			cursor = page.NextCursor
		}
	}
	return all, nil
}

func mergeYoungCommentNode(target, source map[string]any) {
	if lifedata.FirstString(target, "id") != lifedata.FirstString(source, "id") {
		return
	}
	children := lifedata.MapSlice(target["replies"])
	for _, incoming := range lifedata.MapSlice(source["replies"]) {
		found := false
		for _, child := range children {
			if lifedata.FirstString(child, "id") == lifedata.FirstString(incoming, "id") {
				mergeYoungCommentNode(child, incoming)
				found = true
				break
			}
		}
		if !found {
			children = append(children, incoming)
		}
	}
	for key, value := range source {
		if key != "replies" {
			target[key] = value
		}
	}
	target["replies"] = children
}

func (c *Client) CreateYoungComment(ctx context.Context, token, youngID, body, parentID, visibility string, anonymous bool) (map[string]any, error) {
	youngID, body = strings.TrimSpace(youngID), strings.TrimSpace(body)
	if youngID == "" || body == "" {
		return nil, errors.New("young event id and comment body are required")
	}
	payload := openapi.CreateCommentJSONRequestBody{TargetType: "young-event", YoungId: &youngID, Body: body, IsAnonymous: &anonymous, ParentId: stringPtr(strings.TrimSpace(parentID))}
	if value := strings.TrimSpace(visibility); value != "" {
		converted := openapi.CommentCreateRequestSchemaVisibility(value)
		payload.Visibility = &converted
	}
	var out map[string]any
	resp, err := c.Typed(ctx, token).CreateComment(ctx, payload)
	err = typedJSON[openapi.IdResponseSchema](resp, err, "CreateComment", &out)
	return out, err
}

func (c *Client) UpdateYoungComment(ctx context.Context, token, id, body string) (map[string]any, error) {
	id, body = strings.TrimSpace(id), strings.TrimSpace(body)
	if id == "" || body == "" {
		return nil, errors.New("comment id and body are required")
	}
	var out map[string]any
	resp, err := c.Typed(ctx, token).UpdateComment(ctx, id, openapi.UpdateCommentJSONRequestBody{Body: body})
	err = typedJSON[openapi.CommentUpdateResponseSchema](resp, err, "UpdateComment", &out)
	return out, err
}

func (c *Client) DeleteYoungComment(ctx context.Context, token, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("comment id is required")
	}
	return typedResponse[openapi.SuccessResponseSchema](c.Typed(ctx, token).DeleteComment(ctx, id))
}

func (c *Client) ReactYoungComment(ctx context.Context, token, id, reaction string, remove bool) error {
	id, reaction = strings.TrimSpace(id), strings.TrimSpace(reaction)
	if id == "" || reaction == "" {
		return errors.New("comment id and reaction are required")
	}
	if remove {
		return typedResponse[openapi.SuccessResponseSchema](c.Typed(ctx, token).RemoveCommentReaction(ctx, id, &openapi.RemoveCommentReactionParams{Type: openapi.RemoveCommentReactionParamsType(reaction)}))
	}
	return typedResponse[openapi.SuccessResponseSchema](c.Typed(ctx, token).AddCommentReaction(ctx, id, openapi.AddCommentReactionJSONRequestBody{Type: openapi.CommentReactionRequestSchemaType(reaction)}))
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
