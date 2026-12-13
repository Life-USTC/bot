package life

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Life-USTC/client-core/server"
	"unicode/utf8"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("read failed")
}

func TestSearchCourses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/courses" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("search"); got != "math" {
			t.Fatalf("search = %q", got)
		}
		if got := r.URL.Query().Get("pageSize"); got != "2" {
			t.Fatalf("limit = %q", got)
		}
		_, _ = w.Write([]byte(`{"data":[{"code":"MATH1001","namePrimary":"Calculus"}]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	courses, err := client.SearchCourses(context.Background(), "math", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(courses) != 1 || courses[0]["code"] != "MATH1001" {
		t.Fatalf("unexpected courses %#v", courses)
	}
}

func TestSearchTeachers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/teachers" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if q := r.URL.Query(); q.Get("name") != "张" || q.Has("search") {
			t.Errorf("query = %q", q.Encode())
		}
		if got := r.URL.Query().Get("pageSize"); got != "3" {
			t.Fatalf("limit = %q", got)
		}
		_, _ = w.Write([]byte(`{"data":[{"code":"T001","namePrimary":"张三"}]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	teachers, err := client.SearchTeachers(context.Background(), " 张 ", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(teachers) != 1 || teachers[0]["namePrimary"] != "张三" {
		t.Fatalf("unexpected teachers %#v", teachers)
	}
}

func TestNewClientTrimsServerURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/metadata" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	client := NewClient(" "+server.URL+"/// ", server.Client())
	if err := client.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestClientSetsUserAgent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != userAgent {
			t.Fatalf("user-agent = %q", got)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if err := client.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRoomMapUsesPublicBareContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/catalog/rooms/3A204/map" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Fatalf("room map unexpectedly sent authorization %q", got)
		}
		_, _ = w.Write([]byte(`{"code":"3A204","building":"三教","floor":"2","status":"highlighted","imageUrl":"https://static.example/3A204.png","sourceImageUrl":"https://static.example/floor-2.png"}`))
	}))
	defer server.Close()

	room, err := NewClient(server.URL, server.Client()).RoomMap(context.Background(), " ３ａ２０４ ")
	if err != nil {
		t.Fatal(err)
	}
	if room.Code != "3A204" || room.Building != "三教" || room.Floor != "2" || room.Status != "highlighted" || room.ImageURL == "" || room.SourceImageURL == "" {
		t.Fatalf("room map = %#v", room)
	}
}

func TestNormalizeRoomCodeUsesNFKCAndUppercase(t *testing.T) {
	if got := NormalizeRoomCode(" ３ａ２０４ "); got != "3A204" {
		t.Fatalf("NormalizeRoomCode = %q, want 3A204", got)
	}
}

func TestRoomMapPreservesUnavailableNulls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":"GT-Z999","building":null,"floor":null,"status":"unavailable","imageUrl":null,"sourceImageUrl":null}`))
	}))
	defer server.Close()

	room, err := NewClient(server.URL, server.Client()).RoomMap(context.Background(), "GT-Z999")
	if err != nil {
		t.Fatal(err)
	}
	if room.Status != "unavailable" || room.Building != "" || room.Floor != "" || room.ImageURL != "" || room.SourceImageURL != "" {
		t.Fatalf("room map = %#v", room)
	}
}

func TestSearchTrimsQuery(t *testing.T) {
	seen := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.URL.Path] = true
		if got := r.URL.Query().Get("search"); got != "math" {
			t.Fatalf("%s search = %q", r.URL.Path, got)
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if _, err := client.SearchCourses(context.Background(), " math ", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SearchSections(context.Background(), " math ", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SearchTeachers(context.Background(), " math ", 5); err != nil {
		t.Fatal(err)
	}
	if !seen["/api/catalog/courses"] || !seen["/api/catalog/sections"] || !seen["/api/catalog/teachers"] {
		t.Fatalf("seen paths = %#v", seen)
	}
}

func TestSchedulesUsesDataList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/schedules" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token" {
			t.Fatalf("authorization = %q", got)
		}
		if got := r.URL.Query().Get("sectionId"); got != "101" {
			t.Fatalf("sectionId = %q", got)
		}
		_, _ = w.Write([]byte(`{"data":[{"startTime":"09:50","section":{"id":101}}]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	values := url.Values{"sectionId": []string{"101"}}
	schedules, err := client.Schedules(context.Background(), "token", values)
	if err != nil {
		t.Fatal(err)
	}
	if len(schedules) != 1 || schedules[0]["startTime"] != "09:50" {
		t.Fatalf("schedules = %#v", schedules)
	}
}

func TestBusPreferencesUsesAuthEndpoints(t *testing.T) {
	var gotBody BusPreferences
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer token" {
			t.Fatalf("authorization = %q", got)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspace/bus-preferences":
			_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":1,"preferredDestinationCampusId":4,"showDepartedTrips":true}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/workspace/bus-preferences":
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte(`{"preference":{"preferredOriginCampusId":2,"preferredDestinationCampusId":3,"showDepartedTrips":false}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	preferences, err := client.BusPreferences(context.Background(), "token")
	if err != nil {
		t.Fatal(err)
	}
	if preferences.PreferredOriginCampusID == nil || *preferences.PreferredOriginCampusID != 1 ||
		preferences.PreferredDestinationCampusID == nil || *preferences.PreferredDestinationCampusID != 4 ||
		!preferences.ShowDepartedTrips {
		t.Fatalf("preferences = %#v", preferences)
	}
	origin, destination := 2, 3
	preferences, err = client.SetBusPreferences(context.Background(), "token", BusPreferences{
		PreferredOriginCampusID:      &origin,
		PreferredDestinationCampusID: &destination,
		ShowDepartedTrips:            false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotBody.PreferredOriginCampusID == nil || *gotBody.PreferredOriginCampusID != 2 ||
		gotBody.PreferredDestinationCampusID == nil || *gotBody.PreferredDestinationCampusID != 3 ||
		gotBody.ShowDepartedTrips {
		t.Fatalf("body = %#v", gotBody)
	}
	if preferences.PreferredOriginCampusID == nil || *preferences.PreferredOriginCampusID != 2 ||
		preferences.PreferredDestinationCampusID == nil || *preferences.PreferredDestinationCampusID != 3 ||
		preferences.ShowDepartedTrips {
		t.Fatalf("saved preferences = %#v", preferences)
	}
}

func TestScheduleQuery(t *testing.T) {
	values := ScheduleQuery(" 101 ", " 2026-06-07T00:00:00Z ", "\t2026-06-07T23:59:59Z\n")
	if values.Get("sectionId") != "101" ||
		values.Get("dateFrom") != "2026-06-07T00:00:00Z" ||
		values.Get("dateTo") != "2026-06-07T23:59:59Z" ||
		values.Get("limit") != "100" {
		t.Fatalf("values = %s", values.Encode())
	}
}

func TestTodosTrimsCompletedFilter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.URL.Query()["completed"]; ok {
			t.Fatalf("completed query should be omitted: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"todos":[]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if _, err := client.Todos(context.Background(), "token", "   "); err != nil {
		t.Fatal(err)
	}
}

func TestTodosWithOptionsSendsFilters(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		if values.Get("completed") != "true" || values.Get("priority") != "high" || values.Get("dueBefore") != "2026-06-10" || values.Get("dueAfter") != "2026-06-01" {
			t.Fatalf("query = %s", values.Encode())
		}
		_, _ = w.Write([]byte(`{"todos":[]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	_, err := client.TodosWithOptions(context.Background(), "token", TodoListOptions{
		Completed: " true ",
		Priority:  " high ",
		DueBefore: " 2026-06-10 ",
		DueAfter:  " 2026-06-01 ",
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTodosRetriesTransientReadFailure(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests < 3 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"todos":[{"id":"todo-1"}]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	todos, err := client.Todos(context.Background(), "token", "false")
	if err != nil {
		t.Fatal(err)
	}
	if requests != 3 || len(todos) != 1 {
		t.Fatalf("requests = %d, todos = %#v", requests, todos)
	}
}

func TestTodosDoesNotRetryPermanentFailure(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		http.Error(w, "bad filter", http.StatusBadRequest)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if _, err := client.Todos(context.Background(), "token", "false"); err == nil {
		t.Fatal("expected error")
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
}

func TestCreateTodoTrimsTitle(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/todos" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"id":"todo-1"}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if _, err := client.CreateTodo(context.Background(), "token", " 写报告 "); err != nil {
		t.Fatal(err)
	}
	if gotBody["title"] != "写报告" {
		t.Fatalf("body = %#v", gotBody)
	}
}

func TestCreateTodoRejectsBlankTitle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	todo, err := client.CreateTodo(context.Background(), "token", " \n ")
	if err == nil || !strings.Contains(err.Error(), "todo title") {
		t.Fatalf("todo = %#v, err = %v", todo, err)
	}
	if todo != nil {
		t.Fatalf("todo = %#v, want nil", todo)
	}
}

func TestCreateTodoWithOptionsSendsOptionalFields(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/todos" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"id":"todo-1"}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	_, err := client.CreateTodoWithOptions(context.Background(), "token", TodoCreateOptions{
		Title:    " 写报告 ",
		Content:  " 读第一章 ",
		Priority: " high ",
		DueAt:    " 2026-06-10 ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotBody["title"] != "写报告" || gotBody["content"] != "读第一章" || gotBody["priority"] != "high" || gotBody["dueAt"] != "2026-06-10" {
		t.Fatalf("body = %#v", gotBody)
	}
}

func TestCompleteTodoTrimsID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/todos/todo-1" || r.Method != http.MethodPatch {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"success":true,"todo":{"id":"todo-1","completed":true}}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if err := client.CompleteTodo(context.Background(), "token", " todo-1 "); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteTodoRejectsBlankID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	err := client.CompleteTodo(context.Background(), "token", " \t ")
	if err == nil || !strings.Contains(err.Error(), "todo id") {
		t.Fatalf("err = %v", err)
	}
}

func TestUpdateTodoSendsChanges(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/todos/todo-1" || r.Method != http.MethodPatch {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"success":true,"todo":{"id":"todo-1","title":"写报告","completed":false}}`))
	}))
	defer server.Close()

	completed := false
	client := NewClient(server.URL, server.Client())
	todo, err := client.UpdateTodo(context.Background(), "token", " todo-1 ", TodoUpdateOptions{
		Title:     " 写报告 ",
		Content:   " 读第一章 ",
		Priority:  " high ",
		DueAt:     " 2026-06-10 ",
		Completed: &completed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if todo["id"] != "todo-1" || todo["title"] != "写报告" {
		t.Fatalf("updated todo = %#v", todo)
	}
	if gotBody["title"] != "写报告" || gotBody["content"] != "读第一章" || gotBody["priority"] != "high" || gotBody["dueAt"] != "2026-06-10" || gotBody["completed"] != false {
		t.Fatalf("body = %#v", gotBody)
	}
}

func TestUpdateTodoRejectsEmptyChanges(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	_, err := client.UpdateTodo(context.Background(), "token", "todo-1", TodoUpdateOptions{})
	if err == nil || !strings.Contains(err.Error(), "at least one change") {
		t.Fatalf("err = %v", err)
	}
}

func TestUpdateTodoRequiresCanonicalResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/todos/todo-1" || r.Method != http.MethodPatch {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	todo, err := client.UpdateTodo(context.Background(), "token", "todo-1", TodoUpdateOptions{Title: "新标题"})
	if todo != nil || !errors.Is(err, ErrUnconfirmedTodoWrite) {
		t.Fatalf("todo = %#v, err = %v", todo, err)
	}
}

func TestTodoWriteReadFailureKeepsHTTPRejectionsDistinct(t *testing.T) {
	checkWriteReadFailure(t, ErrUnconfirmedTodoWrite, func(client *Client) error {
		return client.DeleteTodo(t.Context(), "token", "todo-1")
	})
}

func checkWriteReadFailure(t *testing.T, unconfirmed error, write func(*Client) error) {
	t.Helper()
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden} {
		client := NewClient("https://life.test", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(errReader{})}, nil
		})})
		err := write(client)
		if status == http.StatusOK {
			if !errors.Is(err, unconfirmed) {
				t.Fatalf("expected unknown outcome, got %v", err)
			}
			continue
		}
		var httpErr HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode != status {
			t.Fatalf("expected HTTP %d, got %v", status, err)
		}
	}
}

func TestDeleteTodoTrimsID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/todos/todo-1" || r.Method != http.MethodDelete {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if err := client.DeleteTodo(context.Background(), "token", " todo-1 "); err != nil {
		t.Fatal(err)
	}
}

func TestSetHomeworkCompletionTrimsID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/homeworks/homework-1/completion" || r.Method != http.MethodPut {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if err := client.SetHomeworkCompletion(context.Background(), "token", " homework-1 ", true); err != nil {
		t.Fatal(err)
	}
}

func TestSetHomeworkCompletionRejectsBlankID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	err := client.SetHomeworkCompletion(context.Background(), "token", "\n", true)
	if err == nil || !strings.Contains(err.Error(), "homework id") {
		t.Fatalf("err = %v", err)
	}
}

func TestSetTodoCompletionsSendsBatch(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/todos/batch" || r.Method != http.MethodPatch {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token" {
			t.Fatalf("authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"results":[
			{"success":true,"completed":true,"todoId":"todo-1","todo":{"id":"todo-1","completed":true}},
			{"success":true,"completed":false,"todoId":"todo-2","todo":{"id":"todo-2","completed":false}}
		]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	_, err := client.SetTodoCompletions(context.Background(), "token", []CompletionItem{
		{ID: "todo-1", Completed: true},
		{ID: "todo-2", Completed: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	items, ok := gotBody["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("items = %#v", gotBody["items"])
	}
	first, _ := items[0].(map[string]any)
	if first["todoId"] != "todo-1" || first["completed"] != true {
		t.Fatalf("first item = %#v", first)
	}
	second, _ := items[1].(map[string]any)
	if second["todoId"] != "todo-2" || second["completed"] != false {
		t.Fatalf("second item = %#v", second)
	}
}

func TestSetTodoCompletionsReturnsHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad request"}`, http.StatusBadRequest)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	_, err := client.SetTodoCompletions(context.Background(), "token", []CompletionItem{{ID: "todo-1", Completed: true}})
	if err == nil {
		t.Fatal("expected error")
	}
	var httpErr HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
}

func TestSetHomeworkCompletionsSendsBatch(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/homeworks/completions" || r.Method != http.MethodPut {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"results":[
			{"success":true,"completed":true,"homeworkId":"hw-1","completedAt":"2026-12-12T12:00:00+08:00"}
		]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	_, err := client.SetHomeworkCompletions(context.Background(), "token", []CompletionItem{
		{ID: "hw-1", Completed: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	items, ok := gotBody["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("items = %#v", gotBody["items"])
	}
	first, _ := items[0].(map[string]any)
	if first["homeworkId"] != "hw-1" || first["completed"] != true {
		t.Fatalf("first item = %#v", first)
	}
}

func TestSubscriptionKindRejectsInvalidInputWithoutSending(t *testing.T) {
	client := NewClient("https://life.test", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid role change sent a request")
		return nil, nil
	})})
	for _, tc := range []struct {
		id   int64
		kind string
	}{{0, "regular"}, {2147483648, "auditor"}, {9401, "owner"}} {
		if data, err := client.SetSubscriptionKind(t.Context(), "token", tc.id, tc.kind); data != nil || err == nil {
			t.Fatalf("input %+v returned %v, %v", tc, data, err)
		}
	}
}

func TestSubscriptionKindReadFailurePreservesHTTPRejections(t *testing.T) {
	checkWriteReadFailure(t, ErrUnconfirmedSubscriptionKind, func(client *Client) error {
		data, err := client.SetSubscriptionKind(t.Context(), "token", 9401, "regular")
		if data != nil {
			t.Fatal("role change returned a result without a receipt")
		}
		return err
	})
}

func TestBulkSubscribeSectionsSendsCodes(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/subscriptions/batch" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{
			"action":"add","semester":{"id":42},"sections":[],"total":0,
			"matchedCodes":[],"unmatchedCodes":["MATH1001.01","CS1001.02"],
			"addedCount":0,"removedCount":0,"unchangedCount":0
		}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	out, err := client.BulkSubscribeSections(context.Background(), "token", []string{"MATH1001.01", "CS1001.02"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	codes, ok := gotBody["codes"].([]any)
	if !ok || len(codes) != 2 || codes[0] != "MATH1001.01" || codes[1] != "CS1001.02" {
		t.Fatalf("codes = %#v", gotBody["codes"])
	}
	if gotBody["action"] != "add" {
		t.Fatalf("action = %#v", gotBody["action"])
	}
	if out["addedCount"] != float64(0) || out["unchangedCount"] != float64(0) {
		t.Fatalf("out = %#v", out)
	}
}

func TestBulkSubscribeSectionsReturnsHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	_, err := client.BulkSubscribeSections(context.Background(), "token", []string{"MATH1001.01"}, 0)
	if err == nil {
		t.Fatal("expected error")
	}
	var httpErr HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestBulkUnsubscribeSectionsSendsCodes(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/subscriptions/batch" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{
			"action":"remove","semester":{"id":42},"total":2,
			"matchedCodes":["MATH1001.01","CS1001.02"],"unmatchedCodes":[],
			"sections":[{"id":12,"code":"MATH1001.01"},{"id":13,"code":"CS1001.02"}],
			"addedCount":0,"removedCount":0,"unchangedCount":2
		}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	out, err := client.BulkUnsubscribeSections(context.Background(), "token", []string{"MATH1001.01", "CS1001.02"}, 42)
	if err != nil {
		t.Fatal(err)
	}
	codes, ok := gotBody["codes"].([]any)
	if !ok || len(codes) != 2 || codes[0] != "MATH1001.01" || codes[1] != "CS1001.02" {
		t.Fatalf("codes = %#v", gotBody["codes"])
	}
	if gotBody["action"] != "remove" || gotBody["semesterId"] != "42" || out["removedCount"] != float64(0) {
		t.Fatalf("body=%#v out=%#v", gotBody, out)
	}
}

func TestAuthHeaderTrimsToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer token" {
			t.Fatalf("authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if _, err := client.Schedules(context.Background(), " token ", nil); err != nil {
		t.Fatal(err)
	}
}

func TestMatchSectionCodesTrimsSemesterID(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/sections/match-codes" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token" {
			t.Fatalf("authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"sections":[]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if _, err := client.MatchSectionCodes(context.Background(), "token", []string{"MATH1001.01"}, "  2026-spring  "); err != nil {
		t.Fatal(err)
	}
	if gotBody["semesterId"] != "2026-spring" {
		t.Fatalf("body = %#v", gotBody)
	}
}

func TestMatchSectionCodesTrimsCodes(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/sections/match-codes" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"sections":[]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if _, err := client.MatchSectionCodes(context.Background(), "token", []string{" MATH1001.01 ", " ", "CS1001.02"}, ""); err != nil {
		t.Fatal(err)
	}
	codes, ok := gotBody["codes"].([]any)
	if !ok || len(codes) != 2 || codes[0] != "MATH1001.01" || codes[1] != "CS1001.02" {
		t.Fatalf("body = %#v", gotBody)
	}
}

func TestMatchSectionCodesRejectsBlankCodes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	matches, err := client.MatchSectionCodes(context.Background(), "token", []string{" ", "\t"}, "")
	if err == nil || !strings.Contains(err.Error(), "section code") {
		t.Fatalf("matches = %#v, err = %v", matches, err)
	}
	if matches != nil {
		t.Fatalf("matches = %#v, want nil", matches)
	}
}

func TestGetReturnsHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	err := client.Health(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	var httpErr HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("error type = %T", err)
	}
	if httpErr.StatusCode != http.StatusServiceUnavailable || httpErr.Method != http.MethodGet || httpErr.Path != "/api/catalog/metadata" {
		t.Fatalf("http error = %#v", httpErr)
	}
}

func TestGetReturnsHTTPErrorForErrorBodyReadFailure(t *testing.T) {
	client := NewClient("https://life.test", &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       io.NopCloser(errReader{}),
		}, nil
	})})

	err := client.Health(context.Background())
	var httpErr HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("error type = %T", err)
	}
	if httpErr.StatusCode != http.StatusServiceUnavailable || !strings.Contains(httpErr.Body, "read response body: read failed") {
		t.Fatalf("http error = %#v", httpErr)
	}
}

func TestGetRejectsWhitespaceInsteadOfTypedJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/catalog/metadata" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(" \n\t "))
	}))
	defer server.Close()

	client := NewClient(server.URL, server.Client())
	if err := client.Health(context.Background()); err == nil {
		t.Fatal("whitespace response passed as typed metadata")
	}
}

func TestHTTPErrorString(t *testing.T) {
	if got := (HTTPError{
		Method:     http.MethodGet,
		Path:       "/api/catalog/metadata",
		StatusCode: http.StatusServiceUnavailable,
		Body:       "not ready",
	}).Error(); got != "GET /api/catalog/metadata returned 503: not ready" {
		t.Fatalf("HTTPError with body = %q", got)
	}
	if got := (HTTPError{
		Method:     http.MethodGet,
		Path:       "/api/catalog/metadata",
		StatusCode: http.StatusServiceUnavailable,
	}).Error(); got != "GET /api/catalog/metadata returned 503" {
		t.Fatalf("HTTPError without body = %q", got)
	}
}

func TestTrimBodyTruncatesByRune(t *testing.T) {
	got := server.ResponseExcerpt([]byte(strings.Repeat("错", 201)))
	if !utf8.ValidString(got) {
		t.Fatalf("trimmed body is invalid UTF-8: %q", got)
	}
	if utf8.RuneCountInString(got) != 200 {
		t.Fatalf("rune count = %d", utf8.RuneCountInString(got))
	}
	if got != strings.Repeat("错", 200) {
		t.Fatalf("trimmed body = %q", got)
	}
}

func TestMePreservesUnauthorizedWithoutProtocolFallback(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/api/account/profile" || r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		http.Error(w, `{"error":"Unauthorized"}`, http.StatusUnauthorized)
	}))
	defer server.Close()
	me, err := NewClient(server.URL, server.Client()).Me(context.Background(), "token")
	if !IsUnauthorized(err) || me != nil || requests != 1 {
		t.Fatalf("unauthorized response changed: %v, %v, %d requests", me, err, requests)
	}
}

func TestIsUnauthorized(t *testing.T) {
	if IsUnauthorized(nil) {
		t.Fatal("nil error reported unauthorized")
	}
	if !IsUnauthorized(errors.New(`GET /api/account/profile returned 401: {"error":"Unauthorized"}`)) {
		t.Fatal("401 error was not recognized")
	}
	if !IsUnauthorized(errors.New("GET /api/account/profile returned 401")) {
		t.Fatal("bodyless 401 error was not recognized")
	}
	if !IsUnauthorized(errors.New("GET /api/account/profile RETURNED 401: Unauthorized")) {
		t.Fatal("case-insensitive 401 error was not recognized")
	}
	if !IsUnauthorized(HTTPError{StatusCode: http.StatusUnauthorized}) {
		t.Fatal("typed 401 error was not recognized")
	}
	if IsUnauthorized(errors.New("GET /api/account/profile returned 500: nope")) {
		t.Fatal("non-401 error was recognized")
	}
	if IsUnauthorized(HTTPError{StatusCode: http.StatusInternalServerError}) {
		t.Fatal("typed non-401 error was recognized")
	}
}
