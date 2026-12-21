package botapp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
	"github.com/Life-USTC/Bot/internal/routing"
	"github.com/Life-USTC/Bot/internal/store"
)

func TestMixedInputCannotBecomeATodo(t *testing.T) {
	var writes atomic.Int32
	chat := newCardConversation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/workspace/todos" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		writes.Add(1)
		_, _ = fmt.Fprint(w, `{"id":"example"}`)
	})
	ctx := t.Context()
	for _, source := range []string{"paste", "file", "forward", "image", "group", "old-job", "old-deferred"} {
		in := jobInbound(source, "待办 写计划")
		switch source {
		case "paste", "old-job":
			in.Text += "\n退出"
		case "file":
			in.Media = []message.InputMedia{{Kind: message.InputMediaFile}}
		case "forward":
			in.Forwarded = []message.ForwardedMessage{{Text: "示例文字"}}
		case "image":
			in.ImageURLs = []string{"https://example.edu/file.png"}
		case "group":
			in = groupJobInbound(source, "42", "天气\n待办 写计划")
			in.BotMentioned = true
		case "old-deferred":
			in.DeferredMedia = json.RawMessage(`{"raw":"file"}`)
		}
		if strings.HasPrefix(source, "old-") {
			// A previous release stored the normalized first command, losing
			// the parser's invalid status. Preserve the original queued payload.
			inv := commands.ParseCommand("待办 写计划").Invocation
			data, err := json.Marshal(conversationJobPayload{Route: routing.ActionCommand, Activation: routing.ActivationDirect, Inbound: in})
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = chat.db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{
				Identity: identityForInbound(in), SourceEventID: inboundSourceEventID(in.Source),
				Input:      store.ConversationJobInput{Text: in.Text, Data: data},
				Invocation: store.ConversationJobInvocation{Name: inv.Name, Command: inv.CanonicalCommand(), Args: inv.Args},
			})
			if err != nil {
				t.Fatal(err)
			}
		} else if err := chat.bot.Enqueue(ctx, in); err != nil {
			t.Fatal(err)
		}
		chat.reopen(t)
		job := claimOnlyConversationJob(t, chat.db)
		chat.bot.execute(ctx, job)
		rows, err := chat.db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
		if err != nil || len(rows) != 1 || !strings.Contains(rows[0].Message.Content.TextContent(), "未执行") || writes.Load() != 0 {
			t.Fatalf("%s: writes=%d messages=%+v err=%v", source, writes.Load(), rows, err)
		}
		acceptCoordinatorOutputs(t, chat.db, rows)
		if err := chat.bot.Enqueue(ctx, in); err != nil {
			t.Fatal(err)
		}
		if dupe, err := chat.db.ClaimNextConversationJob(ctx); err != nil || dupe != nil {
			t.Fatalf("%s duplicate=%+v err=%v", source, dupe, err)
		}
		if ops, err := chat.db.CapabilityExecutionsForJob(ctx, job.ID); err != nil || len(ops) > 0 {
			t.Fatalf("%s persisted %v err=%v", source, ops, err)
		}
	}
	chat.turn(t, "simple", "待办 修改稿件", "")
	chat.turn(t, "continuation", "待办 写计划\n记录会议内容", "")
	if writes.Load() != 2 {
		t.Fatalf("unambiguous writes=%d", writes.Load())
	}
}

func TestAttachmentCannotApproveOrCancelAndHintDoesNotWait(t *testing.T) {
	ctx := t.Context()
	db := newCoordinatorStore(t)
	enableOperationConfirmation(t, db)
	handler := &fixedOutcomeCommand{outcome: commands.SuccessOutcome(commands.Response{Kind: "account", Text: "已退出"})}
	c, err := NewCoordinator(CoordinatorConfig{Jobs: db, Commands: handler, Outputs: db})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Enqueue(ctx, jobInbound("request", "退出")); err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, db)
	c.execute(ctx, job)
	rows, err := db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, len(rows))
	}
	acceptCoordinatorOutputs(t, db, rows)
	for i, word := range []string{"确认", "取消", "ok", "否"} {
		in := jobInbound(fmt.Sprint("attached-", i), word)
		in.DeferredMedia = json.RawMessage(`{"raw":"file"}`)
		for range 2 {
			if err := c.Enqueue(ctx, in); err != nil {
				t.Fatal(err)
			}
		}
		rows, err = db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
		if err != nil || len(rows) != 1 || !strings.Contains(rows[0].Message.Content.TextContent(), "单独发送") {
			t.Fatalf("%s: %#v %v", word, rows, err)
		}
		acceptCoordinatorOutputs(t, db, rows)
		ops, err := db.CapabilityExecutionsForJob(ctx, job.ID)
		if err != nil || len(ops) != 1 || ops[0].State != store.CapabilityExecutionAwaitingConfirmation || handler.calls != 0 {
			t.Fatalf("%s: operations=%v calls=%d err=%v", word, ops, handler.calls, err)
		}
	}
	if err := c.Enqueue(ctx, jobInbound("alone", "确认")); err != nil {
		t.Fatal(err)
	}
	c.execute(ctx, claimOnlyConversationJob(t, db))
	if handler.calls != 1 {
		t.Fatalf("confirmed %d times", handler.calls)
	}
	// With nothing pending, "是" accompanying an image can be ordinary
	// conversation. Don't send a spurious confirmation prompt.
	in := jobInbound("standalone", "是")
	in.ImageURLs = []string{"https://example.edu/example.png"}
	if err := c.Enqueue(ctx, in); err != nil {
		t.Fatal(err)
	}
	queued, err := decodeConversationJobPayload(claimOnlyConversationJob(t, db))
	if err != nil || queued.Route != routing.ActionAgent || !queued.Inbound.HasAttachments() {
		t.Fatalf("standalone image: %v err=%v", queued, err)
	}
}

func TestPreUpgradeMixedCommandPausedForLoginCannotWriteAfterLogin(t *testing.T) {
	ctx := t.Context()
	db := newCoordinatorStore(t)
	handler := &fixedOutcomeCommand{outcome: commands.SuccessOutcome(commands.Response{Text: "不应执行"})}
	c, err := NewCoordinator(CoordinatorConfig{Jobs: db, Commands: handler, Outputs: db})
	if err != nil {
		t.Fatal(err)
	}
	in := jobInbound("old", "待办 写计划\n退出")
	inv := commands.ParseCommand("待办 写计划").Invocation
	data, err := json.Marshal(conversationJobPayload{Inbound: in, Route: routing.ActionCommand, Activation: routing.ActivationDirect})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = db.EnqueueConversationJob(ctx, store.ConversationJobEnqueue{
		Identity: identityForInbound(in), SourceEventID: inboundSourceEventID(in.Source),
		Input:      store.ConversationJobInput{Text: in.Text, Data: data},
		Invocation: store.ConversationJobInvocation{Name: inv.Name, Args: inv.Args, Command: inv.CanonicalCommand()},
	})
	if err != nil {
		t.Fatal(err)
	}
	job := claimOnlyConversationJob(t, db)
	op, _, err := db.PrepareCapabilityExecution(ctx, store.CapabilityExecutionPrepare{
		Identity: job.Identity, JobID: job.ID, LeaseToken: job.LeaseToken, DedupeKey: "pre-upgrade",
		Capability: inv.Name, Arguments: inv.Args, Effect: string(inv.Policy().Effect), Receipt: commands.ReceiptForInvocation(inv),
	})
	if err != nil {
		t.Fatal(err)
	}
	op, claimed, err := db.ClaimCapabilityExecutionForJob(ctx, op.ID, job.ID, job.LeaseToken)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if _, err := db.DeferCapabilityExecutionForAuth(ctx, op.ID, op.LeaseToken); err != nil {
		t.Fatal(err)
	}
	_, err = db.CommitConversationJobOutput(ctx, store.ConversationJobOutputCommit{
		JobID: job.ID, LeaseToken: job.LeaseToken,
		Transition: store.ConversationJobTransition{State: store.ConversationJobStateWaitingAuth, WaitReason: store.ConversationJobWaitReasonAuth},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UnblockConversationJobsAfterAuth(ctx, job.Identity); err != nil {
		t.Fatal(err)
	}
	c.execute(ctx, claimOnlyConversationJob(t, db))
	rows, err := db.ClaimDue(ctx, time.Now().Add(time.Second), 10)
	if err != nil || len(rows) != 1 || !strings.Contains(rows[0].Message.Content.TextContent(), "均未执行") || handler.calls != 0 {
		t.Fatalf("calls=%d outputs=%+v err=%v", handler.calls, rows, err)
	}
	ops, err := db.CapabilityExecutionsForJob(ctx, job.ID)
	if err != nil || len(ops) != 1 || ops[0].State != store.CapabilityExecutionFailed {
		t.Fatalf("ops=%+v err=%v", ops, err)
	}
}
