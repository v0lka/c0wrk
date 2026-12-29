// SPDX-License-Identifier: Apache-2.0
//
// tray_test.go — the tray manager's lifecycle contract, driven entirely
// through the trayController seam with a fake: mount/unmount idempotency,
// the silent off-skip, the host-unavailable fail-safe (Warn + one
// runtime_error toast, never a panic), the click routing through the
// injected seams, the event-tap debounce and safety poll on VIRTUAL TIME
// (testing/synctest), and the App-level wiring (applyMinimizeToTray hook,
// the emit-funnel observer, initTrayRuntime's flag mount). No test touches
// the native tray or the tray library — the production controller is only
// compiled, never constructed here.

package desktop

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/session"
)

// ── Fakes ────────────────────────────────────────────────────────────────

// fakeTrayApply records one controller Apply.
type fakeTrayApply struct {
	model trayMenuModel
	dot   trayDotStatus
	hooks trayMenuHooks
}

// fakeTrayController stands in for the gogpu/systray controller. Every
// method records under its own mutex (the refresh runs on debounce/poll
// goroutines); mountErr/applyErr simulate the failure paths. mountGate
// parks Mounts for the concurrency fixtures (set before any goroutine
// starts, never mutated afterwards — goroutine creation is the
// happens-before edge, so the unlocked read is race-free); the first
// parked Mount closes mountArrived (the test's deterministic rendezvous —
// a second parked Mount, i.e. a regression, does not re-signal); events
// logs the gated call ORDER, which those fixtures assert on (a Mount must
// not straddle a Destroy).
type fakeTrayController struct {
	mu             sync.Mutex
	alive          bool
	mountErr       error
	applyErr       error
	showCalls      int
	hideCalls      int
	destroyCalls   int
	reconcileCalls int
	applies        []fakeTrayApply
	events         []string
	mountGate      chan struct{}
	mountArrived   chan struct{}
	mountOnce      sync.Once
}

func (f *fakeTrayController) Alive() bool    { return f.alive }
func (f *fakeTrayController) HostErr() error { return nil }

func (f *fakeTrayController) Mount() error {
	if f.mountGate != nil {
		f.note("mount:start")
		f.mountOnce.Do(func() {
			if f.mountArrived != nil {
				close(f.mountArrived)
			}
		})
		<-f.mountGate
		f.note("mount:end")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mountErr != nil {
		return f.mountErr
	}
	f.showCalls++
	return nil
}

func (f *fakeTrayController) Unmount() {
	f.mu.Lock()
	f.hideCalls++
	f.mu.Unlock()
}

func (f *fakeTrayController) Apply(model trayMenuModel, dot trayDotStatus, hooks trayMenuHooks) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies = append(f.applies, fakeTrayApply{model: model, dot: dot, hooks: hooks})
	return f.applyErr
}

func (f *fakeTrayController) ReconcileAfterLaunch() {
	f.mu.Lock()
	f.reconcileCalls++
	f.mu.Unlock()
}

func (f *fakeTrayController) Destroy() {
	f.note("destroy")
	f.mu.Lock()
	f.destroyCalls++
	f.mu.Unlock()
}

// note appends to the gated-call event log (serialized with the other
// recorders); eventIndex/eventLog read it back.
func (f *fakeTrayController) note(ev string) {
	f.mu.Lock()
	f.events = append(f.events, ev)
	f.mu.Unlock()
}

func (f *fakeTrayController) eventIndex(ev string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, e := range f.events {
		if e == ev {
			return i
		}
	}
	return -1
}

func (f *fakeTrayController) eventLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeTrayController) shows() int    { f.mu.Lock(); defer f.mu.Unlock(); return f.showCalls }
func (f *fakeTrayController) hides() int    { f.mu.Lock(); defer f.mu.Unlock(); return f.hideCalls }
func (f *fakeTrayController) destroys() int { f.mu.Lock(); defer f.mu.Unlock(); return f.destroyCalls }
func (f *fakeTrayController) reconciles() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reconcileCalls
}
func (f *fakeTrayController) applyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applies)
}

func (f *fakeTrayController) lastApply() fakeTrayApply {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.applies) == 0 {
		return fakeTrayApply{}
	}
	return f.applies[len(f.applies)-1]
}

func (f *fakeTrayController) setMountErr(err error) {
	f.mu.Lock()
	f.mountErr = err
	f.mu.Unlock()
}

func (f *fakeTrayController) setApplyErr(err error) {
	f.mu.Lock()
	f.applyErr = err
	f.mu.Unlock()
}

// errFakeTrayHostGone simulates the unavailable host for the fail-safe
// tests (the production path's real cause: a missing session bus on
// Linux, a missing NSStatusBar on darwin).
var errFakeTrayHostGone = errors.New("the tray host is gone")

// trayActionRecorder records the deps' side effects: window reveals,
// notification-click emissions, quits and runtime_error toasts.
type trayActionRecorder struct {
	mu            sync.Mutex
	showWindow    int
	clicks        []string
	quits         int
	runtimeErrors []string
}

func (r *trayActionRecorder) shown() int { r.mu.Lock(); defer r.mu.Unlock(); return r.showWindow }
func (r *trayActionRecorder) clickCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.clicks)
}
func (r *trayActionRecorder) clickAt(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clicks[i]
}
func (r *trayActionRecorder) quitCount() int { r.mu.Lock(); defer r.mu.Unlock(); return r.quits }
func (r *trayActionRecorder) runtimeErrorCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.runtimeErrors)
}
func (r *trayActionRecorder) runtimeErrorAt(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runtimeErrors[i]
}

// trayManagerFixture wires a manager over a fake controller and a
// recording deps surface, with settable data sources (mutex-guarded: the
// refresh runs on debounce/poll goroutines).
type trayManagerFixture struct {
	mgr *trayManager
	ctl *fakeTrayController
	rec *trayActionRecorder

	mu      sync.Mutex
	sess    []session.SessionInfo
	active  map[string]bool
	pending map[string]bool
	labels  map[string]string
	logBuf  *bytes.Buffer
}

func newTrayManagerFixture(t *testing.T) *trayManagerFixture {
	t.Helper()
	f := &trayManagerFixture{
		ctl:    &fakeTrayController{alive: true},
		rec:    &trayActionRecorder{},
		active: map[string]bool{},
		labels: map[string]string{},
		logBuf: &bytes.Buffer{},
	}
	f.mgr = newTrayManager(trayDeps{
		Log: slog.New(slog.NewTextHandler(f.logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})),
		ListSessions: func() []session.SessionInfo {
			f.mu.Lock()
			defer f.mu.Unlock()
			out := make([]session.SessionInfo, len(f.sess))
			copy(out, f.sess)
			return out
		},
		ActiveSessions: func() map[string]bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			out := make(map[string]bool, len(f.active))
			for k, v := range f.active {
				out[k] = v
			}
			return out
		},
		PendingSessions: func() map[string]bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			out := make(map[string]bool, len(f.pending))
			for k, v := range f.pending {
				out[k] = v
			}
			return out
		},
		ProjectLabels: func() map[string]string {
			f.mu.Lock()
			defer f.mu.Unlock()
			out := make(map[string]string, len(f.labels))
			for k, v := range f.labels {
				out[k] = v
			}
			return out
		},
		ShowWindow: func() {
			f.rec.mu.Lock()
			f.rec.showWindow++
			f.rec.mu.Unlock()
		},
		EmitNotificationClick: func(sessionID, projectID string) {
			f.rec.mu.Lock()
			f.rec.clicks = append(f.rec.clicks, sessionID+"/"+projectID)
			f.rec.mu.Unlock()
		},
		Quit: func() {
			f.rec.mu.Lock()
			f.rec.quits++
			f.rec.mu.Unlock()
		},
		EmitRuntimeError: func(message string) {
			f.rec.mu.Lock()
			f.rec.runtimeErrors = append(f.rec.runtimeErrors, message)
			f.rec.mu.Unlock()
		},
	}, f.ctl)
	// The safety-poll goroutine must never outlive the test: shutdown both
	// here and explicitly inside every synctest body (a bubble cannot end
	// with a live goroutine).
	t.Cleanup(f.mgr.shutdown)
	return f
}

// setSessions swaps the fixture's data sources (copy-in: the refresh reads
// a snapshot under the fixture lock).
func (f *trayManagerFixture) setSessions(sess []session.SessionInfo, active, pending map[string]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sess = sess
	f.active = active
	f.pending = pending
}

// ── Lifecycle ────────────────────────────────────────────────────────────

// TestTrayManager_SilentSkipWhenFlagOff: asserting the off state is a
// no-op — no controller call, no toast, nothing logged. The flag defaults
// to off, so an untouched app must not touch the native side at all.
func TestTrayManager_SilentSkipWhenFlagOff(t *testing.T) {
	f := newTrayManagerFixture(t)

	f.mgr.setEnabled(false)

	if f.ctl.shows()+f.ctl.hides()+f.ctl.applyCount()+f.ctl.destroys() != 0 {
		t.Errorf("flag-off skip touched the controller: shows=%d hides=%d applies=%d destroys=%d",
			f.ctl.shows(), f.ctl.hides(), f.ctl.applyCount(), f.ctl.destroys())
	}
	if f.rec.runtimeErrorCount() != 0 || f.logBuf.Len() != 0 {
		t.Errorf("flag-off skip was not silent: toasts=%d log=%q", f.rec.runtimeErrorCount(), f.logBuf.String())
	}
}

// TestTrayManager_MountUnmountIdempotent: re-asserting the current state
// is a no-op in BOTH directions — the RPC hook may fire freely (a settings
// save, a re-render) without stacking native Show/Hide calls. Mounting
// also performs the initial refresh (menu + icon pushed once).
func TestTrayManager_MountUnmountIdempotent(t *testing.T) {
	f := newTrayManagerFixture(t)

	f.mgr.setEnabled(true)
	if f.ctl.shows() != 1 {
		t.Fatalf("first mount: Show called %d time(s), want 1", f.ctl.shows())
	}
	if f.ctl.applyCount() != 1 {
		t.Fatalf("first mount: Apply called %d time(s), want the initial refresh", f.ctl.applyCount())
	}

	f.mgr.setEnabled(true)
	if f.ctl.shows() != 1 || f.ctl.applyCount() != 1 {
		t.Errorf("redundant mount was not a no-op: shows=%d applies=%d", f.ctl.shows(), f.ctl.applyCount())
	}

	f.mgr.setEnabled(false)
	if f.ctl.hides() != 1 {
		t.Fatalf("first unmount: Hide called %d time(s), want 1", f.ctl.hides())
	}

	f.mgr.setEnabled(false)
	if f.ctl.hides() != 1 {
		t.Errorf("redundant unmount was not a no-op: hides=%d", f.ctl.hides())
	}

	// A remount after an unmount mounts again (the flag can flip back on).
	f.mgr.setEnabled(true)
	if f.ctl.shows() != 2 {
		t.Errorf("remount: Show called %d time(s), want 2", f.ctl.shows())
	}
}

// TestTrayManager_HostUnavailableFailsSafe: a failed Mount leaves the
// manager unmounted, warns, and raises exactly ONE runtime_error toast per
// attempt — never a panic, and the app (this test reaching the end) keeps
// running. A retry re-attempts (another toast), still without Show.
func TestTrayManager_HostUnavailableFailsSafe(t *testing.T) {
	f := newTrayManagerFixture(t)
	f.ctl.setMountErr(errFakeTrayHostGone)

	f.mgr.setEnabled(true)

	if f.ctl.shows() != 0 || f.ctl.applyCount() != 0 {
		t.Errorf("failed mount still touched the tray: shows=%d applies=%d", f.ctl.shows(), f.ctl.applyCount())
	}
	if got := f.rec.runtimeErrorCount(); got != 1 {
		t.Fatalf("failed mount raised %d runtime_error toast(s), want 1", got)
	}
	if msg := f.rec.runtimeErrorAt(0); !strings.Contains(msg, "unavailable") {
		t.Errorf("toast message = %q, want it to say the tray is unavailable", msg)
	}
	if !strings.Contains(f.logBuf.String(), "tray mount failed") {
		t.Errorf("the failure was not warned: log=%q", f.logBuf.String())
	}

	// A second enable re-attempts and fails again — one more toast, still
	// no panic.
	f.mgr.setEnabled(true)
	if got := f.rec.runtimeErrorCount(); got != 2 {
		t.Errorf("retry raised %d toast(s) in total, want 2", got)
	}
}

// TestTrayManager_ApplyErrorWarnsAndContinues: a failing Apply (the
// controller rejecting the model) must not break the mount — the tray
// stays up, the failure is warned, the next refresh retries. Virtual time
// drives the retry's debounce.
func TestTrayManager_ApplyErrorWarnsAndContinues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)
		f.ctl.setApplyErr(errors.New("apply rejected"))

		f.mgr.setEnabled(true)

		if f.ctl.shows() != 1 {
			t.Fatalf("mount succeeded but Show = %d, want 1", f.ctl.shows())
		}
		if !strings.Contains(f.logBuf.String(), "tray apply failed") {
			t.Errorf("apply failure was not warned: log=%q", f.logBuf.String())
		}
		if f.rec.runtimeErrorCount() != 0 {
			t.Errorf("an apply failure raised %d toast(s), want 0 (the tray is mounted; the menu just stays stale)", f.rec.runtimeErrorCount())
		}

		// The next refresh (a manual event) retries the apply.
		f.ctl.setApplyErr(nil)
		before := f.ctl.applyCount()
		f.mgr.notifyEvent(backend.EventBatchEventName)
		time.Sleep(trayDebounceDelay + 10*time.Millisecond)
		if f.ctl.applyCount() != before+1 {
			t.Errorf("post-failure refresh did not retry: applies %d → %d", before, f.ctl.applyCount())
		}

		f.mgr.shutdown()
	})
}

// ── Clicks ───────────────────────────────────────────────────────────────

// TestTrayManager_ClicksRouteThroughSeams: the three menu actions route
// exactly as specified — Open reveals the window; a session row reveals
// the window AND emits notification_clicked with the row's routing ids
// (the SAME event the system-notification click path emits, so the
// frontend navigates identically); Exit quits through the injected quit
// seam. Every click is synchronous and countable.
func TestTrayManager_ClicksRouteThroughSeams(t *testing.T) {
	f := newTrayManagerFixture(t)
	f.setSessions(
		[]session.SessionInfo{
			{ID: "s1", ProjectID: "p1", Name: "Working", LastActiveAt: "2026-01-01T10:00:00Z", UnfinishedTaskStatus: "in_progress"},
		},
		map[string]bool{"s1": true},
		nil,
	)
	f.mgr.setEnabled(true)

	hooks := f.ctl.lastApply().hooks
	if len(f.ctl.lastApply().model.Rows) != 1 {
		t.Fatalf("mounted menu carries %d row(s), want the one live session", len(f.ctl.lastApply().model.Rows))
	}

	hooks.OnOpen()
	if f.rec.shown() != 1 || f.rec.clickCount() != 0 || f.rec.quitCount() != 0 {
		t.Errorf("Open click: shown=%d clicks=%d quits=%d, want shown=1 only", f.rec.shown(), f.rec.clickCount(), f.rec.quitCount())
	}

	hooks.OnSession("s1", "p1")
	if f.rec.shown() != 2 {
		t.Errorf("session click did not reveal the window: shown=%d, want 2", f.rec.shown())
	}
	if f.rec.clickCount() != 1 || f.rec.clickAt(0) != "s1/p1" {
		t.Errorf("session click routing = %v, want [s1/p1]", f.rec.clicks)
	}

	hooks.OnSession("s2", "p2")
	if f.rec.clickCount() != 2 || f.rec.clickAt(1) != "s2/p2" {
		t.Errorf("second session click routing = %v, want s2/p2 appended", f.rec.clicks)
	}

	hooks.OnExit()
	if f.rec.quitCount() != 1 || f.rec.shown() != 3 || f.rec.clickCount() != 2 {
		t.Errorf("Exit click: quits=%d shown=%d clicks=%d, want quits=1 and no other action", f.rec.quitCount(), f.rec.shown(), f.rec.clickCount())
	}
}

// TestTrayManager_NilDepsClicksAreNoOps: a manager with no action seams
// (a degenerate fixture) must not panic on clicks — the menu stays inert.
func TestTrayManager_NilDepsClicksAreNoOps(t *testing.T) {
	mgr := newTrayManager(trayDeps{}, &fakeTrayController{alive: true})
	t.Cleanup(mgr.shutdown)
	mgr.setEnabled(true)

	hooks := mgr.menuHooks()
	hooks.OnOpen()
	hooks.OnSession("s", "p")
	hooks.OnExit() // all no-ops; reaching here without a panic is the test
}

// ── Refresh content ──────────────────────────────────────────────────────

// TestTrayManager_RefreshDerivesRowsAndDot end-to-end over the fixture's
// sources: the pending session leads the menu, the failed one follows
// (urgent first, recency inside the group), the running one after; the
// icon dot shows the MOST urgent aggregate (error red beats pending
// yellow and active green).
func TestTrayManager_RefreshDerivesRowsAndDot(t *testing.T) {
	f := newTrayManagerFixture(t)
	f.mu.Lock()
	f.labels = map[string]string{"p1": "Alpha", "p2": "Beta"}
	f.mu.Unlock()
	f.setSessions(
		[]session.SessionInfo{
			{ID: "s-run", ProjectID: "p1", Name: "Runner", LastActiveAt: "2026-01-01T09:00:00Z"},
			{ID: "s-pend", ProjectID: "p1", Name: "Blocked", LastActiveAt: "2026-01-01T10:00:00Z"},
			{ID: "s-fail", ProjectID: "p2", Name: "Dead", LastActiveAt: "2026-01-01T08:00:00Z", UnfinishedTaskStatus: "failed"},
			{ID: "s-idle", ProjectID: "p2", Name: "Quiet", LastActiveAt: "2026-01-01T12:00:00Z"},
		},
		map[string]bool{"s-run": true},
		map[string]bool{"s-pend": true},
	)

	f.mgr.setEnabled(true)

	apply := f.ctl.lastApply()
	wantLabels := []string{"Alpha • Blocked", "Beta • Dead", "Alpha • Runner"}
	if len(apply.model.Rows) != len(wantLabels) {
		t.Fatalf("menu rows = %d (%+v), want %d", len(apply.model.Rows), apply.model.Rows, len(wantLabels))
	}
	for i, want := range wantLabels {
		if apply.model.Rows[i].Label != want {
			t.Errorf("row %d label = %q, want %q", i, apply.model.Rows[i].Label, want)
		}
	}
	if apply.dot != trayDotError {
		t.Errorf("icon dot = %v, want trayDotError (a failed session outranks pending and running)", apply.dot)
	}
}

func TestTrayManager_RefreshPrefixesScheduledRows(t *testing.T) {
	f := newTrayManagerFixture(t)
	f.mu.Lock()
	f.labels = map[string]string{"p1": "Alpha", "p2": "Beta"}
	f.mu.Unlock()
	f.setSessions(
		[]session.SessionInfo{
			{ID: "s-rec", ProjectID: "p1", Name: "Every Morning", LastActiveAt: "2026-01-01T09:00:00Z", ScheduledTaskID: "task-daily", ScheduledTaskRecurring: true},
			{ID: "s-once", ProjectID: "p1", Name: "One Off", LastActiveAt: "2026-01-01T10:00:00Z", ScheduledTaskID: "task-once"},
			{ID: "s-gone", ProjectID: "p2", Name: "Orphaned", LastActiveAt: "2026-01-01T08:00:00Z", ScheduledTaskID: "task-deleted", ScheduledTaskRecurring: true},
			{ID: "s-plain", ProjectID: "p1", Name: "Plain", LastActiveAt: "2026-01-01T07:00:00Z"},
		},
		map[string]bool{"s-rec": true, "s-once": true, "s-gone": true, "s-plain": true},
		nil,
	)
	f.mgr.setEnabled(true)

	apply := f.ctl.lastApply()
	wantLabels := []string{
		"⏱ Alpha • One Off",
		"🔁 Alpha • Every Morning",
		"🔁 Beta • Orphaned",
		"Alpha • Plain",
	}
	if len(apply.model.Rows) != len(wantLabels) {
		t.Fatalf("menu rows = %d (%+v), want %d", len(apply.model.Rows), apply.model.Rows, len(wantLabels))
	}
	for i, want := range wantLabels {
		if apply.model.Rows[i].Label != want {
			t.Errorf("row %d label = %q, want %q", i, apply.model.Rows[i].Label, want)
		}
	}
}

// TestTrayManager_RefreshWithEmptySourcesMountsThePlaceholder: no live
// sessions renders the "No active sessions" state — zero rows, no dot.
func TestTrayManager_RefreshWithEmptySourcesMountsThePlaceholder(t *testing.T) {
	f := newTrayManagerFixture(t)

	f.mgr.setEnabled(true)

	apply := f.ctl.lastApply()
	if len(apply.model.Rows) != 0 {
		t.Errorf("empty sources built %d row(s), want 0", len(apply.model.Rows))
	}
	if apply.dot != trayDotNone {
		t.Errorf("empty sources dot = %v, want trayDotNone", apply.dot)
	}
}

// ── Debounce and safety poll (virtual time) ──────────────────────────────

// TestTrayManager_DebounceCollapsesBursts: a burst of relevant events
// collapses into ONE refresh, trayDebounceDelay after the LAST event — no
// refresh before that, none extra after.
func TestTrayManager_DebounceCollapsesBursts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)
		f.mgr.setEnabled(true)
		base := f.ctl.applyCount()

		f.mgr.notifyEvent(backend.EventBatchEventName)
		time.Sleep(200 * time.Millisecond)
		f.mgr.notifyEvent(backend.EventBatchEventName)
		f.mgr.notifyEvent(backend.EventSessionsChanged)
		if f.ctl.applyCount() != base {
			t.Fatalf("a refresh fired before the debounce window elapsed: %d → %d", base, f.ctl.applyCount())
		}

		// The timer was re-armed by the burst's LAST event: +500ms from
		// t=200ms. At t=600ms nothing has fired yet.
		time.Sleep(400 * time.Millisecond)
		if f.ctl.applyCount() != base {
			t.Fatalf("refresh fired early: %d → %d", base, f.ctl.applyCount())
		}
		time.Sleep(200 * time.Millisecond)
		if got := f.ctl.applyCount(); got != base+1 {
			t.Errorf("burst of 3 events produced %d refresh(es), want exactly 1 (%d → %d)", got-base, base, got)
		}

		f.mgr.shutdown()
	})
}

// TestTrayManager_DebounceOnlyRelevantEvents: events that cannot change
// the live-session set (a runtime_error toast, a tool-manager progress
// push, a session-scoped event outside the batch envelope) never arm the
// debounce.
func TestTrayManager_DebounceOnlyRelevantEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)
		f.mgr.setEnabled(true)
		base := f.ctl.applyCount()

		f.mgr.notifyEvent(backend.EventRuntimeError)
		f.mgr.notifyEvent(backend.EventToolManagerProgress)
		f.mgr.notifyEvent("session:s1:message")
		time.Sleep(trayDebounceDelay + 100*time.Millisecond)

		if f.ctl.applyCount() != base {
			t.Errorf("irrelevant events armed the debounce: %d → %d", base, f.ctl.applyCount())
		}

		f.mgr.shutdown()
	})
}

// TestTrayManager_DebounceGatedOnMounted: while unmounted the tap is a
// no-op — nothing refreshes, nothing leaks.
func TestTrayManager_DebounceGatedOnMounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)

		f.mgr.notifyEvent(backend.EventBatchEventName)
		time.Sleep(trayDebounceDelay + 100*time.Millisecond)
		if f.ctl.applyCount() != 0 {
			t.Errorf("unmounted manager refreshed: %d apply(ies)", f.ctl.applyCount())
		}

		f.mgr.shutdown()
	})
}

// TestTrayManager_DebounceDisarmedOnTeardown: BOTH teardown paths stop an
// ARMED debounce — an event inside the window when the flag flips off (or
// shutdown lands) is discarded, never fired into an unmounted or destroyed
// tray. The SafetyPollStopsOnUnmount contract ("an unmounted tray does no
// background work") holds for the event-tap refresh too; the mounted/
// closed gate in refresh is the belt-and-braces behind the stopped timer.
func TestTrayManager_DebounceDisarmedOnTeardown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)

		// Disable path: armed, then the flag flips off.
		f.mgr.setEnabled(true)
		base := f.ctl.applyCount()
		f.mgr.notifyEvent(backend.EventBatchEventName)
		f.mgr.setEnabled(false)
		time.Sleep(trayDebounceDelay + 100*time.Millisecond)
		if got := f.ctl.applyCount(); got != base {
			t.Errorf("an armed debounce fired into the unmounted tray: %d → %d", base, got)
		}

		// Shutdown path: armed, then shutdown.
		f.mgr.setEnabled(true)
		base = f.ctl.applyCount()
		f.mgr.notifyEvent(backend.EventBatchEventName)
		f.mgr.shutdown()
		time.Sleep(trayDebounceDelay + 100*time.Millisecond)
		if got := f.ctl.applyCount(); got != base {
			t.Errorf("an armed debounce fired after shutdown: %d → %d", base, got)
		}
	})
}

// TestTrayManager_SafetyPollRefreshesWhileMounted: the 60s backstop fires
// exactly once per interval while mounted — the backstop for any event the
// tap could miss.
func TestTrayManager_SafetyPollRefreshesWhileMounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)
		f.mgr.setEnabled(true)
		base := f.ctl.applyCount()

		time.Sleep(61 * time.Second)
		if got := f.ctl.applyCount(); got != base+1 {
			t.Errorf("after 61s: %d refresh(es), want exactly 1 poll fire (%d → %d)", got-base, base, got)
		}

		time.Sleep(60 * time.Second)
		if got := f.ctl.applyCount(); got != base+2 {
			t.Errorf("after 121s: %d more refresh(es), want 2 poll fires in total (%d → %d)", got-base, base, got)
		}

		f.mgr.shutdown()
	})
}

// TestTrayManager_SafetyPollStopsOnUnmount: the poll only runs while
// mounted — an unmounted tray does no background work.
func TestTrayManager_SafetyPollStopsOnUnmount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)
		f.mgr.setEnabled(true)
		f.mgr.setEnabled(false)
		base := f.ctl.applyCount()

		time.Sleep(125 * time.Second)
		if f.ctl.applyCount() != base {
			t.Errorf("unmounted manager polled: %d → %d applies", base, f.ctl.applyCount())
		}

		f.mgr.shutdown()
	})
}

// TestTrayManager_ShutdownStopsEverything: shutdown stops the debounce and
// the poll (no further refreshes, even far past the intervals), destroys
// the controller exactly once, and later setEnabled calls are no-ops.
func TestTrayManager_ShutdownStopsEverything(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)
		f.mgr.setEnabled(true)
		base := f.ctl.applyCount()

		f.mgr.shutdown()
		if f.ctl.destroys() != 1 {
			t.Fatalf("shutdown destroyed the controller %d time(s), want 1", f.ctl.destroys())
		}
		f.mgr.shutdown()
		if f.ctl.destroys() != 1 {
			t.Errorf("second shutdown destroyed again: %d", f.ctl.destroys())
		}

		f.mgr.notifyEvent(backend.EventBatchEventName)
		f.mgr.setEnabled(true)
		time.Sleep(125 * time.Second)
		if f.ctl.applyCount() != base {
			t.Errorf("work continued after shutdown: %d → %d applies", base, f.ctl.applyCount())
		}
		if f.ctl.shows() != 1 {
			t.Errorf("post-shutdown enable mounted again: shows=%d", f.ctl.shows())
		}
	})
}

// ── Transition serialization (the two review findings) ───────────────────

// TestTrayManager_MountFailureWithNilToastSeamIsSafe: the trayDeps
// contract is nil-tolerance — a partially wired fixture (no
// EmitRuntimeError seam) whose mount ALSO fails must degrade to the Warn
// alone, never a panic: the toast is best-effort, not load-bearing. This
// is the regression for the unguarded deps call in the mount-failure
// branch.
func TestTrayManager_MountFailureWithNilToastSeamIsSafe(t *testing.T) {
	var logBuf bytes.Buffer
	mgr := newTrayManager(trayDeps{
		Log: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}, &fakeTrayController{alive: true, mountErr: errFakeTrayHostGone})
	t.Cleanup(mgr.shutdown)

	mgr.setEnabled(true) // the regression: this panicked on the nil seam

	if mgr.isMounted() {
		t.Error("a failed mount left the manager mounted")
	}
	if !strings.Contains(logBuf.String(), "tray mount failed") {
		t.Errorf("the failure was not warned: log=%q", logBuf.String())
	}
}

// TestTrayManager_ConcurrentEnableMountsExactlyOnce: the RPC hook runs
// synchronously on each Wails binding goroutine, so two setEnabled(true)
// calls can race. The first caller is parked INSIDE Mount — past the
// mounted check — and the second is launched straight into that exact
// check-then-act window before the gate releases; the serialized
// transition still yields exactly ONE Mount and one initial refresh. The
// unserialized alternative double-mounts, and startPollLoop's handle
// overwrite would orphan the first poll goroutine (a leaked 60 s ticker)
// for the rest of the process.
func TestTrayManager_ConcurrentEnableMountsExactlyOnce(t *testing.T) {
	gate := make(chan struct{})
	arrived := make(chan struct{})
	ctl := &fakeTrayController{alive: true, mountGate: gate, mountArrived: arrived}
	mgr := newTrayManager(trayDeps{}, ctl)
	t.Cleanup(mgr.shutdown)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); mgr.setEnabled(true) }()
	<-arrived // the first transition is parked inside Mount, past the check
	go func() { defer wg.Done(); mgr.setEnabled(true) }()
	close(gate) // release; both callers have faced the race window
	wg.Wait()

	if got := ctl.shows(); got != 1 {
		t.Errorf("concurrent enable produced %d Mount(s), want exactly 1 (transitions must serialize)", got)
	}
	if got := ctl.applyCount(); got != 1 {
		t.Errorf("concurrent enable pushed %d initial refresh(es), want 1", got)
	}

	// The off cycle then joins the ONE loop cleanly (single-occupancy
	// handles leave nothing behind to leak past the unmount).
	mgr.setEnabled(false)
	if got := ctl.hides(); got != 1 {
		t.Errorf("disable after the race produced %d Unmount(s), want 1", got)
	}
}

// TestTrayManager_ShutdownWaitsForInFlightMount: shutdown holds the same
// transition lock, so a Destroy cannot slip under an in-flight Mount: the
// mount transition (and its refresh/poll arm) completes FIRST. The
// unserialized alternative Destroyed the native object while the mount was
// still parked, then set mounted=true on a destroyed tray and armed a
// poll loop into it.
func TestTrayManager_ShutdownWaitsForInFlightMount(t *testing.T) {
	gate := make(chan struct{})
	arrived := make(chan struct{})
	ctl := &fakeTrayController{alive: true, mountGate: gate, mountArrived: arrived}
	mgr := newTrayManager(trayDeps{}, ctl)
	t.Cleanup(mgr.shutdown) // idempotent: the body below already shut down

	mountDone := make(chan struct{})
	go func() { defer close(mountDone); mgr.setEnabled(true) }()
	<-arrived

	// The handshake proves the shutdown goroutine is RUNNING (past its
	// first statement) before the mount gate releases — without it the
	// main goroutine's close(gate) can beat the spawn entirely and the
	// interleaving under test never manifests.
	shutdownStarted := make(chan struct{})
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		close(shutdownStarted)
		mgr.shutdown()
	}()
	<-shutdownStarted
	close(gate)

	<-mountDone
	<-shutdownDone

	if i, d := ctl.eventIndex("mount:end"), ctl.eventIndex("destroy"); i == -1 || d == -1 {
		t.Fatalf("missing controller events: %v", ctl.eventLog())
	} else if i > d {
		t.Errorf("Destroy ran before the in-flight Mount finished: events=%v", ctl.eventLog())
	}
	if got := ctl.shows(); got != 1 {
		t.Errorf("the in-flight mount produced %d Mount(s), want 1", got)
	}
	if got := ctl.destroys(); got != 1 {
		t.Errorf("shutdown destroyed %d time(s), want 1", got)
	}
}

// ── App-level wiring ─────────────────────────────────────────────────────

// TestApplyMinimizeToTray_DrivesManager: the FrontendAPI hook path
// (SetMinimizeToTray → OnMinimizeToTrayChanged → applyMinimizeToTray)
// reaches the mounted manager live — the flip is both a mirror update and
// a native mount/dismount.
func TestApplyMinimizeToTray_DrivesManager(t *testing.T) {
	f := newTrayManagerFixture(t)
	app := NewApp()
	app.logger = testLoggerForPhases()
	app.trayMgr.Store(f.mgr)

	app.applyMinimizeToTray(true)
	if f.ctl.shows() != 1 {
		t.Fatalf("applyMinimizeToTray(true) drove %d Show(s), want 1", f.ctl.shows())
	}
	if !app.minimizeToTray.Load() {
		t.Fatal("the mirror did not follow the flip")
	}

	app.applyMinimizeToTray(true)
	app.applyMinimizeToTray(false)
	if f.ctl.hides() != 1 {
		t.Errorf("applyMinimizeToTray(false) drove %d Hide(s), want 1", f.ctl.hides())
	}
}

// TestApplyMinimizeToTray_NoManagerIsSilent: the hook with no manager
// mounted (every fixture before initTrayRuntime) must stay a pure mirror
// flip — no panic, no controller calls.
func TestApplyMinimizeToTray_NoManagerIsSilent(t *testing.T) {
	app := NewApp()
	app.applyMinimizeToTray(true)
	if !app.minimizeToTray.Load() {
		t.Fatal("the mirror did not follow the flip")
	}
}

// TestEmitFunnelDrivesTrayDebounce: the tray observer registered on the
// emit funnel (the same panic-isolated slot pattern as the web-access
// event tap) turns a c0wrk:events:batch envelope — the vehicle every
// session event rides — into a debounced refresh; non-relevant events do
// nothing.
func TestEmitFunnelDrivesTrayDebounce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newTrayManagerFixture(t)
		app := NewApp()
		app.logger = testLoggerForPhases()
		app.wailsEmit = func(string, ...any) {}
		app.trayMgr.Store(f.mgr)
		observer := func(name string, _ []interface{}) { f.mgr.notifyEvent(name) }
		app.trayEventObserver.Store(&observer)

		f.mgr.setEnabled(true)
		base := f.ctl.applyCount()

		app.emit(backend.EventBatchEventName, nil)
		time.Sleep(trayDebounceDelay + 10*time.Millisecond)
		if got := f.ctl.applyCount(); got != base+1 {
			t.Errorf("batch envelope through a.emit drove %d refresh(es), want 1 (%d → %d)", got-base, base, got)
		}

		app.emit(backend.EventRuntimeError, map[string]string{"message": "x"})
		app.emit("session:s1:message", nil)
		time.Sleep(trayDebounceDelay + 10*time.Millisecond)
		if got := f.ctl.applyCount(); got != base+1 {
			t.Errorf("irrelevant events through a.emit drove a refresh: %d → %d", base, got)
		}

		f.mgr.shutdown()
	})
}

// TestInitTrayRuntime_CrashLoopGuardDisablesMountAndFlag: a startup with
// the flag persisted ON and the previous run marked crashed must not mount
// the tray — the guard persists the flag off through the SetMinimizeToTray
// funnel, flips the live mirror, and surfaces the tray_crash_loop_guard
// notice: one crash degrades to a windowed launch instead of a boot loop
// the user cannot escape. The clean-previous-run control case is
// TestInitTrayRuntime_MountsWhenFlagSeeded above.
func TestInitTrayRuntime_CrashLoopGuardDisablesMountAndFlag(t *testing.T) {
	app, agentDir := newTrayFixture(t)
	if err := os.WriteFile(config.WindowStatePath(agentDir),
		[]byte(`{"width":1600,"height":1000,"minimize_to_tray":true}`), 0o600); err != nil {
		t.Fatalf("seed persisted state: %v", err)
	}
	app.seedMinimizeToTray(agentDir)
	app.prevRunCrashed.Store(true)

	recorder := &emitRecorder{}
	app.wailsEmit = recorder.emit
	ctl := &fakeTrayController{alive: true}
	app.trayController = ctl

	app.initTrayRuntime(nil, app.logger)

	if got := ctl.shows(); got != 0 {
		t.Fatalf("crashed-previous startup mounted %d time(s), want 0", got)
	}
	if app.minimizeToTray.Load() {
		t.Fatal("the crash-loop guard did not disarm the live mirror")
	}
	if backend.LoadWindowBounds(agentDir).MinimizeToTray {
		t.Fatal("the crash-loop guard did not persist the flag off")
	}
	notices := phaseEventsByName(recorder.snapshot(), backend.EventRuntimeError)
	if len(notices) != 1 {
		t.Fatalf("the guard emitted %d runtime_error notice(s), want 1", len(notices))
	}
	payload, ok := notices[0].Data[0].(*backend.TrayCrashGuardNotice)
	if !ok {
		t.Fatalf("guard notice payload type = %T, want *backend.TrayCrashGuardNotice", notices[0].Data[0])
	}
	if payload.ErrorCode != trayCrashGuardCode {
		t.Errorf("guard notice error_code = %q, want %q", payload.ErrorCode, trayCrashGuardCode)
	}
	// The notice is ALSO stored — the authoritative copy for the frontend
	// pull: the mid-Startup emit races the webview subscription (Wails
	// drops pre-subscription events, the toolSplashTotal drop class), so
	// the stored notice is what survives the race. Same pointer: the emit
	// and the pull answer one object, one id, one message.
	stored := app.trayCrashGuardNotice.Load()
	if stored == nil {
		t.Fatal("the guard did not store the notice for the frontend pull")
	}
	if stored != payload {
		t.Fatalf("the stored notice (%p) is not the emitted notice (%p)", stored, payload)
	}
	if stored.ID == "" || stored.Message == "" {
		t.Errorf("stored notice has an empty id or message: %+v", stored)
	}
	// The pull path end-to-end: the provider the fixture wires exactly as
	// buildFrontendAPI does hands the stored notice to the backend RPC.
	if pulled := app.frontendAPI().GetTrayCrashGuardNotice(); pulled != stored {
		t.Fatalf("GetTrayCrashGuardNotice() = %p, want the stored notice %p", pulled, stored)
	}

	app.stopTray()
}

// TestInitTrayRuntime_MountsWhenFlagSeeded is the full desktop seam over a
// REAL Init'd FrontendAPI (the tray's session-list closure rides its
// published seed): initTrayRuntime registers the emit-funnel observer,
// reconciles the controller, and mounts when the seeded flag is on.
func TestInitTrayRuntime_MountsWhenFlagSeeded(t *testing.T) {
	app, _ := newTrayFixture(t)
	ctl := &fakeTrayController{alive: true}
	app.trayController = ctl
	app.minimizeToTray.Store(true)

	app.initTrayRuntime(nil, app.logger)

	if ctl.shows() != 1 {
		t.Fatalf("flag-on startup mounted %d time(s), want 1", ctl.shows())
	}
	if ctl.reconciles() != 1 {
		t.Errorf("initTrayRuntime reconciled %d time(s), want 1", ctl.reconciles())
	}
	if got := ctl.applyCount(); got != 1 {
		t.Fatalf("mount delivered %d initial appl(ies), want 1", got)
	}
	if app.trayEventObserver.Load() == nil {
		t.Error("initTrayRuntime did not register the emit-funnel observer")
	}
	// The initial refresh ran against the real seam: no sessions in the
	// fixture store → the placeholder model, no dot.
	if apply := ctl.lastApply(); len(apply.model.Rows) != 0 || apply.dot != trayDotNone {
		t.Errorf("initial apply = %+v, want zero rows and no dot", apply)
	}
	// Clean previous run: no guard notice stored, and the pull answers nil
	// (the crash-loop self-heal only arms on prevRunCrashed).
	if stored := app.trayCrashGuardNotice.Load(); stored != nil {
		t.Errorf("clean startup stored a guard notice: %+v", stored)
	}
	if pulled := app.frontendAPI().GetTrayCrashGuardNotice(); pulled != nil {
		t.Errorf("clean startup pull answered a notice: %+v", pulled)
	}

	app.stopTray()
	if ctl.destroys() != 1 {
		t.Errorf("stopTray destroyed %d time(s), want 1", ctl.destroys())
	}
}

// TestTrayMenuClicksThroughAppSeams: the REAL initTrayRuntime deps, driven
// through the App's own test seams — windowShowFn for the reveal, wailsEmit
// for the notification_clicked payload, quitFn for the Exit quit. This is
// the acceptance-level click contract: Open reveals; a session row reveals
// AND emits notification_clicked {session_id, project_id} (the shared
// frontend navigation event); Exit quits through the injected seam.
func TestTrayMenuClicksThroughAppSeams(t *testing.T) {
	app, _ := newTrayFixture(t)
	app.setContext(context.Background())
	// Own recorder so the click emission is inspectable (the fixture's
	// recorder is local to it).
	recorder := &emitRecorder{}
	app.wailsEmit = recorder.emit

	var mu sync.Mutex
	showCalls := 0
	quitCalls := 0
	app.windowShowFn = func(context.Context) {
		mu.Lock()
		showCalls++
		mu.Unlock()
	}
	app.quitFn = func(context.Context) {
		mu.Lock()
		quitCalls++
		mu.Unlock()
	}
	ctl := &fakeTrayController{alive: true}
	app.trayController = ctl
	app.minimizeToTray.Store(true)
	app.initTrayRuntime(nil, app.logger)

	hooks := ctl.lastApply().hooks

	hooks.OnOpen()
	mu.Lock()
	if showCalls != 1 || quitCalls != 0 {
		mu.Unlock()
		t.Fatalf("Open: showCalls=%d quitCalls=%d, want 1/0", showCalls, quitCalls)
	}
	mu.Unlock()

	hooks.OnSession("s-tray", "p-tray")
	mu.Lock()
	gotShow, gotQuit := showCalls, quitCalls
	mu.Unlock()
	if gotShow != 2 {
		t.Fatalf("session click: showCalls=%d, want 2", gotShow)
	}
	if gotQuit != 0 {
		t.Fatalf("session click: quitCalls=%d, want 0", gotQuit)
	}

	// The click emitted the SHARED navigation event with the row's routing.
	events := recorder.snapshot()
	clickedIdx := -1
	for i, ev := range events {
		if ev.Name == EventNotificationClicked {
			clickedIdx = i
		}
	}
	if clickedIdx < 0 {
		t.Fatalf("session click did not emit %q; events: %v", EventNotificationClicked, events)
	}
	payload, ok := events[clickedIdx].Data[0].(notificationClickedPayload)
	if !ok {
		t.Fatalf("notification_clicked payload type = %T, want notificationClickedPayload", events[clickedIdx].Data[0])
	}
	if payload.SessionID != "s-tray" || payload.ProjectID != "p-tray" {
		t.Errorf("notification_clicked routing = %q/%q, want s-tray/p-tray", payload.SessionID, payload.ProjectID)
	}

	hooks.OnExit()
	mu.Lock()
	if quitCalls != 1 || showCalls != 2 {
		mu.Unlock()
		t.Fatalf("Exit: quitCalls=%d showCalls=%d, want 1/2", quitCalls, showCalls)
	}
	mu.Unlock()

	app.stopTray()
}

// TestInitTrayRuntime_FlagOffMountsNothing: the default-off flag leaves
// the controller hidden — the reconcile call still fires regardless of
// the flag (the seam contract; the method itself is a vestigial no-op on
// every platform — see the trayController doc).
func TestInitTrayRuntime_FlagOffMountsNothing(t *testing.T) {
	app, _ := newTrayFixture(t)
	ctl := &fakeTrayController{alive: true}
	app.trayController = ctl

	app.initTrayRuntime(nil, app.logger)

	if ctl.shows() != 0 || ctl.applyCount() != 0 {
		t.Errorf("flag-off startup touched the tray: shows=%d applies=%d", ctl.shows(), ctl.applyCount())
	}
	if ctl.reconciles() != 1 {
		t.Errorf("flag-off startup skipped the reconciliation: %d", ctl.reconciles())
	}
	app.stopTray()
	if ctl.destroys() != 1 {
		t.Errorf("stopTray destroyed %d time(s), want 1 (shutdown removes the native object)", ctl.destroys())
	}
}

// TestInitTrayRuntime_NoControllerIsInert: without InitTrayHost (every
// test fixture; production always calls it from main.go) the whole seam
// no-ops — no manager, no observer, no panic.
func TestInitTrayRuntime_NoControllerIsInert(t *testing.T) {
	app, _ := newTrayFixture(t)
	app.minimizeToTray.Store(true)

	app.initTrayRuntime(nil, app.logger)

	if app.trayMgr.Load() != nil {
		t.Error("initTrayRuntime built a manager without a controller")
	}
	if app.trayEventObserver.Load() != nil {
		t.Error("initTrayRuntime registered an observer without a controller")
	}
	// The emit funnel with no observer stays a plain emit (no panic).
	app.emit(backend.EventBatchEventName, nil)
}

// TestPendingHITLSessions_SweepsAllSevenMaps: the desktop HITL pending
// maps are the tray's pending source — one entry in each of the seven maps
// must land in the swept set; unrelated ids never appear.
func TestPendingHITLSessions_SweepsAllSevenMaps(t *testing.T) {
	app := NewApp()
	app.pendingConfirmations.Store("c1", &pendingConfirmData{sessionID: "s-confirm"})
	app.pendingAskUser.Store("a1", &pendingAskUserEntry{sessionID: "s-ask"})
	app.pendingMCPInput.Store("m1", &pendingMCPInputEntry{sessionID: "s-mcp"})
	app.pendingStepLimit.Store("l1", &pendingStepLimitEntry{sessionID: "s-limit"})
	app.pendingPlanApprovals.Store("p1", &pendingPlanApprovalEntry{sessionID: "s-plan"})
	app.pendingGoalProposals.Store("g1", &pendingGoalProposalEntry{sessionID: "s-goal"})
	app.pendingGoalSuggestions.Store("gs1", &pendingGoalSuggestionEntry{sessionID: "s-suggest"})

	got := app.pendingHITLSessions()
	want := []string{"s-confirm", "s-ask", "s-mcp", "s-limit", "s-plan", "s-goal", "s-suggest"}
	if len(got) != len(want) {
		t.Fatalf("sweep found %d pending session(s) (%v), want %d", len(got), got, len(want))
	}
	for _, id := range want {
		if !got[id] {
			t.Errorf("session %q missing from the sweep", id)
		}
	}
}

// TestPendingHITLSessions_EmptyMapsSweepEmpty: no pending prompts anywhere
// yields an empty (non-nil) set.
func TestPendingHITLSessions_EmptyMapsSweepEmpty(t *testing.T) {
	app := NewApp()
	got := app.pendingHITLSessions()
	if got == nil || len(got) != 0 {
		t.Errorf("empty sweep = %v, want an empty non-nil set", got)
	}
}

// TestInitTrayHost_OneShotGuard: InitTrayHost rides the Wails binding
// surface (the generator exports every App method — frontend/wailsjs),
// so a stray repeat call must be a no-op — a second constructor run
// would execute off the main OS thread (breaking the library backend's
// pre-Run contract) and orphan the first controller. The
// newTrayControllerFn seam keeps the guard testable without the native
// tray.
func TestInitTrayHost_OneShotGuard(t *testing.T) {
	calls := 0
	prev := newTrayControllerFn
	newTrayControllerFn = func(*slog.Logger) trayController {
		calls++
		return &fakeTrayController{alive: true}
	}
	t.Cleanup(func() { newTrayControllerFn = prev })

	app := NewApp()
	app.logger = testLoggerForPhases()
	app.InitTrayHost()
	app.InitTrayHost()

	if calls != 1 {
		t.Fatalf("the tray constructor ran %d time(s), want exactly 1 (the repeat call is a no-op)", calls)
	}
	if app.trayController == nil {
		t.Fatal("the first call must publish the controller")
	}
}

// TestSystrayController_MountProbeFailsClosed: the per-mount host-liveness
// check gates the mounted flag the close guard trusts before hiding the
// window — a failing probe (Linux without an org.kde.StatusNotifierWatcher
// owner: stock GNOME without the AppIndicator extension, a bare WM) must
// fail the mount closed. The trayMountProbeFn seam keeps this testable on
// every platform without a native tray (the probe error precedes the
// native Show, which this fixture cannot perform).
func TestSystrayController_MountProbeFailsClosed(t *testing.T) {
	prev := trayMountProbeFn
	trayMountProbeFn = func() error { return errors.New("no status notifier watcher") }
	t.Cleanup(func() { trayMountProbeFn = prev })

	c := &systrayController{}
	if err := c.Mount(); err == nil {
		t.Fatal("a failing host-liveness probe must fail the mount (fail-closed)")
	}
}
