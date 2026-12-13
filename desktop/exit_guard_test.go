package desktop

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core/updater"
)

// exitGuardFixture wires an App with the close-guard test hooks: a captured
// event sink (a.wailsEmit), an injectable active-session list, and a captured
// quit call (a.quitFn). Production paths (wailsRuntime calls) stay untouched
// because the hooks take precedence. The event records are mutex-guarded and
// signalled on a channel: the guard's modal emit rides a goroutine (the
// wails#6214 hop), so assertions wait through waitForEmitted and read
// through the snapshot helpers.
type exitGuardFixture struct {
	app       *App
	active    []session.ActiveSessionInfo
	mu        sync.Mutex
	emitted   []string
	payloads  []exitGuardPayload
	emitCh    chan struct{}
	quitCalls int
	// hideCalls counts windowHideFn invocations (the minimize-to-tray close
	// branch); zero unless a tray fixture armed it.
	hideCalls int
	// dockHides counts dockIconHideFn invocations — every hide-to-tray pass
	// drops the dock tile with the window.
	dockHides int
}

func newExitGuardFixture(active []session.ActiveSessionInfo) *exitGuardFixture {
	f := &exitGuardFixture{
		active: active,
		emitCh: make(chan struct{}, 16),
	}
	f.app = NewApp()
	// A non-nil ctx stands in for the Wails context bound in Startup; the
	// guard's wailsRuntime calls are bypassed by the hooks below.
	f.app.ctx = context.Background()
	f.app.activeSessionsFn = func() []session.ActiveSessionInfo { return f.active }
	f.app.quitFn = func(context.Context) { f.quitCalls++ }
	f.app.windowShowFn = func(context.Context) {}
	f.app.dockIconRestoreFn = func() {}
	// Geometry seams for captureWindowGeometry (the close guard snapshots
	// the live window geometry on every pass now): the real wailsRuntime
	// calls fatal on a context no live runtime owns.
	f.app.windowGetSizeFn = func(context.Context) (int, int) { return 1400, 900 }
	f.app.windowIsMaximisedFn = func(context.Context) bool { return false }
	f.app.wailsEmit = func(eventName string, optionalData ...any) {
		f.mu.Lock()
		f.emitted = append(f.emitted, eventName)
		if len(optionalData) > 0 {
			if p, ok := optionalData[0].(exitGuardPayload); ok {
				f.payloads = append(f.payloads, p)
			}
		}
		f.mu.Unlock()
		f.emitCh <- struct{}{}
	}
	return f
}

// waitForEmitted blocks until n events are recorded — a bounded watchdog, so
// a lost event fails the test instead of hanging it. Needed because the
// guard's modal emit is hopped onto a goroutine (wails#6214).
func (f *exitGuardFixture) waitForEmitted(t *testing.T, n int) {
	t.Helper()
	for len(f.emittedSnapshot()) < n {
		select {
		case <-f.emitCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected %d emitted event(s), got %v", n, f.emittedSnapshot())
		}
	}
}

// emittedSnapshot copies the recorded event names under the guard mutex.
func (f *exitGuardFixture) emittedSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.emitted...)
}

// payloadsSnapshot copies the recorded modal payloads under the guard mutex.
func (f *exitGuardFixture) payloadsSnapshot() []exitGuardPayload {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]exitGuardPayload(nil), f.payloads...)
}

// TestShouldPreventClose_NoActiveSessions verifies the guard stays
// transparent when no session has live work — the common quit must not be
// interrupted, and no event may be emitted.
func TestShouldPreventClose_NoActiveSessions(t *testing.T) {
	f := newExitGuardFixture(nil)

	if f.app.ShouldPreventClose(context.Background()) {
		t.Error("expected close to be allowed with no active sessions")
	}
	if len(f.emitted) != 0 {
		t.Errorf("expected no events, got %v", f.emitted)
	}
}

// TestShouldPreventClose_ActiveSessions verifies the interception path: the
// hook prevents the close and emits exactly one app:exit_requested carrying
// the active-session list. windowShowFn is a no-op stand-in for the real
// WindowShow (which requires a live Wails runtime).
func TestShouldPreventClose_ActiveSessions(t *testing.T) {
	f := newExitGuardFixture([]session.ActiveSessionInfo{
		{ID: "sess-1", Name: "Refactor"},
	})

	if !f.app.ShouldPreventClose(context.Background()) {
		t.Error("expected close to be prevented with an active session")
	}
	f.waitForEmitted(t, 1)
	emitted := f.emittedSnapshot()
	if len(emitted) != 1 || emitted[0] != EventAppExitRequested {
		t.Fatalf("expected one %s event, got %v", EventAppExitRequested, emitted)
	}
	payloads := f.payloadsSnapshot()
	if len(payloads) != 1 || len(payloads[0].Sessions) != 1 {
		t.Fatalf("expected the active-session list in the payload, got %+v", payloads)
	}
	if got := payloads[0].Sessions[0]; got.ID != "sess-1" || got.Name != "Refactor" {
		t.Errorf("payload session mismatch: %+v", got)
	}

	// A repeated quit attempt while the dialog is unanswered must intercept
	// again and re-emit, so the frontend can (re)show the modal.
	if !f.app.ShouldPreventClose(context.Background()) {
		t.Error("expected repeated close attempt to be prevented again")
	}
	f.waitForEmitted(t, 2)
	if got := len(f.emittedSnapshot()); got != 2 {
		t.Errorf("expected the request to be re-emitted, got %d events", got)
	}
}

// TestShouldPreventClose_ExitConfirmedBypass verifies the confirmed-quit
// bypass: after ConfirmExit arms the flag, the hook must let the (re-entered)
// quit through without emitting anything.
func TestShouldPreventClose_ExitConfirmedBypass(t *testing.T) {
	f := newExitGuardFixture([]session.ActiveSessionInfo{{ID: "sess-1"}})

	if !f.app.ShouldPreventClose(context.Background()) {
		t.Fatal("expected the initial quit to be intercepted")
	}
	f.waitForEmitted(t, 1)
	if err := f.app.ConfirmExit(); err != nil {
		t.Fatalf("ConfirmExit failed: %v", err)
	}
	if f.quitCalls != 1 {
		t.Errorf("expected exactly one quit call, got %d", f.quitCalls)
	}
	if f.app.ShouldPreventClose(context.Background()) {
		t.Error("expected the confirmed quit to be allowed through")
	}
	if got := len(f.emittedSnapshot()); got != 1 {
		t.Errorf("expected no additional events after confirmation, got %v", f.emittedSnapshot())
	}
}

// TestConfirmExit_NoContext verifies the early-startup failure path: without
// a Wails context there is nothing to quit, and the method must return an
// error instead of arming the bypass flag.
func TestConfirmExit_NoContext(t *testing.T) {
	app := NewApp()
	app.quitFn = func(context.Context) {}

	if err := app.ConfirmExit(); err == nil {
		t.Error("expected an error when the application context is not initialized")
	}
	if app.exitConfirmed.Load() {
		t.Error("the bypass flag must not be armed on failure")
	}
}

// TestShouldPreventClose_UpdatePendingContext verifies the update context in
// the payload: an updater-driven quit (quitApp armed in startup.go) reports
// update_pending=true, a plain quit reports false. The user-facing contract:
// only a quit that still belongs to a live staged updater may be presented as
// a restart.
func TestShouldPreventClose_UpdatePendingContext(t *testing.T) {
	active := []session.ActiveSessionInfo{{ID: "sess-1"}}

	// Plain quit: never armed → no update context.
	f := newExitGuardFixture(active)
	f.app.ShouldPreventClose(context.Background())
	f.waitForEmitted(t, 1)
	if f.payloadsSnapshot()[0].UpdatePending {
		t.Error("a plain quit must not carry update_pending=true")
	}

	// Updater-driven quit: armed just before the quit → update context.
	f2 := newExitGuardFixture(active)
	f2.app.markUpdateQuit()
	f2.app.ShouldPreventClose(context.Background())
	f2.waitForEmitted(t, 1)
	if !f2.payloadsSnapshot()[0].UpdatePending {
		t.Error("a freshly armed update quit must carry update_pending=true")
	}

	// Cancelled long ago: the staged updater's wait window has lapsed, so a
	// quit no longer completes the update and must not claim restart context.
	f3 := newExitGuardFixture(active)
	f3.app.updateQuitAt.Store(time.Now().Add(-(updater.StagedUpdaterShutdownWait + updateQuitSlack + time.Second)))
	f3.app.ShouldPreventClose(context.Background())
	f3.waitForEmitted(t, 1)
	if f3.payloadsSnapshot()[0].UpdatePending {
		t.Error("an expired update-quit marker must not carry update_pending=true")
	}
}

// TestShouldPreventClose_PayloadCarriesHungFlag verifies that a session the
// backend flagged as hung (a stop request that went unanswered) is
// forwarded to the modal, so "quit anyway" is an informed choice. The guard
// copies ActiveSessionInfo verbatim; this pins that the hung field survives.
func TestShouldPreventClose_PayloadCarriesHungFlag(t *testing.T) {
	f := newExitGuardFixture([]session.ActiveSessionInfo{
		{ID: "sess-1", Name: "Stuck", Hung: true},
	})

	if !f.app.ShouldPreventClose(context.Background()) {
		t.Fatal("expected close to be prevented with an active session")
	}
	f.waitForEmitted(t, 1)
	payloads := f.payloadsSnapshot()
	if len(payloads) != 1 || len(payloads[0].Sessions) != 1 {
		t.Fatalf("expected one session in the payload, got %+v", payloads)
	}
	if !payloads[0].Sessions[0].Hung {
		t.Errorf("expected the hung flag to reach the modal payload, got %+v", payloads[0].Sessions[0])
	}
}

// ── Minimize to tray (the hide-to-tray close branch) ─────────────────────

// newExitGuardTrayFixture extends the close-guard fixture with the
// minimize-to-tray state: the live mirror armed, a tray manager over a fake
// controller stored on a.trayMgr exactly as initTrayRuntime stores it, and
// the windowHideFn seam recording hides. mounted is set directly (same
// package, no concurrency in the fixture) instead of driving setEnabled —
// a real setEnabled(true) would start the safety-poll goroutine, which the
// close-guard tests have no need to carry; mounted=false models the
// host-unavailable shape (mount attempted, never succeeded).
func newExitGuardTrayFixture(active []session.ActiveSessionInfo, mounted bool) *exitGuardFixture {
	f := newExitGuardFixture(active)
	f.app.minimizeToTray.Store(true)
	mgr := newTrayManager(trayDeps{}, &fakeTrayController{alive: true})
	mgr.mounted = mounted
	f.app.trayMgr.Store(mgr)
	f.app.windowHideFn = func(context.Context) { f.hideCalls++ }
	f.app.dockIconHideFn = func() { f.dockHides++ }
	return f
}

// TestShouldPreventClose_MinimizeToTrayHidesWindow is the acceptance core:
// flag on + live tray, a window close without explicit quit intent hides
// the window (WindowHide), prevents the close, emits nothing and quits
// nothing — regardless of active sessions (the minimize semantic: closing
// the window is not quitting the app; the work keeps running under the
// tray icon). The geometry snapshot is still taken — the hide pass is a
// full close-guard pass for the capture contract.
func TestShouldPreventClose_MinimizeToTrayHidesWindow(t *testing.T) {
	for _, active := range [][]session.ActiveSessionInfo{
		nil,
		{{ID: "sess-1", Name: "Running"}},
	} {
		f := newExitGuardTrayFixture(active, true)

		if !f.app.ShouldPreventClose(context.Background()) {
			t.Fatal("expected the close to be prevented (window hidden to tray)")
		}
		if f.hideCalls != 1 {
			t.Errorf("expected exactly one WindowHide, got %d", f.hideCalls)
		}
		if f.dockHides != 1 {
			t.Errorf("the dock tile must drop with the hide, got %d", f.dockHides)
		}
		if len(f.emittedSnapshot()) != 0 {
			t.Errorf("expected no app:exit_requested on a hide pass, got %v", f.emittedSnapshot())
		}
		if f.quitCalls != 0 {
			t.Errorf("expected no quit on a hide pass, got %d", f.quitCalls)
		}
		if snap := f.app.windowGeomCache.Load(); snap == nil {
			t.Error("the geometry snapshot must be taken on the hide pass too")
		}

		// A repeated close hides again — the modal must never appear for a
		// plain close while the tray is live.
		if !f.app.ShouldPreventClose(context.Background()) {
			t.Fatal("expected a repeated close to be prevented (hidden again)")
		}
		if f.hideCalls != 2 {
			t.Errorf("repeated close: %d hides, want 2", f.hideCalls)
		}
		if f.dockHides != 2 {
			t.Errorf("repeated close: %d dock hides, want 2", f.dockHides)
		}
		if len(f.emittedSnapshot()) != 0 {
			t.Errorf("repeated close must stay modal-free, got %v", f.emittedSnapshot())
		}
	}
}

// TestShouldPreventClose_TrayNotLiveFallsBackToGuard pins the setting-on
// but tray-not-live shape (the host was unavailable at mount time: the
// manager is stored, the icon never mounted): the guard behaves exactly as
// today — the modal on live work, a quiet close allowed through — and the
// window is never hidden (there would be no tray to restore it from).
func TestShouldPreventClose_TrayNotLiveFallsBackToGuard(t *testing.T) {
	f := newExitGuardTrayFixture([]session.ActiveSessionInfo{{ID: "sess-1"}}, false)

	if !f.app.ShouldPreventClose(context.Background()) {
		t.Fatal("expected today's interception (modal) when the tray is not live")
	}
	f.waitForEmitted(t, 1)
	if emitted := f.emittedSnapshot(); len(emitted) != 1 || emitted[0] != EventAppExitRequested {
		t.Fatalf("expected one %s event, got %v", EventAppExitRequested, emitted)
	}
	if f.hideCalls != 0 {
		t.Errorf("the window must not hide without a live tray, got %d hides", f.hideCalls)
	}

	quiet := newExitGuardTrayFixture(nil, false)
	if quiet.app.ShouldPreventClose(context.Background()) {
		t.Error("expected a quiet close to be allowed through when the tray is not live")
	}
	if quiet.hideCalls != 0 {
		t.Errorf("a quiet close must not hide, got %d hides", quiet.hideCalls)
	}
}

// TestShouldPreventClose_TrayExitIntentBypassesHide: the tray menu's Exit
// is an explicit quit — the marker trayQuit arms keeps it on the guard's
// normal path even with the flag on and the tray live. With live work the
// quit is intercepted with the confirmation modal (today's path, never the
// hide); without it, allowed straight through so the app really quits. The
// marker is one-shot: consumed by the pass it belongs to, the next plain
// window close is a fresh gesture and hides again.
func TestShouldPreventClose_TrayExitIntentBypassesHide(t *testing.T) {
	// No live work: the explicit quit is allowed straight through.
	f := newExitGuardTrayFixture(nil, true)
	f.app.trayQuit()
	if f.quitCalls != 1 {
		t.Fatalf("trayQuit must drive the quit seam, got %d calls", f.quitCalls)
	}
	if !f.app.trayExitIntent.Load() {
		t.Fatal("trayQuit must arm the explicit-quit marker before the quit")
	}
	if f.app.ShouldPreventClose(context.Background()) {
		t.Error("expected the tray-Exit quit (no active sessions) to be allowed through")
	}
	if f.hideCalls != 0 {
		t.Errorf("an explicit quit must never hide, got %d hides", f.hideCalls)
	}
	if len(f.emittedSnapshot()) != 0 {
		t.Errorf("no modal event expected on an allowed quit, got %v", f.emittedSnapshot())
	}

	// With live work: intercepted with the confirmation modal — the guard's
	// today path, not the hide.
	f2 := newExitGuardTrayFixture([]session.ActiveSessionInfo{{ID: "sess-1"}}, true)
	f2.app.trayExitIntent.Store(true)
	if !f2.app.ShouldPreventClose(context.Background()) {
		t.Fatal("expected the tray-Exit quit to be intercepted (modal), not hidden")
	}
	if f2.hideCalls != 0 {
		t.Errorf("the tray-Exit interception must not hide, got %d hides", f2.hideCalls)
	}
	f2.waitForEmitted(t, 1)
	if emitted := f2.emittedSnapshot(); len(emitted) != 1 || emitted[0] != EventAppExitRequested {
		t.Fatalf("expected the confirmation modal event, got %v", emitted)
	}

	// One-shot: the marker is consumed by the pass it belonged to — the
	// next plain window close hides again instead of re-opening the modal.
	if !f2.app.ShouldPreventClose(context.Background()) {
		t.Fatal("expected a fresh close gesture to be prevented (hidden to tray)")
	}
	if f2.hideCalls != 1 {
		t.Errorf("the consumed marker must let the next close hide, got %d hides", f2.hideCalls)
	}
}

// TestShouldPreventClose_UpdateQuitBypassesHide: the updater-driven quit
// (markUpdateQuit, armed by ApplyUpdate's quitApp before runtime.Quit) is
// an explicit quit — with the flag on and the tray live it must not hide,
// because the self-update restart has to complete. With live work the modal
// carries the update context (today's behavior); without it the quit is
// allowed through.
func TestShouldPreventClose_UpdateQuitBypassesHide(t *testing.T) {
	f := newExitGuardTrayFixture([]session.ActiveSessionInfo{{ID: "sess-1"}}, true)
	f.app.markUpdateQuit()
	if !f.app.ShouldPreventClose(context.Background()) {
		t.Fatal("expected the update quit to be intercepted (modal), not hidden")
	}
	f.waitForEmitted(t, 1)
	if payloads := f.payloadsSnapshot(); len(payloads) != 1 || !payloads[0].UpdatePending {
		t.Fatalf("expected the update context in the payload, got %+v", payloads)
	}
	if f.hideCalls != 0 {
		t.Errorf("an update quit must never hide, got %d hides", f.hideCalls)
	}

	f2 := newExitGuardTrayFixture(nil, true)
	f2.app.markUpdateQuit()
	if f2.app.ShouldPreventClose(context.Background()) {
		t.Error("expected the quiet update quit to be allowed through (the restart completes)")
	}
	if f2.hideCalls != 0 {
		t.Errorf("a quiet update quit must not hide, got %d hides", f2.hideCalls)
	}
}

// TestShouldPreventClose_ExitConfirmedBypassWithTrayLive: the confirmed
// bypass (ConfirmExit — and the GPU fallback, which arms the same flag)
// stays the strongest pass-through: allowed even while the hide branch is
// otherwise armed. Reachable in production through the tray-Exit modal's
// "quit anyway".
func TestShouldPreventClose_ExitConfirmedBypassWithTrayLive(t *testing.T) {
	f := newExitGuardTrayFixture([]session.ActiveSessionInfo{{ID: "sess-1"}}, true)

	if !f.app.ShouldPreventClose(context.Background()) {
		t.Fatal("expected the initial close to be hidden to tray (prevented)")
	}
	if err := f.app.ConfirmExit(); err != nil {
		t.Fatalf("ConfirmExit failed: %v", err)
	}
	if f.quitCalls != 1 {
		t.Fatalf("expected exactly one quit call, got %d", f.quitCalls)
	}
	if f.app.ShouldPreventClose(context.Background()) {
		t.Error("expected the confirmed quit to be allowed through despite the live tray")
	}
	if f.hideCalls != 1 {
		t.Errorf("expected only the initial hide, got %d", f.hideCalls)
	}
	if len(f.emitted) != 0 {
		t.Errorf("expected no events in the hide-then-confirm flow, got %v", f.emitted)
	}
}

// TestTrayQuit_NoContextDoesNotArm pins the early-startup path: a tray Exit
// click before the Wails context exists is ignored with a Warn and must not
// arm the intent marker — a stale marker would suppress one later hide
// pass.
func TestTrayQuit_NoContextDoesNotArm(t *testing.T) {
	app := NewApp()
	app.quitFn = func(context.Context) {}
	log, buf := captureLogger()
	app.logger = log

	app.trayQuit()

	if app.trayExitIntent.Load() {
		t.Error("an ignored (context-less) tray Exit must not arm the intent marker")
	}
	if out := buf.String(); !strings.Contains(out, "tray Exit clicked before the Wails context exists") {
		t.Fatalf("the ignored click must be logged as a Warn, got: %s", out)
	}
}
