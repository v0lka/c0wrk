package review

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/v0lka/c0wrk/backend/sessionexport"
)

// rowQuerier is the read surface shared by *sql.DB and *sql.Tx, so the
// transfer reads run unchanged against either.
type rowQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ExportReviewSnapshotTx reads one session's review buffer as the ADR-140
// transfer shape on the caller's transaction: the export runs it on the
// session store's read transaction so the whole snapshot is one consistent
// read (fork parity). Field values only, row ids dropped (import regenerates
// them under the fresh session exactly like CloneReviewTx). See
// specs/decisions/140-session-export-import.md.
func (s *SQLiteReviewStore) ExportReviewSnapshotTx(ctx context.Context, tx *sql.Tx, sessionID string) (*sessionexport.ReviewSnapshot, error) {
	return s.exportReviewSnapshot(ctx, tx, sessionID)
}

func (s *SQLiteReviewStore) exportReviewSnapshot(ctx context.Context, q rowQuerier, sessionID string) (*sessionexport.ReviewSnapshot, error) {
	snap := &sessionexport.ReviewSnapshot{}
	err := q.QueryRowContext(ctx,
		`SELECT status, updated_at FROM review_state WHERE session_id = ?`, sessionID,
	).Scan(&snap.Status, &snap.UpdatedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("query source review state: %w", err)
	}
	if err == nil {
		snap.HasState = true
	}
	// sql.ErrNoRows — the session carries no review state row.

	rows, err := q.QueryContext(ctx, `
		SELECT kind, file_path, hunk_id, body, created_at
		FROM review_comments WHERE session_id = ?
		ORDER BY created_at`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query source review comments: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close review comment rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var c sessionexport.ReviewCommentRow
		var filePath, hunkID sql.NullString
		if err := rows.Scan(&c.Kind, &filePath, &hunkID, &c.Body, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan source review comment: %w", err)
		}
		c.FilePath = filePath.String
		c.HunkID = hunkID.String
		snap.Comments = append(snap.Comments, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate source review comments: %w", err)
	}
	if !snap.HasState && len(snap.Comments) == 0 {
		return nil, nil
	}
	return snap, nil
}

// ImportReviewTx writes a transferred review buffer under dstSessionID on
// the caller's transaction. General/file comments keep their deterministic
// session-owned ids, hunk comments get fresh UUIDs — the CloneReviewTx
// id rules — so a later upsert updates the imported rows in place. A nil
// snapshot is a no-op.
func (s *SQLiteReviewStore) ImportReviewTx(ctx context.Context, tx *sql.Tx, dstSessionID string, snap *sessionexport.ReviewSnapshot) error {
	if snap == nil {
		return nil
	}
	if dstSessionID == "" {
		return errors.New("destination session id is required")
	}
	if snap.HasState {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO review_state (session_id, status, updated_at)
			VALUES (?, ?, ?)`,
			dstSessionID, snap.Status, snap.UpdatedAt,
		); err != nil {
			return fmt.Errorf("insert imported review state: %w", err)
		}
	}
	for _, c := range snap.Comments {
		var filePath, hunkID any
		if c.FilePath != "" {
			filePath = c.FilePath
		}
		if c.HunkID != "" {
			hunkID = c.HunkID
		}
		var id string
		switch CommentKind(c.Kind) {
		case KindGeneral:
			id = generalCommentID(dstSessionID)
		case KindFile:
			id = fileCommentID(dstSessionID, c.FilePath)
		default: // KindHunk
			id = uuid.NewString()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO review_comments (id, session_id, kind, file_path, hunk_id, body, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, dstSessionID, c.Kind, filePath, hunkID, c.Body, c.CreatedAt,
		); err != nil {
			return fmt.Errorf("insert imported review comment: %w", err)
		}
	}
	return nil
}
