package life

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestAcademicListsDistinguishIncompleteFromEmpty(t *testing.T) {
	type page struct {
		count    int
		metadata map[string]any
	}
	modern := func(size, total, pages int) map[string]any {
		return map[string]any{"pageSize": size, "total": total, "totalPages": pages}
	}
	legacy := func(pages int) map[string]any { return map[string]any{"totalPages": pages} }
	for _, op := range []struct {
		name, route string
		read        func(*Client, context.Context) ([]map[string]any, error)
	}{
		{"exam list", "/api/workspace/exams", func(c *Client, ctx context.Context) ([]map[string]any, error) {
			return c.SubscribedExams(ctx, "fixture")
		}},
		{"exam reminder input", "/api/workspace/exams", func(c *Client, ctx context.Context) ([]map[string]any, error) {
			return c.SubscribedExamsForDates(ctx, "fixture", "2026-12-31", "2027-01-01")
		}},
		{"section homework", "/api/community/section-homeworks", func(c *Client, ctx context.Context) ([]map[string]any, error) {
			return c.ListHomeworksBySection(ctx, "fixture", 134)
		}},
	} {
		for _, tc := range []struct {
			name  string
			pages []page
			want  int
		}{
			{"empty with advertised coverage", []page{{0, modern(50, 1, 1)}}, -1},
			{"missing final page", []page{{2, modern(2, 3, 2)}, {0, modern(2, 3, 2)}}, -1},
			{"count changes", []page{{2, modern(2, 3, 2)}, {2, modern(2, 4, 2)}}, -1},
			{"size changes", []page{{3, modern(3, 5, 2)}, {1, modern(4, 5, 2)}}, -1},
			{"modern metadata disappears", []page{{2, modern(2, 3, 2)}, {1, legacy(2)}}, -1},
			{"only total present", []page{{0, map[string]any{"total": 0, "totalPages": 1}}}, -1},
			{"explicitly null counts", []page{{0, map[string]any{"pageSize": nil, "total": nil, "totalPages": 1}}}, -1},
			{"legitimate empty", []page{{0, modern(50, 0, 1)}}, 0},
			{"complete", []page{{2, modern(2, 3, 2)}, {1, modern(2, 3, 2)}}, 3},
			{"legacy empty", []page{{0, legacy(1)}}, 0},
			{"legacy complete", []page{{1, legacy(2)}, {2, legacy(2)}}, 3},
		} {
			t.Run(op.name+"/"+tc.name, func(t *testing.T) {
				var reads atomic.Int32
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					index := int(reads.Add(1)) - 1
					q := r.URL.Query()
					if index >= len(tc.pages) || r.Method != http.MethodGet || r.URL.Path != op.route ||
						q.Get("page") != strconv.Itoa(index+1) || q.Get("pageSize") != "50" || r.Header.Get("Authorization") != "Bearer fixture" {
						t.Errorf("unexpected academic list read: %s %s", r.Method, r.URL)
						http.Error(w, "unexpected request", http.StatusBadRequest)
						return
					}
					if op.name == "exam list" && q.Get("includeDateUnknown") != "true" ||
						op.name == "exam reminder input" && (q.Get("dateFrom") != "2026-12-31" || q.Get("dateTo") != "2027-01-01") ||
						op.name == "section homework" && q.Get("sectionJwId") != "134" {
						t.Errorf("academic list filter changed: %s", q.Encode())
					}
					fixture := tc.pages[index]
					metadata := map[string]any{"page": index + 1}
					for key, value := range fixture.metadata {
						metadata[key] = value
					}
					rows := make([]map[string]any, 0, fixture.count)
					for i := range fixture.count {
						number := index*50 + i + 1
						var id any = number
						if op.name == "section homework" {
							id = strconv.Itoa(number)
						}
						rows = append(rows, map[string]any{"id": id})
					}
					w.Header().Set("Content-Type", "application/json")
					if err := json.NewEncoder(w).Encode(map[string]any{"data": rows, "pagination": metadata}); err != nil {
						t.Error(err)
					}
				}))
				defer s.Close()
				rows, err := op.read(NewClient(s.URL, s.Client()), t.Context())
				if tc.want < 0 && (err == nil || rows != nil) {
					t.Errorf("accepted incomplete list: %d rows, error %v", len(rows), err)
				}
				if tc.want >= 0 && (err != nil || len(rows) != tc.want) {
					t.Errorf("valid academic list: got %d rows and %v, want %d", len(rows), err, tc.want)
				}
				if count := reads.Load(); int(count) != len(tc.pages) {
					t.Errorf("got %d reads, want %d", count, len(tc.pages))
				}
			})
		}
	}
}
