package life

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/Life-USTC/client-core/server/openapi"
)

var ErrUnconfirmedSubscriptionBatch = errors.New("could not confirm subscription changes")

// SetSectionSubscription uses the internal IDs from a saved operation. The
// code is only a check on the returned section and is never sent as a filter.
func (c *Client) SetSectionSubscription(ctx context.Context, token, code string, semesterID, sectionID int64, subscribed bool) (map[string]any, error) {
	if semesterID <= 0 || semesterID > math.MaxInt32 || sectionID <= 0 || sectionID > math.MaxInt32 {
		return nil, errors.New("valid semester and section IDs are required")
	}
	action := openapi.CalendarSubscriptionBatchRequestSchemaActionRemove
	if subscribed {
		action = openapi.CalendarSubscriptionBatchRequestSchemaActionAdd
	}
	return c.updateSubscriptionBatch(ctx, token, action, []string{code}, semesterID, sectionID)
}

// Read the receipt from the original body because the generated model replaces
// missing counts with zero. The separate subscription snapshot can contain
// unrelated classes and private calendar links, so it is never proof of a write.
type subscriptionBatchReceipt struct {
	Action              openapi.CalendarSubscriptionBatchRequestSchemaAction
	Semester            struct{ ID int64 }
	AddedCount          *int
	RemovedCount        *int
	UnchangedCount      *int
	Total               *int
	MatchedCodes        []string
	UnmatchedCodes      []string
	MatchedSectionIDs   []int
	UnmatchedSectionIDs []int
	Sections            []struct {
		ID         int
		Code       string
		Course     struct{ Code string }
		SemesterID *int64
		Semester   *struct{ ID int64 }
	}
}

func verifySubscriptionBatch(raw []byte, action openapi.CalendarSubscriptionBatchRequestSchemaAction, codes []string, semesterID, sectionID int64) error {
	var r subscriptionBatchReceipt
	if json.Unmarshal(raw, &r) != nil || r.Action != action || r.Semester.ID <= 0 ||
		(semesterID > 0 && r.Semester.ID != semesterID) || !r.validCounts() || !r.validSections() {
		return ErrUnconfirmedSubscriptionBatch
	}
	if sectionID > 0 {
		if len(codes) != 1 || !r.matchesSection(sectionID, codes[0]) {
			return ErrUnconfirmedSubscriptionBatch
		}
	} else if !r.matches(codes) {
		return ErrUnconfirmedSubscriptionBatch
	}
	return nil
}

func (r *subscriptionBatchReceipt) validCounts() bool {
	if r.AddedCount == nil || r.RemovedCount == nil || r.UnchangedCount == nil || r.Total == nil ||
		r.Sections == nil || *r.Total != len(r.Sections) || *r.UnchangedCount < 0 || *r.UnchangedCount > *r.Total {
		return false
	}
	changed := *r.Total - *r.UnchangedCount
	switch r.Action {
	case openapi.CalendarSubscriptionBatchRequestSchemaActionAdd:
		return *r.AddedCount == changed && *r.RemovedCount == 0
	case openapi.CalendarSubscriptionBatchRequestSchemaActionRemove:
		return *r.RemovedCount == changed && *r.AddedCount == 0
	}
	return false
}

func (r *subscriptionBatchReceipt) validSections() bool {
	if r.MatchedCodes == nil || r.UnmatchedCodes == nil {
		return false
	}
	seen := make(map[int]bool, len(r.Sections))
	for _, s := range r.Sections {
		if s.ID <= 0 || seen[s.ID] || strings.TrimSpace(s.Code) == "" ||
			(s.SemesterID != nil && *s.SemesterID != r.Semester.ID) ||
			(s.Semester != nil && s.Semester.ID != r.Semester.ID) {
			return false
		}
		seen[s.ID] = true
	}
	return true
}

func (r *subscriptionBatchReceipt) matchesSection(id int64, code string) bool {
	if len(r.MatchedCodes) != 0 || len(r.UnmatchedCodes) != 0 || r.MatchedSectionIDs == nil || r.UnmatchedSectionIDs == nil {
		return false
	}
	if len(r.Sections) == 0 {
		return len(r.MatchedSectionIDs) == 0 && len(r.UnmatchedSectionIDs) == 1 && int64(r.UnmatchedSectionIDs[0]) == id
	}
	return len(r.Sections) == 1 && int64(r.Sections[0].ID) == id &&
		strings.EqualFold(strings.TrimSpace(r.Sections[0].Code), code) &&
		len(r.MatchedSectionIDs) == 1 && int64(r.MatchedSectionIDs[0]) == id && len(r.UnmatchedSectionIDs) == 0
}

// The API can resolve one course code to several sections, or resolve both a
// course and a section code to the same row. Check membership, not response order.
func (r *subscriptionBatchReceipt) matches(codes []string) bool {
	if len(r.MatchedSectionIDs) != 0 || len(r.UnmatchedSectionIDs) != 0 {
		return false
	}
	key := func(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }
	requested := make(map[string]bool, len(codes))
	for _, code := range codes {
		requested[key(code)] = false
	}
	for _, s := range r.Sections {
		found := false
		for _, code := range []string{key(s.Code), key(s.Course.Code)} {
			if _, ok := requested[code]; ok {
				requested[code] = true
				found = true
			}
		}
		if !found {
			return false
		}
	}
	consume := func(codes []string, matched bool) bool {
		for _, code := range codes {
			k := key(code)
			if present, ok := requested[k]; !ok || present != matched {
				return false
			}
			delete(requested, k)
		}
		return true
	}
	return consume(r.MatchedCodes, true) && consume(r.UnmatchedCodes, false) && len(requested) == 0
}
