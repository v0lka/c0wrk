package session

import (
	"context"
	"testing"
)

// This file pins the ONE-SHOT historical answer-id backfill (ADR-156): rows
// persisted before the answer_id column existed must still get a durable
// per-final-answer identity so the chat's Format control appears in every
// historical session — one answer per turn (a session's continuations each
// own one).

func clearAnswerBackfillMarker(t *testing.T, store *SQLiteSessionStore) {
	t.Helper()
	if _, err := store.db.ExecContext(context.Background(),
		`DELETE FROM session_migrations WHERE name = ?`, answerBackfillMigrationName); err != nil {
		t.Fatalf("clear answer backfill marker: %v", err)
	}
}

func seedBackfillMessage(t *testing.T, store *SQLiteSessionStore, sessionID, role, content, answerID, createdAt string) {
	t.Helper()
	if err := store.SaveMessage(context.Background(), ChatMessage{
		SessionID: sessionID,
		Role:      role,
		Content:   content,
		Metadata:  []byte(`{}`),
		AnswerID:  answerID,
		CreatedAt: createdAt,
	}); err != nil {
		t.Fatalf("SaveMessage(%s %s): %v", role, content, err)
	}
}

func answerIDOfContent(t *testing.T, store *SQLiteSessionStore, sessionID, content string) string {
	t.Helper()
	var answerID string
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT answer_id FROM session_messages WHERE session_id = ? AND content = ?`,
		sessionID, content).Scan(&answerID); err != nil {
		t.Fatalf("read answer_id of %q: %v", content, err)
	}
	return answerID
}

func TestMigrateAnswerIDs_BackfillsFinalAssistantOfEveryTurn(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteSessionStore: %v", err)
	}
	createAnswerSession(t, store, "ans-legacy")
	createAnswerSession(t, store, "ans-other")

	// Simulate a database written before ADR-156: the column exists (the
	// additive migration ran) but every row's answer_id is empty, and the
	// backfill marker was not recorded yet.
	clearAnswerBackfillMarker(t, store)

	turn := []struct{ role, content, at string }{
		{"user", "q1", "2026-01-01T10:00:00Z"},
		{"assistant", "intermediate answer", "2026-01-01T10:00:01Z"},
		{"assistant", "final answer one", "2026-01-01T10:00:02Z"},
		{"status", `{"finish":"full"}`, "2026-01-01T10:00:03Z"},
		{"user", "q2", "2026-01-01T10:01:00Z"},
		{"assistant", "final answer two", "2026-01-01T10:01:01Z"},
	}
	for _, m := range turn {
		seedBackfillMessage(t, store, "ans-legacy", m.role, m.content, "", m.at)
	}
	// A row a later task_complete already annotated must be left untouched.
	seedBackfillMessage(t, store, "ans-legacy", "user", "q3", "", "2026-01-01T10:02:00Z")
	seedBackfillMessage(t, store, "ans-legacy", "assistant", "stamped already", "kept-id", "2026-01-01T10:02:01Z")
	// Another session's turn is backfilled on its own (no cross-session bleed).
	seedBackfillMessage(t, store, "ans-other", "user", "q", "", "2026-01-01T10:00:00Z")
	seedBackfillMessage(t, store, "ans-other", "assistant", "other final", "", "2026-01-01T10:00:01Z")

	// Reopen: createTables re-runs the migration, exactly as on app startup.
	migrated, err := NewSQLiteSessionStore(store.db)
	if err != nil {
		t.Fatalf("NewSQLiteSessionStore(reopen): %v", err)
	}

	if got := answerIDOfContent(t, migrated, "ans-legacy", "intermediate answer"); got != "" {
		t.Errorf("intermediate assistant row answer_id = %q, want empty (only the turn's last assistant row is a final answer)", got)
	}
	one := answerIDOfContent(t, migrated, "ans-legacy", "final answer one")
	two := answerIDOfContent(t, migrated, "ans-legacy", "final answer two")
	if one == "" || two == "" {
		t.Fatalf("final answers answer_id = (%q, %q), want both non-empty", one, two)
	}
	if one == two {
		t.Errorf("both turns share answer_id %q, want one id per final answer", one)
	}
	if got := answerIDOfContent(t, migrated, "ans-legacy", "stamped already"); got != "kept-id" {
		t.Errorf("pre-stamped row answer_id = %q, want kept-id (backfill must not overwrite)", got)
	}
	if other := answerIDOfContent(t, migrated, "ans-other", "other final"); other == "" || other == one || other == two {
		t.Errorf("other session answer_id = %q, want its own fresh id", other)
	}
}

func TestMigrateAnswerIDs_RunsOnceThenSkips(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteSessionStore: %v", err)
	}
	createAnswerSession(t, store, "ans-once")

	// The fresh store recorded the marker with nothing to backfill; clear it
	// once to let the real backfill run over the seeded history.
	clearAnswerBackfillMarker(t, store)
	seedBackfillMessage(t, store, "ans-once", "user", "q1", "", "2026-01-01T10:00:00Z")
	seedBackfillMessage(t, store, "ans-once", "assistant", "final one", "", "2026-01-01T10:00:01Z")

	first, err := NewSQLiteSessionStore(store.db)
	if err != nil {
		t.Fatalf("reopen (migrate): %v", err)
	}
	stamped := answerIDOfContent(t, first, "ans-once", "final one")
	if stamped == "" {
		t.Fatal("first reopen did not stamp the historical final answer")
	}

	// A later assistant row that never completed (empty answer_id) must stay
	// un-stamped: the marker makes the heuristic a one-time operation.
	seedBackfillMessage(t, first, "ans-once", "assistant", "unfinished later row", "", "2026-01-01T10:00:02Z")
	second, err := NewSQLiteSessionStore(first.db)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	if got := answerIDOfContent(t, second, "ans-once", "final one"); got != stamped {
		t.Errorf("final answer answer_id changed on second reopen: %q -> %q", stamped, got)
	}
	if got := answerIDOfContent(t, second, "ans-once", "unfinished later row"); got != "" {
		t.Errorf("the marker did not stop a second backfill pass: unfinished row got %q", got)
	}
}

// TestForkSession_MintsFreshAnswerIDs pins the fork half of the answer-id
// identity (ADR-156): a forked final answer carries an answer id so the
// fork's controls work, but a fresh one — answer ids are globally unique and
// the artifact route resolves a presentation by answer id alone — while the
// source keeps its own and non-answer rows stay un-stamped.
func TestForkSession_MintsFreshAnswerIDs(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	createAnswerSession(t, store, "ans-fork-src")
	seedBackfillMessage(t, store, "ans-fork-src", "user", "q", "", "2026-01-01T10:00:00Z")
	seedBackfillMessage(t, store, "ans-fork-src", "assistant", "final answer", "answer-src", "2026-01-01T10:00:01Z")

	fork, err := store.ForkSession(context.Background(), "ans-fork-src", nil)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forked := answerIDOfContent(t, store, fork.ID, "final answer")
	if forked == "" {
		t.Fatal("forked final answer lost its answer id")
	}
	if forked == "answer-src" {
		t.Errorf("forked answer id = %q, want a fresh id", forked)
	}
	if got := answerIDOfContent(t, store, "ans-fork-src", "final answer"); got != "answer-src" {
		t.Errorf("source answer id = %q, want unchanged answer-src", got)
	}
	if got := answerIDOfContent(t, store, fork.ID, "q"); got != "" {
		t.Errorf("forked user row answer_id = %q, want empty", got)
	}
}

func TestEventPersister_AnswerPresentationIsTransient(t *testing.T) {
	store := &captureStore{}
	p := NewEventPersister(store)
	p.Persist(Event{SessionID: "s1", Type: "answer_presentation", Data: AnswerPresentationData{SessionID: "s1"}})
	if rows := store.snapshot(); len(rows) != 0 {
		t.Fatalf("answer_presentation persisted %d row(s): %+v — it is a refetch notification, never chat content", len(rows), rows)
	}
}
