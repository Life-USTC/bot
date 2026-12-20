package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestTargetPreflightRequestsLoginBeforePreparingMutation(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	job, _, err := db.EnqueueConversationJob(t.Context(), store.ConversationJobEnqueue{Identity: ident, SourceEventID: "preflight-auth", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimConversationJob(t.Context(), ident)
	if err != nil || claimed == nil {
		t.Fatalf("claimed=%#v err=%v", claimed, err)
	}
	ctx := store.WithConversationJobLease(t.Context(), job.ID, claimed.LeaseToken)
	svc := &Service{handler: commands.Handler{Store: db}}
	result, err := svc.invokeHostCapability(ctx, hostCapabilityInput{Capability: "todo", Arguments: []string{"delete", "1"}}, ident, job.ID, nil)
	var decoded struct{ Status string }
	if err != nil || json.Unmarshal([]byte(result), &decoded) != nil || decoded.Status != "auth_required" {
		t.Fatalf("result=%s err=%v", result, err)
	}
	executions, err := db.CapabilityExecutionsForJob(ctx, job.ID)
	if err != nil || len(executions) != 0 {
		t.Fatalf("unresolved targets were prepared: %#v err=%v", executions, err)
	}
}

func TestLookupFailureReturnsSafeEvidenceBeforeAgentMutation(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	job, _, err := db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{Identity: ident, SourceEventID: "lookup", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimConversationJob(ctx, ident)
	if err != nil || claimed == nil {
		t.Fatalf("claim failed: %v", err)
	}
	ctx = store.WithConversationJobLease(ctx, job.ID, claimed.LeaseToken)
	campus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/catalog/semesters/current" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		http.Error(w, "sensitive-campus-details", http.StatusServiceUnavailable)
	}))
	defer campus.Close()
	svc := &Service{handler: commands.Handler{Store: db, Life: life.NewClient(campus.URL, campus.Client())}}
	result, err := svc.invokeHostCapability(ctx, hostCapabilityInput{Capability: "subscription", Arguments: []string{"remove", "CS1001.01"}}, ident, job.ID, nil)
	if err != nil || !strings.Contains(result, "未执行") || strings.Contains(result, "sensitive-campus-details") {
		t.Fatalf("tool result %q, err %v", result, err)
	}
	if execs, err := db.CapabilityExecutionsForJob(ctx, job.ID); err != nil || len(execs) != 0 {
		t.Fatalf("prepared %d actions, err %v", len(execs), err)
	}
}
