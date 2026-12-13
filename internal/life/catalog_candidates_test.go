package life

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestCatalogCandidatesRequireCompletePagination(t *testing.T) {
	for _, broken := range []bool{false, true} {
		t.Run(strconv.FormatBool(broken), func(t *testing.T) {
			pages := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pages++
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				if broken && page == 2 {
					http.Error(w, "failed", http.StatusBadGateway)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"jwId": page}}, "pagination": map[string]any{"page": page, "totalPages": 2, "pageSize": 1, "total": 2}})
			}))
			defer server.Close()
			items, err := NewClient(server.URL, server.Client()).SectionCandidates(context.Background(), "001548", 2)
			if pages != 2 {
				t.Fatalf("pages=%d", pages)
			}
			if broken {
				if err == nil || items != nil {
					t.Fatalf("partial candidates escaped: %#v %v", items, err)
				}
			} else if err != nil || len(items) != 2 {
				t.Fatalf("items=%#v err=%v", items, err)
			}
		})
	}
}

func TestCatalogCandidatesCannotUseAnIncompleteOrChangingSearch(t *testing.T) {
	for name, pages := range map[string][]string{
		"short result":  {`{"page":1,"totalPages":1,"pageSize":100,"total":2}`},
		"count drift":   {`{"page":1,"totalPages":2,"pageSize":1,"total":2}`, `{"page":2,"totalPages":3,"pageSize":1,"total":3}`},
		"page repeated": {`{"page":1,"totalPages":2,"pageSize":1,"total":2}`, `{"page":1,"totalPages":2,"pageSize":1,"total":2}`},
		"unreachable":   {`{"page":1,"totalPages":101,"pageSize":1,"total":101}`},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls > len(pages) {
					http.Error(w, "extra query", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"jwId": calls}}, "pagination": json.RawMessage(pages[calls-1])})
			}))
			defer server.Close()
			rows, err := NewClient(server.URL, server.Client()).SectionCandidates(t.Context(), "CODE.01", 17)
			if err == nil || rows != nil || calls != len(pages) {
				t.Fatalf("rows=%v calls=%d error=%v", rows, calls, err)
			}
		})
	}
}
