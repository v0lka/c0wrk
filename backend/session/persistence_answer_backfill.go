package session

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// answerBackfillMigrationName is the one-shot marker for the historical
// answer-id backfill (ADR-156). The marker table makes the scan run exactly
// once per database: the derivation below is a heuristic over history (the
// last assistant row before the next user message), so it must never
// re-stamp rows a later task completion already annotated.
const answerBackfillMigrationName = "answer_id_backfill_v1"

// migrateAnswerIDs stamps a durable answer id onto every FINAL assistant row
// persisted before ADR-156 introduced the session_messages.answer_id column.
//
// Why it exists: the chat's presentation controls key on metadata.answer_id,
// which the event persister only writes on task_complete events. Every row
// persisted earlier reads back with the empty default, so no historical chat
// would ever offer the Format action. A one-time backfill re-derives the
// per-turn final answers from the persisted order and gives each its own
// answer id — a session's continuations each own a final answer, so each
// turn's last assistant row before the next user message (or the end of the
// session) is the unit.
//
// The scan is a single ordered pass over session_messages (indexed by
// session_id, created_at) and the writes run through one prepared statement
// inside one transaction, so an interrupted run rolls back and retries on the
// next start; the marker is inserted in the same transaction as the stamps.
// Failures are logged by the caller (fail-open: the subsystem's controls are
// simply absent until a later start succeeds).
func (s *SQLiteSessionStore) migrateAnswerIDs() error {
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS session_migrations (
			name       TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL
		)`); err != nil {
		return fmt.Errorf("create session_migrations table: %w", err)
	}
	var applied int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_migrations WHERE name = ?`,
		answerBackfillMigrationName).Scan(&applied); err != nil {
		return fmt.Errorf("read answer backfill marker: %w", err)
	}
	if applied > 0 {
		return nil
	}

	candidates, err := s.collectFinalAnswerRowIDs(ctx)
	if err != nil {
		return err
	}
	if len(candidates) == 0 {
		// Nothing to stamp (a fresh database): record the marker anyway so
		// later starts skip the scan entirely.
		return recordAnswerBackfillMarker(ctx, s.db)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin answer id backfill: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := stampAnswerIDs(ctx, tx, candidates); err != nil {
		return err
	}
	if err := recordAnswerBackfillMarker(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit answer id backfill: %w", err)
	}
	return nil
}

// collectFinalAnswerRowIDs returns the id of every turn's final assistant row:
// the last assistant row before the next user message (or the session end).
// The ordering matches LoadMessages (created_at ASC, id ASC breaks
// same-second ties); the created_at UTC normalization migration has already
// run. A later assistant row in the same turn supersedes an earlier one, so
// only the last one is the turn's final answer.
func (s *SQLiteSessionStore) collectFinalAnswerRowIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, role
		FROM session_messages
		ORDER BY session_id, created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("scan session messages for answer backfill: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var candidates []int64
	var currentSession string
	var pendingAnswerID int64
	flush := func() {
		if pendingAnswerID != 0 {
			candidates = append(candidates, pendingAnswerID)
			pendingAnswerID = 0
		}
	}
	for rows.Next() {
		var id int64
		var sessionID, role string
		if err := rows.Scan(&id, &sessionID, &role); err != nil {
			return nil, fmt.Errorf("scan session message row: %w", err)
		}
		if sessionID != currentSession {
			flush()
			currentSession = sessionID
		}
		switch role {
		case "user":
			// The previous turn ends here — its last assistant row is its
			// final answer.
			flush()
		case "assistant":
			pendingAnswerID = id
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate session messages for answer backfill: %w", err)
	}
	flush()
	return candidates, nil
}

// stampAnswerIDs writes a fresh answer id onto each candidate row that has
// none yet (a row a later completion already annotated keeps its id).
func stampAnswerIDs(ctx context.Context, tx *sql.Tx, candidates []int64) error {
	stmt, err := tx.PrepareContext(ctx,
		`UPDATE session_messages SET answer_id = ? WHERE id = ? AND answer_id = ''`)
	if err != nil {
		return fmt.Errorf("prepare answer id backfill update: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	for _, id := range candidates {
		if _, err := stmt.ExecContext(ctx, uuid.NewString(), id); err != nil {
			return fmt.Errorf("stamp answer id on message %d: %w", id, err)
		}
	}
	return nil
}

// sqlExecer is the one-method seam shared by *sql.DB and *sql.Tx so the marker
// write works both standalone (nothing to backfill) and inside the stamping
// transaction.
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// recordAnswerBackfillMarker writes the one-shot marker (inside the caller's
// transaction, or directly on the database when nothing needed stamping).
func recordAnswerBackfillMarker(ctx context.Context, exec sqlExecer) error {
	_, err := exec.ExecContext(ctx,
		`INSERT INTO session_migrations (name, applied_at) VALUES (?, ?)`,
		answerBackfillMigrationName, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("record answer backfill marker: %w", err)
	}
	return nil
}
