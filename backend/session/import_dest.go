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
	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/e2s"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/c0wrk/core/tools"
)

// ImportSource supplies an archive's rows one at a time to the streaming
// import. *sessionexport.Archive implements it directly — rows decode
// incrementally against bounded readers, so the importing process never
// buffers a table entry whole (peak memory is the decoder's current row,
// not the table). snapshotImportSource adapts an already-materialized
// *sessionexport.Snapshot for callers that hold one.
//
// Contract: EachTask yields task rows WITHOUT steps — steps travel only
// through EachTaskStep, correlated by source task id, after the task pass.
type ImportSource interface {
	ImportSessionRow() (sessionexport.SessionRow, error)
	EachMessage(fn func(row sessionexport.MessageRow, i int) error) error
	EachTask(fn func(ts sessionexport.TaskSnapshot, i int) error) error
	EachTaskStep(fn func(taskRef string, step sessionexport.TaskStepRow, i int) error) error
	EachWorkDir(fn func(row sessionexport.WorkDirRow, i int) error) error
	EachTerminal(fn func(row sessionexport.TerminalRow, i int) error) error
	EachBookmark(fn func(row sessionexport.BookmarkRow, i int) error) error
	EachSuggestion(fn func(row sessionexport.SuggestionRow, i int) error) error
	ImportReview() (*sessionexport.ReviewSnapshot, error)
}

// snapshotImportSource adapts a materialized Snapshot to ImportSource — the
// shape the store-level tests (and any tooling that already holds a
// Snapshot) drive the import through. Nil slices are simply empty passes.
type snapshotImportSource struct{ snap *sessionexport.Snapshot }

func (s snapshotImportSource) ImportSessionRow() (sessionexport.SessionRow, error) {
	return s.snap.Session, nil
}

func (s snapshotImportSource) EachMessage(fn func(sessionexport.MessageRow, int) error) error {
	for i := range s.snap.Messages {
		if err := fn(s.snap.Messages[i], i); err != nil {
			return err
		}
	}
	return nil
}

func (s snapshotImportSource) EachTask(fn func(sessionexport.TaskSnapshot, int) error) error {
	for i := range s.snap.Tasks {
		if err := fn(s.snap.Tasks[i], i); err != nil {
			return err
		}
	}
	return nil
}

func (s snapshotImportSource) EachTaskStep(fn func(string, sessionexport.TaskStepRow, int) error) error {
	i := 0
	for t := range s.snap.Tasks {
		for j := range s.snap.Tasks[t].Steps {
			if err := fn(s.snap.Tasks[t].SourceTaskID, s.snap.Tasks[t].Steps[j], i); err != nil {
				return err
			}
			i++
		}
	}
	return nil
}

func (s snapshotImportSource) EachWorkDir(fn func(sessionexport.WorkDirRow, int) error) error {
	for i := range s.snap.WorkDirs {
		if err := fn(s.snap.WorkDirs[i], i); err != nil {
			return err
		}
	}
	return nil
}

func (s snapshotImportSource) EachTerminal(fn func(sessionexport.TerminalRow, int) error) error {
	for i := range s.snap.Terminal {
		if err := fn(s.snap.Terminal[i], i); err != nil {
			return err
		}
	}
	return nil
}

func (s snapshotImportSource) EachBookmark(fn func(sessionexport.BookmarkRow, int) error) error {
	for i := range s.snap.Bookmarks {
		if err := fn(s.snap.Bookmarks[i], i); err != nil {
			return err
		}
	}
	return nil
}

func (s snapshotImportSource) EachSuggestion(fn func(sessionexport.SuggestionRow, int) error) error {
	for i := range s.snap.Suggestions {
		if err := fn(s.snap.Suggestions[i], i); err != nil {
			return err
		}
	}
	return nil
}

func (s snapshotImportSource) ImportReview() (*sessionexport.ReviewSnapshot, error) {
	return s.snap.Review, nil
}

// ImportSnapshot writes snap into the store as a NEW session under projectID.
// Thin wrapper over ImportStream for a materialized snapshot: the optional
// tables present in the snapshot form the selection, and the caller's
// two-context review callback is adapted to ImportStream's shape. See
// specs/decisions/143-session-export-import.md.
func (s *SQLiteSessionStore) ImportSnapshot(ctx context.Context, snap *sessionexport.Snapshot, projectID, workspacePath string, reviewImport func(context.Context, *sql.Tx, string) error) (*sessionexport.ImportResult, error) {
	if snap == nil {
		return nil, errors.New("snapshot is required")
	}
	selection := sessionexport.Options{
		IncludeTerminal:    len(snap.Terminal) > 0,
		IncludeBookmarks:   len(snap.Bookmarks) > 0,
		IncludeSuggestions: len(snap.Suggestions) > 0,
	}
	var adapted func(context.Context, *sql.Tx, string, *sessionexport.ReviewSnapshot) error
	if reviewImport != nil {
		adapted = func(ctx context.Context, tx *sql.Tx, dst string, _ *sessionexport.ReviewSnapshot) error {
			return reviewImport(ctx, tx, dst)
		}
	}
	return s.ImportStream(ctx, snapshotImportSource{snap: snap}, selection, projectID, workspacePath, adapted)
}

// ImportStream writes src's rows into the store as a NEW session under
// projectID (workspacePath = that project's workspace root, used for the
// binding rebind; the No Project target stores no binding — CHAT identity is
// binding-free). Rows stream one at a time out of src — for an archive
// source that means bounded, row-wise decoding, so peak memory is the
// current row and never a whole table entry. The per-row guards the old
// materialized validators enforced up front (JSON payload well-formedness,
// parseable timestamps, enum and identity constraints) run inline as each
// row arrives; a refusal anywhere fails the transaction, whose rollback
// keeps the import all-or-nothing — only the failure's timing moves inside
// it, and every error still names the offending archive row. selection
// filters the optional tables (terminal/bookmarks/suggestions): an unchecked
// table is never read, while the fork-parity core always imports. Fresh
// session/task ids are minted, in_progress tasks normalize to paused (the
// import cannot carry a live run; ADR-143 Decision 3) and an unknown status
// normalizes to paused with a warning, an unknown message role imports
// verbatim with a warning (fail-open — a role a newer exporting build mints
// must not refuse here; no reader renders it), bookmark event keys of the
// history-<rowId> shape remap onto the fresh message row ids (a dangling key
// is renamed under history-unmapped- so it cannot alias a fresh id), and
// prompt suggestions remap task references. The JSON payload columns the
// readers scan back as typed values (routing decision, plan, reflections,
// facts, attachments, trajectory/step JSON, goal state, e2s state,
// delegation specs) decode into those exact reader types and refuse on
// error — the loaders' check made fail-closed inside the transaction, so a
// wrong-typed payload cannot commit and later hard-error its own loader.
// The two enforcement-input tables do NOT import: session_work_directories
// (an archive path would become a live tool-containment root on the target)
// and task_mcp_mentions (membership un-gates a manual-mode server) are
// skipped with a warning naming the count — both are re-establishable only
// through this machine's own UI and mentions. The warning channel is capped
// per class (sessionexport.WarningCollector) with one "... and N more"
// summary per capped class. The review buffer imports on the
// same transaction through reviewImport; a nil reviewImport skips the review
// buffer silently — no warning is raised, so a caller that wants the review
// must pass an importer. See
// specs/decisions/143-session-export-import.md.
func (s *SQLiteSessionStore) ImportStream(ctx context.Context, src ImportSource, selection sessionexport.Options, projectID, workspacePath string, reviewImport func(context.Context, *sql.Tx, string, *sessionexport.ReviewSnapshot) error) (*sessionexport.ImportResult, error) {
	if src == nil {
		return nil, errors.New("import source is required")
	}
	if projectID == "" {
		return nil, errors.New("target project id is required")
	}

	// The archive is untrusted input: every JSON payload column it carries
	// is scanned back as structured JSON on the read path (ChatMessage
	// marshaling, task plan/reflection decodes, step/tip payloads), so one
	// malformed value must not land a session its own loader can no longer
	// decode. Schema checks gate the archive's structure, the per-row checks
	// below gate its payload bytes, and the transaction boundary discards
	// everything on any refusal.

	newSessionID := uuid.NewString()
	// The No Project target hosts CHAT sessions, whose identity carries no
	// workspace binding at all (specs/domains/session-worktrees.md) — a
	// local binding would fail closed in NormalizeWorkspaceBinding. The
	// ADR-143 §5 rebind applies to real projects only; workspacePath is
	// ignored for the CHAT target.
	sessionRow, err := src.ImportSessionRow()
	if err != nil {
		return nil, err
	}
	if err := parseArchiveTimestamp("session.created_at", sessionRow.CreatedAt); err != nil {
		return nil, err
	}
	if err := parseArchiveTimestamp("session.last_active_at", sessionRow.LastActiveAt); err != nil {
		return nil, err
	}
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
		TaskIDs:    make(map[string]string, 8),
		MessageIDs: make(map[int64]int64, 16),
	}
	// The warning channel is bounded per class (sessionexport.WarningCollector):
	// several of its sources fire once per attacker-controlled row (unknown
	// message role, dangling step, ...), so an unbounded slice would scale a
	// crafted archive's row count straight into the RPC payload and the
	// import dialog's DOM.
	warns := sessionexport.NewWarningCollector()
	warn := func(class, msg string) { warns.Add(class, msg) }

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
		newSessionID, projectID, sessionRow.Name, sessionRow.CreatedAt, sessionRow.LastActiveAt,
		sessionRow.Archived, sessionRow.Pinned, sessionRow.TotalInputTokens, sessionRow.TotalOutputTokens,
		sessionRow.Model, sessionRow.Family, sessionRow.FillPercent, bindingJSON,
	); err != nil {
		return nil, fmt.Errorf("insert imported session: %w", err)
	}

	// 2. Messages — per-row inserts record the source→fresh row id map the
	// bookmark remap needs. A repeated source_id is refused outright: a
	// last-write would silently re-pin every bookmark keyed by it. Metadata
	// empty-string rows normalize to "{}" (the LoadMessages convention).
	// tool_calls rides the exact value shape insertMessage (SaveMessage,
	// fork) binds — present → TEXT string, absent → NULL: a raw []byte rides
	// the driver as a BLOB and would stamp typeof()='blob' rows into a
	// column every other writer stores as TEXT, permanently diverging
	// imported rows from app-created ones. reasoning_content is a *string —
	// the driver dereferences it to TEXT (nil → NULL) by itself.
	sourceIDs := make(map[int64]struct{})
	if err := src.EachMessage(func(m sessionexport.MessageRow, i int) error {
		if err := checkArchiveJSON(fmt.Sprintf("messages[%d].tool_calls", i), m.ToolCalls); err != nil {
			return err
		}
		if err := checkArchiveJSON(fmt.Sprintf("messages[%d].metadata", i), m.Metadata); err != nil {
			return err
		}
		if err := parseArchiveTimestamp(fmt.Sprintf("messages[%d].created_at", i), m.CreatedAt); err != nil {
			return err
		}
		if _, known := knownMessageRoles[m.Role]; !known {
			warn("unknown message role", fmt.Sprintf("archive messages[%d].role %q is not one of the roles this build persists — the row imports verbatim, no reader renders it", i, m.Role))
		}
		metadata := m.Metadata
		if len(metadata) == 0 {
			metadata = []byte("{}")
		}
		var toolCallsVal any
		if len(m.ToolCalls) > 0 {
			toolCallsVal = string(m.ToolCalls)
		}
		// Answer id (ADR-156): an archive row that was a final answer gets a
		// FRESH id on import — answer ids are globally unique and the artifact
		// route resolves a presentation by answer id alone, so two sessions
		// (the source and this import, or two imports of one archive) must not
		// share an identity. Rows without one import with the empty default.
		answerID := ""
		if m.AnswerID != "" {
			answerID = uuid.NewString()
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO session_messages (session_id, role, content, reasoning_content, tool_calls, metadata, answer_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			newSessionID, m.Role, m.Content, m.ReasoningContent, toolCallsVal, string(metadata), answerID, m.CreatedAt,
		)
		if err != nil {
			return fmt.Errorf("insert imported message: %w", err)
		}
		newID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("read imported message id: %w", err)
		}
		if m.SourceID != 0 {
			if _, dup := sourceIDs[m.SourceID]; dup {
				return fmt.Errorf("archive messages[%d] repeats source_id %d", i, m.SourceID)
			}
			sourceIDs[m.SourceID] = struct{}{}
			result.MessageIDs[m.SourceID] = newID
		}
		return nil
	}); err != nil {
		return nil, err
	}

	// 3. Tasks + child tables — fresh task id per task; in_progress → paused
	// (the import cannot carry a live run; ADR-143 Decision 3) and an
	// unknown status normalizes to paused with a warning: the row must land
	// in a state the app's task queries understand (the unfinished probes
	// read only in_progress/paused/failed, and nothing outside the known
	// vocabulary has a reader — a typo'd status would import as an inert
	// row no flow can ever resume or finish). JSON columns the readers scan
	// as non-null strings bind as "" when absent — the same shape SaveTask
	// writes (string(nil) is "", never NULL).
	taskPos := make(map[string]int)       // source task id → pass index (error labels)
	taskSeen := make(map[string]struct{}) // source task ids already accepted (repeat refusal)
	stepSeen := make(map[string]struct{}) // "<sourceTaskID>\x00<stepID>" of steps already accepted
	stepPos := make(map[string]int)       // source task id → steps accepted so far (error labels)
	if err := src.EachTask(func(ts sessionexport.TaskSnapshot, i int) error {
		newTaskID := uuid.NewString()
		if _, dup := taskSeen[ts.SourceTaskID]; dup {
			return fmt.Errorf("archive tasks[%d] repeats source_id %q", i, ts.SourceTaskID)
		}
		taskSeen[ts.SourceTaskID] = struct{}{}
		result.TaskIDs[ts.SourceTaskID] = newTaskID
		taskPos[ts.SourceTaskID] = i
		status := ts.Task.Status
		if status == "in_progress" {
			status = "paused"
		}
		switch status {
		case "paused", "completed", "failed", "cancelled":
		default:
			warn("unknown task status", fmt.Sprintf("archive tasks[%d].status %q is not one of in_progress/paused/failed/completed/cancelled — imported as paused", i, ts.Task.Status))
			status = "paused"
		}
		// The JSON payload columns below are decoded into the exact types
		// their readers use (TaskStoreAdapter.LoadTaskState, LoadTrajectory,
		// LoadE2SState, LoadDelegationSpecs) — the same check the loader
		// performs, made fail-closed inside the transaction. A wrong-typed
		// payload that json.Valid alone would admit (e.g. `"plan": "x"` or
		// `"routing_decision": []`) would otherwise commit and hard-error
		// every later blackboard/task-state read of this task.
		var routing router.RoutingDecision
		if err := checkArchiveJSONAs(fmt.Sprintf("tasks[%d].routing_decision", i), ts.Task.RoutingDecision, &routing); err != nil {
			return err
		}
		var plan conductor.Plan
		if err := checkArchiveJSONAs(fmt.Sprintf("tasks[%d].plan", i), ts.Task.Plan, &plan); err != nil {
			return err
		}
		var reflections []conductor.Reflection
		if err := checkArchiveJSONAs(fmt.Sprintf("tasks[%d].reflections", i), ts.Task.Reflections, &reflections); err != nil {
			return err
		}
		if err := requireArchiveTimestamp(fmt.Sprintf("tasks[%d].task.created_at", i), ts.Task.CreatedAt); err != nil {
			return err
		}
		if ts.Task.CompletedAt != nil {
			if err := requireArchiveTimestamp(fmt.Sprintf("tasks[%d].task.completed_at", i), *ts.Task.CompletedAt); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tasks (id, session_id, original_request, routing_decision, plan, reflections, final_output, attempt_count, status, created_at, completed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			newTaskID, newSessionID, ts.Task.OriginalRequest, string(ts.Task.RoutingDecision), string(ts.Task.Plan),
			string(ts.Task.Reflections), ts.Task.FinalOutput, ts.Task.AttemptCount, status, ts.Task.CreatedAt, ts.Task.CompletedAt,
		); err != nil {
			return fmt.Errorf("insert imported task: %w", err)
		}
		// Each payload decodes into the exact reader type of its column —
		// []conductor.Fact / []conductor.Attachment via LoadTaskState,
		// []persistedStep via LoadTrajectory/unmarshalSteps (the persisted
		// step shape, images reified separately), goal.GoalState and
		// e2s.E2SState via their Load* methods.
		facts := []conductor.Fact{}
		attachments := []conductor.Attachment{}
		trajectory := []persistedStep{}
		goalState := goal.GoalState{}
		e2sState := e2s.E2SState{}
		for _, pair := range []struct {
			table     string
			column    string
			jsonLabel string
			timeLabel string
			row       *sessionexport.JSONRow
			into      any
		}{
			{"task_facts", "facts", "task_facts.facts", "task_facts", ts.Facts, &facts},
			{"task_attachments", "attachments", "task_attachments.attachments", "task_attachments", ts.Attachments, &attachments},
			{"task_trajectory", "steps", "task_trajectory.steps", "task_trajectory", ts.Trajectory, &trajectory},
			{"task_goal_state", "goal_state", "task_goal_state.goal_state", "task_goal_state", ts.GoalState, &goalState},
			{"task_e2s_state", "e2s_state", "task_e2s_state.e2s_state", "task_e2s_state", ts.E2SState, &e2sState},
		} {
			if pair.row == nil {
				continue
			}
			if err := checkArchiveJSONAs(fmt.Sprintf("tasks[%d].%s", i, pair.jsonLabel), pair.row.Payload, pair.into); err != nil {
				return err
			}
			if err := parseArchiveTimestamp(fmt.Sprintf("tasks[%d].%s.updated_at", i, pair.timeLabel), pair.row.UpdatedAt); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO `+pair.table+` (task_id, `+pair.column+`, updated_at) VALUES (?, ?, ?)`,
				newTaskID, string(pair.row.Payload), pair.row.UpdatedAt,
			); err != nil {
				return fmt.Errorf("insert imported %s: %w", pair.table, err)
			}
		}
		// MCP mentions do NOT import (ADR-143 review): the rows are the
		// durable user-intent set Orchestrator.prepareTaskMCP consumes, and
		// membership un-gates a manual-mode server — archive bytes would
		// pre-authorize a server the user deliberately put behind
		// "mention to use". The mention is per-conversation intent, so it
		// must be re-issued by the user on this machine.
		if len(ts.Mentions) > 0 {
			warn("mcp mentions", fmt.Sprintf("archive tasks[%d] carries %d MCP server mention(s) — NOT imported (a mention is this conversation's user intent and un-gates manual-mode servers); re-mention the servers in this session", i, len(ts.Mentions)))
		}
		delegSeen := make(map[string]struct{}) // delegation ids accepted for THIS task (PK half)
		for j := range ts.Delegations {
			d := &ts.Delegations[j]
			// Spec is a string column on the transfer shape (it embeds
			// step ids the resume wave correlates through); its reader
			// (LoadDelegationSpecs) decodes it unconditionally into
			// tools.DelegationSpec — mirrored here INCLUDING the empty
			// case: the loader's json.Unmarshal hard-errors on empty
			// bytes, so the import refuses them instead of committing a
			// spec its own resume path can no longer decode.
			var spec tools.DelegationSpec
			if d.Spec == "" {
				return fmt.Errorf("missing delegation spec in archive tasks[%d].delegations[%d]", i, j)
			}
			if err := json.Unmarshal([]byte(d.Spec), &spec); err != nil {
				return fmt.Errorf("invalid JSON in archive payload tasks[%d].delegations[%d].spec: %w", i, j, err)
			}
			if err := requireArchiveTimestamp(fmt.Sprintf("tasks[%d].delegations[%d].created_at", i, j), d.CreatedAt); err != nil {
				return err
			}
			if _, dup := delegSeen[d.DelegationID]; dup {
				return fmt.Errorf("archive tasks[%d].delegations[%d] repeats delegation_id %q — the (task_id, delegation_id) key collides", i, j, d.DelegationID)
			}
			delegSeen[d.DelegationID] = struct{}{}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO task_delegations (task_id, delegation_id, parent_id, depth, spec, created_at)
				VALUES (?, ?, ?, ?, ?, ?)`,
				newTaskID, d.DelegationID, d.ParentID, d.Depth, d.Spec, d.CreatedAt,
			); err != nil {
				return fmt.Errorf("insert imported delegation: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	// 3b. Task steps — correlated by source task id; the (task_id, step_id)
	// composite primary key is guarded by the per-task seen set, so a
	// duplicate refuses with the archive row label instead of a bare driver
	// error mid-transaction.
	sqlStr := func(raw json.RawMessage) string { return string(raw) }
	if err := src.EachTaskStep(func(taskRef string, st sessionexport.TaskStepRow, i int) error {
		newTaskID, ok := result.TaskIDs[taskRef]
		if !ok {
			warn("dangling task step", fmt.Sprintf("task_steps[%d] references unknown task: %s", i, taskRef))
			return nil
		}
		label := fmt.Sprintf("tasks[%d].steps[%d]", taskPos[taskRef], stepPos[taskRef])
		var steps []persistedStep
		if err := checkArchiveJSONAs(label+".steps", st.Steps, &steps); err != nil {
			return err
		}
		if err := requireArchiveTimestamp(label+".created_at", st.CreatedAt); err != nil {
			return err
		}
		seenKey := taskRef + "\x00" + st.StepID
		if _, dup := stepSeen[seenKey]; dup {
			return fmt.Errorf("archive %s.step_id %q repeats within its task — the (task_id, step_id) key collides", label, st.StepID)
		}
		stepSeen[seenKey] = struct{}{}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO task_steps (step_id, task_id, summary, full_output, error_text, steps, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			st.StepID, newTaskID, st.Summary, st.FullOutput, st.ErrorText, sqlStr(st.Steps), st.CreatedAt,
		); err != nil {
			return fmt.Errorf("insert imported task step: %w", err)
		}
		stepPos[taskRef]++
		return nil
	}); err != nil {
		return nil, err
	}

	// 4. Work directories — NOT imported (ADR-143 review): an archive row's
	// path is a machine-local reference on the exporting side, but here it
	// is an enforcement input — Manager.loadWorkDirectories reads the rows
	// back and injects them into sdktools.WithAllowedRoots as the canonical
	// containment set, and renders their descriptions into the system
	// prompt. Importing them verbatim would hand tool containment and
	// prompt content to untrusted archive bytes, so the table is skipped
	// wholesale and the user re-adds the directories they actually need
	// through the UI, whose AddWorkDirectory canonicalizes every path
	// (absolute, cleaned, symlink-resolved, existing directory) before it
	// feeds containment.
	workDirs := 0
	if err := src.EachWorkDir(func(sessionexport.WorkDirRow, int) error {
		workDirs++
		return nil
	}); err != nil {
		return nil, err
	}
	if workDirs > 0 {
		unit := "directories"
		if workDirs == 1 {
			unit = "directory"
		}
		warn("work directories", fmt.Sprintf("archive carries %d work %s — NOT imported (the paths are machine-local and feed tool containment on the target); re-add the ones you need via Additional Work Directories", workDirs, unit))
	}

	// 5. Optional tables — terminal history, remapped bookmarks, remapped
	// suggestions, each gated by the selection (an unchecked table is never
	// read).
	if selection.IncludeTerminal {
		if err := src.EachTerminal(func(t sessionexport.TerminalRow, i int) error {
			if err := parseArchiveTimestamp(fmt.Sprintf("terminal[%d].created_at", i), t.CreatedAt); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO terminal_commands (session_id, command, created_at) VALUES (?, ?, ?)`,
				newSessionID, t.Command, t.CreatedAt,
			); err != nil {
				return fmt.Errorf("insert imported terminal command: %w", err)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if selection.IncludeBookmarks {
		// The (session_id, event_key) unique index on session_bookmarks
		// aborts the transaction on a duplicate final key — refused here by
		// name instead, against the keys as they will actually be inserted
		// (the messages pass above already fixed the fresh id map).
		finalKeys := make(map[string]struct{})
		if err := src.EachBookmark(func(b sessionexport.BookmarkRow, i int) error {
			if err := parseArchiveTimestamp(fmt.Sprintf("bookmarks[%d].created_at", i), b.CreatedAt); err != nil {
				return err
			}
			key, ok := remapBookmarkKey(b.EventKey, result.MessageIDs)
			if !ok {
				warn("dangling bookmark key", "bookmark event key does not reference a transferred message, renamed out of the history namespace: "+b.EventKey)
			}
			if _, dup := finalKeys[key]; dup {
				return fmt.Errorf("archive bookmarks[%d] event key %q resolves to %q after remap — the (session, event_key) unique index collides", i, b.EventKey, key)
			}
			finalKeys[key] = struct{}{}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO session_bookmarks (id, session_id, event_key, title, created_at)
				VALUES (?, ?, ?, ?, ?)`,
				uuid.NewString(), newSessionID, key, b.Title, b.CreatedAt,
			); err != nil {
				return fmt.Errorf("insert imported bookmark: %w", err)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if selection.IncludeSuggestions {
		if err := src.EachSuggestion(func(g sessionexport.SuggestionRow, i int) error {
			if err := requireArchiveTimestamp(fmt.Sprintf("suggestions[%d].created_at", i), g.CreatedAt); err != nil {
				return err
			}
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
			taskID := ""
			if g.SourceTaskID != "" {
				mapped, ok := result.TaskIDs[g.SourceTaskID]
				if !ok {
					warn("dangling prompt suggestion", "prompt suggestion references an unknown task, dropped: "+g.SourceTaskID)
					return nil
				}
				taskID = mapped
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO prompt_suggestions (id, session_id, task_id, kind, text, status, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`,
				uuid.NewString(), newSessionID, taskID, g.Kind, g.Text, g.Status, g.CreatedAt,
			); err != nil {
				return fmt.Errorf("insert imported prompt suggestion: %w", err)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}

	// 6. Review buffer — same transaction, all-or-nothing with the import.
	// The review_state.status CHECK ('active','submitted','approved') is
	// validated here rather than refused up front: an unknown status is a
	// warnable archive quirk, not a fatal one — the CHECK-constrained state
	// row is dropped (the comments, whose kind CHECK the identity checks
	// below gate, still import) and the warning names the value. The
	// mutation is deliberate: the caller's review importer receives this
	// same pointer, so the dropped state stays dropped inside the
	// transaction too.
	review, err := src.ImportReview()
	if err != nil {
		return nil, err
	}
	if review != nil && reviewImport != nil {
		if review.HasState {
			if err := parseArchiveTimestamp("review.state.updated_at", review.UpdatedAt); err != nil {
				return nil, err
			}
		}
		general := false
		files := make(map[string]struct{}, len(review.Comments))
		hunks := make(map[string]struct{}, len(review.Comments))
		for i := range review.Comments {
			c := &review.Comments[i]
			if err := parseArchiveTimestamp(fmt.Sprintf("review.comments[%d].created_at", i), c.CreatedAt); err != nil {
				return nil, err
			}
			switch c.Kind {
			case "general":
				if general {
					return nil, fmt.Errorf("archive review.comments[%d] carries a second general comment — the clone id collides", i)
				}
				general = true
			case "file":
				if _, dup := files[c.FilePath]; dup {
					return nil, fmt.Errorf("archive review.comments[%d] carries a second comment on %q — the clone id collides", i, c.FilePath)
				}
				files[c.FilePath] = struct{}{}
			case "hunk":
				key := c.FilePath + "\x00" + c.HunkID
				if _, dup := hunks[key]; dup {
					return nil, fmt.Errorf("archive review.comments[%d] carries a second hunk comment on %q/%q — the (session, file, hunk) index collides", i, c.FilePath, c.HunkID)
				}
				hunks[key] = struct{}{}
			default:
				return nil, fmt.Errorf("archive review.comments[%d].kind %q is not one of general/hunk/file", i, c.Kind)
			}
		}
		switch review.Status {
		case "active", "submitted", "approved":
		default:
			warn("review status", fmt.Sprintf("archive review status %q is not one of active/submitted/approved — the review state is dropped, comments still import", review.Status))
			review.HasState = false
		}
		if err := reviewImport(ctx, tx, newSessionID, review); err != nil {
			return nil, fmt.Errorf("import review: %w", err)
		}
	}

	result.Warnings = warns.Slice()
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit import transaction: %w", err)
	}
	return result, nil
}

// knownMessageRoles is the vocabulary of roles the app's own writers persist
// into session_messages: the event→role mapping in event_persister.go,
// SendMessage's "user" row and the context-compaction marker. The import
// guard consults it warn-only (fail-open by design — a role minted by a
// newer exporting build must import on an older one, the warning naming the
// offending row), because the read path renders unknown roles as nothing:
// the frontend groupMessages drops them. Extend it when a writer learns a
// new role; a missing entry costs a warning, never a refusal.
var knownMessageRoles = map[string]struct{}{
	"ask_user":              {},
	"assistant":             {},
	"autonomy_decision":     {},
	"context_compaction":    {},
	"error":                 {},
	"eval":                  {},
	"event_unknown":         {},
	"goal_proposal":         {},
	"goal_phase":            {},
	"goal_status":           {},
	"goal_suggestion":       {},
	"goal_verdict":          {},
	"memory_read":           {},
	"plan":                  {},
	"plan_review":           {},
	"plan_step_complete":    {},
	"plan_step_paused":      {},
	"plan_step_start":       {},
	"reflection":            {},
	"retry":                 {},
	"routing":               {},
	"status":                {},
	"step_done":             {},
	"step_limit":            {},
	"step_retry":            {},
	"step_todo_update":      {},
	"subagent_complete":     {},
	"subagent_launch":       {},
	"subagent_paused":       {},
	"task_cancelled":        {},
	"task_failed_resumable": {},
	"task_resumed":          {},
	"thinking":              {},
	"thought":               {},
	"tool_call":             {},
	"tool_result":           {},
	"user":                  {},
}

// checkArchiveJSON fails the import when an archive JSON payload column the
// readers pass through raw (messages.tool_calls, messages.metadata — both
// surface to the frontend as opaque JSON and have no Go loader to break) is
// not well-formed JSON. Absent (nil) payloads pass — absence is the normal
// sparse shape. The label names the offending row so the archive author can
// locate it.
func checkArchiveJSON(what string, raw json.RawMessage) error {
	if len(raw) > 0 && !json.Valid(raw) {
		return fmt.Errorf("invalid JSON in archive payload %s", what)
	}
	return nil
}

// checkArchiveJSONAs fails the import when an archive JSON payload column
// does not decode into the Go type its reader uses — the exact check the
// loader performs (TaskStoreAdapter.LoadTaskState, LoadTrajectory,
// LoadE2SState, LoadDelegationSpecs), made fail-closed inside the import
// transaction. json.Valid alone is not enough: it admits wrong-typed
// payloads (`"plan": "x"`, `"routing_decision": []`) that commit fine and
// then hard-error every later load of the task. Absent (nil) payloads pass
// — absence is the normal sparse shape; `null` also passes, mirroring the
// loader (it decodes to the zero value). The label names the offending row
// so the archive author can locate it.
func checkArchiveJSONAs(what string, raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("invalid JSON in archive payload %s: %w", what, err)
	}
	return nil
}

// parseArchiveTimestamp checks one gracefully-read timestamp column: it
// parses only when non-empty — empty mirrors the nullable columns a
// legitimate database row may still carry.
func parseArchiveTimestamp(what, value string) error {
	if value == "" {
		return nil
	}
	if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
		return fmt.Errorf("invalid timestamp in archive %s: %w", what, err)
	}
	return nil
}

// requireArchiveTimestamp checks one timestamp column the read path parses
// strictly (task, step, delegation and suggestion rows are scanned back into
// time.Time, or parsed with an error), so it must carry a parseable RFC3339
// string — the shape every store writer emits.
func requireArchiveTimestamp(what, value string) error {
	if value == "" {
		return fmt.Errorf("missing timestamp in archive %s", what)
	}
	return parseArchiveTimestamp(what, value)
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
