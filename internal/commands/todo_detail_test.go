package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Life-USTC/client-core/server/openapi"
)

const todoDetailFixture = `{"id":"todo-201","title":"实验报告","content":"西区提交纸质报告。","completed":true,"priority":"high","dueAt":"2027-01-01T09:00:00Z","createdAt":"2026-12-31T10:00:00Z","updatedAt":"2027-01-01T11:00:00Z"}`

func TestTodoDetailReadsExactlyOnePrivateItem(t *testing.T) {
	for _, command := range []string{
		"td get id:todo-201", "待办 查看 ID:todo-201", "td GET id:todo-201",
		"td get id：todo-201", "待办 查看 id：todo-201",
	} {
		t.Run(command, func(t *testing.T) {
			policy := ParseCommand(command).Invocation.Policy()
			if policy.Effect != EffectRead || policy.DataScope != DataScopeUserPrivate {
				t.Fatal(policy)
			}
			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/workspace/todos/todo-201" || r.Header.Get("Authorization") != "Bearer access" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, todoDetailFixture)
			}))
			defer server.Close()
			ident := testIdentity()
			outcome, handled := testAuthedHandler(t, server, ident).HandleOutcome(t.Context(), Input{Text: command, Identity: ident})
			if !handled || outcome.Status != CapabilityOutcomeSuccess || reads.Load() != 1 {
				t.Fatalf("handled=%t status=%s reads=%d", handled, outcome.Status, reads.Load())
			}
			for _, want := range []string{"实验报告", "已完成", "高", "截止（北京时间）：\n2027-01-01 17:00", "西区提交纸质报告。"} {
				if !strings.Contains(outcome.Response.Text, want) {
					t.Errorf("missing %q in reply %q", want, outcome.Response.Text)
				}
			}
			data, ok := outcome.Response.Data.(map[string]any)
			item, typed := data["item"].(openapi.TodoItemSchema)
			if !ok || !typed || item.Id != "todo-201" || data["operation"] != "detail" {
				t.Fatalf("structured detail = %#v", outcome.Response.Data)
			}
		})
	}
}

func TestTodoDetailRejectsAmbiguousAndSharedRequestsWithoutFetching(t *testing.T) {
	for _, tc := range []struct {
		command string
		group   bool
	}{
		{command: "td get"},
		{command: "td GET"},
		{command: "td get id"},
		{command: "td get ID："},
		{command: "td get id=todo-201"},
		{command: "待办 查看 id＝todo-201"},
		{command: "待办 查看 ID:"},
		{command: "待办 查看 id:todo-201 id:todo-202"},
		{command: "td get id:todo-201,id:todo-202"},
		{command: "td get id:.."},
		{command: "td get id:todo-201", group: true},
		{command: "待办 查看 id:todo-201", group: true},
	} {
		t.Run(tc.command, func(t *testing.T) {
			ident := testIdentity()
			if tc.group {
				ident.ConversationType = "group"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer server.Close()
			outcome, handled := testAuthedHandler(t, server, ident).HandleOutcome(t.Context(), Input{Text: tc.command, Identity: ident})
			if tc.group {
				if (handled && outcome.Status != CapabilityOutcomeForbidden) || outcome.Response.Data != nil {
					t.Fatalf("group lookup exposed a result: %+v", outcome)
				}
				return
			}
			if !handled || outcome.Status != CapabilityOutcomeInvalidInput || outcome.Response.Data != nil {
				t.Fatalf("invalid lookup outcome = %+v, handled=%t", outcome, handled)
			}
		})
	}
}

func TestTodoDetailUnavailableOrIncompleteDoesNotShowAnItem(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		status         int
		want           CapabilityOutcomeStatus
	}{
		{"not found", `{"message":"private fixture"}`, http.StatusNotFound, CapabilityOutcomeNotFound},
		{"wrong ID", strings.Replace(todoDetailFixture, "todo-201", "todo-202", 1), http.StatusOK, CapabilityOutcomeFailed},
		{"missing completed", strings.Replace(todoDetailFixture, `"completed":true,`, "", 1), http.StatusOK, CapabilityOutcomeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ident := testIdentity()
			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/todos/todo-201" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.response)
			}))
			defer server.Close()
			outcome, handled := testAuthedHandler(t, server, ident).HandleOutcome(t.Context(), Input{Text: "待办 查看 id:todo-201", Identity: ident})
			if !handled || reads.Load() != 1 || outcome.Status != tc.want || outcome.Response.Data != nil ||
				strings.Contains(outcome.Response.Text, "实验报告") || strings.Contains(outcome.Response.Text, "private fixture") {
				t.Fatalf("unexpected lookup outcome: %+v, reads=%d", outcome, reads.Load())
			}
		})
	}
}

func TestTodoDetailKeepsLongNotesInCopyableText(t *testing.T) {
	const noteLine = "实际提交步骤请查看纸质表格。"
	note := strings.Repeat(noteLine+"\n", 70)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/todos/todo-201" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		response := strings.Replace(todoDetailFixture, `"西区提交纸质报告。"`, fmt.Sprintf("%q", note), 1)
		response = strings.Replace(response, `"dueAt":"2027-01-01T09:00:00Z"`, `"dueAt":null`, 1)
		response = strings.Replace(response, `"completed":true`, `"completed":false`, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, response)
	}))
	defer server.Close()
	ident := testIdentity()
	outcome, handled := testAuthedHandler(t, server, ident).HandleOutcome(t.Context(), Input{Text: "td get id:todo-201", Identity: ident})
	if !handled || outcome.Status != CapabilityOutcomeSuccess ||
		outcome.Response.Image != nil || outcome.Response.TextOrigin != ResponseTextOriginHostAction ||
		strings.Count(outcome.Response.Text, noteLine) != 70 ||
		!strings.Contains(outcome.Response.Text, "截止：未设置") || !strings.Contains(outcome.Response.Text, "状态：未完成") {
		t.Fatal("the full long note and missing deadline must remain readable as text")
	}
}
