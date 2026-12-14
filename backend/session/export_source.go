package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/v0lka/c0wrk/backend/sessionexport"
)

// ExportReviewReader supplies the review-store part of the export on the
// export's own read transaction (ForkReviewCloner shape: the whole snapshot
// is one consistent read). Nil skips review.
type ExportReviewReader func(ctx context.Context, tx *sql.Tx, sessionID string) (*sessionexport.ReviewSnapshot, error)

// ExportSnapshot assembles the ADR-143 snapshot of one session: the
// fork-parity tables always, the optional tables per opts. review supplies
// the review-store part on the export's read transaction (nil skips review).
// All reads run in one transaction (fork parity): the header and the
// per-table queries must observe one snapshot — a live session's writes must
// not tear the export between the session row and the child tables. Row
// identities the importer re-mints are dropped here; message source ids
// travel for the bookmark event-key remap. See
// specs/decisions/143-session-export-import.md.
func (s *SQLiteSessionStore) ExportSnapshot(ctx context.Context, sessionID string, opts sessionexport.Options, review ExportReviewReader) (*sessionexport.Snapshot, error) {
	snap := &sessionexport.Snapshot{Manifest: sessionexport.Manifest{Options: opts}}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin export transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var projectID string
	var bindingRaw sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT name, created_at, last_active_at, archived, pinned,
		       total_input_tokens, total_output_tokens, model, family,
		       fill_percent, workspace_binding, project_id
		FROM sessions WHERE id = ?`, sessionID,
	).Scan(
		&snap.Session.Name, &snap.Session.CreatedAt, &snap.Session.LastActiveAt,
		&snap.Session.Archived, &snap.Session.Pinned,
		&snap.Session.TotalInputTokens, &snap.Session.TotalOutputTokens,
		&snap.Session.Model, &snap.Session.Family, &snap.Session.FillPercent,
		&bindingRaw, &projectID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("source session %q not found", sessionID)
		}
		return nil, fmt.Errorf("load source session row: %w", err)
	}
	snap.Manifest.SourceProject.ID = projectID
	if bindingRaw.Valid && bindingRaw.String != "" {
		snap.Session.WorkspaceBinding = []byte(bindingRaw.String)
	}
	row := tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, projectID)
	switch scanErr := row.Scan(&snap.Manifest.SourceProject.Name); scanErr {
	case nil, sql.ErrNoRows:
		// A project row may legitimately be absent (e.g. __no_project__);
		// the name stays empty and the import dialog shows the fallback.
	default:
		return nil, fmt.Errorf("load source project name: %w", scanErr)
	}
	snap.Manifest.Session = sessionexport.SessionSummary{
		Name:         snap.Session.Name,
		CreatedAt:    snap.Session.CreatedAt,
		LastActiveAt: snap.Session.LastActiveAt,
		Model:        snap.Session.Model,
		Family:       snap.Session.Family,
	}

	if err := s.exportMessages(ctx, tx, sessionID, snap); err != nil {
		return nil, err
	}
	if err := s.exportTasks(ctx, tx, sessionID, snap); err != nil {
		return nil, err
	}
	if err := s.exportWorkDirs(ctx, tx, sessionID, snap); err != nil {
		return nil, err
	}
	if opts.IncludeTerminal {
		if err := s.exportTerminal(ctx, tx, sessionID, snap); err != nil {
			return nil, err
		}
	}
	if opts.IncludeBookmarks {
		if err := s.exportBookmarks(ctx, tx, sessionID, snap); err != nil {
			return nil, err
		}
	}
	if opts.IncludeSuggestions {
		if err := s.exportSuggestions(ctx, tx, sessionID, snap); err != nil {
			return nil, err
		}
	}
	if review != nil {
		r, err := review(ctx, tx, sessionID)
		if err != nil {
			return nil, fmt.Errorf("export review: %w", err)
		}
		snap.Review = r
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit export transaction: %w", err)
	}
	return snap, nil
}

// nullJSON maps a nullable JSON text column onto a raw JSON value (nil when
// NULL or empty — the LoadMessages convention).
func nullJSON(ns sql.NullString) json.RawMessage {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	return json.RawMessage(ns.String)
}

// queryTaskIDs lists a session's task ids in creation order.
func (s *SQLiteSessionStore) queryTaskIDs(ctx context.Context, tx *sql.Tx, sessionID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM tasks WHERE session_id = ? ORDER BY created_at ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query source task ids: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close task-id rows", "error", cerr)
		}
	}()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan source task id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *SQLiteSessionStore) exportMessages(ctx context.Context, tx *sql.Tx, sessionID string, snap *sessionexport.Snapshot) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, role, content, reasoning_content, tool_calls, metadata, answer_id, created_at
		FROM session_messages WHERE session_id = ?
		ORDER BY created_at ASC, id ASC`, sessionID)
	if err != nil {
		return fmt.Errorf("query source messages: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close message rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var m sessionexport.MessageRow
		var reasoning, toolCalls, metadata sql.NullString
		if err := rows.Scan(&m.SourceID, &m.Role, &m.Content, &reasoning, &toolCalls, &metadata, &m.AnswerID, &m.CreatedAt); err != nil {
			return fmt.Errorf("scan source message: %w", err)
		}
		if reasoning.Valid && reasoning.String != "" {
			v := reasoning.String
			m.ReasoningContent = &v
		}
		m.ToolCalls = nullJSON(toolCalls)
		m.Metadata = nullJSON(metadata)
		snap.Messages = append(snap.Messages, m)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source messages: %w", err)
	}
	return nil
}

func (s *SQLiteSessionStore) exportTasks(ctx context.Context, tx *sql.Tx, sessionID string, snap *sessionexport.Snapshot) error {
	ids, err := s.queryTaskIDs(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	for _, taskID := range ids {
		ts := sessionexport.TaskSnapshot{SourceTaskID: taskID}
		var routing, plan, reflections, completed sql.NullString
		if err := tx.QueryRowContext(ctx, `
			SELECT original_request, routing_decision, plan, reflections,
			       final_output, attempt_count, status, created_at, completed_at
			FROM tasks WHERE id = ?`, taskID,
		).Scan(
			&ts.Task.OriginalRequest, &routing, &plan, &reflections,
			&ts.Task.FinalOutput, &ts.Task.AttemptCount, &ts.Task.Status,
			&ts.Task.CreatedAt, &completed,
		); err != nil {
			return fmt.Errorf("scan source task %q: %w", taskID, err)
		}
		ts.Task.RoutingDecision = nullJSON(routing)
		ts.Task.Plan = nullJSON(plan)
		ts.Task.Reflections = nullJSON(reflections)
		if completed.Valid && completed.String != "" {
			v := completed.String
			ts.Task.CompletedAt = &v
		}

		if err := s.exportTaskSteps(ctx, tx, taskID, &ts); err != nil {
			return err
		}

		if err := s.exportTaskJSONRow(ctx, tx, taskID, "task_facts", "facts", &ts.Facts); err != nil {
			return err
		}
		if err := s.exportTaskJSONRow(ctx, tx, taskID, "task_attachments", "attachments", &ts.Attachments); err != nil {
			return err
		}
		if err := s.exportTaskJSONRow(ctx, tx, taskID, "task_trajectory", "steps", &ts.Trajectory); err != nil {
			return err
		}
		if err := s.exportTaskJSONRow(ctx, tx, taskID, "task_goal_state", "goal_state", &ts.GoalState); err != nil {
			return err
		}
		if err := s.exportTaskJSONRow(ctx, tx, taskID, "task_e2s_state", "e2s_state", &ts.E2SState); err != nil {
			return err
		}

		if err := s.exportTaskMentions(ctx, tx, taskID, &ts); err != nil {
			return err
		}

		if err := s.exportTaskDelegations(ctx, tx, taskID, &ts); err != nil {
			return err
		}

		snap.Tasks = append(snap.Tasks, ts)
	}
	return nil
}

// exportTaskJSONRow reads one single-payload task table (task_id PK +
// payload + updated_at); table/payload names are caller-fixed literals, so
// the dynamic SQL carries no untrusted content.
func (s *SQLiteSessionStore) exportTaskJSONRow(ctx context.Context, tx *sql.Tx, taskID, table, column string, dst **sessionexport.JSONRow) error {
	var payload, updated sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT `+column+`, updated_at FROM `+table+` WHERE task_id = ?`, taskID,
	).Scan(&payload, &updated)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // the table is sparse per task — absence is normal
		}
		return fmt.Errorf("query source %s for %q: %w", table, taskID, err)
	}
	if !payload.Valid || payload.String == "" {
		return nil
	}
	*dst = &sessionexport.JSONRow{Payload: json.RawMessage(payload.String), UpdatedAt: updated.String}
	return nil
}

// exportTaskSteps appends the task's persisted steps (deferred close keeps
// every early return inside one function scope).
func (s *SQLiteSessionStore) exportTaskSteps(ctx context.Context, tx *sql.Tx, taskID string, ts *sessionexport.TaskSnapshot) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT step_id, summary, full_output, error_text, steps, created_at
		FROM task_steps WHERE task_id = ?
		ORDER BY created_at ASC, step_id ASC`, taskID)
	if err != nil {
		return fmt.Errorf("query source steps for %q: %w", taskID, err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close step rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var st sessionexport.TaskStepRow
		var steps sql.NullString
		if err := rows.Scan(&st.StepID, &st.Summary, &st.FullOutput, &st.ErrorText, &steps, &st.CreatedAt); err != nil {
			return fmt.Errorf("scan source step for %q: %w", taskID, err)
		}
		st.Steps = nullJSON(steps)
		ts.Steps = append(ts.Steps, st)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source steps for %q: %w", taskID, err)
	}
	return nil
}

// exportTaskMentions appends the task's durable MCP server names.
func (s *SQLiteSessionStore) exportTaskMentions(ctx context.Context, tx *sql.Tx, taskID string, ts *sessionexport.TaskSnapshot) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT server_name FROM task_mcp_mentions WHERE task_id = ? ORDER BY server_name`, taskID)
	if err != nil {
		return fmt.Errorf("query source MCP mentions for %q: %w", taskID, err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close MCP mention rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan source MCP mention for %q: %w", taskID, err)
		}
		ts.Mentions = append(ts.Mentions, name)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source MCP mentions for %q: %w", taskID, err)
	}
	return nil
}

// exportTaskDelegations appends the task's durable delegation specs.
func (s *SQLiteSessionStore) exportTaskDelegations(ctx context.Context, tx *sql.Tx, taskID string, ts *sessionexport.TaskSnapshot) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT delegation_id, parent_id, depth, spec, created_at
		FROM task_delegations WHERE task_id = ?
		ORDER BY created_at ASC, delegation_id ASC`, taskID)
	if err != nil {
		return fmt.Errorf("query source delegations for %q: %w", taskID, err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close delegation rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var d sessionexport.DelegationRow
		if err := rows.Scan(&d.DelegationID, &d.ParentID, &d.Depth, &d.Spec, &d.CreatedAt); err != nil {
			return fmt.Errorf("scan source delegation for %q: %w", taskID, err)
		}
		ts.Delegations = append(ts.Delegations, d)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source delegations for %q: %w", taskID, err)
	}
	return nil
}

func (s *SQLiteSessionStore) exportWorkDirs(ctx context.Context, tx *sql.Tx, sessionID string, snap *sessionexport.Snapshot) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT path, description, created_at
		FROM session_work_directories WHERE session_id = ?
		ORDER BY created_at ASC`, sessionID)
	if err != nil {
		return fmt.Errorf("query source work directories: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close work-directory rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var w sessionexport.WorkDirRow
		if err := rows.Scan(&w.Path, &w.Description, &w.CreatedAt); err != nil {
			return fmt.Errorf("scan source work directory: %w", err)
		}
		snap.WorkDirs = append(snap.WorkDirs, w)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source work directories: %w", err)
	}
	return nil
}

func (s *SQLiteSessionStore) exportTerminal(ctx context.Context, tx *sql.Tx, sessionID string, snap *sessionexport.Snapshot) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT command, created_at FROM terminal_commands
		WHERE session_id = ? ORDER BY id ASC`, sessionID)
	if err != nil {
		return fmt.Errorf("query source terminal commands: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close terminal-command rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var t sessionexport.TerminalRow
		if err := rows.Scan(&t.Command, &t.CreatedAt); err != nil {
			return fmt.Errorf("scan source terminal command: %w", err)
		}
		snap.Terminal = append(snap.Terminal, t)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source terminal commands: %w", err)
	}
	return nil
}

func (s *SQLiteSessionStore) exportBookmarks(ctx context.Context, tx *sql.Tx, sessionID string, snap *sessionexport.Snapshot) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT event_key, title, created_at FROM session_bookmarks
		WHERE session_id = ? ORDER BY created_at ASC, id ASC`, sessionID)
	if err != nil {
		return fmt.Errorf("query source bookmarks: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close bookmark rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var b sessionexport.BookmarkRow
		if err := rows.Scan(&b.EventKey, &b.Title, &b.CreatedAt); err != nil {
			return fmt.Errorf("scan source bookmark: %w", err)
		}
		snap.Bookmarks = append(snap.Bookmarks, b)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source bookmarks: %w", err)
	}
	return nil
}

func (s *SQLiteSessionStore) exportSuggestions(ctx context.Context, tx *sql.Tx, sessionID string, snap *sessionexport.Snapshot) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT task_id, kind, text, status, created_at FROM prompt_suggestions
		WHERE session_id = ? ORDER BY created_at ASC, id ASC`, sessionID)
	if err != nil {
		return fmt.Errorf("query source prompt suggestions: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close prompt-suggestion rows", "error", cerr)
		}
	}()
	for rows.Next() {
		var g sessionexport.SuggestionRow
		if err := rows.Scan(&g.SourceTaskID, &g.Kind, &g.Text, &g.Status, &g.CreatedAt); err != nil {
			return fmt.Errorf("scan source prompt suggestion: %w", err)
		}
		snap.Suggestions = append(snap.Suggestions, g)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate source prompt suggestions: %w", err)
	}
	return nil
}
