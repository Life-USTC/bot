package life

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Life-USTC/client-core/server/openapi"
)

// YoungEvent is the public second-classroom event contract returned by Life.
// The date fields are instants; callers should render them in the user's
// intended local timezone.
type YoungEvent struct {
	CategoryCode           string   `json:"categoryCode,omitempty"`
	ModuleCode             string   `json:"moduleCode,omitempty"`
	FormCode               string   `json:"formCode,omitempty"`
	ActivityLevelCode      string   `json:"activityLevelCode,omitempty"`
	DepartmentId           string   `json:"departmentId,omitempty"`
	UpstreamOrganizerIds   []string `json:"upstreamOrganizerIds,omitempty"`
	UpstreamSponsorIds     []string `json:"upstreamSponsorIds,omitempty"`
	TagIds                 []string `json:"tagIds,omitempty"`
	SignupScopeCode        string   `json:"signupScopeCode,omitempty"`
	SignupDepartmentIds    []string `json:"signupDepartmentIds,omitempty"`
	RequiresSignupInfo     *bool    `json:"requiresSignupInfo,omitempty"`
	AllowedAttachmentTypes []string `json:"allowedAttachmentTypes,omitempty"`
	IsOnline               *bool    `json:"isOnline,omitempty"`
	OnlineMeetingInfo      string   `json:"onlineMeetingInfo,omitempty"`
	ExternalSponsor        string   `json:"externalSponsor,omitempty"`
	ActivityLevel          string   `json:"activityLevel,omitempty"`
	Module                 string   `json:"module,omitempty"`
	Form                   string   `json:"form,omitempty"`
	Grades                 string   `json:"grades,omitempty"`
	Sponsor                string   `json:"sponsor,omitempty"`
	ContactName            string   `json:"contactName,omitempty"`
	ContactTel             string   `json:"contactTel,omitempty"`
	ParticipationNotes     string   `json:"participationNotes,omitempty"`

	ApplyEndAt         *time.Time `json:"applyEndAt"`
	ApplyStartAt       *time.Time `json:"applyStartAt"`
	Category           string     `json:"category,omitempty"`
	Department         string     `json:"department,omitempty"`
	Description        string     `json:"description,omitempty"`
	DateUnknown        bool       `json:"dateUnknown,omitempty"`
	EndAt              *time.Time `json:"endAt"`
	Hours              *float64   `json:"hours,omitempty"`
	Capacity           *int       `json:"capacity,omitempty"`
	AppliedCount       *int       `json:"appliedCount,omitempty"`
	ImageURL           string     `json:"imageUrl,omitempty"`
	IsActive           bool       `json:"isActive,omitempty"`
	Location           *string    `json:"location"`
	Name               string     `json:"name"`
	Organizer          string     `json:"organizer,omitempty"`
	OrganizerID        string     `json:"organizerId,omitempty"`
	OrganizerName      string     `json:"organizerName,omitempty"`
	ActivityStatusCode string     `json:"activityStatusCode,omitempty"`
	SignupStatusCode   string     `json:"signupStatusCode,omitempty"`
	RequiresSignup     *bool      `json:"requiresSignup,omitempty"`
	Status             string     `json:"status,omitempty"`
	SourceMissing      bool       `json:"sourceMissing,omitempty"`
	StartAt            *time.Time `json:"startAt"`
	URL                string     `json:"url,omitempty"`
	YoungID            string     `json:"youngId"`
	CreatedAt          *time.Time `json:"createdAt,omitempty"`
	LastSeenAt         *time.Time `json:"lastSeenAt,omitempty"`
}

type YoungEventPagination struct {
	Page       int `json:"page"`
	PageSize   int `json:"pageSize"`
	Total      int `json:"total"`
	TotalPages int `json:"totalPages"`
}

type YoungEventPage struct {
	Data       []YoungEvent         `json:"data"`
	Pagination YoungEventPagination `json:"pagination"`
	Meta       YoungEventMetadata   `json:"meta"`
}

type YoungEventMetadata struct {
	UnknownDateCount int            `json:"unknownDateCount"`
	Source           map[string]any `json:"source"`
}

// ListYoungEvents returns public second-classroom events. Life's API uses
// page/pageSize for this endpoint. The server resolves public search terms.
func (c *Client) ListYoungEvents(ctx context.Context, page, pageSize int, search string) (YoungEventPage, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 10
	}
	params := openapi.GetApiCatalogYoungEventsParams{
		Page:     int64Ptr(int64(page)),
		PageSize: int64Ptr(int64(pageSize)),
	}
	if search = strings.TrimSpace(search); search != "" {
		params.Search = &search
	}

	var out YoungEventPage
	resp, err := c.Typed(ctx, "").GetApiCatalogYoungEvents(ctx, &params)
	if err := typedJSON[openapi.PaginatedYoungEventResponseSchema](resp, err, "young events", &out); err != nil {
		return YoungEventPage{}, err
	}
	return out, nil
}

// GetYoungEvent returns one public second-classroom event by its upstream ID.
func (c *Client) GetYoungEvent(ctx context.Context, youngID string) (YoungEvent, error) {
	youngID = strings.TrimSpace(youngID)
	if youngID == "" {
		return YoungEvent{}, errors.New("young event id is required")
	}

	client := c.Typed(ctx, "")
	resp, err := client.GetApiCatalogYoungEventsByIdYoungId(ctx, youngID)
	var out YoungEvent
	err = typedJSON[openapi.YoungEventStructuredDetailSchema](resp, err, "young event", &out)
	var status HTTPError
	if errors.As(err, &status) && status.StatusCode == http.StatusNotFound {
		// Older servers expose only the full record. YoungEvent excludes rawJson.
		resp, err = client.GetApiCatalogYoungEventsYoungId(ctx, youngID)
		err = typedJSON[openapi.YoungEventDetailSchema](resp, err, "young event", &out)
	}
	if err != nil {
		return YoungEvent{}, err
	}
	return out, nil
}

// YoungEventURL builds the public Life web link for an event.
func (c *Client) YoungEventURL(youngID string) string {
	return strings.TrimRight(c.server, "/") + "/catalog/young-events/" + url.PathEscape(strings.TrimSpace(youngID))
}
