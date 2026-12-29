package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SQLite half of the scheduled-task feature: the durable state of the
// scheduler's frozen sends. A scheduled task is one user-authored message
// plus its firing schedule; its run ledger records every dispatch attempt
// (which session it landed in, and the failure/skip reason when it did not
// land). The schema lives in persistence.go (createTables + the
// sessions.scheduled_task_id marker migration); this file owns the CRUD on
// the same *sql.DB. Recurrence and params stay OPAQUE JSON blobs here — the
// scheduler and the frontend own their shapes; the store round-trips the
// bytes (an empty blob loads back as nil, the LoadFacts contract). The
// timestamps (next_run_at, last_run_at, created_at, started_at) are written
// in ONE canonical zone-free form — UTC RFC3339, via
// scheduledTaskTimestamp — because the due filter and the list/ledger
// orderings compare them as TEXT: a mix of zone-labeled driver strings
// would compare by the zone suffix, not the instant.

// ScheduledTask is a persisted scheduled task row: the frozen send
// (message_text plus the params blob — mentions/model/reasoning/workspace/
// workdirs/attachments) and the firing bookkeeping. NextRunAt nil = not
// scheduled (paused or finished); LastRunAt nil = never run.
type ScheduledTask struct {
	ID            string          `json:"id"`
	ProjectID     string          `json:"project_id"`
	Name          string          `json:"name"`
	MessageText   string          `json:"message_text"`
	NextRunAt     *time.Time      `json:"next_run_at,omitempty"`
	Recurrence    json.RawMessage `json:"recurrence,omitempty"`
	SingleSession bool            `json:"single_session"`
	Params        json.RawMessage `json:"params,omitempty"`
	Pinned        bool            `json:"pinned"`
	CreatedAt     time.Time       `json:"created_at"`
	LastRunAt     *time.Time      `json:"last_run_at,omitempty"`
}

// ScheduledTaskRun is one dispatch attempt of a scheduled task: the session
// the frozen send landed in (empty when none was created — a skip or a
// pre-session failure), the attempt's status and its error text.
type ScheduledTaskRun struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	SessionID string    `json:"session_id"`
	StartedAt time.Time `json:"started_at"`
	Status    string    `json:"status"` // dispatched | failed | skipped
	Error     string    `json:"error"`
}

// Scheduled run statuses (the scheduled_task_runs.status CHECK values).
const (
	ScheduledRunDispatched = "dispatched"
	ScheduledRunFailed     = "failed"
	ScheduledRunSkipped    = "skipped"
)

// ScheduledTaskRunSummary aggregates one task's run ledger for list views:
// the attempt counts by terminal status plus the newest attempt. Last is
// nil when the task never ran.
type ScheduledTaskRunSummary struct {
	TaskID     string
	Total      int
	Dispatched int
	Failed     int
	Skipped    int
	Last       *ScheduledTaskRun
}

// ScheduledTaskStore provides persistent storage for scheduled tasks, their
// run ledger, and the sessions.scheduled_task_id marker.
type ScheduledTaskStore interface {
	// SaveScheduledTask inserts or fully updates one task row (message,
	// params, schedule and bookkeeping in one write); the task's project is
	// immutable — a save that moves it fails (the SaveSession contract).
	SaveScheduledTask(ctx context.Context, task ScheduledTask) error
	// LoadScheduledTask returns the task by id, or nil, nil when absent.
	LoadScheduledTask(ctx context.Context, id string) (*ScheduledTask, error)
	// ListScheduledTasks returns every task, pinned first, then soonest
	// next_run_at first (unscheduled last), deterministically ordered.
	ListScheduledTasks(ctx context.Context) ([]ScheduledTask, error)
	// ListScheduledTasksByProject scopes ListScheduledTasks to one project.
	ListScheduledTasksByProject(ctx context.Context, projectID string) ([]ScheduledTask, error)
	// ListDueScheduledTasks returns the tasks whose next_run_at is set and
	// not after at, soonest first — the scheduler tick's read.
	ListDueScheduledTasks(ctx context.Context, at time.Time) ([]ScheduledTask, error)
	// DeleteScheduledTask cascades run rows, not session origins.
	DeleteScheduledTask(ctx context.Context, id string) error
	// DeleteFiredScheduledTask preserves a one-shot rescheduled during dispatch.
	DeleteFiredScheduledTask(ctx context.Context, id string, firedAt time.Time) error
	// UpdateScheduledTaskSchedule advances the firing bookkeeping (next
	// firing + last run) in one guarded write — a compare-and-swap on the
	// fired instant: the row's next_run_at must still equal firedAt, so a
	// reschedule that lands under an in-flight firing wins instead of being
	// silently reverted. Zero affected rows fail (the row is gone or was
	// rescheduled underneath).
	UpdateScheduledTaskSchedule(ctx context.Context, id string, firedAt, nextRunAt, lastRunAt *time.Time) error
	// SetScheduledTaskPinned flips the list-ordering flag.
	SetScheduledTaskPinned(ctx context.Context, id string, pinned bool) error
	// RenameScheduledTask renames one task with a targeted single-column
	// write — it can neither resurrect an engine-deleted row nor touch the
	// firing bookkeeping. Zero affected rows fail (not found).
	RenameScheduledTask(ctx context.Context, id, name string) error
	// UpdateScheduledTaskRow changes author-controlled fields of an existing task only.
	UpdateScheduledTaskRow(ctx context.Context, task ScheduledTask) error

	// SaveScheduledTaskRun records one dispatch attempt; the CHECK
	// constraint rejects an unknown status.
	SaveScheduledTaskRun(ctx context.Context, run ScheduledTaskRun) error
	// UpdateScheduledTaskRunStatus records a run's terminal outcome — a
	// dispatched run that failed carries the error text.
	UpdateScheduledTaskRunStatus(ctx context.Context, id, status, errorText string) error
	// ListScheduledTaskRuns returns the task's attempts, newest first.
	ListScheduledTaskRuns(ctx context.Context, taskID string) ([]ScheduledTaskRun, error)
	// ListScheduledTaskRunSummaries aggregates the run ledgers of the given
	// tasks in one query; a task with no runs gets a zero summary (Last nil).
	ListScheduledTaskRunSummaries(ctx context.Context, taskIDs []string) (map[string]ScheduledTaskRunSummary, error)

	// ListSessionsByScheduledTask returns the sessions the task's firings
	// spawned (the single-session adoption read), effective-activity ordered.
	ListSessionsByScheduledTask(ctx context.Context, taskID string) ([]SessionInfo, error)
}

// compile-time check
var _ ScheduledTaskStore = (*SQLiteSessionStore)(nil)

// scheduledTaskListOrderSQL orders task lists: pinned first, then the
// soonest scheduled firing (an unscheduled task sorts last), with
// deterministic tie-breaks on creation and id.
const scheduledTaskListOrderSQL = `ORDER BY pinned DESC, next_run_at IS NULL, next_run_at ASC, created_at DESC, id ASC`

// A variable fraction sorts .1Z before Z. Fixed width preserves both TEXT
// order and the full precision of the fired instant used for CAS.
const scheduledTimeLayout = "2006-01-02T15:04:05.000000000Z"

func scheduledTaskTimestamp(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(scheduledTimeLayout)
}

// SaveScheduledTask inserts a new task record, or fully updates the
// schedule/message/params of an existing one (the CREATE path's write —
// see UpdateScheduledTaskRow for the update-only form). The project is
// immutable: the conflict guard mirrors SaveSession's, and a save that
// moves the task to another project fails instead of silently reassigning
// it.
func (s *SQLiteSessionStore) SaveScheduledTask(ctx context.Context, task ScheduledTask) error {
	if task.ID == "" {
		return errors.New("scheduled task identity is required")
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO scheduled_tasks (id, project_id, name, message_text, next_run_at, recurrence, single_session, params, pinned, created_at, last_run_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			message_text = excluded.message_text,
			next_run_at = excluded.next_run_at,
			recurrence = excluded.recurrence,
			single_session = excluded.single_session,
			params = excluded.params,
			pinned = excluded.pinned,
			created_at = excluded.created_at,
			last_run_at = excluded.last_run_at
		WHERE scheduled_tasks.project_id = excluded.project_id`,
		task.ID, task.ProjectID, task.Name, task.MessageText,
		scheduledTaskTimestamp(task.NextRunAt), string(task.Recurrence), task.SingleSession,
		string(task.Params), task.Pinned, scheduledTaskTimestamp(&task.CreatedAt),
		scheduledTaskTimestamp(task.LastRunAt),
	)
	if err != nil {
		return fmt.Errorf("failed to save scheduled task: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check saved scheduled task: %w", err)
	}
	if changed == 0 {
		return errors.New("scheduled task project is immutable")
	}
	return nil
}

// LoadScheduledTask loads a scheduled task by id. Returns nil, nil if not found.
func (s *SQLiteSessionStore) LoadScheduledTask(ctx context.Context, id string) (*ScheduledTask, error) {
	tasks, err := s.queryScheduledTasks(ctx,
		`SELECT id, project_id, name, message_text, next_run_at, recurrence, single_session, params, pinned, created_at, last_run_at
		FROM scheduled_tasks WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		return nil, nil
	}
	return &tasks[0], nil
}

// ListScheduledTasks returns every scheduled task (see
// scheduledTaskListOrderSQL for the ordering).
func (s *SQLiteSessionStore) ListScheduledTasks(ctx context.Context) ([]ScheduledTask, error) {
	return s.queryScheduledTasks(ctx,
		`SELECT id, project_id, name, message_text, next_run_at, recurrence, single_session, params, pinned, created_at, last_run_at
		FROM scheduled_tasks
		`+scheduledTaskListOrderSQL)
}

// ListScheduledTasksByProject returns the project's scheduled tasks (see
// scheduledTaskListOrderSQL for the ordering).
func (s *SQLiteSessionStore) ListScheduledTasksByProject(ctx context.Context, projectID string) ([]ScheduledTask, error) {
	return s.queryScheduledTasks(ctx,
		`SELECT id, project_id, name, message_text, next_run_at, recurrence, single_session, params, pinned, created_at, last_run_at
		FROM scheduled_tasks
		WHERE project_id = ?
		`+scheduledTaskListOrderSQL, projectID)
}

// ListDueScheduledTasks returns the tasks due at or before at (next_run_at
// set and not after at), soonest first — the scheduler tick's read. The
// bound parameter is the same canonical UTC RFC3339 form the writers use,
// so the TEXT comparison is chronological.
func (s *SQLiteSessionStore) ListDueScheduledTasks(ctx context.Context, at time.Time) ([]ScheduledTask, error) {
	return s.queryScheduledTasks(ctx,
		`SELECT id, project_id, name, message_text, next_run_at, recurrence, single_session, params, pinned, created_at, last_run_at
		FROM scheduled_tasks
		WHERE next_run_at IS NOT NULL AND next_run_at <= ?
		ORDER BY next_run_at ASC, id ASC`, scheduledTaskTimestamp(&at))
}

// DeleteScheduledTask leaves the session's birth marker intact.
func (s *SQLiteSessionStore) DeleteScheduledTask(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM scheduled_tasks WHERE id = ?`, id); err != nil {
		return fmt.Errorf("failed to delete scheduled task: %w", err)
	}
	return nil
}

// ErrScheduledTaskScheduleRace reports a compare-and-swap failure on the
// terminal schedule write: the row's next_run_at no longer equals the
// fired instant the firing snapshot read — the task was rescheduled or
// deleted under the in-flight firing, and the concurrent write won.
var ErrScheduledTaskScheduleRace = errors.New("scheduled task changed under the firing")

// UpdateScheduledTaskSchedule advances the firing bookkeeping in one
// guarded write: a compare-and-swap on the fired instant. The row's
// next_run_at must still equal firedAt (nil firedAt matches a NULL
// next_run_at — the IS comparison), so an authoring-side reschedule that
// lands between the engine's due snapshot and this terminal write wins
// instead of being silently reverted. Zero affected rows fail with
// ErrScheduledTaskScheduleRace (the row is gone or was rescheduled
// underneath the firing).
func (s *SQLiteSessionStore) UpdateScheduledTaskSchedule(ctx context.Context, id string, firedAt, nextRunAt, lastRunAt *time.Time) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE scheduled_tasks SET next_run_at = ?, last_run_at = ?
		WHERE id = ? AND next_run_at IS ?`,
		scheduledTaskTimestamp(nextRunAt), scheduledTaskTimestamp(lastRunAt),
		id, scheduledTaskTimestamp(firedAt),
	)
	if err != nil {
		return fmt.Errorf("failed to update scheduled task schedule: %w", err)
	}
	return checkScheduledOccurrence(result, id)
}

func (s *SQLiteSessionStore) DeleteFiredScheduledTask(ctx context.Context, id string, firedAt time.Time) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM scheduled_tasks WHERE id = ? AND next_run_at = ?`, id, scheduledTaskTimestamp(&firedAt))
	if err != nil {
		return fmt.Errorf("delete fired scheduled task: %w", err)
	}
	return checkScheduledOccurrence(result, id)
}

func checkScheduledOccurrence(result sql.Result, id string) error {
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check scheduled task write: %w", err)
	}
	if changed == 0 {
		return fmt.Errorf("%w: task %s", ErrScheduledTaskScheduleRace, id)
	}
	return nil
}

// SetScheduledTaskPinned sets the pinned flag on a scheduled task.
func (s *SQLiteSessionStore) SetScheduledTaskPinned(ctx context.Context, id string, pinned bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE scheduled_tasks SET pinned = ? WHERE id = ?`, pinned, id)
	if err != nil {
		return fmt.Errorf("failed to pin scheduled task: %w", err)
	}
	return nil
}

// RenameScheduledTask renames one task — a targeted single-column write in
// the SetScheduledTaskPinned shape: it can neither resurrect an engine-
// deleted row (a load-modify-save upsert would re-insert it with a stale
// next_run_at) nor touch the firing bookkeeping. Zero affected rows fail.
func (s *SQLiteSessionStore) RenameScheduledTask(ctx context.Context, id, name string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE scheduled_tasks SET name = ? WHERE id = ?`, name, id)
	if err != nil {
		return fmt.Errorf("failed to rename scheduled task: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check renamed scheduled task: %w", err)
	}
	if changed == 0 {
		return fmt.Errorf("scheduled task %q not found", id)
	}
	return nil
}

// ErrScheduledTaskEditConflict signals that the editor must reload before retrying.
var ErrScheduledTaskEditConflict = errors.New("scheduled task changed or no longer exists; reload before saving")

// UpdateScheduledTaskRow uses the last run loaded before attachment conversion.
// If a tick intervened, only a time strictly after that tick is still unconsumed.
func (s *SQLiteSessionStore) UpdateScheduledTaskRow(ctx context.Context, task ScheduledTask) error {
	if task.ID == "" {
		return errors.New("scheduled task identity is required")
	}
	next := scheduledTaskTimestamp(task.NextRunAt)
	result, err := s.db.ExecContext(ctx, `
		UPDATE scheduled_tasks SET
			name = ?, message_text = ?, next_run_at = ?, recurrence = ?,
			single_session = ?, params = ?
		WHERE id = ? AND project_id = ? AND (last_run_at IS ? OR last_run_at < ?)`,
		task.Name, task.MessageText, next, string(task.Recurrence),
		task.SingleSession, string(task.Params), task.ID, task.ProjectID,
		scheduledTaskTimestamp(task.LastRunAt), next,
	)
	if err != nil {
		return fmt.Errorf("failed to update scheduled task row: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check updated scheduled task row: %w", err)
	}
	if changed == 0 {
		return fmt.Errorf("%w: task %s", ErrScheduledTaskEditConflict, task.ID)
	}
	return nil
}

// SaveScheduledTaskRun inserts a run record. The started_at timestamp uses
// the canonical UTC RFC3339 form, so the ledger's newest-first ORDER BY
// (and the summaries' newest-first window) compares chronologically.
func (s *SQLiteSessionStore) SaveScheduledTaskRun(ctx context.Context, run ScheduledTaskRun) error {
	if run.ID == "" {
		return errors.New("scheduled task run identity is required")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO scheduled_task_runs (id, task_id, session_id, started_at, status, error)
		VALUES (?, ?, ?, ?, ?, ?)`,
		run.ID, run.TaskID, run.SessionID, scheduledTaskTimestamp(&run.StartedAt), run.Status, run.Error,
	)
	if err != nil {
		return fmt.Errorf("failed to save scheduled task run: %w", err)
	}
	return nil
}

// UpdateScheduledTaskRunStatus records a run's outcome and error text.
func (s *SQLiteSessionStore) UpdateScheduledTaskRunStatus(ctx context.Context, id, status, errorText string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE scheduled_task_runs SET status = ?, error = ? WHERE id = ?`,
		status, errorText, id,
	)
	if err != nil {
		return fmt.Errorf("failed to update scheduled task run: %w", err)
	}
	return nil
}

// ListScheduledTaskRuns loads a task's run records, newest first.
func (s *SQLiteSessionStore) ListScheduledTaskRuns(ctx context.Context, taskID string) ([]ScheduledTaskRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, session_id, started_at, status, error
		FROM scheduled_task_runs
		WHERE task_id = ?
		ORDER BY started_at DESC, id ASC`,
		taskID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load scheduled task runs: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var runs []ScheduledTaskRun
	for rows.Next() {
		var run ScheduledTaskRun
		if err := rows.Scan(&run.ID, &run.TaskID, &run.SessionID, &run.StartedAt, &run.Status, &run.Error); err != nil {
			return nil, fmt.Errorf("failed to scan scheduled task run: %w", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating scheduled task runs: %w", err)
	}

	if runs == nil {
		runs = []ScheduledTaskRun{}
	}
	return runs, nil
}

// ListScheduledTaskRunSummaries aggregates the run ledgers of the given
// tasks in ONE query (window functions over an IN-filtered scan): per task
// the attempt counts by terminal status plus the newest attempt — "newest"
// is the first row of ListScheduledTaskRuns' order (started_at DESC, id
// ASC), so the two reads always agree on which run is last. A task with no
// runs simply does not appear in the result; the caller seeds zero
// summaries. An empty id list short-circuits to an empty map without
// touching the database.
func (s *SQLiteSessionStore) ListScheduledTaskRunSummaries(ctx context.Context, taskIDs []string) (map[string]ScheduledTaskRunSummary, error) {
	summaries := make(map[string]ScheduledTaskRunSummary, len(taskIDs))
	if len(taskIDs) == 0 {
		return summaries, nil
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(taskIDs)), ",")
	args := make([]any, 0, len(taskIDs))
	for _, id := range taskIDs {
		args = append(args, id)
	}

	rows, err := s.db.QueryContext(ctx, `
		WITH ledger AS (
			SELECT id, task_id, session_id, started_at, status, error,
			       ROW_NUMBER() OVER (PARTITION BY task_id ORDER BY started_at DESC, id ASC) AS rn,
			       COUNT(*) OVER (PARTITION BY task_id) AS total,
			       COALESCE(SUM(status = 'dispatched') OVER (PARTITION BY task_id), 0) AS dispatched,
			       COALESCE(SUM(status = 'failed') OVER (PARTITION BY task_id), 0) AS failed,
			       COALESCE(SUM(status = 'skipped') OVER (PARTITION BY task_id), 0) AS skipped
			FROM scheduled_task_runs
			WHERE task_id IN (`+placeholders+`)
		)
		SELECT task_id, total, dispatched, failed, skipped, id, session_id, started_at, status, error
		FROM ledger WHERE rn = 1
		ORDER BY task_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list scheduled task run summaries: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	for rows.Next() {
		var summary ScheduledTaskRunSummary
		last := &ScheduledTaskRun{}
		if err := rows.Scan(&summary.TaskID, &summary.Total, &summary.Dispatched,
			&summary.Failed, &summary.Skipped,
			&last.ID, &last.SessionID, &last.StartedAt, &last.Status, &last.Error); err != nil {
			return nil, fmt.Errorf("failed to scan scheduled task run summary: %w", err)
		}
		last.TaskID = summary.TaskID
		summary.Last = last
		summaries[summary.TaskID] = summary
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating scheduled task run summaries: %w", err)
	}
	return summaries, nil
}

// ListSessionsByScheduledTask returns the sessions a scheduled task's
// firings spawned — the single-session adoption read — effective-activity
// ordered (see ListSessions for the definition).
func (s *SQLiteSessionStore) ListSessionsByScheduledTask(ctx context.Context, taskID string) ([]SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, project_id, name, created_at,
		       `+sessionEffectiveActivitySQL+` AS effective_activity,
		       archived, COALESCE(pinned, 0), COALESCE(total_input_tokens, 0), COALESCE(total_output_tokens, 0), COALESCE(model, ''), COALESCE(family, ''), COALESCE(fill_percent, 0), scheduled_task_id, scheduled_task_recurring,
		EXISTS(SELECT 1 FROM tasks WHERE tasks.session_id = sessions.id AND tasks.status IN ('in_progress', 'paused', 'failed')),
		`+unfinishedTaskStatusSQL+`, `+sessionBindingColumns+`
		FROM sessions
		WHERE scheduled_task_id = ?
		`+sessionListOrderSQL, taskID)
	if err != nil {
		return nil, fmt.Errorf("failed to list sessions by scheduled task: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var sessions []SessionInfo
	for rows.Next() {
		var info SessionInfo
		var rawBinding, projectRoot string
		if err := rows.Scan(&info.ID, &info.ProjectID, &info.Name, &info.CreatedAt, &info.LastActiveAt, &info.Archived, &info.Pinned, &info.TotalInputTokens, &info.TotalOutputTokens, &info.Model, &info.Family, &info.FillPercent, &info.ScheduledTaskID, &info.ScheduledTaskRecurring, &info.HasUnfinishedTask, &info.UnfinishedTaskStatus, &rawBinding, &projectRoot); err != nil {
			return nil, fmt.Errorf("failed to scan session: %w", err)
		}
		info.WorkspaceBinding, err = decodeWorkspaceBinding(rawBinding, info.ProjectID, projectRoot)
		if err != nil {
			return nil, fmt.Errorf("invalid stored session binding: %w", err)
		}
		sessions = append(sessions, info)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating sessions: %w", err)
	}

	if sessions == nil {
		sessions = []SessionInfo{}
	}
	return sessions, nil
}

// queryScheduledTasks runs a scheduled_tasks SELECT and scans the rows; the
// empty JSON blobs (recurrence, params) load back as nil (the LoadFacts
// contract), the nullable timestamps as nil pointers.
func (s *SQLiteSessionStore) queryScheduledTasks(ctx context.Context, query string, args ...any) ([]ScheduledTask, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query scheduled tasks: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var tasks []ScheduledTask
	for rows.Next() {
		var task ScheduledTask
		var nextRun, lastRun sql.NullTime
		var recurrence, params string
		if err := rows.Scan(&task.ID, &task.ProjectID, &task.Name, &task.MessageText,
			&nextRun, &recurrence, &task.SingleSession, &params, &task.Pinned,
			&task.CreatedAt, &lastRun); err != nil {
			return nil, fmt.Errorf("failed to scan scheduled task: %w", err)
		}
		if nextRun.Valid {
			task.NextRunAt = &nextRun.Time
		}
		if lastRun.Valid {
			task.LastRunAt = &lastRun.Time
		}
		if recurrence != "" {
			task.Recurrence = json.RawMessage(recurrence)
		}
		if params != "" {
			task.Params = json.RawMessage(params)
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating scheduled tasks: %w", err)
	}

	if tasks == nil {
		tasks = []ScheduledTask{}
	}
	return tasks, nil
}

// Backfill ID-only rows once, atomically with the new column: subsequent
// edits to a task must never reclassify sessions it already spawned.
func (s *SQLiteSessionStore) migrateScheduledOrigin(ctx context.Context) error {
	if err := s.normalizeScheduledTimes(ctx); err != nil {
		return fmt.Errorf("normalize scheduled timestamps: %w", err)
	}
	if !s.columnExists("sessions", "scheduled_task_id") {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN scheduled_task_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if s.columnExists("sessions", "scheduled_task_recurring") {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN scheduled_task_recurring BOOLEAN NOT NULL DEFAULT FALSE`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE sessions SET scheduled_task_recurring = TRUE
		WHERE scheduled_task_id <> '' AND scheduled_task_id IN (
			SELECT id FROM scheduled_tasks WHERE CASE WHEN json_valid(recurrence)
				THEN json_extract(recurrence, '$.kind') IN ('daily', 'weekly', 'monthly') END
		)`); err != nil {
		return err
	}
	return tx.Commit()
}
