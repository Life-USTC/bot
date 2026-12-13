package life

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Life-USTC/client-core/server/openapi"
)

func TestSubscriptionBatchReceipt(t *testing.T) {
	// Two sections for one course, one also requested directly, and one
	// unmatched code. The server deduplicates case-insensitively.
	const valid = `{
		"action":"add","semester":{"id":17},"total":2,
		"addedCount":1,"removedCount":0,"unchangedCount":1,
		"matchedCodes":["MATH1001.01","MATH1001"],"unmatchedCodes":["OTHER"],
		"matchedSectionIds":[],"unmatchedSectionIds":[],
		"sections":[
			{"id":11,"code":"MATH1001.02","course":{"code":"Math1001"},"semesterId":17},
			{"id":12,"code":"MATH1001.01","course":{"code":"MATH1001"},"semester":{"id":17}}
		]
	}`
	codes := []string{"MATH1001", "other", " math1001.01 ", "Math1001"}
	check := func(body string) error {
		return verifySubscriptionBatch([]byte(body), openapi.CalendarSubscriptionBatchRequestSchemaActionAdd, codes, 17, 0)
	}
	if err := check(valid); err != nil {
		t.Fatalf("valid course expansion: %v", err)
	}
	for _, tc := range []struct{ name, field, replacement string }{
		{"missing zero", `"removedCount":0,`, ``},
		{"null count", `"removedCount":0`, `"removedCount":null`},
		{"impossible count", `"addedCount":1`, `"addedCount":12`},
		{"wrong direction", `"removedCount":0`, `"removedCount":1`},
		{"negative count", `"addedCount":1,"removedCount":0,"unchangedCount":1`, `"addedCount":3,"removedCount":0,"unchangedCount":-1`},
		{"wrong total", `"total":2`, `"total":1`},
		{"duplicate section", `"id":11`, `"id":12`},
		{"invalid section", `"id":11`, `"id":0`},
		{"cross term", `"semesterId":17`, `"semesterId":18`},
		{"conflicting semester", `"semester":{"id":17}}`, `"semester":{"id":18}}`},
		{"unrelated course", `"code":"Math1001"`, `"code":"MATH2002"`},
		{"omitted result", `"OTHER"`, ``},
		{"duplicate match", `"OTHER"`, `"OTHER","other"`},
		{"incorrect unmatched", `"OTHER"`, `"MATH1001"`},
		{"extra ID", `"matchedSectionIds":[]`, `"matchedSectionIds":[12]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := check(strings.Replace(valid, tc.field, tc.replacement, 1)); !errors.Is(err, ErrUnconfirmedSubscriptionBatch) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestSubscriptionBatchCountsIncludeRetiredMatches(t *testing.T) {
	// A legacy removal by code can match retired classes as well as the
	// current ones. Three resolved rows with two removals is a valid result.
	body := []byte(`{
		"action":"remove","semester":{"id":17},"total":3,
		"addedCount":0,"removedCount":2,"unchangedCount":1,
		"matchedCodes":["MATH1001.01"],"unmatchedCodes":[],
		"sections":[{"id":11,"code":"MATH1001.01"},{"id":12,"code":"MATH1001.01"},{"id":13,"code":"MATH1001.01"}]
	}`)
	if err := verifySubscriptionBatch(body, openapi.CalendarSubscriptionBatchRequestSchemaActionRemove, []string{"MATH1001.01"}, 17, 0); err != nil {
		t.Fatal(err)
	}
}

func TestSubscriptionBatchRequiresExactSectionID(t *testing.T) {
	const receipt = `{
		"action":"remove","semester":{"id":17},"total":1,
		"addedCount":0,"removedCount":1,"unchangedCount":0,
		"matchedCodes":[],"unmatchedCodes":[],
		"matchedSectionIds":[12],"unmatchedSectionIds":[],
		"sections":[{"id":12,"code":"math1001.01"}]
	}`
	const missing = `{
		"action":"remove","semester":{"id":17},"total":0,
		"addedCount":0,"removedCount":0,"unchangedCount":0,
		"matchedCodes":[],"unmatchedCodes":[],
		"matchedSectionIds":[],"unmatchedSectionIds":[12],"sections":[]
	}`
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"matching row", receipt, true},
		{"row no longer available", missing, true},
		{"no such request", strings.Replace(missing, "[12]", "[13]", 1), false},
		{"same code on different row", strings.Replace(receipt, `"id":12`, `"id":13`, 1), false},
		{"different code", strings.Replace(receipt, ".01", ".02", 1), false},
		{"extra ID", strings.Replace(receipt, "[12]", "[12,13]", 1), false},
		{"code selector", strings.Replace(receipt, `"matchedCodes":[]`, `"matchedCodes":["MATH1001.01"]`, 1), false},
		{"matched and unmatched", strings.Replace(receipt, `"unmatchedSectionIds":[]`, `"unmatchedSectionIds":[12]`, 1), false},
		{"missing explicit negatives", strings.Replace(receipt, `"unmatchedSectionIds":[]`, `"unmatchedSectionIds":null`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			out, err := NewClient(server.URL, server.Client()).SetSectionSubscription(t.Context(), "access", "MATH1001.01", 17, 12, false)
			if tc.valid {
				if err != nil || out == nil {
					t.Fatalf("out = %v err = %v", out, err)
				}
			} else if !errors.Is(err, ErrUnconfirmedSubscriptionBatch) || out != nil {
				t.Fatalf("out = %v err = %v", out, err)
			}
		})
	}
}

func TestSubscriptionBatchCannotFallBackToCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Errorf("unexpected request %s", r.URL) }))
	defer server.Close()
	client := NewClient(server.URL, server.Client())
	for _, ids := range [][2]int64{{17, 0}, {17, -1}, {0, 12}, {17, 2147483648}, {2147483648, 12}} {
		if _, err := client.SetSectionSubscription(t.Context(), "token", "MATH1001.01", ids[0], ids[1], true); err == nil {
			t.Errorf("accepted IDs %v", ids)
		}
	}
}
