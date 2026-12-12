package commands

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Life-USTC/Bot/internal/life"
)

func TestAcademicSearchParameters(t *testing.T) {
	for _, tc := range []struct {
		input, path, field, value string
	}{
		{"老师搜索 department_id 5", "teachers", "departmentId", "5"},
		{"老师 搜索 院系ID 5", "teachers", "departmentId", "5"},
		{"课程搜索 category_id 2", "courses", "categoryId", "2"},
		{"教学班搜索 course_id 11", "sections", "courseId", "11"},
		{"课程 数", "courses", "name", "数"},
		{"教学班 数", "sections", "courseName", "数"},
		{"老师 𠮷", "teachers", "search", "𠮷"},
		{"老师 张三", "teachers", "search", "张三"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				want := url.Values{tc.field: {tc.value}, "pageSize": {"5"}}
				if r.URL.Path != "/api/catalog/"+tc.path || r.URL.Query().Encode() != want.Encode() {
					t.Errorf("unexpected catalog request %s", r.URL.RequestURI())
				}
				_, _ = w.Write([]byte(`{"data":[]}`))
			}))
			defer server.Close()
			handler := Handler{Life: life.NewClient(server.URL, server.Client())}
			reply, ok := handler.Handle(t.Context(), Input{Text: tc.input})
			if !ok || calls.Load() != 1 || reply == "" {
				t.Fatalf("got %q, handled=%t calls=%d", reply, ok, calls.Load())
			}
		})
	}
}

func TestInvalidCatalogSearchFiltersStayLocal(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()
	handler := Handler{Life: life.NewClient(server.URL, server.Client())}
	for _, input := range []string{
		"课程搜索 数学 category_id 0", "老师搜索 张 department_id x",
		"老师搜索 张 limit 101", "老师搜索 张 limit", "老师 搜索 张 数量 101",
		"教学班搜索 数学 teacher_id 2147483648", "教学班搜索 数学 teacher_code",
		"教学班搜索 数学 course_id 1 course_id 2",
	} {
		reply, ok := handler.Handle(t.Context(), Input{Text: input})
		if !ok || !strings.Contains(reply, "帮助：") {
			t.Errorf("%q expected command help, got %q, handled=%t", input, reply, ok)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid filters sent %d requests", calls.Load())
	}
}
