package life

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCompletionBatchRequiresCompleteUnambiguousResults(t *testing.T) {
	const (
		rejected = `{"todoId":"a","success":false,"completed":false,"error":{"code":"not_found","message":"private"}}`
		restored = `{"todoId":"b","success":true,"completed":false,"todo":{"id":"b","completed":false}}`
	)
	for _, tc := range []struct {
		name, results string
		homework      bool
	}{
		{"empty", "", false},
		{"missing", rejected, false},
		{"repeated", rejected + "," + rejected, false},
		{"foreign", rejected + "," + strings.ReplaceAll(restored, `"b"`, `"c"`), false},
		{"extra", rejected + "," + restored + "," + rejected, false},
		{"missing completed", rejected + "," + strings.Replace(restored, `"completed":false,`, "", 1), false},
		{"missing success", strings.Replace(rejected, `"success":false,`, "", 1) + "," + restored, false},
		{"wrong completed", strings.Replace(rejected, `"completed":false`, `"completed":true`, 1) + "," + restored, false},
		{"wrong todo", rejected + "," + strings.Replace(restored, `"id":"b"`, `"id":"a"`, 1), false},
		{"contradictory state", rejected + "," + strings.Replace(restored, `"completed":false}`, `"completed":true}`, 1), false},
		{"wrong code", strings.Replace(rejected, "not_found", "deleted", 1) + "," + restored, false},
		{"null", rejected + ",null", false},
		{"wrong flag type", rejected + "," + strings.Replace(restored, `true`, `"true"`, 1), false},
		{"malformed", rejected + ",", false},
		{"wrong resource", rejected + "," + restored, true},
		{"contradictory timestamp", `{"homeworkId":"a","success":true,"completed":false,"completedAt":null},{"homeworkId":"b","success":true,"completed":false,"completedAt":"2026-01-01T01:00:00Z"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writes.Add(1)
				_, _ = fmt.Fprintf(w, `{"results":[%s]}`, tc.results)
			}))
			defer s.Close()
			client := NewClient(s.URL, s.Client())
			send := client.SetTodoCompletions
			if tc.homework {
				send = client.SetHomeworkCompletions
			}
			got, err := send(t.Context(), "token", []CompletionItem{{ID: "a"}, {ID: "b"}})
			if !errors.Is(err, ErrUnconfirmedCompletionBatch) || got != nil || writes.Load() != 1 {
				t.Fatalf("got %#v, err=%v, writes=%d", got, err, writes.Load())
			}
		})
	}
}

func TestCompletionBatchInterruptedBodyIsUnconfirmed(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte(`{"results":[{"homeworkId":"a","completed":false,"completedAt":null,"success":true}]}`))
	}))
	defer s.Close()
	client := NewClient(s.URL, s.Client())
	got, err := client.SetHomeworkCompletions(t.Context(), "token", []CompletionItem{{ID: "a"}})
	if !errors.Is(err, ErrUnconfirmedCompletionBatch) || got != nil || calls.Load() != 1 {
		t.Fatalf("got %#v, err=%v, calls=%d", got, err, calls.Load())
	}
}

func TestCompletionBatchRequestBounds(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var results []string
		for i := 99; i >= 0; i-- {
			results = append(results, fmt.Sprintf(`{"homeworkId":"h%d","completed":false,"completedAt":null,"success":true}`, i))
		}
		_, _ = fmt.Fprintf(w, `{"results":[%s]}`, strings.Join(results, ","))
	}))
	defer s.Close()
	client := NewClient(s.URL, s.Client())
	items := make([]CompletionItem, 101)
	for i := range items {
		items[i].ID = fmt.Sprintf("h%d", i)
	}
	for _, bad := range [][]CompletionItem{nil, {{ID: " "}}, {{ID: "a "}}, {{ID: "a"}, {ID: "a", Completed: true}}, items} {
		_, err := client.SetTodoCompletions(t.Context(), "token", bad)
		if !errors.Is(err, ErrInvalidCompletionBatch) || calls.Load() != 0 {
			t.Fatalf("invalid todos: err=%v calls=%d", err, calls.Load())
		}
		_, err = client.SetHomeworkCompletions(t.Context(), "token", bad)
		if !errors.Is(err, ErrInvalidCompletionBatch) || calls.Load() != 0 {
			t.Fatalf("invalid homework: err=%v calls=%d", err, calls.Load())
		}
	}
	got, err := client.SetHomeworkCompletions(t.Context(), "token", items[:100])
	if err != nil || len(got) != 100 || calls.Load() != 1 {
		t.Fatalf("got %d results, err=%v calls=%d", len(got), err, calls.Load())
	}
	for i, result := range got {
		if result.ID != items[i].ID || !result.Success {
			t.Fatalf("result %d = %+v", i, result)
		}
	}
}
