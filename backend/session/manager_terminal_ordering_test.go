package session

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
)

// terminalObservation records session.active at the instant a terminal event
// left the manager. It is captured synchronously inside the emit func — on the
// very goroutine that emitted the event — so it observes the flag exactly as a
// consumer reacting to that event would, with no scheduling gap in between.
// See specs/domains/session-lifecycle.md (live messages: the active=false flip
// precedes every normal terminal event).
type terminalObservation struct {
	eventType string
	finish    string // agent_metrics finish, "" for every other terminal type
	active    bool
}

// terminalRecorder wraps a test's event sink: every terminal event is recorded
// (type, agent_metrics finish, session.active) before it is forwarded.
type terminalRecorder struct {
	mu   sync.Mutex
	obs  []terminalObservation
	mgr  *Manager
	next func(Event)
}

// terminalFinish reports whether e is a terminal event and, for agent_metrics,
// its finish value.
func terminalFinish(e Event) (string, bool) {
	switch e.Type {
	case "agent_metrics":
		if d, ok := e.Data.(AgentMetricsData); ok {
			return d.Finish, true
		}
		return "", true
	case "error", "task_failed_resumable", "task_cancelled":
		return "", true
	}
	return "", false
}

func (r *terminalRecorder) emit(e Event) {
	if finish, terminal := terminalFinish(e); terminal {
		active := false
		if s, ok := r.mgr.sessionByID(e.SessionID); ok {
			s.mu.Lock()
			active = s.active
			s.mu.Unlock()
		}
		r.mu.Lock()
		r.obs = append(r.obs, terminalObservation{eventType: e.Type, finish: finish, active: active})
		r.mu.Unlock()
	}
	r.next(e)
}

// snapshot returns the terminal observations recorded so far and clears them,
// so a chained scenario can assert on exactly its own run.
func (r *terminalRecorder) snapshot() []terminalObservation {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.obs
	r.obs = nil
	return out
}

// terminalFixture is a manager over a real file-backed SQLite store (the task
// goroutines query it concurrently with the test goroutine) whose every event
// passes through a terminalRecorder before reaching the test's channel.
type terminalFixture struct {
	t         *testing.T
	mgr       *Manager
	rec       *terminalRecorder
	events    chan Event
	sessionID string
}

// newTerminalFixture builds the fixture with the given orchestrator factory and
// LLM caller, a persisted project + session (the tasks FK needs the row), and a
// silent manager logger (routine INFO teardown records must not reach stderr).
// An optional wrap decorates the store before the manager sees it.
func newTerminalFixture(t *testing.T, factory OrchestratorFactory, wrap ...func(TaskStore) TaskStore) *terminalFixture {
	t.Helper()

	dbPath := filepath.Join(runtimeTempDir(t), "terminal-ordering.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA foreign_keys=ON"); err != nil {
		_ = db.Close()
		t.Fatalf("failed to enable foreign keys: %v", err)
	}
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("failed to create test store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var taskStore TaskStore = store
	for _, w := range wrap {
		if w != nil {
			taskStore = w(taskStore)
		}
	}

	events := make(chan Event, 200)
	rec := &terminalRecorder{next: func(e Event) { events <- e }}
	mgr := NewManager(factory, rec.emit, runtimeTempDir(t))
	rec.mgr = mgr
	silenceManagerLogs(mgr)
	ws := runtimeTempDir(t)
	t.Cleanup(mgr.Shutdown)
	mgr.SetSessionStore(store)
	mgr.SetTaskStore(taskStore)

	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if err := store.SaveSession(context.Background(), SessionInfo{
		ID:        info.ID,
		ProjectID: testProjectID,
		Name:      info.Name,
		CreatedAt: info.CreatedAt,
	}); err != nil {
		t.Fatalf("SaveSession failed: %v", err)
	}
	return &terminalFixture{t: t, mgr: mgr, rec: rec, events: events, sessionID: info.ID}
}

func (f *terminalFixture) send(text string) {
	f.t.Helper()
	if err := f.mgr.SendMessage(context.Background(), f.sessionID, text, nil, nil, nil, "", "", false, "", false, false); err != nil {
		f.t.Fatalf("SendMessage(%q) failed: %v", text, err)
	}
}

// waitTerminal drains events until the wanted terminal event (agent_metrics
// with the finish value, or another terminal type) is seen; the bounded wait
// is a hang watchdog, not an assertion on elapsed time.
func (f *terminalFixture) waitTerminal(eventType, finish string) {
	f.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case e := <-f.events:
			if e.Type != eventType {
				continue
			}
			if eventType == "agent_metrics" {
				if d, ok := e.Data.(AgentMetricsData); !ok || d.Finish != finish {
					continue
				}
			}
			return
		case <-deadline:
			f.t.Fatalf("timeout waiting for terminal event %q (finish=%q)", eventType, finish)
		}
	}
}

// assertInactive fails when any recorded terminal event was emitted while the
// session was still active.
func (f *terminalFixture) assertInactive(obs []terminalObservation) {
	f.t.Helper()
	if len(obs) == 0 {
		f.t.Fatal("no terminal events were recorded")
	}
	for _, o := range obs {
		if o.active {
			f.t.Errorf("terminal event %q (finish=%q) was emitted while session.active was still true — deactivateSessionTask must run BEFORE the terminal events (see its doc comment and specs/domains/session-lifecycle.md)", o.eventType, o.finish)
		}
	}
}

// errUnrecoverableLLM is a plain (non-*llm.Error) failure: it is not
// auto-retryable, so no background retry is scheduled behind the run.
var errUnrecoverableLLM = errors.New("llm: unrecoverable provider failure (500)")

// TestTerminalEventsObserveInactiveSession pins the terminal-ordering invariant
// on every normal terminal path: a consumer reacting to error / agent_metrics /
// task_failed_resumable / task_cancelled must already see the session as free
// (active == false), or a send issued in reaction — the frontend unlocks on
// these events — is classified as a live interjection into the run that just
// finished and, on the failure paths (liveActionNone), is stranded in the
// orchestrator queue with no follow-up run to deliver it. That stranded shape
// is what flaked TestRepro_E2E_FailThenResume_ContextPreserved on a loaded CI
// runner: its continuation landed between agent_metrics and the deferred
// deactivation. The observation is taken inside the emit func on the emitting
// goroutine, so the test is deterministic by construction — no sleeps, no
// retries. See specs/domains/session-lifecycle.md.
func TestTerminalEventsObserveInactiveSession(t *testing.T) {
	t.Run("fresh send fails", func(t *testing.T) {
		script := &reproScriptLLM{script: []reproScriptEntry{
			{resp: routingJSONResponse("general", 1)},
			{err: errUnrecoverableLLM},
		}}
		f := newTerminalFixture(t, routingFunctionalFactory(script))

		f.send("первая задача")
		f.waitTerminal("task_failed_resumable", "")

		obs := f.rec.snapshot()
		f.assertInactive(obs)
		assertObservationTypes(t, obs, "error", "agent_metrics:failed", "task_failed_resumable")
	})

	t.Run("continue-interrupted resume fails", func(t *testing.T) {
		script := &reproScriptLLM{script: []reproScriptEntry{
			// The seeding run: a fresh task that fails, leaving a resumable row.
			{resp: routingJSONResponse("general", 1)},
			{err: errUnrecoverableLLM},
			// The continued run under test fails at its first LLM call.
			{err: errUnrecoverableLLM},
		}}
		f := newTerminalFixture(t, routingFunctionalFactory(script))

		f.send("первая задача")
		f.waitTerminal("task_failed_resumable", "")
		f.rec.snapshot() // the seeding run's observations are the first subtest's concern

		f.send("продолжай")
		f.waitTerminal("task_failed_resumable", "")

		obs := f.rec.snapshot()
		f.assertInactive(obs)
		assertObservationTypes(t, obs, "error", "agent_metrics:failed", "task_failed_resumable")
	})

	t.Run("ResumeTask fails", func(t *testing.T) {
		script := &reproScriptLLM{script: []reproScriptEntry{
			{resp: routingJSONResponse("general", 1)},
			{err: errUnrecoverableLLM},
			{err: errUnrecoverableLLM},
		}}
		f := newTerminalFixture(t, routingFunctionalFactory(script))

		f.send("первая задача")
		f.waitTerminal("task_failed_resumable", "")
		f.rec.snapshot()

		if err := f.mgr.ResumeTask(context.Background(), f.sessionID, "", "", ""); err != nil {
			t.Fatalf("ResumeTask failed: %v", err)
		}
		f.waitTerminal("task_failed_resumable", "")

		obs := f.rec.snapshot()
		f.assertInactive(obs)
		assertObservationTypes(t, obs, "error", "agent_metrics:failed", "task_failed_resumable")
	})

	t.Run("plain cancel", func(t *testing.T) {
		gate := &cancelGatingLLM{started: make(chan struct{})}
		f := newTerminalFixture(t, routingFunctionalFactory(gate))

		f.send("долгая задача")
		select {
		case <-gate.started:
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for the executor to reach its LLM call")
		}
		if err := f.mgr.CancelTask(f.sessionID); err != nil {
			t.Fatalf("CancelTask failed: %v", err)
		}
		f.waitTerminal("agent_metrics", "cancelled")

		obs := f.rec.snapshot()
		f.assertInactive(obs)
		assertObservationTypes(t, obs, "task_cancelled", "agent_metrics:cancelled")
	})
}

// assertObservationTypes checks that the terminal observations are exactly the
// wanted sequence, in order (agent_metrics entries carry ":finish").
func assertObservationTypes(t *testing.T, obs []terminalObservation, want ...string) {
	t.Helper()
	got := make([]string, 0, len(obs))
	for _, o := range obs {
		s := o.eventType
		if o.eventType == "agent_metrics" {
			s += ":" + o.finish
		}
		got = append(got, s)
	}
	if len(got) != len(want) {
		t.Fatalf("terminal events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("terminal events = %v, want %v", got, want)
		}
	}
}

// cancelGatingLLM drives a plain (non-forced) user cancel through the routing
// factory: the router's call (the first) answers immediately, the executor's
// call (the second) reports started and then blocks until the task context is
// cancelled, returning the context error — so the goroutine observes the
// cancellation promptly and settles through its own cancel branch. Any later
// call finishes immediately.
type cancelGatingLLM struct {
	started chan struct{}
	calls   atomic.Int32
}

func (g *cancelGatingLLM) Call(ctx context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	switch g.calls.Add(1) {
	case 1:
		return routingJSONResponse("general", 1), nil
	case 2:
		close(g.started)
		<-ctx.Done()
		return nil, ctx.Err()
	default:
		return finishResponse("cancel-gate-done"), nil
	}
}

// gatedUnfinishedStore decorates the real store so a test can park the manager
// goroutine exactly inside the failure path's post-agent_metrics work: the
// first GetUnfinishedTask call after arm() (emitResumableIfUnfinished's lookup)
// reports parked and then blocks until release is closed. Every other call
// goes straight through.
type gatedUnfinishedStore struct {
	TaskStore
	mu      sync.Mutex
	armed   bool
	parked  chan struct{}
	release chan struct{}
}

func (s *gatedUnfinishedStore) arm() {
	s.mu.Lock()
	s.armed = true
	s.mu.Unlock()
}

func (s *gatedUnfinishedStore) GetUnfinishedTask(ctx context.Context, sessionID string) (*TaskRecord, error) {
	s.mu.Lock()
	gated := s.armed
	if gated {
		s.armed = false
	}
	s.mu.Unlock()
	if gated {
		close(s.parked)
		<-s.release
	}
	return s.TaskStore.GetUnfinishedTask(ctx, sessionID)
}

// errorArmingLLM arms the gate after the FIRST call that returns an error. The
// failure path's unfinished-task lookup follows that return on the same
// goroutine, so it is — by happens-before — the first lookup the armed gate
// sees: sendMessage's own pre-check and the resume path's lookup ran before
// the error existed and pass through untouched.
type errorArmingLLM struct {
	agent.LLMCaller
	arm  func()
	once sync.Once
}

func (a *errorArmingLLM) Call(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	resp, err := a.LLMCaller.Call(ctx, req)
	if err != nil {
		a.once.Do(a.arm)
	}
	return resp, err
}

// TestSendInsideFailureWindowIsFreshNotLive reproduces, deterministically, the
// interleaving that flaked TestRepro_E2E_FailThenResume_ContextPreserved on
// loaded CI runners (observed on the macOS, linux/amd64 and linux/arm64 legs
// alike): the continuation is sent while the manager goroutine sits between
// the failed run's agent_metrics and the end of its terminal handling — the
// gate parks that goroutine precisely there. Before the ordering fix the send
// saw session.active == true, was classified SendLive (a live interjection of
// the run that just failed) and, the failure epilogue being liveActionNone,
// stayed stranded in the orchestrator queue with no follow-up run to deliver
// it — the test's "timeout waiting for the run to settle". Now the window is
// closed before agent_metrics: the send is SendFresh and the continued run
// settles on its own. Channel-synchronized throughout; the bounded waits are
// hang watchdogs only. See specs/domains/session-lifecycle.md.
func TestSendInsideFailureWindowIsFreshNotLive(t *testing.T) {
	script := &reproScriptLLM{script: []reproScriptEntry{
		{resp: routingJSONResponse("general", 1)},
		{err: errUnrecoverableLLM},            // the run under test fails (and arms the gate)
		{resp: finishResponse("window-done")}, // the continuation sent inside the window finishes
	}}
	gate := &gatedUnfinishedStore{parked: make(chan struct{}), release: make(chan struct{})}
	f := newTerminalFixture(t, routingFunctionalFactory(&errorArmingLLM{LLMCaller: script, arm: gate.arm}), func(s TaskStore) TaskStore {
		gate.TaskStore = s
		return gate
	})

	// The run fails; its failure path is parked right after agent_metrics —
	// exactly the window the flaky continuation landed in.
	f.send("первая задача")
	select {
	case <-gate.parked:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout: the failure path never reached its unfinished-task lookup")
	}

	// The continuation, sent from inside the window.
	class, err := f.mgr.SendMessageClassified(context.Background(), f.sessionID, "продолжай", nil, nil, nil, "", "", false, "", false, false)
	if err != nil {
		t.Fatalf("SendMessageClassified failed: %v", err)
	}
	if class != SendFresh {
		t.Fatalf("send inside the failure window classified %v, want SendFresh — a live classification strands the message (the failure epilogue keeps the queue with no follow-up run)", class)
	}

	// Let the parked goroutine finish its terminal handling.
	close(gate.release)

	// The continued run must settle on its own — no further send, no retry.
	f.waitTerminal("agent_metrics", "full")
}
