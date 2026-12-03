package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/sessionexport"
)

// ImportSnapshot writes snap into the store as a NEW session under projectID
// (workspacePath = that project's workspace root, used for the binding
// rebind; the No Project target stores no binding — CHAT identity is
// binding-free). Fresh session/task ids are minted, in_progress tasks
// normalize to paused, bookmark event keys of the history-<rowId> shape
// remap onto the fresh message row ids (a dangling key is renamed under
// history-unmapped- so it cannot alias a fresh id), and prompt suggestions
// remap task references. One transaction; reviewImport runs on it with the
// fresh session id when the snapshot carries a review buffer. See
// specs/decisions/140-session-export-import.md.
func (s *SQLiteSessionStore) ImportSnapshot(ctx context.Context, snap *sessionexport.Snapshot, projectID, workspacePath string, reviewImport func(context.Context, *sql.Tx, string) error) (*sessionexport.ImportResult, error) {
	if snap == nil {
		return nil, errors.New("snapshot is required")
	}
	if projectID == "" {
		return nil, errors.New("target project id is required")
	}

	// The archive is untrusted input: every JSON payload column it carries
	// is scanned back as structured JSON on the read path (ChatMessage
	// marshaling, task plan/reflection decodes, step/tip payloads), so one
	// malformed value would permanently break loading the imported session.
	// Validate well-formedness up front and fail closed — schema checks
	// gate the archive's structure, this gates payload bytes.
	if err := validateSnapshotJSON(snap); err != nil {
		return nil, err
	}
	if err := validateSnapshotTimestamps(snap); err != nil {
		return nil, err
	}
	if err := validateSnapshotConstraints(snap); err != nil {
		return nil, err
	}

	newSessionID := uuid.NewString()
	// The No Project target hosts CHAT sessions, whose identity carries no
	// workspace binding at all (specs/domains/session-worktrees.md) — a
	// local binding would fail closed in NormalizeWorkspaceBinding. The
	// ADR-140 §5 rebind applies to real projects only; workspacePath is
	// ignored for the CHAT target.
	var binding *WorkspaceBinding
	if projectID != project.NoProjectID {
		binding = &WorkspaceBinding{Kind: WorkspaceLocal, WorkspacePath: workspacePath}
	}
	bindingJSON, err := s.sessionBindingJSON(ctx, SessionInfo{
		ProjectID:        projectID,
		WorkspaceBinding: binding,
	})
	if err != nil {
		return nil, fmt.Errorf("prepare target workspace binding: %w", err)
	}

	result := &sessionexport.ImportResult{
		SessionID:  newSessionID,
		TaskIDs:    make(map[string]string, len(snap.Tasks)),
		MessageIDs: make(map[int64]int64, len(snap.Messages)),
	}
	warn := func(msg string) { result.Warnings = append(result.Warnings, msg) }

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin import transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 1. Fresh session row — display fields and timestamps carry over,
	// identity and binding are re-minted.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sessions (id, project_id, name, created_at, last_active_at, archived, pinned, total_input_tokens, total_output_tokens, model, family, fill_percent, workspace_binding)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		newSessionID, projectID, snap.Session.Name, snap.Session.CreatedAt, snap.Session.LastActiveAt,
		snap.Session.Archived, snap.Session.Pinned, snap.Session.TotalInputTokens, snap.Session.TotalOutputTokens,
		snap.Session.Model, snap.Session.Family, snap.Session.FillPercent, bindingJSON,
	); err != nil {
		return nil, fmt.Errorf("insert imported session: %w", err)
	}

	// 2. Messages — per-row inserts record the source→fresh row id map the
	// bookmark remap needs. Metadata empty-string rows normalize to "{}"
	// (the LoadMessages convention).
	for i := range snap.Messages {
		m := &snap.Messages[i]
		metadata := m.Metadata
		if len(metadata) == 0 {
			metadata = []byte("{}")
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO session_messages (session_id, role, content, reasoning_content, tool_calls, metadata, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			newSessionID, m.Role, m.Content, m.ReasoningContent, m.ToolCalls, string(metadata), m.CreatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("insert imported message: %w", err)
		}
		newID, err := res.LastInsertId()
		if err != nil {
			return nil, fmt.Errorf("read imported message id: %w", err)
		}
		if m.SourceID != 0 {
			result.MessageIDs[m.SourceID] = newID
		}
	}

	// 3. Tasks + child tables — fresh task id per task, in_progress → paused
	// (the import cannot carry a live run; ADR-140 Decision 3). JSON columns
	// the readers scan as non-null strings bind as "" when absent — the same
	// shape SaveTask writes (string(nil) is "", never NULL).
	sqlStr := func(raw json.RawMessage) string { return string(raw) }
	for i := range snap.Tasks {
		src := &snap.Tasks[i]
		newTaskID := uuid.NewString()
		result.TaskIDs[src.SourceTaskID] = newTaskID
		status := src.Task.Status
		if status == "in_progress" {
			status = "paused"
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tasks (id, session_id, original_request, routing_decision, plan, reflections, final_output, attempt_count, status, created_at, completed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			newTaskID, newSessionID, src.Task.OriginalRequest, sqlStr(src.Task.RoutingDecision), sqlStr(src.Task.Plan),
			sqlStr(src.Task.Reflections), src.Task.FinalOutput, src.Task.AttemptCount, status, src.Task.CreatedAt, src.Task.CompletedAt,
		); err != nil {
			return nil, fmt.Errorf("insert imported task: %w", err)
		}
		for j := range src.Steps {
			st := &src.Steps[j]
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO task_steps (step_id, task_id, summary, full_output, error_text, steps, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`,
				st.StepID, newTaskID, st.Summary, st.FullOutput, st.ErrorText, sqlStr(st.Steps), st.CreatedAt,
			); err != nil {
				return nil, fmt.Errorf("insert imported task step: %w", err)
			}
		}
		for _, pair := range []struct {
			table  string
			column string
			row    *sessionexport.JSONRow
		}{
			{"task_facts", "facts", src.Facts},
			{"task_attachments", "attachments", src.Attachments},
			{"task_trajectory", "steps", src.Trajectory},
			{"task_goal_state", "goal_state", src.GoalState},
			{"task_e2s_state", "e2s_state", src.E2SState},
		} {
			if pair.row == nil {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO `+pair.table+` (task_id, `+pair.column+`, updated_at) VALUES (?, ?, ?)`,
				newTaskID, string(pair.row.Payload), pair.row.UpdatedAt,
			); err != nil {
				return nil, fmt.Errorf("insert imported %s: %w", pair.table, err)
			}
		}
		for _, name := range src.Mentions {
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO task_mcp_mentions (task_id, server_name) VALUES (?, ?)`,
				newTaskID, name,
			); err != nil {
				return nil, fmt.Errorf("insert imported MCP mention: %w", err)
			}
		}
		for j := range src.Delegations {
			d := &src.Delegations[j]
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO task_delegations (task_id, delegation_id, parent_id, depth, spec, created_at)
				VALUES (?, ?, ?, ?, ?, ?)`,
				newTaskID, d.DelegationID, d.ParentID, d.Depth, d.Spec, d.CreatedAt,
			); err != nil {
				return nil, fmt.Errorf("insert imported delegation: %w", err)
			}
		}
	}

	// 4. Work directories — regenerated UUID PK per row (fork semantics).
	for _, w := range snap.WorkDirs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO session_work_directories (id, session_id, path, description, created_at)
			VALUES (?, ?, ?, ?, ?)`,
			uuid.NewString(), newSessionID, w.Path, w.Description, w.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("insert imported work directory: %w", err)
		}
	}

	// 5. Optional tables — terminal history, remapped bookmarks, remapped
	// suggestions.
	for _, t := range snap.Terminal {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO terminal_commands (session_id, command, created_at) VALUES (?, ?, ?)`,
			newSessionID, t.Command, t.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("insert imported terminal command: %w", err)
		}
	}
	for _, b := range snap.Bookmarks {
		key, ok := remapBookmarkKey(b.EventKey, result.MessageIDs)
		if !ok {
			warn("bookmark event key does not reference a transferred message, renamed out of the history namespace: " + b.EventKey)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO session_bookmarks (id, session_id, event_key, title, created_at)
			VALUES (?, ?, ?, ?, ?)`,
			uuid.NewString(), newSessionID, key, b.Title, b.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("insert imported bookmark: %w", err)
		}
	}
	for _, g := range snap.Suggestions {
		taskID := ""
		if g.SourceTaskID != "" {
			mapped, ok := result.TaskIDs[g.SourceTaskID]
			if !ok {
				warn("prompt suggestion references an unknown task, dropped: " + g.SourceTaskID)
				continue
			}
			taskID = mapped
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO prompt_suggestions (id, session_id, task_id, kind, text, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			uuid.NewString(), newSessionID, taskID, g.Kind, g.Text, g.Status, g.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("insert imported prompt suggestion: %w", err)
		}
	}

	// 6. Review buffer — same transaction, all-or-nothing with the import.
	// The review_state.status CHECK ('active','submitted','approved') is
	// validated here rather than refused up front: an unknown status is a
	// warnable archive quirk, not a fatal one — the CHECK-constrained state
	// row is dropped (the comments, whose kind CHECK the constraints
	// validator gates, still import) and the warning names the value. The
	// mutation is deliberate: the RPC's reviewImporter closure shares this
	// ReviewSnapshot pointer, so the dropped state stays dropped inside the
	// transaction too.
	if snap.Review != nil && reviewImport != nil {
		switch snap.Review.Status {
		case "active", "submitted", "approved":
		default:
			warn(fmt.Sprintf("archive review status %q is not one of active/submitted/approved — the review state is dropped, comments still import", snap.Review.Status))
			snap.Review.HasState = false
		}
		if err := reviewImport(ctx, tx, newSessionID); err != nil {
			return nil, fmt.Errorf("import review: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit import transaction: %w", err)
	}
	return result, nil
}

// validateSnapshotJSON fails closed on archive JSON payload columns the
// readers scan back as structured values: messages (tool_calls, metadata),
// task columns (routing_decision, plan, reflections), task steps, the
// single-payload task tables and delegation specs. Absent (nil) payloads
// pass — absence is the normal sparse shape. The label names the offending
// row so the archive author can locate it.
func validateSnapshotJSON(snap *sessionexport.Snapshot) error {
	check := func(what string, raw json.RawMessage) error {
		if len(raw) > 0 && !json.Valid(raw) {
			return fmt.Errorf("invalid JSON in archive payload %s", what)
		}
		return nil
	}
	for i := range snap.Messages {
		m := &snap.Messages[i]
		if err := check(fmt.Sprintf("messages[%d].tool_calls", i), m.ToolCalls); err != nil {
			return err
		}
		if err := check(fmt.Sprintf("messages[%d].metadata", i), m.Metadata); err != nil {
			return err
		}
	}
	for i := range snap.Tasks {
		src := &snap.Tasks[i]
		if err := check(fmt.Sprintf("tasks[%d].routing_decision", i), src.Task.RoutingDecision); err != nil {
			return err
		}
		if err := check(fmt.Sprintf("tasks[%d].plan", i), src.Task.Plan); err != nil {
			return err
		}
		if err := check(fmt.Sprintf("tasks[%d].reflections", i), src.Task.Reflections); err != nil {
			return err
		}
		for j := range src.Steps {
			if err := check(fmt.Sprintf("tasks[%d].steps[%d].steps", i, j), src.Steps[j].Steps); err != nil {
				return err
			}
		}
		for _, pair := range []struct {
			label string
			row   *sessionexport.JSONRow
		}{
			{"task_facts.facts", src.Facts},
			{"task_attachments.attachments", src.Attachments},
			{"task_trajectory.steps", src.Trajectory},
			{"task_goal_state.goal_state", src.GoalState},
			{"task_e2s_state.e2s_state", src.E2SState},
		} {
			if pair.row == nil {
				continue
			}
			if err := check(fmt.Sprintf("tasks[%d].%s", i, pair.label), pair.row.Payload); err != nil {
				return err
			}
		}
		for j := range src.Delegations {
			// Spec is a string column on the transfer shape (it embeds
			// step ids the resume wave correlates through); validate its
			// bytes the same way.
			if err := check(fmt.Sprintf("tasks[%d].delegations[%d].spec", i, j), json.RawMessage(src.Delegations[j].Spec)); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateSnapshotConstraints fails closed on archive rows whose enum or
// identity columns would otherwise abort the import mid-transaction with a
// bare driver error: the prompt_suggestions kind/status CHECKs, the composite
// (task_id, step_id) primary key of task_steps, and the review clone's
// identity rules — the review_comments kind CHECK, the deterministic clone
// ids (one general comment per session, one file comment per file:
// persistence.go's generalCommentID/fileCommentID) and the
// (session_id, file_path, hunk_id) unique index. The label names the
// offending row so the archive author can locate it. Kind literals are used
// instead of the review package's constants — session must not import review
// (the RPC wires the review importer in as a callback for the same reason).
func validateSnapshotConstraints(snap *sessionexport.Snapshot) error {
	for i := range snap.Suggestions {
		g := &snap.Suggestions[i]
		switch g.Kind {
		case "next_task", "goal_advance":
		default:
			return fmt.Errorf("archive suggestions[%d].kind %q is not one of next_task/goal_advance", i, g.Kind)
		}
		switch g.Status {
		case "active", "accepted", "dismissed", "stale":
		default:
			return fmt.Errorf("archive suggestions[%d].status %q is not one of active/accepted/dismissed/stale", i, g.Status)
		}
	}
	for i := range snap.Tasks {
		src := &snap.Tasks[i]
		seen := make(map[string]struct{}, len(src.Steps))
		for j := range src.Steps {
			id := src.Steps[j].StepID
			if _, dup := seen[id]; dup {
				return fmt.Errorf("archive tasks[%d].steps[%d].step_id %q repeats within its task — the (task_id, step_id) key collides", i, j, id)
			}
			seen[id] = struct{}{}
		}
	}
	// The (session_id, event_key) unique index on session_bookmarks aborts
	// the import transaction on a duplicate final key — refused here by
	// name instead. The store-level remap (remapBookmarkKey) runs later,
	// against fresh ids validation cannot know, so the final-key space is
	// simulated: history-<id> of a transferred message becomes that fresh
	// id (pairwise distinct exactly when the source ids are — the \x00
	// token cannot equal any verbatim key), a dangling history-<id> lands
	// under history-unmapped-<id> (where a verbatim row CAN collide with
	// it), anything else passes verbatim.
	transferred := make(map[int64]struct{}, len(snap.Messages))
	for i := range snap.Messages {
		if id := snap.Messages[i].SourceID; id != 0 {
			transferred[id] = struct{}{}
		}
	}
	finalKeys := make(map[string]struct{}, len(snap.Bookmarks))
	for i := range snap.Bookmarks {
		key := snap.Bookmarks[i].EventKey
		final := key
		if rest, ok := strings.CutPrefix(key, "history-"); ok {
			if old, err := strconv.ParseInt(rest, 10, 64); err == nil {
				if _, live := transferred[old]; live {
					final = "\x00mapped:" + rest
				} else {
					final = "history-unmapped-" + rest
				}
			}
		}
		if _, dup := finalKeys[final]; dup {
			return fmt.Errorf("archive bookmarks[%d] event key %q resolves to %q after remap — the (session, event_key) unique index collides", i, key, final)
		}
		finalKeys[final] = struct{}{}
	}
	if snap.Review != nil {
		general := false
		files := make(map[string]struct{}, len(snap.Review.Comments))
		hunks := make(map[string]struct{}, len(snap.Review.Comments))
		for i := range snap.Review.Comments {
			c := &snap.Review.Comments[i]
			switch c.Kind {
			case "general":
				if general {
					return fmt.Errorf("archive review.comments[%d] carries a second general comment — the clone id collides", i)
				}
				general = true
			case "file":
				if _, dup := files[c.FilePath]; dup {
					return fmt.Errorf("archive review.comments[%d] carries a second comment on %q — the clone id collides", i, c.FilePath)
				}
				files[c.FilePath] = struct{}{}
			case "hunk":
				key := c.FilePath + "\x00" + c.HunkID
				if _, dup := hunks[key]; dup {
					return fmt.Errorf("archive review.comments[%d] carries a second hunk comment on %q/%q — the (session, file, hunk) index collides", i, c.FilePath, c.HunkID)
				}
				hunks[key] = struct{}{}
			default:
				return fmt.Errorf("archive review.comments[%d].kind %q is not one of general/hunk/file", i, c.Kind)
			}
		}
	}
	return nil
}

// validateSnapshotTimestamps fails closed on the archive's timestamp
// columns. Task, step, delegation and suggestion rows are scanned back into
// time.Time (or parsed explicitly with an error) on the read path, so one
// malformed value would import cleanly and then permanently break loading
// the imported session — those must carry a parseable RFC3339 string, the
// shape every store writer emits. Every other timestamp degrades gracefully
// on read (COALESCE/fallback or string records), so it parses only when
// non-empty; empty mirrors the nullable columns a legitimate database row
// may still carry.
func validateSnapshotTimestamps(snap *sessionexport.Snapshot) error {
	parse := func(what, value string) error {
		if value == "" {
			return nil
		}
		if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
			return fmt.Errorf("invalid timestamp in archive %s: %w", what, err)
		}
		return nil
	}
	require := func(what, value string) error {
		if value == "" {
			return fmt.Errorf("missing timestamp in archive %s", what)
		}
		return parse(what, value)
	}
	if err := parse("session.created_at", snap.Session.CreatedAt); err != nil {
		return err
	}
	if err := parse("session.last_active_at", snap.Session.LastActiveAt); err != nil {
		return err
	}
	for i := range snap.Messages {
		if err := parse(fmt.Sprintf("messages[%d].created_at", i), snap.Messages[i].CreatedAt); err != nil {
			return err
		}
	}
	for i := range snap.Tasks {
		src := &snap.Tasks[i]
		if err := require(fmt.Sprintf("tasks[%d].task.created_at", i), src.Task.CreatedAt); err != nil {
			return err
		}
		if src.Task.CompletedAt != nil {
			if err := require(fmt.Sprintf("tasks[%d].task.completed_at", i), *src.Task.CompletedAt); err != nil {
				return err
			}
		}
		for j := range src.Steps {
			if err := require(fmt.Sprintf("tasks[%d].steps[%d].created_at", i, j), src.Steps[j].CreatedAt); err != nil {
				return err
			}
		}
		for _, pair := range []struct {
			label string
			row   *sessionexport.JSONRow
		}{
			{"task_facts", src.Facts},
			{"task_attachments", src.Attachments},
			{"task_trajectory", src.Trajectory},
			{"task_goal_state", src.GoalState},
			{"task_e2s_state", src.E2SState},
		} {
			if pair.row == nil {
				continue
			}
			if err := parse(fmt.Sprintf("tasks[%d].%s.updated_at", i, pair.label), pair.row.UpdatedAt); err != nil {
				return err
			}
		}
		for j := range src.Delegations {
			if err := require(fmt.Sprintf("tasks[%d].delegations[%d].created_at", i, j), src.Delegations[j].CreatedAt); err != nil {
				return err
			}
		}
	}
	for i := range snap.WorkDirs {
		if err := parse(fmt.Sprintf("work_dirs[%d].created_at", i), snap.WorkDirs[i].CreatedAt); err != nil {
			return err
		}
	}
	for i := range snap.Terminal {
		if err := parse(fmt.Sprintf("terminal[%d].created_at", i), snap.Terminal[i].CreatedAt); err != nil {
			return err
		}
	}
	for i := range snap.Bookmarks {
		if err := parse(fmt.Sprintf("bookmarks[%d].created_at", i), snap.Bookmarks[i].CreatedAt); err != nil {
			return err
		}
	}
	for i := range snap.Suggestions {
		if err := require(fmt.Sprintf("suggestions[%d].created_at", i), snap.Suggestions[i].CreatedAt); err != nil {
			return err
		}
	}
	if snap.Review != nil {
		if snap.Review.HasState {
			if err := parse("review.state.updated_at", snap.Review.UpdatedAt); err != nil {
				return err
			}
		}
		for i := range snap.Review.Comments {
			if err := parse(fmt.Sprintf("review.comments[%d].created_at", i), snap.Review.Comments[i].CreatedAt); err != nil {
				return err
			}
		}
	}
	return nil
}

// remapBookmarkKey rewrites the history-<rowId> event-key shape onto the
// fresh message row ids; every other key shape (routing-<ts>, step-N,
// thought-…) derives from surviving fields and passes verbatim. ok=false
// means the key names history-<id> but no transferred message carries it;
// the returned key is renamed under history-unmapped- so the stale numeric
// suffix cannot alias one of the ids this import mints.
func remapBookmarkKey(key string, ids map[int64]int64) (string, bool) {
	rest, ok := strings.CutPrefix(key, "history-")
	if !ok {
		return key, true
	}
	old, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return key, true
	}
	newID, ok := ids[old]
	if !ok {
		// Kept verbatim, the dangling numeric suffix would collide whenever
		// the same number is minted as a fresh message row id — the bookmark
		// would silently pin a message it never pointed at. Fresh keys are
		// always "history-<decimal>", so the renamed key never resolves.
		return "history-unmapped-" + rest, false
	}
	return "history-" + strconv.FormatInt(newID, 10), true
}
