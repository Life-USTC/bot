package life

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestWorkspaceDeliveryRequiresACompleteUnreadWindow(t *testing.T) {
	for _, mode := range []string{"full", "empty", "missing total", "null total", "duplicate", "shift", "short", "read", "missing timestamp", "wrong page", "wrong page count"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				page, err := strconv.Atoi(q.Get("page"))
				if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/notifications/qq" || err != nil || page < 1 || page > 2 ||
					q.Get("pageSize") != "100" || q.Has("delivery") || q.Has("unread") || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Errorf("unexpected delivery read: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if mode == "missing total" || mode == "null total" {
					counts := map[string]any{"page": 1, "pageSize": 100, "totalPages": 1}
					if mode == "null total" {
						counts["total"] = nil
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "pagination": counts, "preference": nil, "nextReminderAt": nil})
					return
				}
				total, pages := 101, 2
				if mode == "empty" {
					total, pages = 0, 1
				} else if mode == "shift" && page == 2 {
					total++
				}
				rows := make([]WorkspaceNotification, 0)
				for i := (page - 1) * 100; i < min(page*100, total); i++ {
					n := WorkspaceNotification{Kind: "exam_changed", ID: fmt.Sprintf("campus:%d", i), SourceID: "001234567890123",
						CreatedAt: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC), Title: "期末考试", Body: "考场更改"}
					if i == 100 {
						switch mode {
						case "duplicate":
							n.ID = "campus:0"
						case "short":
							continue
						case "read":
							n.ReadAt = &n.CreatedAt
						case "missing timestamp":
							n.CreatedAt = time.Time{}
						}
					}
					rows = append(rows, n)
				}
				if mode == "wrong page" {
					page++
				}
				if mode == "wrong page count" {
					pages = 1
				}
				_ = json.NewEncoder(w).Encode(qqPage{QQDeliveries: QQDeliveries{Data: rows}, Pagination: YoungEventPagination{
					Page: page, PageSize: 100, Total: total, TotalPages: pages,
				}})
			}))
			defer server.Close()
			window, err := NewClient(server.URL, server.Client()).DeliveryNotifications(t.Context(), "fixture", time.Time{})
			result := window.Data
			switch mode {
			case "empty":
				if err != nil || len(result) != 0 {
					t.Fatalf("valid empty window failed: %v", err)
				}
			case "full":
				if err != nil || len(result) != 101 || result[100].ID != "campus:100" || result[0].SourceID != "001234567890123" {
					t.Fatalf("delivery data lost: %d, %v", len(result), err)
				}
			default:
				if err == nil || result != nil {
					t.Fatalf("partial delivery window escaped: %d, %v", len(result), err)
				}
			}
		})
	}
}

func TestNotificationLinks(t *testing.T) {
	const host = "https://campus.test"
	client := NewClient(host+"/", nil)
	for _, path := range []string{"/workspace/todos?id=abc", "/catalog/young-events/a%2Fb", "/catalog/sections/2026#exams"} {
		if got := client.NotificationURL(path); got != host+path {
			t.Errorf("link for %q = %q", path, got)
		}
	}
	for _, path := range []string{"", "https://elsewhere.test/", "//elsewhere.test", "/wrong/", "/workspace/line%0Aend", "/catalog/\\invalid"} {
		if got := client.NotificationURL(path); got != host+"/workspace/notifications" {
			t.Errorf("missing inbox fallback for %q: %q", path, got)
		}
	}
}
