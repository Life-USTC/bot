package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/delivery"
	"github.com/Life-USTC/Bot/internal/message"
	_ "github.com/mattn/go-sqlite3"
	"gorm.io/gorm"
)

func TestOutgoingMessageLifecycleAndDedupe(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	now := time.Now().UTC().Add(time.Minute)
	outbound := message.Outbound{
		Kind:      "auth.result",
		Target:    message.Conversation{Platform: "napcat", Type: "private", ID: "42"},
		Content:   message.Content{Parts: []message.ContentPart{{Text: "登录完成。"}}},
		DedupeKey: "auth:device:approved",
		ExpiresAt: now.Add(time.Hour),
	}
	first, created, err := s.Enqueue(ctx, outbound)
	if err != nil || !created || first.ID <= 0 {
		t.Fatalf("first enqueue = %#v created=%v err=%v", first, created, err)
	}
	second, created, err := s.Enqueue(ctx, outbound)
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("duplicate enqueue = %#v created=%v err=%v", second, created, err)
	}

	claimed, err := s.ClaimDue(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 1 || claimed[0].Status != delivery.StatusDelivering || claimed[0].Attempts != 1 {
		t.Fatalf("claimed = %#v", claimed)
	}
	acceptedAt := now.Add(time.Second)
	if err := s.Complete(ctx, first.ID, delivery.Outcome{
		State: delivery.OutcomeAccepted,
		Receipt: message.Receipt{
			PlatformMessageID: "platform-message",
			DeliveryMethod:    "api",
			AcceptedAt:        acceptedAt,
		},
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimDue(ctx, now.Add(time.Minute), 10); err != nil || len(claimed) != 0 {
		t.Fatalf("accepted message reclaimed = %#v err=%v", claimed, err)
	}
}

func TestOutgoingMessagesKeepConversationOrderAcrossRetry(t *testing.T) {
	db, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	enqueue := func(conversation, key string) int64 {
		t.Helper()
		record, created, err := db.Enqueue(ctx, message.Outbound{
			Target:    message.Conversation{Platform: "qqbot", Type: "private", ID: conversation},
			DedupeKey: key, Content: message.Content{Parts: []message.ContentPart{{Text: key}}},
		})
		if err != nil || !created {
			t.Fatalf("enqueue %q: created=%v err=%v", key, created, err)
		}
		return record.ID
	}
	first, second, other := enqueue("A", "A1"), enqueue("A", "A2"), enqueue("B", "B1")
	now := time.Now().UTC()
	claim := func(at time.Time, want ...int64) {
		t.Helper()
		records, err := db.ClaimDue(ctx, at, 10)
		if err != nil || len(records) != len(want) {
			t.Fatalf("claim = %#v, want IDs %v, err=%v", records, want, err)
		}
		for i, record := range records {
			if record.ID != want[i] {
				t.Fatalf("claimed at index %d: got %d, want %d", i, record.ID, want[i])
			}
		}
	}
	claim(now, first, other)
	claim(now)
	if err := db.Complete(ctx, first, delivery.Outcome{State: delivery.OutcomeRetryable}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	claim(now)
	claim(now.Add(time.Minute), first)
	if err := db.Complete(ctx, first, delivery.Outcome{State: delivery.OutcomeUnknown}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	claim(now.Add(time.Minute), second)
}

func TestPruneOutgoingMessagesDropsAttachmentBytesButKeepsReplyContext(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	outbound := message.Outbound{
		Kind:   "bus",
		Target: message.Conversation{Platform: "napcat", Type: "group", ID: "g"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "东区 06:50",
			Attachment: &message.Attachment{
				MIMEType: "image/png", AltText: "校车", Data: bytes.Repeat([]byte{7}, 64<<10),
			}}},
		},
		DedupeKey: "prune-1",
	}
	record, _, err := db.Enqueue(ctx, outbound)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimDue(ctx, time.Now(), 10); err != nil {
		t.Fatal(err)
	}
	if err := db.Complete(ctx, record.ID, delivery.Outcome{
		State: delivery.OutcomeAccepted, Receipt: message.Receipt{PlatformMessageID: "m-1"},
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := db.PruneOutgoingMessages(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var row outgoingMessageRow
	if err := db.db.WithContext(ctx).Where("id = ?", record.ID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if len(row.PayloadJSON) > 4<<10 {
		t.Fatalf("attachment bytes were retained: payload=%d bytes", len(row.PayloadJSON))
	}
	// Everything a reply lookup or an audit needs must survive.
	var kept message.Outbound
	if err := json.Unmarshal([]byte(row.PayloadJSON), &kept); err != nil {
		t.Fatalf("pruned payload is not decodable: %v", err)
	}
	if kept.Kind != "bus" || kept.Content.TextContent() != "东区 06:50" {
		t.Fatalf("pruned payload lost reply context: %#v", kept)
	}
	if kept.Content.Parts[0].Attachment == nil || kept.Content.Parts[0].Attachment.MIMEType != "image/png" ||
		kept.Content.Parts[0].Attachment.AltText != "校车" || len(kept.Content.Parts[0].Attachment.Data) != 0 {
		t.Fatalf("attachment metadata not preserved without bytes: %#v", kept.Content.Parts[0].Attachment)
	}
}

func TestPruneOutgoingMessagesKeepsPendingPayloadsIntact(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	record, _, err := db.Enqueue(ctx, message.Outbound{
		Kind:   "bus",
		Target: message.Conversation{Platform: "napcat", Type: "group", ID: "g"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "待发送", Attachment: &message.Attachment{
			MIMEType: "image/png", Data: bytes.Repeat([]byte{7}, 64<<10),
		}}}},
		DedupeKey: "prune-pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PruneOutgoingMessages(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A message that can still be sent must keep the exact bytes to send.
	records, err := db.ClaimDue(ctx, time.Now(), 10)
	if err != nil || len(records) != 1 || records[0].ID != record.ID {
		t.Fatalf("claim after prune: records=%#v err=%v", records, err)
	}
	if records[0].Message.Content.Parts[0].Attachment == nil || len(records[0].Message.Content.Parts[0].Attachment.Data) != 64<<10 {
		t.Fatal("pending attachment bytes were pruned")
	}
}

func TestPruneOutgoingMessagesKeepsRetryPayloadsIntact(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Add(time.Minute)
	db, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	record, _, err := db.Enqueue(ctx, message.Outbound{
		Kind:   "bus",
		Target: message.Conversation{Platform: "napcat", Type: "group", ID: "g"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "待重试", Attachment: &message.Attachment{
			MIMEType: "image/png", Data: bytes.Repeat([]byte{8}, 64<<10),
		}}}},
		DedupeKey: "prune-retry",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimDue(ctx, now, 10); err != nil {
		t.Fatal(err)
	}
	if err := db.Complete(ctx, record.ID, delivery.Outcome{State: delivery.OutcomeRetryable, Code: "offline"}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.PruneOutgoingMessages(ctx, now); err != nil {
		t.Fatal(err)
	}
	records, err := db.ClaimDue(ctx, now.Add(time.Minute), 10)
	if err != nil || len(records) != 1 || records[0].Message.Content.Parts[0].Attachment == nil || len(records[0].Message.Content.Parts[0].Attachment.Data) != 64<<10 {
		t.Fatalf("retry attachment was pruned: records=%#v err=%v", records, err)
	}
}

func TestPruneOutgoingMessagesDeletesExpiredTerminalRows(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Add(time.Minute)
	db, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	record, _, err := db.Enqueue(ctx, message.Outbound{
		Kind: "text", Target: message.Conversation{Platform: "napcat", Type: "private", ID: "u"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "old"}}}, DedupeKey: "prune-old",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimDue(ctx, now, 10); err != nil {
		t.Fatal(err)
	}
	if err := db.Complete(ctx, record.ID, delivery.Outcome{State: delivery.OutcomeRejected, Code: "rejected"}, now); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-OutgoingMessageRetention - time.Second)
	if err := db.db.Model(&outgoingMessageRow{}).Where("id = ?", record.ID).Update("updated_at", old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.PruneOutgoingMessages(ctx, now); err != nil {
		t.Fatal(err)
	}
	var row outgoingMessageRow
	if err := db.db.Where("id = ?", record.ID).First(&row).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("old terminal row still exists or query failed: err=%v row=%#v", err, row)
	}
}

func TestOutgoingMessageRetryExpiryAndStaleRecovery(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	now := time.Now().UTC().Add(time.Minute)
	makeOutbound := func(key string, expiresAt time.Time) message.Outbound {
		return message.Outbound{
			Kind:    "reminder.class",
			Target:  message.Conversation{Platform: "qqbot", Type: "private", ID: "42"},
			Content: message.Content{Parts: []message.ContentPart{{Text: key}}}, DedupeKey: key, ExpiresAt: expiresAt,
		}
	}
	retryRecord, _, err := s.Enqueue(ctx, makeOutbound("retry", now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimDue(ctx, now, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim retry = %#v err=%v", claimed, err)
	}
	next := now.Add(time.Minute)
	if err := s.Complete(ctx, retryRecord.ID, delivery.Outcome{State: delivery.OutcomeRetryable, Code: "offline"}, next); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimDue(ctx, now.Add(30*time.Second), 10); err != nil || len(claimed) != 0 {
		t.Fatalf("retry claimed early = %#v err=%v", claimed, err)
	}
	claimed, err = s.ClaimDue(ctx, next, 10)
	if err != nil || len(claimed) != 1 || claimed[0].ID != retryRecord.ID || claimed[0].Attempts != 2 {
		t.Fatalf("retry claim = %#v err=%v", claimed, err)
	}
	if err := s.RecoverStale(ctx, next); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimDue(ctx, next.Add(time.Hour), 10); err != nil || len(claimed) != 0 {
		t.Fatalf("unknown message reclaimed = %#v err=%v", claimed, err)
	}

	if _, _, err := s.Enqueue(ctx, makeOutbound("expired", now.Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	if err := s.ExpireDue(ctx, now); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimDue(ctx, now, 10); err != nil || len(claimed) != 0 {
		t.Fatalf("expired message claimed = %#v err=%v", claimed, err)
	}
}

func TestPublicCommandCacheUsesVersionAndExpiration(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	now := time.Date(2026, 7, 17, 13, 0, 0, 0, time.UTC)
	entry := PublicCommandCacheEntry{
		Version:   " version-a ",
		Command:   " course ",
		Args:      " math ",
		Response:  "first",
		ExpiresAt: now.Add(5 * time.Minute),
	}
	if err := s.SavePublicCommandCache(ctx, entry); err != nil {
		t.Fatal(err)
	}

	got, ok, err := s.PublicCommandCache(ctx, "version-a", "course", "math", now)
	if err != nil || !ok || got.Response != "first" {
		t.Fatalf("cache hit = %#v, ok = %v, err = %v", got, ok, err)
	}
	if _, ok, err := s.PublicCommandCache(ctx, "version-b", "course", "math", now); err != nil || ok {
		t.Fatalf("different-version cache ok = %v, err = %v", ok, err)
	}
	if _, ok, err := s.PublicCommandCache(ctx, "version-a", "course", "math", now.Add(5*time.Minute)); err != nil || ok {
		t.Fatalf("expired cache ok = %v, err = %v", ok, err)
	}

	entry.Response = "updated"
	entry.ExpiresAt = now.Add(10 * time.Minute)
	if err := s.SavePublicCommandCache(ctx, entry); err != nil {
		t.Fatal(err)
	}
	got, ok, err = s.PublicCommandCache(ctx, "version-a", "course", "math", now)
	if err != nil || !ok || got.Response != "updated" {
		t.Fatalf("updated cache = %#v, ok = %v, err = %v", got, ok, err)
	}

	if err := s.SavePublicCommandCache(ctx, PublicCommandCacheEntry{
		Version: "version-b", Command: "teacher", Args: "zhang", Response: "teacher", ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PurgePublicCommandCache(ctx, "version-b", now); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.PublicCommandCache(ctx, "version-a", "course", "math", now); err != nil || ok {
		t.Fatalf("old-version cache survived purge: ok = %v, err = %v", ok, err)
	}
	if got, ok, err := s.PublicCommandCache(ctx, "version-b", "teacher", "zhang", now); err != nil || !ok || got.Response != "teacher" {
		t.Fatalf("current-version cache = %#v, ok = %v, err = %v", got, ok, err)
	}
}

func TestPublicCommandCacheRejectsIncompleteEntries(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	if err := s.SavePublicCommandCache(context.Background(), PublicCommandCacheEntry{}); err == nil {
		t.Fatal("incomplete cache entry was accepted")
	}
	if _, _, err := s.PublicCommandCache(context.Background(), "", "course", "", time.Now()); err == nil {
		t.Fatal("blank cache version was accepted")
	}
	if err := s.PurgePublicCommandCache(context.Background(), "", time.Now()); err == nil {
		t.Fatal("blank purge version was accepted")
	}
}

func TestOpenConfiguresSerializedSQLitePoolAndBusyTimeout(t *testing.T) {
	path := t.TempDir() + "/bot.db"
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	var timeout int
	if err := s.db.Raw("PRAGMA busy_timeout").Scan(&timeout).Error; err != nil {
		t.Fatal(err)
	}
	if timeout != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", timeout)
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if max := sqlDB.Stats().MaxOpenConnections; max != 1 {
		t.Fatalf("max open SQLite connections = %d, want 1", max)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database was not created at %q: %v", path, err)
	}
}

func TestConcurrentStoreWaitsForWriter(t *testing.T) {
	path := t.TempDir() + "/bot.db"
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()

	tx := first.db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	if err := tx.Exec(
		"INSERT INTO users (platform, external_user_id, created_at, updated_at) VALUES (?, ?, ?, ?)",
		"napcat", "locked-writer", time.Now(), time.Now(),
	).Error; err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	errCh := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		defer wg.Done()
		close(started)
		_, err := second.EnsureUser(context.Background(), Identity{Platform: "napcat", UserID: "waiting-writer"})
		errCh <- err
	}()
	<-started
	time.Sleep(100 * time.Millisecond)
	select {
	case err := <-errCh:
		t.Fatalf("concurrent writer returned before lock release: %v", err)
	default:
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err := <-errCh; err != nil {
		t.Fatalf("concurrent writer failed after lock release: %v", err)
	}
}

func TestEnsureUserRejectsIncompleteIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	tests := []Identity{
		{},
		{Platform: "napcat"},
		{UserID: "42"},
		{Platform: "   ", UserID: "42"},
		{Platform: "napcat", UserID: "   "},
	}
	for _, ident := range tests {
		_, err := s.EnsureUser(context.Background(), ident)
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("EnsureUser(%#v) error = %v", ident, err)
		}
	}
}

func TestRecordInteractionStoresPlatformAcceptanceReceipt(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{
		Platform:         "qqbot",
		UserID:           "user-openid",
		ConversationType: "private",
		ConversationID:   "user-openid",
	}
	acceptedAt := time.Date(2026, 7, 18, 1, 2, 3, 0, time.FixedZone("CST", 8*60*60))
	if err := s.RecordInteraction(ctx, ident, Interaction{
		Direction:         InteractionDirectionOutbound,
		RawText:           "课程结果",
		Handled:           true,
		Status:            InteractionStatusAccepted,
		PlatformMessageID: " message-123 ",
		DeliveryMethod:    " media_cache ",
		SourceMessageID:   " source-456 ",
		AcceptedAt:        acceptedAt,
	}); err != nil {
		t.Fatal(err)
	}

	var row interactionRow
	if err := s.db.WithContext(ctx).Where("platform_message_id = ?", "message-123").Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != InteractionStatusAccepted || row.AcceptedAt == nil {
		t.Fatalf("receipt row = %#v", row)
	}
	if !row.AcceptedAt.Equal(acceptedAt.UTC()) {
		t.Fatalf("accepted_at = %s, want %s", row.AcceptedAt, acceptedAt.UTC())
	}
	if row.DeliveryMethod != DeliveryMethodMediaCache || row.SourceMessageID != "source-456" {
		t.Fatalf("delivery metadata = method %q source %q", row.DeliveryMethod, row.SourceMessageID)
	}
}

func TestEnsureUserTrimsIdentityKeys(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	first, err := s.EnsureUser(ctx, Identity{Platform: " napcat ", UserID: " 42 "})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.EnsureUser(ctx, Identity{Platform: "napcat", UserID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("user ids = %d, %d", first, second)
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&userRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("user count = %d", count)
	}
}

func TestIdentityCompletenessHelpersTrimFields(t *testing.T) {
	full := Identity{Platform: " napcat ", UserID: " 42 ", ConversationType: " private ", ConversationID: " 42 "}
	if !HasUserIdentity(full) {
		t.Fatal("HasUserIdentity rejected padded user identity")
	}
	if !HasConversationTarget(full) {
		t.Fatal("HasConversationTarget rejected padded conversation target")
	}
	if !HasConversationIdentity(full) {
		t.Fatal("HasConversationIdentity rejected padded full identity")
	}
	if !IsDirectConversation(full) {
		t.Fatal("IsDirectConversation rejected padded private conversation type")
	}
	if !IsSharedConversation(Identity{ConversationType: " GROUP "}) {
		t.Fatal("IsSharedConversation rejected padded group conversation type")
	}
	if IsDirectConversation(Identity{ConversationType: "group"}) {
		t.Fatal("IsDirectConversation accepted group conversation type")
	}
	if IsSharedConversation(Identity{ConversationType: "private"}) {
		t.Fatal("IsSharedConversation accepted private conversation type")
	}
	if !IsDirectConversation(Identity{ConversationType: "guild_private"}) {
		t.Fatal("IsDirectConversation rejected guild direct message")
	}
	if !IsSharedConversation(Identity{ConversationType: "channel"}) {
		t.Fatal("IsSharedConversation rejected channel")
	}
	if got := SurfaceForConversation(Identity{ConversationType: "unsupported"}); got != ConversationSurfaceUnknown {
		t.Fatalf("unsupported surface = %q", got)
	}
	if HasUserIdentity(Identity{Platform: "napcat", UserID: " "}) {
		t.Fatal("HasUserIdentity accepted blank user id")
	}
	if HasConversationTarget(Identity{ConversationType: " ", ConversationID: "42"}) {
		t.Fatal("HasConversationTarget accepted blank conversation type")
	}
	if HasConversationIdentity(Identity{Platform: "napcat", UserID: "42", ConversationType: "private"}) {
		t.Fatal("HasConversationIdentity accepted missing conversation id")
	}
}

func TestRecordConversationStateRejectsIncompleteIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	tests := []Identity{
		{},
		{Platform: "napcat", UserID: "42"},
		{Platform: "napcat", UserID: "42", ConversationType: "private"},
		{Platform: "napcat", UserID: "42", ConversationID: "42"},
	}
	for _, ident := range tests {
		err = s.RecordConversationState(context.Background(), ident, "todo", "pending")
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("RecordConversationState(%#v) error = %v", ident, err)
		}
	}
}

func TestRecordInteractionRejectsIncompleteIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	tests := []Identity{
		{},
		{Platform: "napcat", UserID: "42"},
		{Platform: "napcat", UserID: "42", ConversationType: "private"},
		{Platform: "napcat", UserID: "42", ConversationID: "42"},
	}
	for _, ident := range tests {
		err = s.RecordInteraction(context.Background(), ident, Interaction{RawText: "hello"})
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("RecordInteraction(%#v) error = %v", ident, err)
		}
	}
}

func TestCredentialAndConversationStatePersist(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	cred := Credential{
		ClientID:     "client",
		AccessToken:  "access",
		RefreshToken: "refresh",
		TokenType:    "Bearer",
		ExpiresAt:    time.Now().Add(time.Hour),
		Scope:        "openid",
		Resource:     "https://life.example",
	}
	if err := s.SaveCredential(context.Background(), ident, cred); err != nil {
		t.Fatal(err)
	}
	got, err := s.Credential(context.Background(), ident)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.AccessToken != "access" || got.RefreshToken != "refresh" {
		t.Fatalf("credential = %#v", got)
	}
	if err := s.RecordConversationState(context.Background(), ident, "todo", "pending"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordInteraction(context.Background(), ident, Interaction{
		RawText: "td done 1",
		Command: "todo",
		Args:    "done 1",
		Handled: true,
		Reply:   "已完成：写报告",
		Status:  "handled",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordInteraction(context.Background(), ident, Interaction{
		Direction: "outbound",
		RawText:   "已完成：写报告",
		Handled:   true,
		Status:    "sent",
	}); err != nil {
		t.Fatal(err)
	}
	var count int
	err = s.db.WithContext(context.Background()).Raw(`SELECT COUNT(*) FROM interactions
		WHERE platform = ? AND user_id = ? AND direction = 'inbound' AND command = ? AND handled = 1 AND status = 'handled'`,
		ident.Platform, ident.UserID, "todo").Scan(&count).Error
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("inbound interaction count = %d", count)
	}
	err = s.db.WithContext(context.Background()).Raw(`SELECT COUNT(*) FROM interactions
		WHERE platform = ? AND user_id = ? AND direction = 'outbound' AND raw_text = ? AND status = 'sent'`,
		ident.Platform, ident.UserID, "已完成：写报告").Scan(&count).Error
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("outbound interaction count = %d", count)
	}
	recent, err := s.RecentHandledInteractions(context.Background(), ident, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 1 || recent[0].RawText != "td done 1" || recent[0].Reply != "已完成：写报告" {
		t.Fatalf("recent = %#v", recent)
	}
}

func TestSaveCredentialTrimsFields(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveCredential(context.Background(), ident, Credential{
		ClientID:     " client ",
		AccessToken:  " access ",
		RefreshToken: " refresh ",
		TokenType:    " Bearer ",
		ExpiresAt:    time.Now().Add(time.Hour),
		Scope:        " openid ",
		Resource:     " https://life.example ",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Credential(context.Background(), ident)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("credential not found")
	}
	if got.ClientID != "client" || got.AccessToken != "access" || got.RefreshToken != "refresh" || got.TokenType != "Bearer" || got.Scope != "openid" || got.Resource != "https://life.example" {
		t.Fatalf("credential = %#v", got)
	}
	var row credentialRow
	if err := s.db.WithContext(context.Background()).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.UpdatedAt.IsZero() {
		t.Fatal("credential UpdatedAt is zero")
	}
}

func TestCredentialTrimsIdentityKeys(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	if err := s.SaveCredential(ctx, Identity{Platform: "napcat", UserID: "42"}, Credential{
		ClientID:    "client",
		AccessToken: "access",
		ExpiresAt:   time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Credential(ctx, Identity{Platform: " napcat ", UserID: " 42 "})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.AccessToken != "access" {
		t.Fatalf("credential = %#v", got)
	}
}

func TestCredentialRejectsIncompleteIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	tests := []Identity{
		{},
		{Platform: "napcat"},
		{UserID: "42"},
		{Platform: "   ", UserID: "42"},
		{Platform: "napcat", UserID: "   "},
	}
	for _, ident := range tests {
		_, err := s.Credential(context.Background(), ident)
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("Credential(%#v) error = %v", ident, err)
		}
	}
}

func TestDeleteCredentialDoesNotCreateMissingUser(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	if err := s.DeleteCredential(ctx, Identity{Platform: "napcat", UserID: "42"}); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&userRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("user count after missing credential delete = %d", count)
	}
}

func TestSaveCredentialRejectsBlankRequiredFields(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := Identity{Platform: "napcat", UserID: "42"}
	base := Credential{
		ClientID:    "client",
		AccessToken: "access",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	tests := []Credential{
		func() Credential { next := base; next.ClientID = " "; return next }(),
		func() Credential { next := base; next.AccessToken = " "; return next }(),
	}
	for _, cred := range tests {
		err := s.SaveCredential(context.Background(), ident, cred)
		if err == nil || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("SaveCredential(%#v) error = %v", cred, err)
		}
	}
	var count int64
	if err := s.db.WithContext(context.Background()).Model(&userRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("user count after invalid credential = %d", count)
	}
}

func TestRecentHandledInteractionsOrdersOldestFirst(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	for _, text := range []string{"你好", "你是谁", "我上面说了什么"} {
		if err := s.RecordInteraction(context.Background(), ident, Interaction{
			RawText: text,
			Command: "agent",
			Handled: true,
			Reply:   "reply " + text,
			Status:  "handled",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordInteraction(context.Background(), ident, Interaction{
		Direction: "outbound",
		RawText:   "ignored for history",
		Handled:   true,
		Status:    "sent",
	}); err != nil {
		t.Fatal(err)
	}
	recent, err := s.RecentHandledInteractions(context.Background(), ident, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 2 || recent[0].RawText != "你是谁" || recent[1].RawText != "我上面说了什么" {
		t.Fatalf("recent = %#v", recent)
	}
}

func TestRecentHandledInteractionsBreaksCreatedAtTiesByID(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	for _, text := range []string{"first", "second", "third"} {
		if err := s.RecordInteraction(ctx, ident, Interaction{
			RawText: text,
			Command: "agent",
			Handled: true,
			Reply:   "reply " + text,
			Status:  "handled",
		}); err != nil {
			t.Fatal(err)
		}
	}
	sameTime := time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)
	if err := s.db.WithContext(ctx).Model(&interactionRow{}).Where("1 = 1").Update("created_at", sameTime).Error; err != nil {
		t.Fatal(err)
	}

	recent, err := s.RecentHandledInteractions(ctx, ident, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 2 || recent[0].RawText != "second" || recent[1].RawText != "third" {
		t.Fatalf("recent = %#v", recent)
	}
}

func TestRecentHandledInteractionsTrimsIdentityKeys(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	paddedIdent := Identity{Platform: " napcat ", UserID: " 42 ", ConversationType: " private ", ConversationID: " 42 "}
	if err := s.RecordInteraction(ctx, paddedIdent, Interaction{
		RawText: "我上面说了什么",
		Command: "agent",
		Handled: true,
		Reply:   "reply",
		Status:  "handled",
	}); err != nil {
		t.Fatal(err)
	}
	recent, err := s.RecentHandledInteractions(ctx, ident, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 1 || recent[0].RawText != "我上面说了什么" {
		t.Fatalf("recent = %#v", recent)
	}
}

func TestRecentHandledInteractionsNormalizesIdentityCase(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	recordedIdent := Identity{Platform: " NapCat ", UserID: "42", ConversationType: " GROUP ", ConversationID: "100"}
	lookupIdent := Identity{Platform: "napcat", UserID: "42", ConversationType: "group", ConversationID: "100"}
	if err := s.RecordInteraction(ctx, recordedIdent, Interaction{
		RawText: "校车",
		Command: "bus",
		Handled: true,
		Reply:   "reply",
		Status:  "handled",
	}); err != nil {
		t.Fatal(err)
	}
	recent, err := s.RecentHandledInteractions(ctx, lookupIdent, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 1 || recent[0].Command != "bus" {
		t.Fatalf("recent = %#v", recent)
	}
}

func TestRecentHandledInteractionsRejectsIncompleteIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	tests := []Identity{
		{},
		{Platform: "napcat", UserID: "42"},
		{Platform: "napcat", UserID: "42", ConversationType: "private"},
		{Platform: "napcat", UserID: "42", ConversationID: "42"},
	}
	for _, ident := range tests {
		_, err := s.RecentHandledInteractions(context.Background(), ident, 0)
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("RecentHandledInteractions(%#v) error = %v", ident, err)
		}
	}
}

func TestRecordInteractionAllowsEmptyRawText(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.RecordInteraction(context.Background(), ident, Interaction{
		Handled: false,
		Status:  "ignored",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordInteraction(context.Background(), ident, Interaction{
		Direction: "outbound",
		Handled:   true,
		Status:    "send_failed",
		Error:     "missing message body",
	}); err != nil {
		t.Fatal(err)
	}
	count, err := s.InteractionCount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("interaction count = %d", count)
	}
}

func TestRecordInteractionNormalizesKnownDirection(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.RecordInteraction(ctx, ident, Interaction{
		Direction: " OUTBOUND ",
		RawText:   "sent",
		Handled:   true,
		Status:    "sent",
	}); err != nil {
		t.Fatal(err)
	}
	var direction string
	err = s.db.WithContext(ctx).Raw(`SELECT direction FROM interactions WHERE raw_text = ?`, "sent").Scan(&direction).Error
	if err != nil {
		t.Fatal(err)
	}
	if direction != "outbound" {
		t.Fatalf("direction = %q", direction)
	}
	recent, err := s.RecentHandledInteractions(ctx, ident, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 0 {
		t.Fatalf("recent = %#v", recent)
	}
}

func TestRecordInteractionTrimsUnknownDirection(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.RecordInteraction(ctx, ident, Interaction{
		Direction: " Custom ",
		RawText:   "custom",
		Handled:   true,
		Status:    "handled",
	}); err != nil {
		t.Fatal(err)
	}
	var direction string
	err = s.db.WithContext(ctx).Raw(`SELECT direction FROM interactions WHERE raw_text = ?`, "custom").Scan(&direction).Error
	if err != nil {
		t.Fatal(err)
	}
	if direction != "Custom" {
		t.Fatalf("direction = %q", direction)
	}
}

func TestBusSettingsDefaultAndSave(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42"}
	settings, err := s.BusSettings(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if settings.ShowSouthCampus {
		t.Fatalf("default settings = %#v", settings)
	}

	settings.ShowSouthCampus = true
	if err := s.SaveBusSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	got, err := s.BusSettings(ctx, Identity{Platform: " NapCat ", UserID: " 42 "})
	if err != nil {
		t.Fatal(err)
	}
	if !got.ShowSouthCampus {
		t.Fatalf("settings = %#v", got)
	}
}

func TestRecordInteractionTrimsMetadataOnly(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.RecordConversationState(ctx, ident, " todo ", " raw state "); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordInteraction(ctx, ident, Interaction{
		Direction: " inbound ",
		RawText:   "  td done 1  ",
		Command:   " todo ",
		Args:      " done 1 ",
		Handled:   true,
		Reply:     "  已完成：写报告  ",
		Status:    " handled ",
		Error:     " warning ",
	}); err != nil {
		t.Fatal(err)
	}
	var state conversationStateRow
	if err := s.db.WithContext(ctx).First(&state).Error; err != nil {
		t.Fatal(err)
	}
	if state.LastCommand != "todo" || state.State != " raw state " {
		t.Fatalf("state = %#v", state)
	}
	if state.CreatedAt.IsZero() {
		t.Fatal("state CreatedAt is zero")
	}
	var row interactionRow
	if err := s.db.WithContext(ctx).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RawText != "  td done 1  " || row.Reply != "  已完成：写报告  " {
		t.Fatalf("text fields changed: %#v", row)
	}
	if row.Direction != "inbound" || row.Command != "todo" || row.Args != "done 1" || row.Status != "handled" || row.Error != "warning" {
		t.Fatalf("metadata = %#v", row)
	}
	if row.CreatedAt.IsZero() {
		t.Fatal("interaction CreatedAt is zero")
	}
}

func TestLoginSessionLifecycle(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := Identity{Platform: "napcat", UserID: "42"}
	session := LoginSession{
		DeviceCode:              "device",
		UserCode:                "USER-CODE",
		VerificationURI:         "https://life.example/device",
		VerificationURIComplete: "https://life.example/device?user_code=USER-CODE",
		ClientID:                "client",
		ExpiresAt:               time.Now().Add(time.Minute),
		IntervalSeconds:         5,
		Status:                  "pending",
	}
	if err := s.SaveLoginSession(context.Background(), ident, session); err != nil {
		t.Fatal(err)
	}
	var row loginSessionRow
	if err := s.db.WithContext(context.Background()).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
		t.Fatalf("session timestamps are zero: %#v", row)
	}
	got, err := s.ActiveLoginSession(context.Background(), ident)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.DeviceCode != "device" {
		t.Fatalf("session = %#v", got)
	}
	transitioned, err := s.TransitionLoginSession(context.Background(), ident, "device", LoginTransition{
		Status: LoginStatusApproved,
		Credential: &Credential{
			ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !transitioned {
		t.Fatal("session was not transitioned")
	}
	if err := s.db.WithContext(context.Background()).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != "approved" || row.UpdatedAt.IsZero() {
		t.Fatalf("marked session = %#v", row)
	}
	got, err = s.ActiveLoginSession(context.Background(), ident)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("expected no active session, got %#v", got)
	}
}

func TestTransitionLoginSessionAtomicallySavesCredentialAndOutbox(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveLoginSession(ctx, ident, LoginSession{
		DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute), Status: "pending",
	}); err != nil {
		t.Fatal(err)
	}
	outbound := message.Outbound{
		Kind: "login_result", Target: message.Conversation{Platform: "napcat", Type: "private", ID: "42"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "登录完成。"}}}, DedupeKey: "login:test:approved",
	}
	transitioned, err := s.TransitionLoginSession(ctx, ident, "device", LoginTransition{
		Status:     LoginStatusApproved,
		Credential: &Credential{ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour)},
		Outbound:   &outbound,
	})
	if err != nil || !transitioned {
		t.Fatalf("transitioned = %v, err = %v", transitioned, err)
	}
	credential, err := s.Credential(ctx, ident)
	if err != nil || credential == nil || credential.AccessToken != "access" {
		t.Fatalf("credential = %#v, err = %v", credential, err)
	}
	var row loginSessionRow
	if err := s.db.Where("device_code = ?", "device").Take(&row).Error; err != nil || row.Status != "approved" {
		t.Fatalf("session = %#v, err = %v", row, err)
	}
	var messages int64
	if err := s.db.Model(&outgoingMessageRow{}).Count(&messages).Error; err != nil || messages != 1 {
		t.Fatalf("outbox count = %d, err = %v", messages, err)
	}
	transitioned, err = s.TransitionLoginSession(ctx, ident, "device", LoginTransition{
		Status:     LoginStatusApproved,
		Credential: &Credential{ClientID: "client", AccessToken: "other", ExpiresAt: time.Now().Add(time.Hour)},
		Outbound:   &outbound,
	})
	if err != nil || transitioned {
		t.Fatalf("second transition = %v, err = %v", transitioned, err)
	}
}

func TestTransitionLoginSessionRollsBackTerminalStateWhenOutboxFails(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveLoginSession(ctx, ident, LoginSession{
		DeviceCode: "device", ClientID: "client", ExpiresAt: time.Now().Add(time.Minute), Status: "pending",
	}); err != nil {
		t.Fatal(err)
	}
	invalid := message.Outbound{Content: message.Content{Parts: []message.ContentPart{{Text: "登录完成。"}}}, DedupeKey: "login:test"}
	transitioned, err := s.TransitionLoginSession(ctx, ident, "device", LoginTransition{
		Status:     LoginStatusApproved,
		Credential: &Credential{ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour)},
		Outbound:   &invalid,
	})
	if err == nil || transitioned {
		t.Fatalf("transitioned = %v, err = %v", transitioned, err)
	}
	active, err := s.ActiveLoginSession(ctx, ident)
	if err != nil || active == nil {
		t.Fatalf("active = %#v, err = %v", active, err)
	}
	credential, err := s.Credential(ctx, ident)
	if err != nil || credential != nil {
		t.Fatalf("credential = %#v, err = %v", credential, err)
	}
}

func TestRecordConversationStateTrimsIdentityKeys(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	paddedIdent := Identity{Platform: " napcat ", UserID: " 42 ", ConversationType: " private ", ConversationID: " 42 "}
	if err := s.RecordConversationState(ctx, paddedIdent, " todo ", "pending"); err != nil {
		t.Fatal(err)
	}
	var row conversationStateRow
	if err := s.db.WithContext(ctx).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	want := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	got := Identity{Platform: row.Platform, UserID: row.UserID, ConversationType: row.ConversationType, ConversationID: row.ConversationID}
	if got != want {
		t.Fatalf("identity = %#v", got)
	}
}

func TestSaveLoginSessionTrimsFields(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveLoginSession(ctx, ident, LoginSession{
		DeviceCode:              " device ",
		UserCode:                " USER-CODE ",
		VerificationURI:         " https://life.example/device ",
		VerificationURIComplete: " https://life.example/device?user_code=USER-CODE ",
		ClientID:                " client ",
		ExpiresAt:               time.Now().Add(time.Minute),
		Status:                  " pending ",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ActiveLoginSession(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("session not found")
	}
	if got.DeviceCode != "device" || got.UserCode != "USER-CODE" || got.VerificationURI != "https://life.example/device" || got.ClientID != "client" || got.Status != "pending" {
		t.Fatalf("session = %#v", got)
	}
}

func TestActiveLoginSessionTrimsIdentityKeys(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	if err := s.SaveLoginSession(ctx, Identity{Platform: "napcat", UserID: "42"}, LoginSession{
		DeviceCode:      "device",
		UserCode:        "USER-CODE",
		VerificationURI: "https://life.example/device",
		ClientID:        "client",
		ExpiresAt:       time.Now().Add(time.Minute),
		Status:          "pending",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ActiveLoginSession(ctx, Identity{Platform: " napcat ", UserID: " 42 "})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.DeviceCode != "device" {
		t.Fatalf("session = %#v", got)
	}
}

func TestActiveLoginSessionRejectsIncompleteIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	tests := []Identity{
		{},
		{Platform: "napcat"},
		{UserID: "42"},
		{Platform: "   ", UserID: "42"},
		{Platform: "napcat", UserID: "   "},
	}
	for _, ident := range tests {
		_, err := s.ActiveLoginSession(context.Background(), ident)
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("ActiveLoginSession(%#v) error = %v", ident, err)
		}
	}
}

func TestSaveLoginSessionRejectsBlankRequiredFields(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42"}
	base := LoginSession{
		DeviceCode: "device",
		ClientID:   "client",
		ExpiresAt:  time.Now().Add(time.Minute),
		Status:     "pending",
	}
	tests := []LoginSession{
		func() LoginSession { next := base; next.DeviceCode = " "; return next }(),
		func() LoginSession { next := base; next.ClientID = " "; return next }(),
		func() LoginSession { next := base; next.Status = " "; return next }(),
	}
	for _, session := range tests {
		err := s.SaveLoginSession(ctx, ident, session)
		if err == nil || !strings.Contains(err.Error(), "login session") {
			t.Fatalf("SaveLoginSession(%#v) error = %v", session, err)
		}
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&userRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("user count after invalid login session = %d", count)
	}
}

func TestTransitionLoginSessionTrimsDeviceCode(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42"}
	if err := s.SaveLoginSession(ctx, ident, LoginSession{
		DeviceCode: "device",
		ClientID:   "client",
		ExpiresAt:  time.Now().Add(time.Minute),
		Status:     "pending",
	}); err != nil {
		t.Fatal(err)
	}
	transitioned, err := s.TransitionLoginSession(ctx, ident, " device ", LoginTransition{Status: LoginStatusExpired})
	if err != nil {
		t.Fatal(err)
	}
	if !transitioned {
		t.Fatal("session was not transitioned")
	}
	got, err := s.ActiveLoginSession(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("expected no active session, got %#v", got)
	}
}

func TestTransitionLoginSessionDoesNotCreateMissingUser(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42"}
	transitioned, err := s.TransitionLoginSession(ctx, ident, "device", LoginTransition{Status: LoginStatusExpired})
	if err != nil {
		t.Fatal(err)
	}
	if transitioned {
		t.Fatal("missing session transitioned")
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&userRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("user count after missing login session update = %d", count)
	}
}

func TestTransitionLoginSessionRejectsInvalidFields(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42"}
	tests := []struct {
		deviceCode string
		status     LoginStatus
	}{
		{deviceCode: "", status: LoginStatusExpired},
		{deviceCode: "   ", status: LoginStatusExpired},
		{deviceCode: "device", status: ""},
		{deviceCode: "device", status: LoginStatusPending},
	}
	for _, tt := range tests {
		_, err := s.TransitionLoginSession(ctx, ident, tt.deviceCode, LoginTransition{Status: tt.status})
		if err == nil {
			t.Fatalf("TransitionLoginSession(%q, %q) error = %v", tt.deviceCode, tt.status, err)
		}
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&userRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("user count after invalid login session update = %d", count)
	}
}

func TestPendingLoginSessionsIncludeNotificationIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	paddedIdent := Identity{Platform: " napcat ", UserID: " 42 ", ConversationType: " private ", ConversationID: " 42 "}
	if err := s.SaveLoginSession(context.Background(), paddedIdent, LoginSession{
		DeviceCode: "device",
		ClientID:   "client",
		ExpiresAt:  time.Now().Add(time.Minute),
		Status:     "pending",
	}); err != nil {
		t.Fatal(err)
	}
	sessions, err := s.PendingLoginSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %#v", sessions)
	}
	if sessions[0].Identity != ident {
		t.Fatalf("identity = %#v", sessions[0].Identity)
	}
}

func TestSaveLoginSessionSupersedesPendingSession(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveLoginSession(ctx, ident, LoginSession{
		DeviceCode: "old-device",
		ClientID:   "client",
		ExpiresAt:  time.Now().Add(time.Minute),
		Status:     "pending",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLoginSession(ctx, ident, LoginSession{
		DeviceCode: "new-device",
		ClientID:   "client",
		ExpiresAt:  time.Now().Add(time.Minute),
		Status:     "pending",
	}); err != nil {
		t.Fatal(err)
	}
	sessions, err := s.PendingLoginSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].DeviceCode != "new-device" {
		t.Fatalf("sessions = %#v", sessions)
	}
}

func TestNotificationSettings(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	settings, err := s.NotificationSettings(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ClassesEnabled || !settings.HomeworkEnabled || !settings.YoungEnabled || !settings.TodosEnabled || !settings.ReauthRequired {
		t.Fatalf("default settings = %#v", settings)
	}

	settings.ClassesEnabled = true
	settings.HomeworkEnabled = true
	settings.YoungEnabled = true
	settings.TodosEnabled = true
	if err := s.SaveCredential(ctx, ident, Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNotificationSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	enabled, err := s.EnabledNotificationSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(enabled) != 1 || !enabled[0].ClassesEnabled || !enabled[0].HomeworkEnabled || !enabled[0].YoungEnabled || !enabled[0].TodosEnabled || enabled[0].Identity != ident {
		t.Fatalf("enabled settings = %#v", enabled)
	}
	var settingRow notificationSettingRow
	if err := s.db.WithContext(ctx).First(&settingRow, "conversation_type = ? AND conversation_id = ?", "private", "42").Error; err != nil {
		t.Fatal(err)
	}
	if settingRow.UpdatedAt.IsZero() {
		t.Fatal("notification settings updated_at was not set")
	}
}

func TestTodoNotificationSettingsAreIndependent(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "todo-only", ConversationType: "private", ConversationID: "todo-only"}
	if err := s.SaveCredential(ctx, ident, Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNotificationSettings(ctx, NotificationSettings{Identity: ident, TodosEnabled: true}); err != nil {
		t.Fatal(err)
	}

	settings, err := s.NotificationSettings(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.TodosEnabled || settings.ClassesEnabled || settings.HomeworkEnabled || settings.YoungEnabled {
		t.Fatalf("todo-only settings = %#v", settings)
	}
	enabled, err := s.EnabledNotificationSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(enabled) != 1 || !enabled[0].TodosEnabled || enabled[0].ClassesEnabled || enabled[0].HomeworkEnabled || enabled[0].YoungEnabled {
		t.Fatalf("todo-only enabled settings = %#v", enabled)
	}
}

func TestSaveNotificationSettingsTrimsConversationIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveCredential(ctx, ident, Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNotificationSettings(ctx, NotificationSettings{
		Identity: Identity{
			Platform:         " napcat ",
			UserID:           " 42 ",
			ConversationType: " private ",
			ConversationID:   " 42 ",
		},
		ClassesEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	enabled, err := s.EnabledNotificationSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if len(enabled) != 1 || enabled[0].Identity != want {
		t.Fatalf("enabled = %#v", enabled)
	}
}

func TestNotificationSettingsPauseUntilCredentialRestored(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveNotificationSettings(ctx, NotificationSettings{Identity: ident, TodosEnabled: true}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.NotificationSettings(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ReauthRequired || !settings.TodosEnabled || settings.HomeworkEnabled {
		t.Fatalf("settings without credential = %#v", settings)
	}
	if enabled, err := s.EnabledNotificationSettings(ctx); err != nil || len(enabled) != 0 {
		t.Fatalf("enabled while paused = %#v, err = %v", enabled, err)
	}

	if err := s.SaveCredential(ctx, ident, Credential{
		ClientID: "client", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	settings, err = s.NotificationSettings(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if settings.ReauthRequired {
		t.Fatalf("settings after login = %#v", settings)
	}
	if enabled, err := s.EnabledNotificationSettings(ctx); err != nil || len(enabled) != 1 {
		t.Fatalf("enabled after login = %#v, err = %v", enabled, err)
	}

	if err := s.DeleteCredential(ctx, ident); err != nil {
		t.Fatal(err)
	}
	settings, err = s.NotificationSettings(ctx, ident)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ReauthRequired || !settings.TodosEnabled || settings.HomeworkEnabled {
		t.Fatalf("settings after logout = %#v", settings)
	}
}

func TestNotificationSettingsTrimsIdentityKeys(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	want := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	if err := s.SaveNotificationSettings(ctx, NotificationSettings{
		Identity:        want,
		HomeworkEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.NotificationSettings(ctx, Identity{
		Platform:         " napcat ",
		UserID:           " 42 ",
		ConversationType: " private ",
		ConversationID:   " 42 ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.HomeworkEnabled || got.Identity != want {
		t.Fatalf("settings = %#v", got)
	}
}

func TestNotificationSettingsRejectsIncompleteIdentity(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	tests := []Identity{
		{},
		{Platform: "napcat"},
		{UserID: "42"},
		{Platform: "   ", UserID: "42"},
		{Platform: "napcat", UserID: "   "},
	}
	for _, ident := range tests {
		_, err := s.NotificationSettings(context.Background(), ident)
		if err == nil || !strings.Contains(err.Error(), "identity") {
			t.Fatalf("NotificationSettings(%#v) error = %v", ident, err)
		}
	}
}

func TestSaveNotificationSettingsRejectsEnabledWithoutConversation(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	tests := []NotificationSettings{
		{
			Identity:       Identity{Platform: "napcat", UserID: "42"},
			ClassesEnabled: true,
		},
		{
			Identity:        Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: " "},
			HomeworkEnabled: true,
		},
		{
			Identity:     Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: " "},
			TodosEnabled: true,
		},
	}
	for _, settings := range tests {
		err := s.SaveNotificationSettings(ctx, settings)
		if err == nil || !strings.Contains(err.Error(), "notification settings") {
			t.Fatalf("SaveNotificationSettings(%#v) error = %v", settings, err)
		}
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&userRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("user count after invalid notification settings = %d", count)
	}
	if err := s.SaveNotificationSettings(ctx, NotificationSettings{
		Identity: Identity{Platform: "napcat", UserID: "42"},
	}); err != nil {
		t.Fatalf("disabled settings should remain saveable: %v", err)
	}
}

func TestAgentRunLifecycle(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	id, err := s.RecordAgentRun(ctx, ident, AgentRun{
		RawText:  "帮我查一下",
		Provider: "deepseek",
		Model:    "deepseek-v4-pro",
		Currency: SpendingCurrencyCNY,
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("agent run id was not set")
	}
	spending := AgentSpending{
		PromptTokens:     100,
		CachedTokens:     40,
		CompletionTokens: 20,
		TotalTokens:      120,
		CostNanoCNY:      301_000,
		ModelRequests:    3,
		ToolCalls:        2,
		Currency:         SpendingCurrencyCNY,
	}
	if err := s.FinishAgentRun(ctx, id, AgentRunStatusCompleted, "查到了", nil, spending); err != nil {
		t.Fatal(err)
	}
	var row agentRunRow
	if err := s.db.WithContext(ctx).First(&row, id).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != AgentRunStatusCompleted || row.RawText != "帮我查一下" || row.Reply != "查到了" ||
		row.Provider != "deepseek" || row.Model != "deepseek-v4-pro" || row.CostNanoCNY != spending.CostNanoCNY ||
		row.ModelRequests != spending.ModelRequests || row.ToolCalls != spending.ToolCalls {
		t.Fatalf("agent run row = %#v", row)
	}
	if err := s.FinishAgentRun(ctx, id, AgentRunStatusFailed, "失败了", errors.New("deepseek timeout"), spending); err != nil {
		t.Fatal(err)
	}
	if err := s.db.WithContext(ctx).First(&row, id).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != AgentRunStatusFailed || row.Reply != "失败了" || row.Error != "deepseek timeout" {
		t.Fatalf("failed agent run row = %#v", row)
	}
}

func TestInterruptStartedAgentRuns(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	startedID, err := s.RecordAgentRun(ctx, ident, AgentRun{RawText: "unfinished"})
	if err != nil {
		t.Fatal(err)
	}
	completedID, err := s.RecordAgentRun(ctx, ident, AgentRun{RawText: "finished"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAgentRun(ctx, completedID, AgentRunStatusCompleted, "ok", nil, AgentSpending{}); err != nil {
		t.Fatal(err)
	}

	count, err := s.InterruptStartedAgentRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("interrupted = %d, want 1", count)
	}
	var started, completed agentRunRow
	if err := s.db.WithContext(ctx).First(&started, startedID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.WithContext(ctx).First(&completed, completedID).Error; err != nil {
		t.Fatal(err)
	}
	if started.Status != AgentRunStatusInterrupted || started.Error != "process interrupted" {
		t.Fatalf("started row = %#v", started)
	}
	if completed.Status != AgentRunStatusCompleted {
		t.Fatalf("completed row = %#v", completed)
	}
}

func TestAgentSpendingTotalsByConversationAndUser(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	first := Identity{Platform: "qqbot", UserID: "admin", ConversationType: "private", ConversationID: "conversation-1"}
	second := Identity{Platform: "qqbot", UserID: "admin", ConversationType: "private", ConversationID: "conversation-2"}
	other := Identity{Platform: "qqbot", UserID: "other", ConversationType: "private", ConversationID: "conversation-3"}
	record := func(ident Identity, cost int64) {
		t.Helper()
		id, err := s.RecordAgentRun(ctx, ident, AgentRun{
			RawText: "hello", Provider: "premium", Model: "premium-model", Currency: SpendingCurrencyCNY,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.FinishAgentRun(ctx, id, AgentRunStatusCompleted, "ok", nil, AgentSpending{
			PromptTokens: 10, CachedTokens: 2, CompletionTokens: 3, TotalTokens: 13,
			CostNanoCNY: cost, ModelRequests: 2, ToolCalls: 1, Currency: SpendingCurrencyCNY,
		}); err != nil {
			t.Fatal(err)
		}
	}
	record(first, 100)
	record(second, 200)
	record(other, 400)

	conversation, err := s.ConversationSpending(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if conversation.CostNanoCNY != 100 || conversation.TotalTokens != 13 || conversation.ModelRequests != 2 ||
		conversation.ToolCalls != 1 || conversation.Currency != SpendingCurrencyCNY {
		t.Fatalf("conversation spending = %#v", conversation)
	}
	user, err := s.UserSpending(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if user.CostNanoCNY != 300 || user.TotalTokens != 26 || user.ModelRequests != 4 ||
		user.ToolCalls != 2 || user.Currency != SpendingCurrencyCNY {
		t.Fatalf("user spending = %#v", user)
	}
}

func TestConversationEventsPreserveTypedTranscriptAndDedupe(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	inputs := []ConversationEvent{
		{Identity: ident, DedupeKey: "job:7:user", Type: ConversationEventUser, Content: "订阅数学分析"},
		{Identity: ident, DedupeKey: "job:7:assistant:call-1", Type: ConversationEventAssistant, ToolCalls: []ConversationToolCall{{ID: "call-1", Name: "invoke_bot_capability", Arguments: `{"capability":"subscription"}`}}},
		{Identity: ident, DedupeKey: "job:7:tool:call-1", Type: ConversationEventToolResult, ToolCallID: "call-1", ToolName: "invoke_bot_capability", Content: "已订阅数学分析"},
		{Identity: ident, DedupeKey: "job:7:assistant:final", Type: ConversationEventAssistant, Content: "已经订阅好了。"},
	}
	for _, input := range inputs {
		if _, created, err := s.AppendConversationEvent(ctx, input); err != nil || !created {
			t.Fatalf("append event: created=%v err=%v", created, err)
		}
	}
	if _, created, err := s.AppendConversationEvent(ctx, inputs[2]); err != nil || created {
		t.Fatalf("duplicate tool event: created=%v err=%v", created, err)
	}
	events, err := s.RecentConversationEvents(ctx, ident, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].Type != ConversationEventUser || events[1].ToolCalls[0].ID != "call-1" || events[2].Type != ConversationEventToolResult || events[3].Content != "已经订阅好了。" {
		t.Fatalf("events = %#v", events)
	}
}

func TestConversationEventsRequireCurrentJobLease(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := t.Context()
	ident := conversationJobTestIdentity()
	now := time.Now().UTC()
	job := enqueueConversationJobTest(t, s, ident, "event-lease", ConversationJobEnqueue{ExpiresAt: now.Add(time.Hour)})
	first, err := s.ClaimConversationJob(ctx, ident, now)
	if err != nil || first == nil {
		t.Fatalf("first claim=%#v err=%v", first, err)
	}
	firstEvent := ConversationEvent{
		Identity: ident, JobID: job.ID, JobRevision: first.Revision, JobLeaseToken: first.LeaseToken,
		DedupeKey: "event-lease:first", Type: ConversationEventUser, Content: "first",
	}
	if _, created, err := s.AppendConversationEvent(ctx, firstEvent); err != nil || !created {
		t.Fatalf("first event created=%v err=%v", created, err)
	}
	recoveredAt := first.ClaimedAt.Add(time.Minute)
	if err := s.RecoverConversationJobLeases(ctx, recoveredAt, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	second, err := s.ClaimConversationJob(ctx, ident, recoveredAt)
	if err != nil || second == nil {
		t.Fatalf("second claim=%#v err=%v", second, err)
	}
	stale := firstEvent
	stale.DedupeKey = "event-lease:stale"
	stale.Type = ConversationEventAssistant
	stale.Content = "stale assistant output"
	if _, created, err := s.AppendConversationEvent(ctx, stale); err == nil || created {
		t.Fatalf("stale transcript event created=%v err=%v", created, err)
	}
	current := stale
	current.JobRevision = second.Revision
	current.JobLeaseToken = second.LeaseToken
	current.DedupeKey = "event-lease:current"
	current.Content = "current assistant output"
	if _, created, err := s.AppendConversationEvent(ctx, current); err != nil || !created {
		t.Fatalf("current transcript event created=%v err=%v", created, err)
	}
	if ok, err := s.CompleteConversationJob(ctx, second.ID, second.LeaseToken); err != nil || !ok {
		t.Fatalf("complete job ok=%v err=%v", ok, err)
	}
	current.DedupeKey = "event-lease:late"
	if _, created, err := s.AppendConversationEvent(ctx, current); err == nil || created {
		t.Fatalf("late terminal transcript event created=%v err=%v", created, err)
	}
}

func TestConversationEventsPersistSupportedMultimodalParts(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	ident := conversationJobTestIdentity()
	event := ConversationEvent{
		Identity: ident, DedupeKey: "job:7:image", Type: ConversationEventUser,
		Content: "看图", Parts: []ConversationMessagePart{
			{Type: "text", Text: "看图"},
			{Type: "image_url", URL: "data:image/png;base64,AAAA", Reference: "https://source.example/image.png", Detail: "auto", MIMEType: "image/png"},
		},
	}
	if _, created, err := s.AppendConversationEvent(ctx, event); err != nil || !created {
		t.Fatalf("append multimodal event: created=%v err=%v", created, err)
	}
	events, err := s.RecentConversationEvents(ctx, ident, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || len(events[0].Parts) != 2 || !reflect.DeepEqual(events[0].Parts[1], event.Parts[1]) {
		t.Fatalf("multimodal event round trip = %#v", events)
	}
}

func TestConversationEventsRejectOversizedMessageParts(t *testing.T) {
	s := openConversationJobTestStore(t)
	ctx := context.Background()
	event := ConversationEvent{
		Identity: conversationJobTestIdentity(), DedupeKey: "job:7:oversized", Type: ConversationEventAssistant,
		Parts: []ConversationMessagePart{{Type: "text", Text: strings.Repeat("x", maxConversationMessagePartsJSONBytes)}},
	}
	if _, created, err := s.AppendConversationEvent(ctx, event); err == nil || created {
		t.Fatalf("oversized message parts accepted: created=%v err=%v", created, err)
	}
}

func TestCreateFeedbackWithOutboundsRollsBackOnIntentFailure(t *testing.T) {
	s, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	ident := Identity{Platform: "qqbot", UserID: "u", ConversationType: "private", ConversationID: "u"}
	if err := s.db.Callback().Create().Before("gorm:create").Register("test:fail_outgoing_message", func(tx *gorm.DB) {
		if tx.Statement.Table == "outgoing_messages" {
			_ = tx.AddError(errors.New("forced outgoing message failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.CreateFeedbackWithOutbounds(ctx, ident, FeedbackRecord{
		Source:   "user",
		Category: "user_feedback",
		Content:  "需要考试地点查询工具",
		Context:  "用户问考试地点",
	}, func(id int64) []message.Outbound {
		return []message.Outbound{{
			Kind:      "feedback_admin",
			Target:    message.Conversation{Platform: "napcat", Type: "private", ID: "admin"},
			Content:   message.Content{Parts: []message.ContentPart{{Text: "feedback"}}},
			DedupeKey: fmt.Sprintf("feedback:%d:admin", id),
		}}
	})
	if err == nil || !strings.Contains(err.Error(), "forced outgoing message failure") {
		t.Fatalf("error = %v", err)
	}
	count, err := s.FeedbackCount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("feedback count after rollback = %d", count)
	}
	var outgoingCount int64
	if err := s.db.WithContext(ctx).Model(&outgoingMessageRow{}).Count(&outgoingCount).Error; err != nil {
		t.Fatal(err)
	}
	if outgoingCount != 0 {
		t.Fatalf("outgoing count after rollback = %d", outgoingCount)
	}
}

func TestClaimDueLeavesUnavailablePlatformPendingUntilRecoveryOrExpiry(t *testing.T) {
	db, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := t.Context()
	now := time.Now().UTC()
	makeOutbound := func(platform, key string, expiresAt time.Time) message.Outbound {
		return message.Outbound{
			Target:    message.Conversation{Platform: platform, Type: "private", ID: "123"},
			Content:   message.Content{Parts: []message.ContentPart{{Text: key}}},
			DedupeKey: key, ExpiresAt: expiresAt,
		}
	}
	for _, outbound := range []message.Outbound{
		makeOutbound("napcat", "expires-offline", now.Add(time.Minute)),
		makeOutbound("napcat", "still-useful", now.Add(time.Hour)),
		makeOutbound("qq", "available", now.Add(time.Hour)),
	} {
		if _, _, err := db.Enqueue(ctx, outbound); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := db.ClaimDue(ctx, now.Add(time.Second), 10, "napcat")
	if err != nil || len(claimed) != 1 || claimed[0].Message.DedupeKey != "available" {
		t.Fatalf("claimed with NapCat paused: %#v, %v", claimed, err)
	}
	if err := db.ExpireDue(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	claimed, err = db.ClaimDue(ctx, now.Add(2*time.Minute), 10)
	if err != nil || len(claimed) != 1 || claimed[0].Message.DedupeKey != "still-useful" || claimed[0].Attempts != 1 {
		t.Fatalf("claimed after recovery: %#v, %v", claimed, err)
	}
}

func TestPrunedLongLivedReminderRetainsDedupeAndActivity(t *testing.T) {
	db, err := Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	now := time.Now().UTC()
	outbound := message.Outbound{
		Kind: "notification.young", Target: message.Conversation{Platform: "napcat", Type: "private", ID: "123"},
		Content: message.Content{Parts: []message.ContentPart{{Text: "reminder"}}}, DedupeKey: "notice-id",
		ExpiresAt: now.Add(50 * 24 * time.Hour),
	}
	record, created, err := db.Enqueue(ctx, outbound)
	if err != nil || !created {
		t.Fatalf("enqueue created=%t error=%v", created, err)
	}
	if _, err := db.ClaimDue(ctx, now.Add(time.Second), 10); err != nil {
		t.Fatal(err)
	}
	if err := db.Complete(ctx, record.ID, delivery.Outcome{State: delivery.OutcomeAccepted}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := db.PruneOutgoingMessages(ctx, now.Add(OutgoingMessageRetention+time.Minute)); err != nil {
		t.Fatal(err)
	}
	var payloads int64
	if err := db.db.Model(&outgoingMessageRow{}).Count(&payloads).Error; err != nil || payloads != 0 {
		t.Fatalf("retained payloads=%d: %v", payloads, err)
	}
	same, created, err := db.Enqueue(ctx, outbound)
	if err != nil || created || same.ID != record.ID || same.Status != delivery.StatusAccepted {
		t.Fatalf("duplicate id=%d created=%t error=%v", same.ID, created, err)
	}
	counters, err := db.MessageActivitySince(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	stages := map[string]int64{}
	for _, counter := range counters {
		if counter.Platform != "napcat" || counter.Surface != "private" || counter.Feature != "notification.young" {
			t.Fatalf("wrong counter metadata: %#v", counter)
		}
		stages[counter.Stage] += counter.Count
	}
	if stages["outbox_queued"] != 1 || stages["outbox_accepted"] != 1 || len(stages) != 2 {
		t.Fatalf("wrong activity counts: %#v", stages)
	}
}
