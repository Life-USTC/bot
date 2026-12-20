package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/toolresult"
)

// Exercise the real history, model protocol, local tools, image references
// and durable replay. Only the model's choices and campus API are scripted.
func TestClarificationAndTwoReadsPreserveAvailableResults(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		t.Run(fmt.Sprintf("todos_unavailable_%v", unavailable), func(t *testing.T) {
			ctx := t.Context()
			db, err := store.Open(t.TempDir() + "/chat.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			id := store.Identity{Platform: "napcat", ConversationType: "private", UserID: "fixture", ConversationID: "fixture"}
			var weather, todos, requests atomic.Int32
			campus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected write %s", r.Method)
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/catalog/weather":
					if r.URL.Query().Get("locationKey") != "ustc-gaoxin" {
						t.Errorf("lost location %v", r.URL.Query())
					}
					weather.Add(1)
					_, _ = fmt.Fprintf(w, `{"location":{"key":"ustc-gaoxin","name":"高新校区"},"fetchedAt":%q,"providers":["amap"],"current":{"temperature":25,"feelsLike":25,"humidity":78,"windDirection":"东北","windSpeed":3,"condition":{"text":"阴","icon":"cloudy"}},"hourly":[],"daily":[],"alerts":[]}`, time.Now().Format(time.RFC3339))
				case "/api/workspace/todos":
					if r.Header.Get("Authorization") != "Bearer fixture" {
						t.Error("missing personal authorization")
					}
					todos.Add(1)
					if unavailable {
						http.Error(w, "unavailable", http.StatusBadRequest)
						return
					}
					_, _ = io.WriteString(w, `{"todos":[{"id":"opaque-example","title":"归还图书","completed":false}]}`)
				default:
					t.Errorf("unexpected campus path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer campus.Close()
			if err := db.SaveCredential(ctx, id, store.Credential{ClientID: "client", AccessToken: "fixture", Resource: campus.URL, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			const first = "帮我一起看下天气和待办"
			const question = "看本部还是高新校区？"
			const answer = "高新那边"
			server := newAgentTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				say := func(text string) {
					_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": text}, "finish_reason": "stop"}}})
				}
				switch requests.Add(1) {
				case 1:
					if !bytes.Contains(body, []byte(first)) {
						t.Error("missing original request")
					}
					say(question)
				case 2:
					for _, want := range []string{first, question, answer} {
						if !bytes.Contains(body, []byte(want)) {
							t.Errorf("missing conversation history %s", want)
						}
					}
					_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[
 {"id":"weather","type":"function","function":{"name":"run_bot_command","arguments":"{\"command\":\"天气 高新\"}"}},
 {"id":"todos","type":"function","function":{"name":"run_bot_command","arguments":"{\"command\":\"待办\"}"}}
 ]},"finish_reason":"tool_calls"}]}`)
				case 3:
					var prompt struct {
						Messages []struct {
							Role    string
							Content json.RawMessage
						}
					}
					if err := json.Unmarshal(body, &prompt); err != nil {
						t.Error(err)
					}
					results := map[string]toolresult.Result{}
					for _, msg := range prompt.Messages {
						if msg.Role != "tool" {
							continue
						}
						var raw string
						var result toolresult.Result
						if json.Unmarshal(msg.Content, &raw) != nil || json.Unmarshal([]byte(raw), &result) != nil {
							t.Error("invalid tool evidence")
							continue
						}
						results[result.Operation] = result
					}
					sky, task := results["weather"], results["todo"]
					if len(results) != 2 || sky.Status != "succeeded" || len(sky.Images) != 1 || task.Status == "" || unavailable == (task.Status == "succeeded") {
						t.Errorf("weather %q images=%d todo %q", sky.Status, len(sky.Images), task.Status)
						say("无法核对")
						return
					}
					text := "还要归还图书。"
					if unavailable {
						text = "待办暂时查不到。"
					}
					say("![](" + sky.Images[0].ID + ")\n" + text)
				default:
					t.Error("unexpected model replay")
					http.Error(w, "unexpected", 400)
				}
			}))
			defer server.Close()
			handler := commands.Handler{Store: db, Life: life.NewClient(campus.URL, campus.Client()), Auth: &auth.Manager{Store: db, Server: campus.URL, HTTPClient: campus.Client()}}
			turn := func(source, text string) commands.Response {
				t.Helper()
				// Recreate the service to force history reconstruction on both turns.
				svc, err := New(ctx, Config{Enabled: true, BaseURL: server.URL, Model: "test", APIKey: "test"}, handler, server.Client())
				if err != nil {
					t.Fatal(err)
				}
				job, _, err := db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{Identity: id, SourceEventID: source, Input: store.ConversationJobInput{Text: text}})
				if err != nil {
					t.Fatal(err)
				}
				input := claimAgentInput(t, db, id, Input{Identity: id, Text: text, JobID: job.ID})
				result := svc.Run(ctx, input)
				if !result.Handled || result.State != RunStateCompleted || result.Err != nil {
					t.Fatalf("turn=%s result=%+v", source, result)
				}
				replay := svc.Run(ctx, input)
				if replay.State != RunStateCompleted || len(replay.Response.Parts) != len(result.Response.Parts) || replay.Response.Text != result.Response.Text {
					t.Fatalf("lost completed output: %+v", replay)
				}
				if ok, err := db.CompleteConversationJob(ctx, job.ID, input.JobLeaseToken); err != nil || !ok {
					t.Fatalf("complete=%v err=%v", ok, err)
				}
				if err := svc.Acknowledge(ctx, job.ID, input.JobRevision, input.JobLeaseToken); err != nil {
					t.Fatal(err)
				}
				return result.Response
			}
			if got := turn("question", first); got.Text != question || weather.Load()+todos.Load() != 0 {
				t.Fatalf("clarification=%+v", got)
			}
			response := turn("answer", answer)
			want := "归还图书"
			if unavailable {
				want = "查不到"
			}
			if len(response.Parts) != 2 || response.Parts[0].Image == nil || response.Parts[0].Image.Weather == nil || !strings.Contains(response.Parts[1].Text, want) {
				t.Fatalf("missing card or partial result: %+v", response)
			}
			if requests.Load() != 3 || weather.Load() != 1 || todos.Load() != 1 {
				t.Fatalf("model=%d weather=%d todos=%d", requests.Load(), weather.Load(), todos.Load())
			}
		})
	}
}
