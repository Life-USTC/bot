package life

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Life-USTC/client-core/server/openapi"
	"github.com/google/uuid"
)

type Reminder = openapi.WorkspaceReminderSchema

// Check explicit nulls before generated model decoding can turn a
// truncated receipt into a daily, unpaused rule without an end date.
func reminderFields(body []byte) error {
	var fields struct {
		Paused  *bool           `json:"paused"`
		Weekday json.RawMessage `json:"weekday"`
		End     json.RawMessage `json:"endDate"`
		Next    json.RawMessage `json:"nextAt"`
	}
	if json.Unmarshal(body, &fields) != nil || fields.Paused == nil || fields.Weekday == nil || fields.End == nil || fields.Next == nil {
		return errors.New("incomplete reminder fields")
	}
	return nil
}

func reminderListFields(body []byte) error {
	var page struct {
		Data []json.RawMessage `json:"data"`
	}
	if json.Unmarshal(body, &page) != nil || page.Data == nil {
		return errors.New("missing reminder data")
	}
	for _, row := range page.Data {
		if err := reminderFields(row); err != nil {
			return err
		}
	}
	return nil
}

func validReminder(r Reminder) bool {
	if r.Id < 1 || r.Version < 1 || strings.TrimSpace(r.Text) == "" || r.Timezone == "" || !r.Frequency.Valid() {
		return false
	}
	if _, err := time.Parse("15:04", r.TimeOfDay); err != nil {
		return false
	}
	if r.Weekday != nil && (*r.Weekday < 0 || *r.Weekday > 6) {
		return false
	}
	return (r.Weekday == nil) == (r.Frequency == openapi.Daily) && (!r.Paused || r.NextAt == nil)
}

func (c *Client) PersonalReminders(ctx context.Context, token string) ([]Reminder, error) {
	const size = 100
	var rules []Reminder
	last := int32(0)
	total := -1
	for page := 1; page <= 100000; page++ {
		var result openapi.WorkspaceReminderPage
		resp, err := c.Typed(ctx, token).ListWorkspaceReminders(ctx, &openapi.ListWorkspaceRemindersParams{Page: int64Ptr(int64(page)), PageSize: int64Ptr(size)})
		if _, err = typedJSONWithStage[openapi.WorkspaceReminderPage](resp, err, "ListWorkspaceReminders", &result, requirePaginationCounts, reminderListFields); err != nil {
			return nil, err
		}
		p := result.Pagination
		if page == 1 {
			total = p.Total
		}
		if result.Data == nil || p.Page != page || p.PageSize != size || p.Total < 0 || p.Total != total || p.TotalPages != max(1, (total+size-1)/size) || len(result.Data) != min(size, total-len(rules)) {
			return nil, errors.New("incomplete personal reminder list")
		}
		for _, r := range result.Data {
			if !validReminder(r) || r.Id <= last {
				return nil, errors.New("invalid personal reminder")
			}
			last = r.Id
			rules = append(rules, r)
		}
		if page == p.TotalPages {
			return rules, nil
		}
	}
	return nil, errors.New("too many reminder pages")
}

// A receipt must describe the submitted rule, including optional fields that
// can be explicitly cleared when editing. Never remove a local copy on an
// ambiguous response.
func matchingReminder(got, want Reminder) bool {
	if !validReminder(got) || got.Text != want.Text || got.Frequency != want.Frequency || got.TimeOfDay != want.TimeOfDay || got.Timezone != want.Timezone || got.Paused != want.Paused {
		return false
	}
	if (got.Weekday == nil) != (want.Weekday == nil) || (got.EndDate == nil) != (want.EndDate == nil) {
		return false
	}
	return (got.Weekday == nil || *got.Weekday == *want.Weekday) && (got.EndDate == nil || got.EndDate.String() == want.EndDate.String())
}

func (c *Client) SavePersonalReminder(ctx context.Context, token string, input Reminder, requestID uuid.UUID) (Reminder, error) {
	var result Reminder
	if input.Id == 0 {
		if requestID == uuid.Nil {
			return Reminder{}, errors.New("missing creation request ID")
		}
		resp, err := c.Typed(ctx, token).CreateWorkspaceReminder(ctx, openapi.WorkspaceReminderCreateInput{
			RequestId: requestID, Text: input.Text, Frequency: input.Frequency, Weekday: input.Weekday, TimeOfDay: input.TimeOfDay, Timezone: input.Timezone, EndDate: input.EndDate, Paused: input.Paused,
		})
		if _, err = typedJSONWithStage[openapi.WorkspaceReminderSchema](resp, err, "CreateWorkspaceReminder", &result, reminderFields); err != nil {
			return Reminder{}, err
		}
	} else {
		resp, err := c.Typed(ctx, token).UpdateWorkspaceReminder(ctx, input.Id, openapi.WorkspaceReminderUpdateInput{
			Version: input.Version, Text: input.Text, Frequency: input.Frequency, Weekday: input.Weekday, TimeOfDay: input.TimeOfDay, Timezone: input.Timezone, EndDate: input.EndDate, Paused: input.Paused,
		})
		if _, err = typedJSONWithStage[openapi.WorkspaceReminderSchema](resp, err, "UpdateWorkspaceReminder", &result, reminderFields); err != nil {
			return Reminder{}, err
		}
		if result.Id != input.Id || result.Version != input.Version+1 {
			return Reminder{}, errors.New("invalid reminder revision")
		}
	}
	if !matchingReminder(result, input) {
		return Reminder{}, errors.New("invalid reminder receipt")
	}
	return result, nil
}

func (c *Client) DeletePersonalReminder(ctx context.Context, token string, id, version int32) error {
	resp, err := c.Typed(ctx, token).DeleteWorkspaceReminder(ctx, id, &openapi.DeleteWorkspaceReminderParams{Version: version})
	var result openapi.WorkspaceReminderDeleted
	if err = typedJSON[openapi.WorkspaceReminderDeleted](resp, err, "DeleteWorkspaceReminder", &result); err != nil {
		return err
	}
	if !result.Success || result.Id != id {
		return errors.New("unconfirmed reminder deletion")
	}
	return nil
}
