package agent

import (
	"context"
	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCampusAgent(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != "{\"question\":\"停水\"}" || r.Header.Get("X-Campus-Agent-Key") != "secret" || r.URL.Path != "/_internal/agent" {
			t.Error("unexpected request")
		}
		_, _ = io.WriteString(w, "{\"answer\":\"东区\",\"sources\":[\"/news/1\"]}")
	}))
	defer server.Close()
	s := Service{enabled: true, campusSecret: "secret", campusServer: server.URL, httpClient: server.Client()}
	in := Input{Identity: store.Identity{ConversationType: "private", UserID: "private-id"}, Text: "校园问答 停水"}
	reply, ok := s.HandleResponse(context.Background(), in)
	if !ok || reply.Text != "东区\n"+server.URL+"/news/1" {
		t.Fatal(reply.Text)
	}
	in.HadAttachments = true
	if _, ok := s.campusQuestion(in); ok {
		t.Fatal("attachment forwarded")
	}
	in.HadAttachments = false
	in.Identity.ConversationType = "group"
	if _, ok := s.campusQuestion(in); ok {
		t.Fatal("group forwarded")
	}
	s.campusServer = "http://example.com"
	if s.askCampus(context.Background(), "x") != unavailable {
		t.Fatal("insecure endpoint")
	}
}

func TestRemoteOnlyWithoutProviderKey(t *testing.T) {
	s, err := New(context.Background(), Config{Enabled: true, Runtime: "server", CampusServer: "https://example.org", CampusAgentSecret: "secret"}, commands.Handler{}, nil)
	if err != nil || !s.RemoteOnly() || s.model != nil {
		t.Fatal(err)
	}
	in := Input{Identity: store.Identity{ConversationType: "private"}, Text: "今天有什么讲座"}
	if q, ok := s.campusQuestion(in); !ok || q != in.Text {
		t.Fatal(q)
	}
	in.HadAttachments = true
	if _, ok := s.HandleResponse(context.Background(), in); !ok {
		t.Fatal("missing unsupported input guide")
	}
}
