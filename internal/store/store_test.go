package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(":memory:", time.Second)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return st
}

func TestOpenValidatesArguments(t *testing.T) {
	if _, err := Open("", time.Second); err == nil {
		t.Fatal("Open accepted an empty path")
	}
	if _, err := Open(":memory:", 0); err == nil {
		t.Fatal("Open accepted a zero busy timeout")
	}
}

func TestSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	if _, err := st.CreateSession(ctx, "  ", ""); err == nil {
		t.Fatal("CreateSession accepted an empty user")
	}
	session, err := st.CreateSession(ctx, " user-1 ", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if session.UserID != "user-1" || session.Title != defaultSessionTitle || !session.HasDefaultTitle() {
		t.Fatalf("unexpected session: %+v", session)
	}

	got, err := st.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.ID != session.ID {
		t.Fatalf("GetSession id = %q, want %q", got.ID, session.ID)
	}
	if _, err := st.GetSession(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetSession missing error = %v, want ErrNotFound", err)
	}

	for i := 0; i < 2; i++ {
		if _, err := st.CreateSession(ctx, "user-1", ""); err != nil {
			t.Fatalf("CreateSession %d: %v", i, err)
		}
	}
	if _, err := st.ListSessions(ctx, ""); err == nil {
		t.Fatal("ListSessions accepted an empty user")
	}
	all, err := st.ListSessions(ctx, "user-1")
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("ListSessions returned %d sessions, want 3", len(all))
	}

	page, hasMore, err := st.ListSessionsPage(ctx, "user-1", 2, 0)
	if err != nil {
		t.Fatalf("ListSessionsPage: %v", err)
	}
	if len(page) != 2 || !hasMore {
		t.Fatalf("ListSessionsPage = %d, %v; want 2, true", len(page), hasMore)
	}
	if _, _, err := st.ListSessionsPage(ctx, "user-1", 0, 0); err == nil {
		t.Fatal("ListSessionsPage accepted a zero limit")
	}
	if _, _, err := st.ListSessionsPage(ctx, "user-1", 2, -1); err == nil {
		t.Fatal("ListSessionsPage accepted a negative offset")
	}

	if err := st.UpdateSessionTitle(ctx, session.ID, " 新标题 "); err != nil {
		t.Fatalf("UpdateSessionTitle: %v", err)
	}
	got, err = st.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession after update: %v", err)
	}
	if got.Title != "新标题" || got.HasDefaultTitle() {
		t.Fatalf("title = %q, want 新标题", got.Title)
	}
	if err := st.UpdateSessionTitle(ctx, "", "x"); err == nil {
		t.Fatal("UpdateSessionTitle accepted an empty id")
	}
	if err := st.UpdateSessionTitle(ctx, "missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateSessionTitle missing error = %v, want ErrNotFound", err)
	}

	if err := st.DeleteSession(ctx, "user-1", ""); err == nil {
		t.Fatal("DeleteSession accepted an empty id")
	}
	if err := st.DeleteSession(ctx, "user-2", session.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteSession foreign error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSession(ctx, "user-1", session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.GetSession(ctx, session.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetSession after delete error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSession(ctx, "user-1", session.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteSession twice error = %v, want ErrNotFound", err)
	}
}

func TestSessionProjectPathAndOrdering(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	session, err := st.CreateSession(ctx, "user-1", "  /workspace/demo  ")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if session.ProjectPath != "/workspace/demo" {
		t.Fatalf("project path = %q, want /workspace/demo", session.ProjectPath)
	}

	if err := st.UpdateSessionProjectPath(ctx, session.ID, " /workspace/other "); err != nil {
		t.Fatalf("UpdateSessionProjectPath: %v", err)
	}
	got, err := st.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.ProjectPath != "/workspace/other" {
		t.Fatalf("project path after update = %q, want /workspace/other", got.ProjectPath)
	}
	if err := st.UpdateSessionProjectPath(ctx, "", "/workspace/x"); err == nil {
		t.Fatal("UpdateSessionProjectPath accepted an empty id")
	}
	if err := st.UpdateSessionProjectPath(ctx, "missing", "/workspace/x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateSessionProjectPath missing error = %v, want ErrNotFound", err)
	}

	// Sessions list newest activity first, so a touched older session leads.
	older, err := st.CreateSession(ctx, "user-1", "/workspace/older")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	page, _, err := st.ListSessionsPage(ctx, "user-1", 10, 0)
	if err != nil {
		t.Fatalf("ListSessionsPage: %v", err)
	}
	if len(page) != 2 || page[0].ID != older.ID {
		t.Fatalf("page order = %+v, want %q first", page, older.ID)
	}
	if err := st.UpdateSessionProjectPath(ctx, session.ID, "/workspace/other"); err != nil {
		t.Fatalf("UpdateSessionProjectPath: %v", err)
	}
	page, _, err = st.ListSessionsPage(ctx, "user-1", 10, 0)
	if err != nil {
		t.Fatalf("ListSessionsPage: %v", err)
	}
	if len(page) != 2 || page[0].ID != session.ID {
		t.Fatalf("page order = %+v, want the touched session first", page)
	}
}

func TestMessageLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	session, err := st.CreateSession(ctx, "user-1", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if _, err := st.AppendMessageWithID(ctx, "", session.ID, RoleUser, "x", ""); err == nil {
		t.Fatal("AppendMessageWithID accepted an empty id")
	}
	if _, err := st.AppendMessageWithID(ctx, "m1", "", RoleUser, "x", ""); err == nil {
		t.Fatal("AppendMessageWithID accepted an empty session")
	}
	if _, err := st.AppendMessageWithID(ctx, "m1", session.ID, Role("tool"), "x", ""); err == nil {
		t.Fatal("AppendMessageWithID accepted an invalid role")
	}
	if _, err := st.AppendMessageWithID(ctx, "m1", session.ID, RoleUser, "x", "{"); err == nil {
		t.Fatal("AppendMessageWithID accepted invalid render events")
	}
	if _, err := st.AppendMessageWithID(ctx, "m1", "missing", RoleUser, "x", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AppendMessageWithID unknown session error = %v, want ErrNotFound", err)
	}

	first, err := st.AppendMessage(ctx, session.ID, RoleUser, "hello")
	if err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	second, err := st.AppendMessageWithID(ctx, "reply-1", session.ID, RoleAssistant, "hi", `[{"type":"delta"}]`)
	if err != nil {
		t.Fatalf("AppendMessageWithID: %v", err)
	}
	messages, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 || messages[0].ID != first.ID || messages[1].ID != second.ID {
		t.Fatalf("ListMessages = %+v", messages)
	}
	if messages[1].RenderEvents != `[{"type":"delta"}]` {
		t.Fatalf("RenderEvents = %q", messages[1].RenderEvents)
	}

	page, hasMore, err := st.ListMessagesPage(ctx, session.ID, 1, 0)
	if err != nil {
		t.Fatalf("ListMessagesPage: %v", err)
	}
	if len(page) != 1 || !hasMore {
		t.Fatalf("ListMessagesPage = %d, %v; want 1, true", len(page), hasMore)
	}
	if _, _, err := st.ListMessagesPage(ctx, "", 1, 0); err == nil {
		t.Fatal("ListMessagesPage accepted an empty session")
	}
	if _, _, err := st.ListMessagesPage(ctx, session.ID, 1, -1); err == nil {
		t.Fatal("ListMessagesPage accepted a negative offset")
	}

	recent, err := st.ListRecentMessages(ctx, session.ID, 10)
	if err != nil {
		t.Fatalf("ListRecentMessages: %v", err)
	}
	if len(recent) != 2 || recent[0].ID != first.ID || recent[1].ID != second.ID {
		t.Fatalf("ListRecentMessages = %+v", recent)
	}
	if _, err := st.ListRecentMessages(ctx, "", 10); err == nil {
		t.Fatal("ListRecentMessages accepted an empty session")
	}
	if _, err := st.ListRecentMessages(ctx, session.ID, 0); err == nil {
		t.Fatal("ListRecentMessages accepted a zero limit")
	}

	if !RoleUser.Valid() || !RoleAssistant.Valid() || Role("tool").Valid() {
		t.Fatal("Role.Valid is inconsistent")
	}
}

func TestProfileUpsert(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	if _, err := st.UpsertProfile(ctx, "", ProfileInput{}); err == nil {
		t.Fatal("UpsertProfile accepted an empty user")
	}
	if _, err := st.GetProfile(ctx, ""); err == nil {
		t.Fatal("GetProfile accepted an empty user")
	}
	if _, err := st.GetProfile(ctx, "user-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProfile missing error = %v, want ErrNotFound", err)
	}

	profile, err := st.UpsertProfile(ctx, "user-1", ProfileInput{
		UserType:         " student ",
		SkillLevel:       "beginner",
		GoalType:         "exam",
		PurchasedCourses: []string{"go-101"},
		CurrentTopic:     "goroutines",
		CurrentStage:     "practice",
	})
	if err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	if profile.UserType != "student" || len(profile.PurchasedCourses) != 1 {
		t.Fatalf("unexpected profile: %+v", profile)
	}

	updated, err := st.UpsertProfile(ctx, "user-1", ProfileInput{CurrentTopic: "channels"})
	if err != nil {
		t.Fatalf("UpsertProfile update: %v", err)
	}
	if updated.CurrentTopic != "channels" || updated.UserType != "" {
		t.Fatalf("unexpected updated profile: %+v", updated)
	}
}

func TestApprovalLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	if err := st.CreateApproval(ctx, nil); err == nil {
		t.Fatal("CreateApproval accepted nil")
	}
	if err := st.CreateApproval(ctx, &Approval{}); err == nil {
		t.Fatal("CreateApproval accepted missing fields")
	}
	if err := st.CreateApproval(ctx, &Approval{SessionID: "s", CheckpointID: "c", ToolName: "terminal_exec", Status: ApprovalApproved}); err == nil {
		t.Fatal("CreateApproval accepted a non-pending status")
	}

	approval := &Approval{SessionID: "s", CheckpointID: "c", ToolName: "terminal_exec", Arguments: `{"command":"rm -rf x"}`}
	if err := st.CreateApproval(ctx, approval); err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	if approval.ID == "" || approval.Status != ApprovalPending {
		t.Fatalf("unexpected approval: %+v", approval)
	}
	if _, err := st.GetApproval(ctx, ""); err == nil {
		t.Fatal("GetApproval accepted an empty id")
	}
	if _, err := st.GetApproval(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetApproval missing error = %v, want ErrNotFound", err)
	}
	if _, err := st.GetPendingApproval(ctx, ""); err == nil {
		t.Fatal("GetPendingApproval accepted an empty session")
	}
	pending, err := st.GetPendingApproval(ctx, "s")
	if err != nil {
		t.Fatalf("GetPendingApproval: %v", err)
	}
	if pending.ID != approval.ID {
		t.Fatalf("pending id = %q, want %q", pending.ID, approval.ID)
	}

	if _, err := st.ResolveApproval(ctx, approval.ID, ApprovalPending, "", ""); err == nil {
		t.Fatal("ResolveApproval accepted a pending status")
	}
	ok, err := st.ResolveApproval(ctx, approval.ID, ApprovalApproved, "looks safe", "")
	if err != nil || !ok {
		t.Fatalf("ResolveApproval = %v, %v; want true, nil", ok, err)
	}
	ok, err = st.ResolveApproval(ctx, approval.ID, ApprovalRejected, "", "")
	if err != nil || ok {
		t.Fatalf("ResolveApproval second = %v, %v; want false, nil", ok, err)
	}
	if _, err := st.GetPendingApproval(ctx, "s"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetPendingApproval after resolve error = %v, want ErrNotFound", err)
	}

	if _, err := st.FinishApproval(ctx, approval.ID, ApprovalPending, ""); err == nil {
		t.Fatal("FinishApproval accepted a pending status")
	}
	ok, err = st.FinishApproval(ctx, approval.ID, ApprovalExecuted, "exit 0")
	if err != nil || !ok {
		t.Fatalf("FinishApproval = %v, %v; want true, nil", ok, err)
	}
	ok, err = st.FinishApproval(ctx, approval.ID, ApprovalExecuted, "exit 0")
	if err != nil || ok {
		t.Fatalf("FinishApproval second = %v, %v; want false, nil", ok, err)
	}

	if err := st.SetApprovalInterrupt(ctx, approval.ID, " interrupt-1 "); err != nil {
		t.Fatalf("SetApprovalInterrupt: %v", err)
	}
	got, err := st.GetApproval(ctx, approval.ID)
	if err != nil {
		t.Fatalf("GetApproval after interrupt: %v", err)
	}
	if got.InterruptID != "interrupt-1" {
		t.Fatalf("InterruptID = %q", got.InterruptID)
	}
	if err := st.SetApprovalInterrupt(ctx, "missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetApprovalInterrupt missing error = %v, want ErrNotFound", err)
	}
}

func TestCheckpointLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	if err := st.SaveCheckpoint(ctx, "", []byte("x")); err == nil {
		t.Fatal("SaveCheckpoint accepted an empty id")
	}
	if err := st.SaveCheckpoint(ctx, "cp-1", []byte("first")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	if err := st.SaveCheckpoint(ctx, "cp-1", []byte("second")); err != nil {
		t.Fatalf("SaveCheckpoint update: %v", err)
	}
	data, found, err := st.LoadCheckpoint(ctx, "cp-1")
	if err != nil || !found || string(data) != "second" {
		t.Fatalf("LoadCheckpoint = %q, %v, %v", data, found, err)
	}
	if _, _, err := st.LoadCheckpoint(ctx, ""); err == nil {
		t.Fatal("LoadCheckpoint accepted an empty id")
	}
	if _, found, err := st.LoadCheckpoint(ctx, "missing"); err != nil || found {
		t.Fatalf("LoadCheckpoint missing = %v, %v; want false, nil", found, err)
	}

	adapter := st.Checkpoints()
	if err := adapter.Set(ctx, "cp-2", []byte("adapter")); err != nil {
		t.Fatalf("CheckpointStore.Set: %v", err)
	}
	if data, found, err := adapter.Get(ctx, "cp-2"); err != nil || !found || string(data) != "adapter" {
		t.Fatalf("CheckpointStore.Get = %q, %v, %v", data, found, err)
	}

	if err := st.DeleteCheckpoint(ctx, ""); err == nil {
		t.Fatal("DeleteCheckpoint accepted an empty id")
	}
	if err := st.DeleteCheckpoint(ctx, "cp-1"); err != nil {
		t.Fatalf("DeleteCheckpoint: %v", err)
	}
	if _, found, _ := st.LoadCheckpoint(ctx, "cp-1"); found {
		t.Fatal("checkpoint still exists after delete")
	}
	if err := st.DeleteCheckpoint(ctx, "cp-1"); err != nil {
		t.Fatalf("DeleteCheckpoint absent: %v", err)
	}
}

func TestIdempotencyRecordLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	if _, err := st.GetIdempotencyRecord(ctx, "user-1", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing record error = %v, want ErrNotFound", err)
	}
	if _, err := st.GetIdempotencyRecord(ctx, "", "key"); err == nil {
		t.Fatal("GetIdempotencyRecord accepted an empty user")
	}

	if err := st.SaveIdempotencyRecord(ctx, nil); err == nil {
		t.Fatal("SaveIdempotencyRecord accepted nil")
	}
	for _, record := range []*IdempotencyRecord{
		{Key: "key", RequestHash: "hash", SessionID: "session", Response: "{}"},
		{UserID: "user-1", RequestHash: "hash", SessionID: "session", Response: "{}"},
		{UserID: "user-1", Key: "key", SessionID: "session", Response: "{}"},
		{UserID: "user-1", Key: "key", RequestHash: "hash", Response: "{}"},
		{UserID: "user-1", Key: "key", RequestHash: "hash", SessionID: "session"},
	} {
		if err := st.SaveIdempotencyRecord(ctx, record); err == nil {
			t.Fatalf("SaveIdempotencyRecord accepted incomplete record: %+v", record)
		}
	}

	record := &IdempotencyRecord{
		UserID:      " user-1 ",
		Key:         " key-1 ",
		RequestHash: "hash-1",
		SessionID:   "session-1",
		Response:    `{"content":"first"}`,
	}
	if err := st.SaveIdempotencyRecord(ctx, record); err != nil {
		t.Fatalf("SaveIdempotencyRecord: %v", err)
	}
	if record.ID == 0 || record.CreatedAt.IsZero() {
		t.Fatalf("saved record missing generated fields: %+v", record)
	}
	got, err := st.GetIdempotencyRecord(ctx, "user-1", "key-1")
	if err != nil {
		t.Fatalf("GetIdempotencyRecord: %v", err)
	}
	if got.RequestHash != "hash-1" || got.SessionID != "session-1" || got.Response != `{"content":"first"}` {
		t.Fatalf("record = %+v", got)
	}

	// A retry with the same key replaces the result instead of creating a
	// duplicate row.
	record.RequestHash = "hash-2"
	record.Response = `{"content":"second"}`
	if err := st.SaveIdempotencyRecord(ctx, record); err != nil {
		t.Fatalf("SaveIdempotencyRecord update: %v", err)
	}
	got, err = st.GetIdempotencyRecord(ctx, "user-1", "key-1")
	if err != nil {
		t.Fatalf("GetIdempotencyRecord after update: %v", err)
	}
	if got.RequestHash != "hash-2" || got.Response != `{"content":"second"}` {
		t.Fatalf("updated record = %+v", got)
	}
	var count int64
	if err := st.db.Model(&IdempotencyRecord{}).Count(&count).Error; err != nil {
		t.Fatalf("count records: %v", err)
	}
	if count != 1 {
		t.Fatalf("record count = %d, want 1", count)
	}

	other, err := st.GetIdempotencyRecord(ctx, "user-2", "key-1")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user lookup = %+v, %v; want ErrNotFound", other, err)
	}
}
