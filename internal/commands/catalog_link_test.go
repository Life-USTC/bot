package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestRetiredDirectoriesOnlyReturnWebsiteLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("web link made an API call: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	h := Handler{Life: life.NewClient(server.URL, server.Client())}
	for input, path := range map[string]string{
		"我的收藏": "/search?list=saved", "收藏夹 班级": "/catalog/sections?list=saved",
		"我的收藏 课程": "/catalog/courses?list=saved", "我的收藏 教师": "/catalog/teachers?list=saved",
		"全部收藏 活动": "/catalog/young-events?list=saved", "我的收藏 教室": "/catalog/rooms?list=saved",
		"我的收藏 主办方":            "/catalog/young-organizers?list=saved",
		"saved organizer":     "/catalog/young-organizers?list=saved",
		"我的收藏 主办方 private-id": "/search?list=saved",
		"我的收藏 新闻":             "/news?list=saved", "我的收藏 活动 private-keyword": "/search?list=saved",
		"我的班级 身份 12345 旁听":   "/catalog/sections?list=saved",
		"第二课堂 主办方关注 org off": "/catalog/young-organizers?list=saved",

		"帮我查王老师的课":                                   "/catalog/teachers",
		"班级收藏 身份 12345 旁听":                           "/catalog/sections?list=saved",
		"课程 订阅 身份 12345 旁听":                          "/catalog/sections?list=saved",
		"subscription kind 12345 teaching_assistant": "/catalog/sections?list=saved",
		"课程":               "/catalog/courses",
		"课程 帮助":            "/catalog/courses",
		"帮助 课程搜索":          "/catalog/courses",
		"帮助 course_search": "/catalog/courses",
		"课程 查看":            "/catalog/courses",
		"课程 123":           "/catalog/courses/123",
		"课程 搜索 123":        "/catalog/courses?search=123",
		"老师 搜索 token abc":  "/catalog/teachers",
		"课程 查看 123":        "/catalog/courses/123",
		"课程 查看 001548":     "/catalog/courses?search=001548",
		"课程 code:1548":     "/catalog/courses?search=1548",
		"课程 搜索 关键词 数学分析 培养层次ID 1 数量 8": "/catalog/courses?search=" + url.QueryEscape("数学分析"),
		"/course_search C++":                  "/catalog/courses?search=C%2B%2B",
		"教学班 搜索 课程ID 11 老师代码 T001":            "/catalog/sections",
		"教学班 详情 123":                          "/catalog/sections/123",
		"课堂 数学分析 课表":                          "/catalog/sections?search=" + url.QueryEscape("数学分析"),
		"课堂 123 课表":                           "/catalog/sections/123#schedule",
		"教学班课表 123 2026-07-01 2026-07-07":     "/catalog/sections/123#schedule",
		"教学班 作业 123 第2页":                      "/catalog/sections/123#homework",
		"教学班 考试 123 第2页":                      "/catalog/sections/123#exams",
		"教学班 001548.06 考试":                    "/catalog/sections?search=001548.06",
		"教师 查看 42":                            "/catalog/teachers/42",
		"老师 搜索 陈 院系ID 12 数量 5":                "/catalog/teachers?search=" + url.QueryEscape("陈"),
		"老师 搜索 院系ID 5":                        "/catalog/teachers",
		"第二课堂":                                "/catalog/young-events",
		"二课 搜索 计院 讲座":                         "/catalog/young-events?search=" + url.QueryEscape("计院 讲座"),
		"第二课堂 日历 周":                           "/catalog/young-events/calendar",
		"第二课堂 列表 模块 智 搜索 讲座":                  "/catalog/young-events",
		"第二课堂 查看 Event-1":                     "/catalog/young-events/Event-1",
		"第二课堂 主办方 查看 Org-1":                   "/catalog/young-organizers/Org-1",
		"主办方 搜索 团委":                           "/catalog/young-organizers?search=" + url.QueryEscape("团委"),
		"第二课堂 评论 event-1 回复 comment-1 私密文字":   "/catalog/young-events/event-1",
		"第二课堂 收藏 活动 very-long-id 开":           "/catalog/young-events?list=saved",
		"主办方收藏 org-1 关":                       "/catalog/young-organizers?list=saved",
		"活动通知 已读 secret":                      "/workspace/notifications",
		"活动评论 https://example.net/token 我的评论": "/catalog/young-events",
		"课程 查看 ../../workspace/account":       "/catalog/courses",
		"老师 搜索 张?token=secret":                "/catalog/teachers",
		"第二课堂 查看 ..":                          "/catalog/young-events",
		"请帮我查一下有哪些教学班":                        "/catalog/sections",
		"现在能查询到二课都有哪些项目了吗":                    "/catalog/young-events",
	} {
		t.Run(input, func(t *testing.T) {
			for _, audience := range []string{"private", "group"} {
				id := store.Identity{Platform: "napcat", ConversationType: audience, UserID: "42", ConversationID: "42"}
				out, ok := h.HandleOutcome(t.Context(), Input{Text: input, Identity: id})
				got := out.Response
				if !ok || out.Status != CapabilityOutcomeSuccess || got.Text != server.URL+path || got.TextOrigin != ResponseTextOriginHostAction || got.Image != nil || len(got.Images) != 0 {
					t.Errorf("%s got %#v, want just %s", audience, out, server.URL+path)
				}
			}
		})
	}
}

func TestQueuedCatalogInvocationsDoNotRestoreRemovedTools(t *testing.T) {
	h := Handler{Life: life.NewClient("https://life.example", http.DefaultClient)}
	for _, tc := range []struct {
		id   CapabilityID
		args []string
		path string
	}{
		{"subscription", []string{"kind", "12345", "auditor"}, "/catalog/sections?list=saved"},
		{"course_search", []string{"keyword", "math", "limit", "5"}, "/catalog/courses?search=math"},
		{"section_homeworks", []string{"23"}, "/catalog/sections/23#homework"},
		{"teacher_by_id", []string{"284"}, "/catalog/teachers/284"},
		{"young_comment", []string{"event1", "回复", "old-id", "private text"}, "/catalog/young-events/event1"},
		{"young_subscription", []string{"organizer", "org-1", "on"}, "/catalog/young-organizers?list=saved"},
		{"young_notification", []string{"read", "old-id"}, "/workspace/notifications"},
	} {
		inv, ok := RestoreInvocation(tc.id, tc.args)
		if !ok || !inv.IsDirectoryLink() || inv.Policy().Effect != EffectRead {
			t.Fatalf("restored %s as %#v", tc.id, inv)
		}
		response, ok := h.HandleInvocationResponse(t.Context(), Input{Identity: testIdentity()}, inv)
		if !ok || response.Text != "https://life.example"+tc.path || response.Image != nil {
			t.Errorf("%s returned %#v", tc.id, response)
		}
	}
	usage, err := json.Marshal(CapabilityUsages())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"course", "section", "teacher", "course_search", "section_search", "teacher_search", "course_by_jw_id", "section_by_jw_id", "teacher_by_id", "section_homeworks", "section_exams", "section_schedules", "young_event", "young_organizer", "young_calendar", "young_comment"} {
		if _, ok := CapabilityDescriptorFor(CapabilityID(id)); ok || strings.Contains(string(usage), `"id":"`+id+`"`) {
			t.Errorf("retired capability %s is discoverable", id)
		}
	}
	for _, shared := range []bool{false, true} {
		for _, doc := range []string{HelpOverview(shared), CommandManual(shared), helpRichText(shared, "快捷入口")} {
			for _, term := range []string{"课程搜索", "查看老师详情", "教学班 搜索", "第二课堂 搜索", "第二课堂 查看", "youngId", "organizerId", "teacher_search", "course_search", "section_search"} {
				if strings.Contains(doc, term) {
					t.Errorf("still recommends %s in %s", term, doc)
				}
			}
		}
	}
}

func TestDirectoryIntentLeavesPersonalAndCompositeRequestsAlone(t *testing.T) {
	h := Handler{Life: life.NewClient("https://life.example", http.DefaultClient)}
	for _, input := range []string{"我明天有哪些课程", "请帮我查一下周二课表", "周二课程有哪些", "我有哪些已选课程", "我有哪些老师布置的作业", "请帮我查询我的活动收藏", "查询课程，顺便查校车", "查一下明天的课和考试", "我有哪些二课通知", "今天第二节课在哪里", "我想查老师的课表", "有哪些课程\n帮我删除待办"} {
		if link := h.DirectoryLink(input); link != "" {
			t.Errorf("%q replaced by %q", input, link)
		}
	}
}

func TestPersonalActivityListsRemainPrivateAndOmitIDs(t *testing.T) {
	id := testIdentity()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		var item string
		switch r.URL.Path {
		case "/api/workspace/young-organizer-subscriptions":
			item = `{"organizerId":"hidden-org","organizer":{"id":"hidden-org","name":"活动组委会"}}`
		case "/api/workspace/young-event-subscriptions":
			item = `{"youngId":"hidden-event","event":{"youngId":"hidden-event","name":"科普讲座"}}`
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":[%s],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`, item)
	}))
	defer server.Close()
	h := testAuthedHandler(t, server, id)
	for input, name := range map[string]string{"我的活动": "科普讲座", "我的主办方": "活动组委会", "活动跟踪": "科普讲座", "主办方关注": "活动组委会", "活动收藏": "科普讲座", "主办方收藏": "活动组委会", "第二课堂 收藏 活动": "科普讲座", "第二课堂 主办方收藏": "活动组委会", "第二课堂 收藏 主办方": "活动组委会"} {
		out, ok := h.HandleOutcome(t.Context(), Input{Text: input, Identity: id})
		data, _ := json.Marshal(out.Response.Data)
		target := "/catalog/young-events?list=saved"
		if name == "活动组委会" {
			target = "/catalog/young-organizers?list=saved"
		}
		if !ok || out.Status != CapabilityOutcomeSuccess || !strings.HasPrefix(out.Response.Text, "收藏的") || !strings.Contains(out.Response.Text, name) || !strings.Contains(out.Response.Text, server.URL+target) || strings.Contains(out.Response.Text+string(data), "hidden-") {
			t.Errorf("%s got %#v", input, out)
		}
		group := id
		group.ConversationType = "group"
		if out, _ := h.HandleOutcome(t.Context(), Input{Text: input, Identity: group}); out.Status != CapabilityOutcomeForbidden || strings.Contains(out.Response.Text, name) {
			t.Errorf("%s leaked to group: %#v", input, out)
		}
	}
}
