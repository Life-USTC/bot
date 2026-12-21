package store

import "testing"

func TestConfirmationPreferencePersistsAndDoesNotReleasePendingWork(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/bot.db"
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	on := true
	if _, err = db.ConfirmationPreference(ctx, id, &on); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	other := id
	other.UserID = "43"
	if enabled, err := db.ConfirmationPreference(ctx, other, nil); err != nil || enabled {
		t.Fatal(enabled, err)
	}
	other = id
	other.Platform = "qq"
	if enabled, err := db.ConfirmationPreference(ctx, other, nil); err != nil || enabled {
		t.Fatal(enabled, err)
	}
	other = id
	other.ConversationType = "group"
	if _, err := db.ConfirmationPreference(ctx, other, &on); err == nil {
		t.Fatal("group changed setting")
	}
	job, _, err := db.EnqueueConversationJob(ctx, ConversationJobEnqueue{Identity: id, SourceEventID: "delete", Input: ConversationJobInput{Text: "待办删除1"}})
	if err != nil {
		t.Fatal(err)
	}
	req := CapabilityExecutionPrepare{Identity: id, JobID: job.ID, Capability: "todo", Arguments: []string{"delete", "1"}, Effect: "destructive", DedupeKey: "delete", UseConfirmationPreference: true}
	first, created, err := db.PrepareCapabilityExecution(ctx, req)
	if err != nil || !created || first.State != CapabilityExecutionAwaitingConfirmation {
		t.Fatal(first.State, err)
	}
	off := false
	if _, err = db.ConfirmationPreference(ctx, id, &off); err != nil {
		t.Fatal(err)
	}
	replay, created, err := db.PrepareCapabilityExecution(ctx, req)
	if err != nil || created || replay.ID != first.ID || replay.State != CapabilityExecutionAwaitingConfirmation {
		t.Fatal(replay.State, err)
	}
}
