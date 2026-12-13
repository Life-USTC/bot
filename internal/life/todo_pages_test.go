package life

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

func pendingTodoRows(offset, count int) []map[string]any {
	rows := make([]map[string]any, count)
	for i := range rows {
		rows[i] = map[string]any{"id": strconv.Itoa(offset + i + 1), "completed": false}
	}
	return rows
}

func TestCommandTodosReadBudgetAndOrder(t *testing.T) {
	for _, tc := range []struct{ total, tasks, requests int }{
		{0, 0, 1}, {37, 37, 1}, {200, 200, 1}, {201, 201, 2}, {300, 300, 2}, {301, 301, 3},
		{1000, 1000, 9}, {1001, 1000, 9}, {2000000, 1000, 9},
	} {
		t.Run(strconv.Itoa(tc.total), func(t *testing.T) {
			var requests atomic.Int32
			counts := map[string]int{"incomplete": tc.total, "completed": 0}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := int(requests.Add(1))
				want := "/api/workspace/todos?limit=200"
				page := call + 1
				if call > 1 {
					want = fmt.Sprintf("/api/workspace/todos?page=%d&pageSize=100", page)
				}
				if call > tc.requests || r.Method != http.MethodGet || r.URL.RequestURI() != want || r.Header.Get("Authorization") != "Bearer test" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if call == 1 {
					_ = json.NewEncoder(w).Encode(map[string]any{"todos": pendingTodoRows(0, min(200, tc.total)), "counts": counts})
					return
				}
				offset := (page - 1) * 100
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": pendingTodoRows(offset, min(100, tc.total-offset)), "meta": map[string]any{"counts": counts},
					"pagination": map[string]int{"page": page, "pageSize": 100, "total": tc.total, "totalPages": (tc.total + 99) / 100},
				})
			}))
			defer server.Close()
			list, err := NewClient(server.URL, server.Client()).CommandTodos(t.Context(), "test")
			if err != nil || len(list.Todos) != tc.tasks || int(requests.Load()) != tc.requests || list.Limited != (tc.total > tc.tasks) {
				t.Fatalf("rows=%d reads=%d limited=%t err=%v", len(list.Todos), requests.Load(), list.Limited, err)
			}
			for i, row := range list.Todos {
				if row["id"] != strconv.Itoa(i+1) {
					t.Fatalf("row %d has ID %v", i+1, row["id"])
				}
			}
		})
	}
}

func TestCommandTodosRejectsPartialResults(t *testing.T) {
	for _, problem := range []string{"clipped first read", "duplicate ID", "missing ID", "wrong page", "wrong size", "total drift", "page count drift", "changed counts", "short page", "bad status order", "missing metadata", "malformed", "unavailable", "retry"} {
		t.Run(problem, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := requests.Add(1)
				if call == 1 {
					first := pendingTodoRows(0, 200)
					if problem == "clipped first read" {
						first = first[:100]
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"todos": first, "counts": map[string]int{"incomplete": 237}})
					return
				}
				if r.Method != http.MethodGet || r.URL.RawQuery != "page=3&pageSize=100" {
					t.Errorf("read repeated or changed: %s", r.URL)
				}
				pg := map[string]int{"page": 3, "pageSize": 100, "total": 237, "totalPages": 3}
				rows := pendingTodoRows(200, 37)
				counts := map[string]int{"incomplete": 237}
				switch problem {
				case "duplicate ID":
					rows[1]["id"] = "200"
				case "missing ID":
					delete(rows[0], "id")
				case "wrong page":
					pg["page"] = 2
				case "wrong size":
					pg["pageSize"] = 50
				case "total drift":
					pg["total"] = 236
				case "page count drift":
					pg["totalPages"] = 4
				case "changed counts":
					counts["incomplete"] = 236
					counts["completed"] = 1
				case "short page":
					rows = rows[:36]
				case "bad status order":
					rows[0]["completed"] = true
				case "missing metadata":
					counts = nil
				case "malformed":
					_, _ = w.Write([]byte("{"))
					return
				case "unavailable", "retry":
					if problem == "unavailable" || call == 2 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": rows, "pagination": pg, "meta": map[string]any{"counts": counts}})
			}))
			defer server.Close()
			list, err := NewClient(server.URL, server.Client()).CommandTodos(t.Context(), "test")
			if problem == "retry" {
				if err != nil || len(list.Todos) != 237 || requests.Load() != 3 {
					t.Fatalf("rows=%d reads=%d err=%v", len(list.Todos), requests.Load(), err)
				}
				return
			}
			wantRequests, wantStage := int32(2), ReadValidation
			switch problem {
			case "clipped first read":
				wantRequests = 1
			case "unavailable":
				wantRequests, wantStage = 4, ReadBody
			case "malformed":
				wantStage = ReadDecode
			}
			if list.Todos != nil || err == nil || list.FailedAt != wantStage || requests.Load() != wantRequests || (wantStage == ReadValidation && !errors.Is(err, ErrInconsistentTodoList)) {
				t.Fatalf("rows=%d reads=%d stage=%v err=%v", len(list.Todos), requests.Load(), list.FailedAt, err)
			}
		})
	}
}

func TestFilteredTodoReadIgnoresAccountWideCount(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) != 1 || r.URL.Query().Get("completed") != "false" || r.URL.Query().Get("limit") != "200" || r.URL.Query().Has("page") {
			t.Errorf("unexpected filtered read %s", r.URL)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"todos": pendingTodoRows(0, 200), "counts": map[string]int{"incomplete": 237}})
	}))
	defer server.Close()
	list, err := NewClient(server.URL, server.Client()).TodosWithOptions(t.Context(), "test", TodoListOptions{Completed: "false", DueBefore: "2026-12-13T18:00:00+08:00"})
	if err != nil || len(list.Todos) != 200 || requests.Load() != 1 {
		t.Fatalf("rows=%d reads=%d err=%v", len(list.Todos), requests.Load(), err)
	}
}
