package commands

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/store"
)

func TestSubscriptionSemesterSurvivesConfirmationAndExecution(t *testing.T) {
	for _, tc := range []struct {
		input, action string
		effect        CapabilityEffect
	}{
		{"订阅 取消 CS1001.01 CS1002.01 semester_id 17", "remove", EffectDestructive},
		{"subscription import CS1001.01 CS1002.01 semester_id 17", "add", EffectWrite},
	} {
		t.Run(tc.action, func(t *testing.T) {
			var writes []string
			sectionIDs := map[string]int{"CS1001.01": 12, "CS1002.01": 13}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/catalog/sections":
					if r.URL.Query().Get("semesterId") != "17" || r.Header.Get("Authorization") != "" {
						t.Errorf("unexpected catalog request %s", r.URL)
					}
					code := r.URL.Query().Get("search")
					section := academicTestSection(sectionIDs[code], 17, "数学分析")
					section["code"] = strings.ToLower(code)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"data":       []any{section},
						"pagination": map[string]int{"page": 1, "totalPages": 1, "total": 1, "pageSize": 100},
					})
				case "POST /api/workspace/subscriptions/batch":
					var body struct {
						Action, SemesterID string
						Codes              json.RawMessage
						SectionIDs         []int
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.SemesterID != "17" || body.Action != tc.action || body.Codes != nil || len(body.SectionIDs) != 1 {
						t.Errorf("batch = %+v, err = %v", body, err)
						http.Error(w, "invalid batch", http.StatusBadRequest)
						return
					}
					id := body.SectionIDs[0]
					code := map[int]string{12: "CS1001.01", 13: "CS1002.01"}[id]
					writes = append(writes, code)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"action": body.Action, "semester": map[string]int{"id": 17}, "total": 1,
						"matchedCodes": []string{}, "unmatchedCodes": []string{},
						"matchedSectionIds": body.SectionIDs, "unmatchedSectionIds": []int{},
						"sections":   []any{map[string]any{"id": id, "code": strings.ToLower(code)}},
						"addedCount": map[string]int{"add": 1}[tc.action], "removedCount": map[string]int{"remove": 1}[tc.action], "unchangedCount": 0,
					})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			ident := testIdentity()
			h := testAuthedHandler(t, server, ident)
			inv, ok := h.parse(tc.input)
			if !ok || inv.Policy().Effect != tc.effect || inv.Policy().DataScope != DataScopeUserPrivate {
				t.Fatalf("unexpected invocation %+v", inv)
			}
			input := Input{Identity: ident}
			items := ExpandMutationInvocations(inv)
			if len(items) != 2 {
				t.Fatalf("expanded invocations = %+v", items)
			}
			for _, item := range items {
				description, err := h.DescribeInvocation(t.Context(), input, item.ID(), item.Args)
				if err != nil || description.Receipt == nil || !strings.Contains(description.Receipt.Subject, "2026秋") || !strings.HasSuffix(description.Invocation.CanonicalCommand(), " semester_id 17") {
					t.Fatalf("description=%+v, error=%v", description, err)
				}
				prepared := description.Invocation
				claimed := Input{Identity: ident, PreparedReceipt: description.Receipt}
				out, err := h.ExecuteCapability(t.Context(), claimed, prepared.ID(), prepared.Args)
				if err != nil || out.Status != CapabilityOutcomeSuccess {
					t.Fatalf("status = %s, error = %v", out.Status, err)
				}
			}
			if strings.Join(writes, ",") != "CS1001.01,CS1002.01" {
				t.Fatalf("mutations = %v", writes)
			}
		})
	}
}

func TestSubscriptionSemesterPreflightRejectsIncompleteOrConflictingMatches(t *testing.T) {
	for _, scenario := range []string{"wrong term", "missing term", "conflicting term", "missing section ID", "overflowing section ID", "second match", "broken page"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/catalog/sections" || r.URL.Query().Get("semesterId") != "17" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				calls++
				if r.URL.Query().Get("page") != strconv.Itoa(calls) || calls > 2 {
					t.Errorf("unexpected page %s", r.URL)
					http.NotFound(w, r)
					return
				}
				section := academicTestSection(10+calls, 17, "数学分析")
				section["code"] = "CS1001.01"
				pages := 1
				switch scenario {
				case "wrong term":
					section = academicTestSection(12, 42, "数学分析")
					section["code"] = "CS1001.01"
				case "missing term":
					delete(section, "semester")
				case "conflicting term":
					section["semesterId"] = 42
				case "missing section ID":
					delete(section, "id")
				case "overflowing section ID":
					section["id"] = int64(2147483648)
				case "second match", "broken page":
					pages = 2
					if calls == 2 && scenario == "broken page" {
						http.Error(w, "unavailable", http.StatusBadGateway)
						return
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []any{section}, "pagination": map[string]int{"page": calls, "totalPages": pages, "total": pages, "pageSize": 1},
				})
			}))
			defer server.Close()
			h := testAuthedHandler(t, server, testIdentity())
			desc, err := h.DescribeInvocation(t.Context(), Input{Identity: testIdentity()}, CapabilitySubscription, []string{"remove", "CS1001.01", "semester_id", "17"})
			if err == nil || desc.Receipt != nil || calls == 0 || (scenario == "second match" && !errors.Is(err, errCapabilityReceiptTargetAmbiguous)) {
				t.Fatalf("receipt=%+v err=%v calls=%d", desc.Receipt, err, calls)
			}
		})
	}
}

func TestSubscriptionSemesterRejectsInvalidAndGroupRequestsBeforeRead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
		http.NotFound(w, r)
	}))
	defer server.Close()
	h := testAuthedHandler(t, server, testIdentity())
	for _, id := range []string{"0", "-1", "+17", "2147483648", "17.0", ""} {
		_, err := h.DescribeInvocation(t.Context(), Input{Identity: testIdentity()}, CapabilitySubscription, []string{"remove", "CS1001.01", "semester_id", id})
		if !errors.Is(err, errCapabilityInvalidInput) {
			t.Errorf("semester_id %q = %v", id, err)
		}
	}
	_, err := h.DescribeInvocation(t.Context(), Input{Identity: store.Identity{ConversationType: "group"}}, CapabilitySubscription, []string{"remove", "CS1001.01", "semester_id", "17"})
	if !errors.Is(err, errCapabilityForbidden) {
		t.Fatalf("group=%v", err)
	}
}

func TestSubscriptionExpansionRequiresWholeCodes(t *testing.T) {
	for _, raw := range []string{
		"CODE.01X", "CODE.01X OTHER.02", "CODE.01 OTHER.02Z", "CODE.01X，OTHER.02",
		"CODE.01 section_id 12", "CODE.01 sectionId 12 semester_id 17",
	} {
		for _, action := range []string{"import", "remove"} {
			args := append([]string{action}, strings.Fields(raw)...)
			if _, ok := NewInvocation(CapabilitySubscription, args); ok {
				t.Errorf("accepted %q", args)
			}
			restored, _ := RestoreInvocation(CapabilitySubscription, args)
			if got := ExpandMutationInvocations(restored); len(got) != 0 {
				t.Errorf("expanded %q to %+v", args, got)
			}
		}
	}
	pasted := "订阅 导入 022063.01， CODE.02;code.02\nPE_126w.03；OTHER.04, LAST.05 semester_id 17"
	inv, ok := (Handler{}).parse(pasted)
	if !ok {
		t.Fatal("valid timetable was rejected")
	}
	var codes []string
	for _, item := range ExpandMutationInvocations(inv) {
		if len(item.Args) != 4 || item.Args[2] != "semester_id" || item.Args[3] != "17" {
			t.Fatalf("unexpected prepared command: %v", item.Args)
		}
		codes = append(codes, item.Args[1])
	}
	if strings.Join(codes, ",") != "022063.01,CODE.02,PE_126W.03,OTHER.04,LAST.05" {
		t.Fatalf("codes = %v", codes)
	}
}
