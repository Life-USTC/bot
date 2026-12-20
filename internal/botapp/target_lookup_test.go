package botapp

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestTargetLookupFailureRepliesOnceWithoutWriting(t *testing.T) {
	for _, tc := range []struct {
		text     string
		status   int
		want     string
		platform bool
	}{
		{"待办完成1", 404, "没有找到", false},
		{"待办恢复1", 403, "没有访问权限", false},
		{"待办删除1", 429, "请求较多", false},
		{"作业完成1", 503, "暂时不可用", false},
		{"作业恢复1", 408, "超时", false},
		{"收藏 CONT5103P.01", 502, "暂时不可用", false},
		{"取消收藏 CONT5103P.01", 404, "没有找到", false},
		{"待办 完成 1", 200, "不完整", false},
		{"删除提醒1", 503, "暂时不可用", true},
		{"周期提醒 同步 1", 0, "登录", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			var reads atomic.Int32
			chat := newCardConversation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || tc.status == 0 {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, `{"error":"private-response"}`)
			})
			if tc.platform {
				cred := store.Credential{ClientID: "fixture", AccessToken: "access", Resource: chat.server.URL, Scope: auth.RequestedScope(), ExpiresAt: time.Now().Add(time.Hour)}
				if err := chat.db.SaveCredential(t.Context(), identityForInbound(jobInbound("seed", "")), cred); err != nil {
					t.Fatal(err)
				}
			}
			reply := chat.turn(t, "action", tc.text, "")
			if (reads.Load() == 0) != (tc.status == 0) || !strings.Contains(reply, tc.want) || !strings.Contains(reply, "未执行") || strings.Contains(reply, "private-response") || strings.Contains(reply, "待确认") {
				t.Fatalf("reads=%d reply=%q", reads.Load(), reply)
			}
		})
	}
}

func TestBatchLookupFailureDiscardsPreviouslyResolvedTargets(t *testing.T) {
	var reads atomic.Int32
	chat := newCardConversation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/catalog/sections" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("search") {
		case "CS1001.01":
			_, _ = fmt.Fprint(w, `{"data":[{"id":12,"code":"CS1001.01","course":{"nameCn":"线性代数"},"teachers":[{"nameCn":"张老师"}],"semester":{"id":17,"nameCn":"2026秋"}}],"pagination":{"page":1,"pageSize":100,"total":1,"totalPages":1}}`)
		case "CS1002.01":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Error("unexpected section")
		}
	})
	reply := chat.turn(t, "batch", "订阅 取消 CS1001.01 CS1002.01 semester_id 17", "")
	if reads.Load() != 2 || !strings.Contains(reply, "未执行") || strings.Contains(reply, "待确认") {
		t.Fatalf("reads=%d reply=%q", reads.Load(), reply)
	}
	chat.reopen(t)
	if reply := chat.turn(t, "confirm", "确认", ""); strings.Contains(reply, "已完成") || reads.Load() != 2 {
		t.Fatalf("unexpected pending action: %q", reply)
	}
}
