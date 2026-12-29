package scheduledtasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	// SendMessage dispatches one frozen send through the existing
	// SendMessage gates.
	SendMessage(req SendRequest) error
	// ProjectRoot resolves a project's repository path ("" for No Project).
	ProjectRoot(projectID string) (string, error)
	// InsertSessionWorkDir adds a session-scoped auxiliary directory.
	InsertSessionWorkDir(sessionID, path, description string) error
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
// minute cadence follows.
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
				m.log.Error("scheduled-tasks ticker loop panicked", "panic", r)
			}
		}()
		m.loop(ctx, done)
	}()
}

// Stop cancels the loop and waits up to budget for the in-flight tick to
// finish (the serial dispatch: store writes, session creation, the
// SendMessage call — the spawned task itself runs asynchronously and is
// joined by the application teardown). Idempotent.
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
	m.tick(ctx, m.now())
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.tick(ctx, m.now())
		}
	}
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
	if err != nil {
		m.log.Warn("scheduled tasks: due read failed", "error", err)
		return
	}
	for _, task := range tasks {
		if ctx.Err() != nil {
			return
		}
		m.fireTask(ctx, task, now)
	}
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
		m.updateSchedule(ctx, task.ID, &next, &now)
	} else {
		// One-shot: the firing (dispatched, failed or skipped) was the
		// task's single attempt — its life ends here. The run row's
		// cascade is the designed consequence: the ledger of a deleted
		// task is its session and the log, not a run row.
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
func (m *Manager) dispatch(ctx context.Context, task session.ScheduledTask, recurring bool) firingOutcome {
	sessionID, fresh, early := m.targetSession(ctx, task, recurring)
	if early != nil {
		return *early
	}

	send, err := ParseFrozenSend(task.Params)
	if err != nil {
		return firingOutcome{status: session.ScheduledRunFailed, sessionID: sessionID,
			err: fmt.Errorf("decode frozen params: %w", err)}
	}

	if len(send.Attachments) > 0 || len(send.Images) > 0 {
		if err := m.sessions.SeedSessionPendingAttachments(sessionID, send.Attachments, send.Images); err != nil {
			return firingOutcome{status: session.ScheduledRunFailed, sessionID: sessionID, err: err}
		}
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

	// The workspace choice applies at the FIRST binding only: a session
	// this firing created. A reused dedicated session is already bound —
	// re-threading the choice would fail the send on the freshness gate.
	var workspace *FrozenWorkspace
	if fresh {
		workspace = send.Workspace
	}

	if err := m.api.SendMessage(SendRequest{
		SessionID:        sessionID,
		Text:             task.MessageText,
		ActiveSkills:     send.ActiveSkills,
		ActiveAgents:     send.ActiveAgents,
		ActiveMCPServers: send.ActiveMCPServers,
		ModelOverride:    send.ModelOverride,
		ReasoningEffort:  send.ReasoningEffort,
		Workspace:        workspace,
	}); err != nil {
		return firingOutcome{status: session.ScheduledRunFailed, sessionID: sessionID,
			err: fmt.Errorf("dispatch send: %w", err)}
	}
	return firingOutcome{status: session.ScheduledRunDispatched, sessionID: sessionID}
}

// targetSession resolves the firing's target session: a dedicated session
// for single-session tasks (adopted from the marker read, created at the
// first firing), a freshly created named session otherwise. An unfinished
// task in the dedicated session skips the firing — the frozen send would
// interject into live work.
func (m *Manager) targetSession(ctx context.Context, task session.ScheduledTask, recurring bool) (sessionID string, fresh bool, early *firingOutcome) {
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
	return m.createTargetSession(ctx, task, recurring)
}

// createTargetSession creates the firing's named session and persists its
// row (the birth marker rides the INSERT). The persist is best-effort —
// the CreateSession RPC contract: the dispatch continues on a failed save
// (the session works in memory), and the announcement follows the attempt.
func (m *Manager) createTargetSession(ctx context.Context, task session.ScheduledTask, recurring bool) (sessionID string, fresh bool, early *firingOutcome) {
	repoPath, err := m.api.ProjectRoot(task.ProjectID)
	if err != nil {
		return "", false, &firingOutcome{status: session.ScheduledRunFailed,
			err: fmt.Errorf("resolve project %s: %w", task.ProjectID, err)}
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
	m.updateSchedule(ctx, task.ID, nil, &now)
	m.api.EmitScheduledChanged()
}

// updateSchedule advances the firing bookkeeping in one write.
func (m *Manager) updateSchedule(ctx context.Context, taskID string, nextRunAt, lastRunAt *time.Time) {
	opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
	err := m.store.UpdateScheduledTaskSchedule(opCtx, taskID, nextRunAt, lastRunAt)
	cancel()
	if err != nil {
		m.log.Error("failed to update scheduled task schedule",
			"task_id", taskID, "next_run_at", nextRunAt, "error", err)
	}
}

// deleteTask removes a fired one-shot (runs and session markers cascade or
// clear in the store's transaction).
func (m *Manager) deleteTask(ctx context.Context, task session.ScheduledTask) {
	opCtx, cancel := context.WithTimeout(ctx, storeOpTimeout)
	err := m.store.DeleteScheduledTask(opCtx, task.ID)
	cancel()
	if err != nil {
		m.log.Error("failed to delete fired one-shot task",
			"task_id", task.ID, "error", err)
	}
}
