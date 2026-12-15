package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestCatalogDetailRecoveryUsesOnlyTheTypedNotFound(t *testing.T) {
	cases := []struct{ command, path, search string }{
		{"课程 查看 2147000000", "/api/catalog/courses/2147000000", "课程 搜索 数学分析"},
		{"教学班 查看 2147000000", "/api/catalog/sections/2147000000", "教学班 搜索 高等数学"},
		{"老师 查看 2147000000", "/api/catalog/teachers/2147000000", "老师 搜索 张"},
	}
	for _, tc := range cases {
		for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("%s/%d", tc.command, status), func(t *testing.T) {
				var reads atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					reads.Add(1)
					if r.Method != http.MethodGet || r.URL.Path != tc.path || r.Header.Get("Authorization") != "" {
						t.Errorf("unexpected catalog request: %s %s", r.Method, r.URL.Path)
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = fmt.Fprint(w, `{"error":"fixture error"}`)
				}))
				defer server.Close()
				handler := Handler{Life: life.NewClient(server.URL, server.Client())}
				outcome, handled := handler.HandleOutcome(t.Context(), Input{
					Text: tc.command, Identity: store.Identity{Platform: "napcat", ConversationType: "group", ConversationID: "100", UserID: "42"},
				})
				if !handled || reads.Load() != 1 {
					t.Fatalf("handled=%v reads=%d, want one catalog read", handled, reads.Load())
				}
				if status == http.StatusNotFound {
					if outcome.Status != CapabilityOutcomeNotFound || outcome.Response.TextOrigin != ResponseTextOriginHostAction || outcome.Response.Image != nil ||
						!strings.HasSuffix(outcome.Response.Text, "\n"+tc.search) {
						t.Fatalf("missing detail outcome = %+v", outcome)
					}
				} else if outcome.Status != CapabilityOutcomeFailed || outcome.Response.TextOrigin == ResponseTextOriginHostAction ||
					strings.Contains(outcome.Response.Text, tc.search) {
					t.Fatalf("temporary error outcome = %+v", outcome)
				}
			})
		}
	}
}

func TestTeacherSearchKeepsTheCopyableDetailCommandOnAStorageCacheHit(t *testing.T) {
	var lookups atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected catalog request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/catalog/teachers":
			_, _ = fmt.Fprint(w, `{"data":[{"id":910019,"jwId":789,"code":"05142","namePrimary":"演示教师"}],"pagination":{"page":1,"pageSize":5,"total":1,"totalPages":1}}`)
		case "/api/catalog/teachers/910019":
			_, _ = fmt.Fprint(w, `{"id":910019,"jwId":789,"code":"05142","namePrimary":"演示教师"}`)
		default:
			t.Errorf("unexpected teacher lookup: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	state, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	client := life.NewClient(server.URL, server.Client())
	user := store.Identity{Platform: "napcat", ConversationType: "group", ConversationID: "100", UserID: "42"}
	for _, command := range []string{"老师 搜索 演示", "老师 演示"} {
		before := lookups.Load()
		for range 2 {
			handler := Handler{Life: client, PublicCache: NewPublicCommandCache(state, "catalog-copy-test", time.Hour, nil)}
			outcome, handled := handler.HandleOutcome(t.Context(), Input{Text: command, Identity: user})
			if !handled || outcome.Status != CapabilityOutcomeSuccess || outcome.Response.TextOrigin != ResponseTextOriginHostAction || outcome.Response.Image != nil ||
				!strings.Contains(outcome.Response.Text, "05142 演示教师") || !strings.Contains(outcome.Response.Text, "\n  老师 查看 910019") {
				t.Fatalf("teacher search outcome for %q = %+v", command, outcome)
			}
			if lookups.Load() != before+1 {
				t.Fatalf("teacher search %q made %d requests, want one", command, lookups.Load()-before)
			}
		}
	}
	handler := Handler{Life: client}
	detail, handled := handler.HandleOutcome(t.Context(), Input{Text: "老师 查看 910019", Identity: user})
	if !handled || detail.Status != CapabilityOutcomeSuccess || !strings.Contains(detail.Response.Text, "演示教师") ||
		detail.Response.TextOrigin == ResponseTextOriginHostAction || lookups.Load() != 3 {
		t.Fatalf("teacher detail outcome = %+v, requests = %d", detail, lookups.Load())
	}
}
