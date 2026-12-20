package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSubscriptionBatchUnconfirmedResult(t *testing.T) {
	const receipt = `{"action":"add","semester":{"id":17},"addedCount":1,"removedCount":0,"unchangedCount":0,
        "total":1,"sections":[{"id":12,"semesterId":17,"code":"CS1001.01"}],"matchedCodes":["CS1001.01"],
        "unmatchedCodes":[],"subscription":{"calendarUrl":"https://example.invalid/fixture-private"}}`
	for _, tc := range []struct {
		name, action string
		status       int
		body         string
		want         CapabilityOutcomeStatus
	}{
		{"empty response", "add", 204, "", CapabilityOutcomeUnknown},
		{"missing receipt", "add", 200, `{}`, CapabilityOutcomeUnknown},
		{"wrong section", "add", 200, strings.ReplaceAll(receipt, "CS1001.01", "CS1002.01"), CapabilityOutcomeUnknown},
		{"wrong semester", "add", 200, strings.ReplaceAll(receipt, "17", "18"), CapabilityOutcomeUnknown},
		{"wrong action on confirmed removal", "remove", 200, receipt, CapabilityOutcomeUnknown},
		{"partial response", "remove", 200, `{"removedCount":1,`, CapabilityOutcomeUnknown},
		{"lost reply", "remove", 503, `{"error":"fixture-private"}`, CapabilityOutcomeUnknown},
		{"rejected", "add", 403, `{"error":"fixture-private"}`, CapabilityOutcomeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/api/workspace/subscriptions/batch" ||
					r.Header.Get("Authorization") != "Bearer access" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				var got struct {
					Action, SemesterID string
					Codes              []string
				}
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got.Action != tc.action || got.SemesterID != "17" || strings.Join(got.Codes, ",") != "CS1001.01" {
					t.Errorf("body = %+v, err = %v", got, err)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			ident := testIdentity()
			h := testAuthedHandler(t, server, ident)
			input := Input{Identity: ident, Text: "订阅 导入 CS1001.01 semester_id 17"}
			var out CapabilityOutcome
			if tc.action == "remove" {
				var err error
				out, err = h.ExecuteCapability(t.Context(), input, CapabilitySubscription, []string{"remove", "CS1001.01", "semester_id", "17"})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var handled bool
				out, handled = h.HandleOutcome(t.Context(), input)
				if !handled {
					t.Fatal("subscription import was not handled")
				}
			}
			text := out.Response.Text
			if calls != 1 || out.Status != tc.want || out.Response.Data != nil || strings.Contains(text, "fixture-private") {
				t.Fatalf("calls = %d, outcome = %+v", calls, out)
			}
			if tc.want == CapabilityOutcomeUnknown && (!strings.Contains(text, "「我的班级」") || !strings.Contains(text, "不会自动重试")) {
				t.Fatalf("missing readback guidance: %q", text)
			}
		})
	}
}
