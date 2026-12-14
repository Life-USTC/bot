package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Life-USTC/Bot/internal/store"
)

func TestTodoListNotesStayOnDirectPrivateCards(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != "GET" || r.URL.Path != "/api/workspace/todos" || r.Header.Get("Authorization") != "Bearer access" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		const due = "2027-01-01T17:00:00+08:00"
		item := func(id, title, content string, completed bool) map[string]any {
			return map[string]any{"id": id, "title": title, "dueAt": due, "content": content, "completed": completed}
		}
		prefix := strings.Repeat("重", todoNoteCueLimit)
		items := []map[string]any{
			item("a", "实验报告", "\u202e电路实验\n东区 |讲台", false),
			item("b", "实验报告", "\n力学实验\t在西区", false),
			item("c", "取设备", prefix+"东", false),
			item("d", "取设备", prefix+"西", false),
			item("e", "取设备", " \t\u2028\u202e", false),
			item("f", "归还图书", "普通备注", false),
			item("g", "实验报告", "已经完成的备注", true),
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"todos": items}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	identity := testIdentity()
	handler := testAuthedHandler(t, server, identity)
	run := func(id store.Identity, origin InvocationOrigin) CapabilityOutcome {
		t.Helper()
		outcome, err := handler.ExecuteCapability(t.Context(), Input{Identity: id, Origin: origin}, CapabilityTodo, []string{"all"})
		if err != nil {
			t.Fatal(err)
		}
		return outcome
	}
	const circuit = "电路实验 东区 ｜讲台"
	const mechanics = "力学实验 在西区"
	const web = "如仍无法区分，请在网页查看完整待办。"
	direct := run(identity, InvocationOriginDirectCommand)
	if direct.Status != CapabilityOutcomeSuccess || direct.Response.Image == nil {
		t.Fatalf("direct private response status %s", direct.Status)
	}
	for _, card := range []string{direct.Response.Image.RichText, direct.Response.Image.AltText} {
		for _, cue := range []string{circuit, mechanics, web} {
			if !strings.Contains(card, cue) {
				t.Errorf("card omitted %q: %q", cue, card)
			}
		}
		for _, hidden := range []string{"\u202e", "重重重", "普通备注", "已经完成的备注"} {
			if strings.Contains(card, hidden) {
				t.Errorf("card contains %q: %q", hidden, card)
			}
		}
	}
	agent := run(identity, InvocationOriginAgent)
	if agent.Status != CapabilityOutcomeSuccess || agent.Response.Image == nil ||
		direct.Response.Text != agent.Response.Text || !reflect.DeepEqual(direct.Response.Data, agent.Response.Data) {
		t.Fatal("direct card changed the command text or structured result")
	}
	if strings.Contains(direct.Response.Text, mechanics) || strings.Contains(agent.Response.Image.AltText, mechanics) {
		t.Fatal("private note cue reached interaction or agent text")
	}
	identity.ConversationType = "group"
	group := run(identity, InvocationOriginDirectCommand)
	if group.Status != CapabilityOutcomeForbidden || group.Response.Image != nil || reads.Load() != 2 {
		t.Fatalf("shared list was not blocked before a read: %s, reads=%d", group.Status, reads.Load())
	}
}
