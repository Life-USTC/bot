package commands

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestMutationPreflightFreezesTargetsBeforeListChanges(t *testing.T) {
	items := []map[string]any{{"id": "a", "title": "第一项"}, {"id": "b", "title": "第二项"}, {"id": "c", "title": "第三项"}}
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/todos":
			_ = json.NewEncoder(w).Encode(map[string]any{"todos": items})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/workspace/todos/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/workspace/todos/")
			deleted = append(deleted, id)
			remaining := make([]map[string]any, 0, len(items))
			for _, item := range items {
				if item["id"] != id {
					remaining = append(remaining, item)
				}
			}
			items = remaining
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	ident := testIdentity()
	handler := testAuthedHandler(t, server, ident)
	invocation := ParseCommand("待办 删除 1,2").Invocation
	var descriptions []CapabilityInvocationDescription
	for _, expanded := range ExpandMutationInvocations(invocation) {
		description, err := handler.DescribeInvocation(t.Context(), Input{Identity: ident}, expanded.ID(), expanded.Args)
		if err != nil {
			t.Fatal(err)
		}
		descriptions = append(descriptions, description)
	}
	if len(descriptions) != 2 || descriptions[0].Invocation.Args[1] != "id:a" || descriptions[1].Invocation.Args[1] != "id:b" || !strings.Contains(descriptions[1].Receipt.Subject, "第二项") {
		t.Fatalf("descriptions=%#v", descriptions)
	}
	for _, description := range descriptions {
		outcome, err := handler.ExecuteCapability(t.Context(), Input{Identity: ident}, description.Invocation.ID(), description.Invocation.Args)
		if err != nil || outcome.Status != CapabilityOutcomeSuccess {
			t.Fatalf("outcome=%#v err=%v", outcome, err)
		}
	}
	if !reflect.DeepEqual(deleted, []string{"a", "b"}) {
		t.Fatalf("deleted=%v", deleted)
	}
}

func TestPersonalTargetConfirmationUsesTheFullTitle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/workspace/todos" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"todos":[{"id":"a","title":"报告 05"},{"id":"b","title":"报告 06"}]}`))
	}))
	defer server.Close()
	input := Input{Identity: testIdentity()}
	handler := testAuthedHandler(t, server, input.Identity)
	for _, action := range []string{"done", "undo", "delete"} {
		desc, err := handler.DescribeInvocation(t.Context(), input, CapabilityTodo, []string{action, "报告", "06"})
		if err != nil || desc.Receipt == nil || !reflect.DeepEqual(desc.Invocation.Args, []string{action, "id:b"}) {
			t.Fatalf("%q: description=%+v err=%v", action, desc, err)
		}
	}
	desc, err := handler.DescribeInvocation(t.Context(), input, CapabilityTodo, []string{"update", "2", "title", "新", "标题"})
	if err != nil || !reflect.DeepEqual(desc.Invocation.Args, []string{"update", "id:b", "title", "新", "标题"}) {
		t.Fatalf("update description=%+v err=%v", desc, err)
	}
	for _, kind := range []CapabilityID{CapabilityTodo, CapabilityHomework} {
		desc, err := handler.DescribeInvocation(t.Context(), input, kind, []string{"done", "id:a,id:b"})
		if !errors.Is(err, errCapabilityMutationMustExpand) || desc.Receipt != nil {
			t.Fatalf("unexpanded %s: description=%+v err=%v", kind, desc, err)
		}
	}
}

func TestExactTargetIDDoesNotFallBackToAnotherItem(t *testing.T) {
	items := []map[string]any{{"id": "a", "title": "报告甲"}, {"id": "b", "title": "报告乙"}}
	if _, ok := resolveByTarget(items, "报告"); ok {
		t.Fatal("ambiguous title selected a target")
	}
	if _, ok := resolveByTarget(items, "id:missing"); ok {
		t.Fatal("missing exact ID selected a target")
	}
	numeric := []map[string]any{{"id": "2", "title": "实际ID"}, {"id": "other", "title": "第二条"}}
	got, ok := resolveByTarget(numeric, "id:2")
	if !ok || got["id"] != "2" {
		t.Fatalf("explicit numeric ID=%#v", got)
	}
}

func TestPersonalTargetNumbersAreOnlyPositions(t *testing.T) {
	overflow := strings.Repeat("8", 40)
	items := []map[string]any{
		{"id": "7", "title": "第 9 章 0 -1 +5"},
		{"id": "b", "title": overflow + " 项目"},
	}
	for _, target := range []string{"9", "９", "𝟿", "0", "-1", "+5", "7", overflow} {
		if item, ok := resolveByTarget(items, target); ok {
			t.Errorf("invalid position %q matched %#v", target, item)
		}
	}
	for target, want := range map[string]string{
		"id:7": "7", "第 ９ 章": "7", " １ ": "7", "𝟸": "b", "b": "b", overflow + " 项目": "b",
	} {
		if item, ok := resolveByTarget(items, target); !ok || item["id"] != want {
			t.Errorf("target %q got %#v, want %q", target, item, want)
		}
	}
}

func TestMissingPersonalPositionCannotPrepareOrExecuteMutation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/todos":
			_, _ = w.Write([]byte(`{"todos":[{"id":"a","title":"第 9 章"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/homeworks":
			_, _ = w.Write([]byte(`{"pagination":{"page":1,"totalPages":1},"data":[{"id":"b","title":"第 9 章","completionRequired":true}]}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	ident := testIdentity()
	handler := testAuthedHandler(t, server, ident)
	for _, command := range []string{"td delete 9", "td done ９", "td undo 𝟿", "td update 9 title 新标题", "作业 done 9", "作业 undo 9"} {
		input := Input{Identity: ident, Text: command}
		inv := ParseCommand(command).Invocation
		if _, err := handler.DescribeInvocation(t.Context(), input, inv.ID(), inv.Args); !errors.Is(err, errCapabilityPersonalTarget) {
			t.Errorf("%q preflight got %v, want missing target", command, err)
		}
		outcome, handled := handler.HandleOutcome(t.Context(), input)
		if !handled || outcome.Status != CapabilityOutcomeNotFound || !strings.Contains(outcome.Response.Text, "看编号") {
			t.Errorf("%q got %#v, handled=%v", command, outcome, handled)
		}
	}
}
