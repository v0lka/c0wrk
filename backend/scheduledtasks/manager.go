package scheduledtasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core/conductor"
)

// tickInterval is the engine's cadence: minute-granularity firing (a task
// due within the minute fires on the tick that first observes it).
const tickInterval = time.Minute

// storeOpTimeout bounds one store round-trip of a tick — the background
// loop must never park forever on a contended SQLite pool.
const storeOpTimeout = 15 * time.Second

// Store is the scheduler's persistence surface: the scheduled-task store
// plus the session-row write the spawned sessions need. The production
// implementation is the shared *session.SQLiteSessionStore.
type Store interface {
	session.ScheduledTaskStore
	SaveSession(ctx context.Context, info session.SessionInfo) error
}

// SessionAPI is the session-manager surface the dispatcher uses; the
// production implementation is the *session.Manager itself.
type SessionAPI interface {
	// CreateScheduledSession creates the firing's target session (named
	// after the task, marked with the scheduled_task_id at birth).
	CreateScheduledSession(projectID, repositoryPath, name, scheduledTaskID string, recurring bool) (*session.SessionInfo, error)
	// GetSessionRuntimeStatus is the skip check: a dedicated session with
	// an unfinished task refuses the firing.
	GetSessionRuntimeStatus(sessionID string) (session.SessionRuntimeStatus, error)
	// SeedSessionPendingAttachments stages the frozen attachments.
	SeedSessionPendingAttachments(sessionID string, docs []conductor.Attachment, images []session.ImageSeed) error
	// RemovePendingAttachment unstages one seeded attachment — the
	// dispatch's rollback seam: a send rejected at a pre-manager gate must
	// not leave the frozen chips staged for a later, unrelated send.
	RemovePendingAttachment(sessionID, attachmentID string) error
}

// SendRequest is one frozen send materialized for dispatch — the SendMessage
// arguments frozen at task-creation time, with the scheduler-fixed ones
// applied: goal/e2s/reviewMode are their zero values (a scheduled send is a
// plain task send) and clientSendID is empty (an internal send has no
// optimistic card to dedup). Workspace threads only into the first binding
// of a session this firing spawned.
type SendRequest struct {
	SessionID        string
	Text             string
	ActiveSkills     []string
	ActiveAgents     []string
	ActiveMCPServers []string
	ModelOverride    string
	ReasoningEffort  string
	Workspace        *FrozenWorkspace
}

// BackendAPI is the FrontendAPI surface the engine dispatches through: the
// existing SendMessage gates (the production adapter forwards to
// FrontendAPI.SendMessage verbatim), the project-root resolver, the
// session-scoped workdir RPC, and the change-event emissions. Tests fake
// it; the desktop wiring lives in the backend package's bridge
// (scheduledtasks_bridge.go) so this package never imports backend (which
// would cycle).
type BackendAPI interface {
	// ValidateMessage checks the effective command before any session side effects.
	ValidateMessage(text string, skills, agents, servers []string) error
	// SendMessage dispatches one frozen send through the existing
	// SendMessage gates.
	SendMessage(req SendRequest) error
	// ProjectRoot resolves a project's repository path ("" for No Project)
	// and refuses an unavailable project (archived): the firing must fail
	// BEFORE any session is minted for it.
	ProjectRoot(projectID string, choice *FrozenWorkspace) (string, error)
	// CreateWorkspaceSession commits the scheduled marker only with the resolved binding.
	CreateWorkspaceSession(ctx context.Context, info session.SessionInfo, root string, choice FrozenWorkspace) error
	// InsertSessionWorkDir adds a session-scoped auxiliary directory.
	InsertSessionWorkDir(sessionID, path, description string) error
	// RemoveTaskDir sweeps a task's frozen-attachment directory
	// (best-effort, logged) — the engine-side counterpart of the explicit
	// delete RPC's sweep, run after the row delete of a fired one-shot.
	RemoveTaskDir(projectID, taskID string)
	// EmitScheduledChanged announces a scheduled-task mutation.
	EmitScheduledChanged()
	// EmitSessionsChanged announces a session-list mutation.
	EmitSessionsChanged()
	// AppCtx is the application context the loop derives from.
	AppCtx() context.Context
}

// Deps wires the engine. Store, Sessions, API and Logger are required;
// Location, Interval, Now and TickFn are test seams with production
// defaults (time.Local, tickInterval, time.Now, nil).
type Deps struct {
	Store    Store
	Sessions SessionAPI
	API      BackendAPI
	Logger   *slog.Logger

	Location *time.Location
	Interval time.Duration
	Now      func() time.Time
	// TickFn, when non-nil, replaces the Tick call made by the loop — the
	// loop-mechanics test seam (nil in production).
	TickFn func(ctx context.Context, now time.Time)
}

// Manager is the scheduled-task trigger engine: a minute-granularity
// ticker whose serial tick fires the due tasks (soonest first, one
// dispatch at a time) — dispatching each task's frozen send through the
// existing SendMessage gates, advancing a recurring task's schedule past
// now (missed intervals collapse into one firing), deleting a fired
// one-shot, and recording every attempt in the run ledger.
type Manager struct {
	store    Store
	sessions SessionAPI
	api      BackendAPI
	log      *slog.Logger
	loc      *time.Location
	interval time.Duration
	now      func() time.Time
	tickFn   func(ctx context.Context, now time.Time)

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewManager builds the engine from its seams.
func NewManager(deps Deps) (*Manager, error) {
	if deps.Store == nil {
		return nil, errors.New("scheduled tasks: store is required")
	}
	if deps.Sessions == nil {
		return nil, errors.New("scheduled tasks: session manager is required")
	}
	if deps.API == nil {
		return nil, errors.New("scheduled tasks: backend API is required")
	}
	if deps.Logger == nil {
		return nil, errors.New("scheduled tasks: logger is required")
	}
	loc := deps.Location
	if loc == nil {
		loc = time.Local
	}
	interval := deps.Interval
	if interval <= 0 {
		interval = tickInterval
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Manager{
		store:    deps.Store,
		sessions: deps.Sessions,
		api:      deps.API,
		log:      deps.Logger,
		loc:      loc,
		interval: interval,
		now:      nowFn,
		tickFn:   deps.TickFn,
	}, nil
}

// Start starts the ticker loop — idempotent. The first tick runs
// immediately on the loop goroutine (the startup catch-up: everything
// missed while the app was closed fires once and advances past now), the
// minute cadence follows. Each tick runs behind its own panic guard (see
// runTick); the goroutine-level recover below stays as the last resort for
// a panic outside a tick.
func (m *Manager) Start() {
	m.mu.Lock()
	if m.cancel != nil {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(m.api.AppCtx())
	done := make(chan struct{})
	m.cancel = cancel
	m.done = done
	m.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				m.log.Error("scheduled-tasks ticker loop panicked outside a tick", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		m.loop(ctx, done)
	}()
}

// Stop cancels the loop and waits up to budget for the in-flight tick to
// finish. Cancellation stops new attempts; see specs/domains/scheduled-tasks.md.
func (m *Manager) Stop(budget time.Duration) {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(budget):
		m.log.Warn("scheduled-tasks loop join timed out", "budget", budget.String())
	}
}

// loop is the thin cadence driver around Tick; it closes done on exit so
// Stop (and tests) can observe the goroutine's termination.
func (m *Manager) loop(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	m.runTick(ctx)
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.runTick(ctx)
		}
	}
}

// runTick also guards failures outside individual dispatches (clock and due read).
func (m *Manager) runTick(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("scheduled tasks: tick panicked — continuing with the next tick",
				"panic", r, "stack", string(debug.Stack()))
		}
	}()
	m.tick(ctx, m.now())
}

// tick dispatches one cycle, honoring the test seam.
func (m *Manager) tick(ctx context.Context, now time.Time) {
	if m.tickFn != nil {
		m.tickFn(ctx, now)
		return
	}
	m.Tick(ctx, now)
}

// Tick fires every task due at now, serially: soonest first, one dispatch
// at a time — a slow firing never parallelizes. A cancelled context stops
// between tasks (an in-flight firing completes).
func (m *Manager) Tick(ctx context.Context, now time.Time) {
	opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
	tasks, err := m.store.ListDueScheduledTasks(opCtx, now)
	cancel()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		m.log.Warn("scheduled tasks: due read failed", "error", err)
		return
	}
	for _, task := range tasks {
		if ctx.Err() != nil {
			return
		}
		m.fireCurrent(ctx, task, now)
	}
}

// Catch-up can take minutes. Don't send a stale snapshot after an edit or delete.
func (m *Manager) fireCurrent(ctx context.Context, snapshot session.ScheduledTask, now time.Time) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("scheduled task firing panicked", "task_id", snapshot.ID, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
	defer cancel()
	current, err := m.store.LoadScheduledTask(opCtx, snapshot.ID)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		m.log.Warn("scheduled task recheck failed", "task_id", snapshot.ID, "error", err)
		return
	}
	if current == nil || current.NextRunAt == nil || snapshot.NextRunAt == nil || !current.NextRunAt.Equal(*snapshot.NextRunAt) {
		return
	}
	// An accepted send must finish its bookkeeping even if Stop cancels the loop.
	m.fireTask(context.WithoutCancel(ctx), *current, now)
}

// firingOutcome is one firing attempt's terminal outcome for the run
// ledger: the session the send landed in (empty when none was created),
// the ledger status, and the failure reason.
type firingOutcome struct {
	status    string
	sessionID string
	err       error
}

// fireTask processes one due task: dispatch (or skip), record the run,
// then the terminal bookkeeping — advance a recurring task's schedule past
// now (or park it when the schedule cannot advance), delete a fired
// one-shot — and announce the change.
func (m *Manager) fireTask(ctx context.Context, task session.ScheduledTask, now time.Time) {
	rec, err := ParseRecurrence(task.Recurrence)
	if err != nil {
		m.recordRun(ctx, task, firingOutcome{status: session.ScheduledRunFailed, err: fmt.Errorf("invalid recurrence: %w", err)}, now)
		m.parkTask(ctx, task, now)
		return
	}

	recurring := rec.Recurring()
	outcome := m.dispatch(ctx, task, recurring)
	m.recordRun(ctx, task, outcome, now)

	if recurring {
		next, advErr := rec.Advance(firingAnchor(task, now), now, m.loc)
		if advErr != nil {
			// A schedule that cannot advance must not stay due — the next
			// tick would re-fire it forever. The task parks (unscheduled)
			// with the failure on the ledger; the failure is also logged
			// because the ledger row is invisible while parked.
			m.log.Error("scheduled task parked: schedule failed to advance",
				"task_id", task.ID, "name", task.Name, "error", advErr)
			m.parkTask(ctx, task, now)
			return
		}
		m.updateSchedule(ctx, task, &next, &now)
	} else {
		// The delete cascades to the run, and a rejected send may have no session.
		if outcome.status != session.ScheduledRunDispatched {
			m.log.Warn("scheduled one-shot not dispatched", "task_id", task.ID,
				"status", outcome.status, "error", outcome.err)
		}
		m.deleteTask(ctx, task)
	}
	m.api.EmitScheduledChanged()
}

// firingAnchor returns the missed firing the advance walks from — the
// task's due time; now stands in defensively for a task read without one.
func firingAnchor(task session.ScheduledTask, now time.Time) time.Time {
	if task.NextRunAt != nil {
		return *task.NextRunAt
	}
	return now
}

// dispatch resolves the firing's target session, seeds the frozen
// attachments and workdirs, and sends the frozen message through the
// existing SendMessage gates.
func (m *Manager) dispatch(ctx context.Context, task session.ScheduledTask, recurring bool) (out firingOutcome) {
	var sessionID string
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("scheduled dispatch panicked", "task_id", task.ID, "panic", r, "stack", string(debug.Stack()))
			out = firingOutcome{status: session.ScheduledRunFailed, sessionID: sessionID, err: errors.New("scheduled dispatch panicked")}
		}
	}()
	send, err := ParseFrozenSend(task.Params)
	if err != nil {
		return firingOutcome{status: session.ScheduledRunFailed, err: fmt.Errorf("decode frozen params: %w", err)}
	}
	if err := m.api.ValidateMessage(task.MessageText, send.ActiveSkills, send.ActiveAgents, send.ActiveMCPServers); err != nil {
		return firingOutcome{status: session.ScheduledRunFailed, err: err}
	}
	sessionID, _, early := m.targetSession(ctx, task, recurring, send.Workspace)
	if early != nil {
		return *early
	}
	if len(send.Attachments) > 0 || len(send.Images) > 0 {
		// Session image paths derive from IDs. Rollback must never unlink an
		// earlier message's image or unstage a pre-existing chip.
		for i := range send.Attachments {
			send.Attachments[i].ID = uuid.NewString()
		}
		for i := range send.Images {
			send.Images[i].ID = uuid.NewString()
		}
		if err := m.sessions.SeedSessionPendingAttachments(sessionID, send.Attachments, send.Images); err != nil {
			return firingOutcome{status: session.ScheduledRunFailed, sessionID: sessionID, err: err}
		}
		defer func() {
			if out.status != session.ScheduledRunDispatched {
				m.rollbackSeededAttachments(sessionID, send)
			}
		}()
	}

	// Frozen workdirs are best-effort: a directory that vanished since the
	// freeze is skipped with a warning — a stale aux root must not block
	// the send. The insertion itself rides the RPC's validation
	// (canonicalization + existence) through the adapter.
	for _, wd := range send.WorkDirs {
		if err := m.api.InsertSessionWorkDir(sessionID, wd.Path, wd.Description); err != nil {
			m.log.Warn("scheduled task workdir skipped",
				"task_id", task.ID, "session_id", sessionID, "path", wd.Path, "error", err)
		}
	}

	// The target already has its execution workspace. Never bind a second
	// time after publication, even for a branch held by the main checkout.
	if err := m.api.SendMessage(SendRequest{
		SessionID:        sessionID,
		Text:             task.MessageText,
		ActiveSkills:     send.ActiveSkills,
		ActiveAgents:     send.ActiveAgents,
		ActiveMCPServers: send.ActiveMCPServers,
		ModelOverride:    send.ModelOverride,
		ReasoningEffort:  send.ReasoningEffort,
	}); err != nil {
		return firingOutcome{status: session.ScheduledRunFailed, sessionID: sessionID,
			err: fmt.Errorf("dispatch send: %w", err)}
	}
	return firingOutcome{status: session.ScheduledRunDispatched, sessionID: sessionID}
}

// rollbackSeededAttachments unstages the frozen attachments a rejected
// dispatch leaves behind — the engine knows exactly which IDs it staged.
// Best-effort (warned on failure): a send rejected after the manager's
// snapshot-and-clear no-ops here (the IDs are no longer staged).
func (m *Manager) rollbackSeededAttachments(sessionID string, send FrozenSend) {
	for _, doc := range send.Attachments {
		if err := m.sessions.RemovePendingAttachment(sessionID, doc.ID); err != nil {
			m.log.Warn("failed to unstage a frozen attachment after the rejected dispatch",
				"session_id", sessionID, "attachment_id", doc.ID, "error", err)
		}
	}
	for _, img := range send.Images {
		if err := m.sessions.RemovePendingAttachment(sessionID, img.ID); err != nil {
			m.log.Warn("failed to unstage a frozen image after the rejected dispatch",
				"session_id", sessionID, "attachment_id", img.ID, "error", err)
		}
	}
}

// targetSession resolves the firing's target session: a dedicated session
// for single-session tasks (adopted from the marker read, created at the
// first firing), a freshly created named session otherwise. An unfinished
// task in the dedicated session skips the firing — the frozen send would
// interject into live work.
func (m *Manager) targetSession(ctx context.Context, task session.ScheduledTask, recurring bool, choice *FrozenWorkspace) (sessionID string, fresh bool, early *firingOutcome) {
	if task.SingleSession {
		opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
		sessions, err := m.store.ListSessionsByScheduledTask(opCtx, task.ID)
		cancel()
		if err != nil {
			return "", false, &firingOutcome{status: session.ScheduledRunFailed,
				err: fmt.Errorf("read dedicated sessions: %w", err)}
		}
		for i := range sessions {
			target := &sessions[i]
			// A CHAT session may have been promoted to another project.
			if target.ProjectID != task.ProjectID || target.Archived {
				continue
			}
			status, stErr := m.sessions.GetSessionRuntimeStatus(target.ID)
			if stErr != nil {
				return "", false, &firingOutcome{status: session.ScheduledRunFailed,
					err: fmt.Errorf("check dedicated session %s: %w", target.ID, stErr)}
			}
			if status.Active || status.Compacting || status.HasUnfinishedTask || target.HasUnfinishedTask {
				return "", false, &firingOutcome{status: session.ScheduledRunSkipped, sessionID: target.ID,
					err: errors.New("dedicated session is busy or has an unfinished task — firing skipped")}
			}
			return target.ID, false, nil
		}
	}
	return m.createTargetSession(ctx, task, recurring, choice)
}

// Workspace sessions require a durable binding before publication; only
// ordinary sessions can run memory-only. See specs/domains/scheduled-tasks.md.
func (m *Manager) createTargetSession(ctx context.Context, task session.ScheduledTask, recurring bool, choice *FrozenWorkspace) (sessionID string, fresh bool, early *firingOutcome) {
	repoPath, err := m.api.ProjectRoot(task.ProjectID, choice)
	if err != nil {
		return "", false, &firingOutcome{status: session.ScheduledRunFailed,
			err: fmt.Errorf("resolve project %s: %w", task.ProjectID, err)}
	}
	if choice != nil {
		info := session.SessionInfo{
			ID: uuid.NewString(), ProjectID: task.ProjectID, Name: task.Name,
			CreatedAt:       time.Now().UTC().Format(time.RFC3339),
			ScheduledTaskID: task.ID, ScheduledTaskRecurring: recurring,
		}
		if err := m.api.CreateWorkspaceSession(ctx, info, repoPath, *choice); err != nil {
			return "", false, &firingOutcome{status: session.ScheduledRunFailed,
				err: fmt.Errorf("create workspace session: %w", err)}
		}
		m.api.EmitSessionsChanged()
		return info.ID, true, nil
	}
	info, err := m.sessions.CreateScheduledSession(task.ProjectID, repoPath, task.Name, task.ID, recurring)
	if err != nil {
		return "", false, &firingOutcome{status: session.ScheduledRunFailed,
			err: fmt.Errorf("create target session: %w", err)}
	}
	opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
	saveErr := m.store.SaveSession(opCtx, *info)
	cancel()
	if saveErr != nil {
		m.log.Error("failed to persist scheduled task session",
			"task_id", task.ID, "session_id", info.ID, "error", saveErr)
	}
	m.api.EmitSessionsChanged()
	return info.ID, true, nil
}

// recordRun writes the firing's run row — dispatched, skipped or failed.
func (m *Manager) recordRun(ctx context.Context, task session.ScheduledTask, outcome firingOutcome, now time.Time) {
	run := session.ScheduledTaskRun{
		ID:        uuid.NewString(),
		TaskID:    task.ID,
		SessionID: outcome.sessionID,
		StartedAt: now,
		Status:    outcome.status,
	}
	if outcome.err != nil {
		run.Error = outcome.err.Error()
	}
	opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
	err := m.store.SaveScheduledTaskRun(opCtx, run)
	cancel()
	if err != nil {
		m.log.Error("failed to record scheduled task run",
			"task_id", task.ID, "run_id", run.ID, "error", err)
	}
}

// parkTask unschedules a task whose firing could not complete its
// bookkeeping (an invalid or unadvanceable schedule): next_run_at is
// cleared so the ticker stops picking it up, and last_run_at records the
// attempted firing.
func (m *Manager) parkTask(ctx context.Context, task session.ScheduledTask, now time.Time) {
	m.updateSchedule(ctx, task, nil, &now)
	m.api.EmitScheduledChanged()
}

// updateSchedule advances only the fired occurrence.
func (m *Manager) updateSchedule(ctx context.Context, task session.ScheduledTask, nextRunAt, lastRunAt *time.Time) {
	opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
	err := m.store.UpdateScheduledTaskSchedule(opCtx, task.ID, task.NextRunAt, nextRunAt, lastRunAt)
	cancel()
	if err != nil {
		if errors.Is(err, session.ErrScheduledTaskScheduleRace) {
			m.log.Warn("scheduled task rescheduled under the firing — the user's schedule stands",
				"task_id", task.ID)
			return
		}
		m.log.Error("failed to update scheduled task schedule",
			"task_id", task.ID, "next_run_at", nextRunAt, "error", err)
	}
}

// deleteTask sweeps images only if this occurrence actually ended the task.
func (m *Manager) deleteTask(ctx context.Context, task session.ScheduledTask) {
	opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
	err := m.store.DeleteFiredScheduledTask(opCtx, task.ID, *task.NextRunAt)
	cancel()
	if errors.Is(err, session.ErrScheduledTaskScheduleRace) {
		m.log.Debug("one-shot changed during dispatch", "task_id", task.ID)
		return
	}
	if err != nil {
		m.log.Error("failed to delete fired one-shot task",
			"task_id", task.ID, "error", err)
		return
	}
	m.api.RemoveTaskDir(task.ProjectID, task.ID)
}
