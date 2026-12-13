package desktop

import (
	"context"
	"errors"
	"time"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core/updater"
)

// EventAppExitRequested is the global event emitted when a quit attempt is
// intercepted because sessions have live work; the frontend answers through
// the ConfirmExit RPC (no response event — the decision must reach the
// process owning the exit-confirmed flag).
// See specs/contracts/event-catalog.md (app:exit_requested).
const EventAppExitRequested = "app:exit_requested"

// exitGuardPayload is the payload of app:exit_requested; snake_case keys,
// mirroring the other backend → frontend payloads.
type exitGuardPayload struct {
	Sessions []session.ActiveSessionInfo `json:"sessions"`
	// UpdatePending: the intercepted quit was issued by ApplyUpdate (a
	// self-update restart in progress), so the modal presents restart context.
	UpdatePending bool `json:"update_pending"`
}

// updateQuitSlack covers the staged updater's 500ms PID poll granularity plus
// minor scheduling delay.
const updateQuitSlack = 10 * time.Second

// markUpdateQuit records that the updater-driven quit was issued. Time-based
// on purpose: a cancelled interception self-expires once the staged updater
// gives up waiting, so a much later quit is never presented as an update
// restart. See specs/contracts/desktop-frontend.md (Close guard).
func (a *App) markUpdateQuit() {
	a.updateQuitAt.Store(time.Now())
}

// updateQuitPending reports whether an updater-driven quit is still within
// the staged updater's parent-wait window (plus slack); past it, a parent
// quit no longer completes the update and must not claim update context.
func (a *App) updateQuitPending() bool {
	v, ok := a.updateQuitAt.Load().(time.Time)
	if !ok || v.IsZero() {
		return false
	}
	return time.Since(v) <= updater.StagedUpdaterShutdownWait+updateQuitSlack
}

// ShouldPreventClose implements the Wails OnBeforeClose hook: every quit path
// (close button, Cmd+Q / OS quit, runtime.Quit) funnels through it, so this
// one hook guards the whole quit surface — including the confirmed-quit
// re-entry, allowed through by the a.exitConfirmed flag, and the webview-GPU
// watchdog's post-relaunch quit (the sessions it would protect are
// auto-resumed in the relaunched instance, and the dialog would render into
// the grey webview being replaced). An intercepted attempt tears nothing
// down: it emits app:exit_requested (with the active-session list) and
// returns prevent=true; "quit anyway" calls ConfirmExit, so the regular
// Shutdown path still runs.
// With minimize_to_tray on and the tray live, a close gesture without an
// explicit quit intent never reaches the guard: it hides the window instead
// (hideToTrayOnClose) — the tray IS the window's resting place, and the
// sessions keep running under the tray icon.
// See specs/contracts/desktop-frontend.md (Close guard).
func (a *App) ShouldPreventClose(_ context.Context) bool {
	// Geometry must be snapshotted while the window is alive — this hook runs
	// on every quit path before Wails destroys it (see captureWindowGeometry);
	// on every pass, so a resize made under the open modal is still reflected.
	// A hide-to-tray pass is no exception: the geometry must survive the hide
	// the same way it survives an interception.
	a.captureWindowGeometry()

	if a.exitConfirmed.Load() {
		return false
	}

	if a.hideToTrayOnClose() {
		a.log().Info("close hidden to tray: minimize_to_tray on and the tray is live")
		a.hideWindow()
		return true
	}

	active := a.lookupActiveSessions()
	if len(active) == 0 {
		return false
	}

	a.log().Info("quit intercepted: sessions have live work", "count", len(active))

	// The confirmation modal lives in the webview: reveal the window before
	// delivering the request (a.emit tolerates a nil ctx by dropping the
	// event, but that window cannot have active sessions).
	if a.wailsCtx() != nil {
		a.showWindow(a.wailsCtx())
	}
	// The emit rides a goroutine: this hook runs on the AppKit main thread
	// (every quit gesture funnels through the window/NSApp delegates), and a
	// runtime entry from that thread double-releases ExecJS's script
	// NSString on wails v2.16 (wails#6214). The modal render is async in the
	// webview anyway, so the hop changes no consumer.
	go a.emit(EventAppExitRequested, exitGuardPayload{
		Sessions:      active,
		UpdatePending: a.updateQuitPending(),
	})
	return true
}

// hideToTrayOnClose decides whether THIS close pass is the minimize-to-tray
// hide gesture: the minimize_to_tray setting on, the tray icon actually live
// (mounted — a host unavailable at mount time leaves the manager unmounted
// and the guard's today-behavior intact), and no explicit quit intent on the
// pass. The intent markers: exitConfirmed (already handled above — the
// webview-GPU fallback and ConfirmExit arm it), the updater's updateQuitAt
// (that quit must complete a self-update restart), and the tray Exit
// one-shot (consumed here).
//
// OS-level quits (Cmd+Q, dock Quit) cannot be told apart from the window
// close button inside OnBeforeClose: the tray spike verified all five quit
// gestures (close button, performClose, Cmd+Q, [NSApp terminate:],
// runtime.Quit) funnel into this one hook with no distinguishing marker —
// so they take the documented fallback and hide too. While minimize_to_tray
// is on, the tray's Exit item is the quit surface, and any tray click (or
// the second-instance relay) reveals the hidden window again. No live Wails
// context: not a hide pass (nothing to hide, and no tray can be mounted
// without one).
func (a *App) hideToTrayOnClose() bool {
	if !a.minimizeToTray.Load() || a.wailsCtx() == nil {
		return false
	}
	if a.trayExitIntent.Swap(false) || a.updateQuitPending() {
		return false
	}
	mgr := a.trayMgr.Load()
	return mgr != nil && mgr.isMounted()
}

// hideWindow conceals the main window — the minimize-to-tray close outcome:
// plain WindowHide, no confirmation modal, no app:exit_requested, no quit
// (the guard returns prevent=true right after). Every reveal path — the
// tray's Open item and session rows, the second-instance relay, the
// notification clicks — goes through showWindow. On darwin the dock tile
// drops with the window (after it: the Accessory flip strips the menu bar,
// which must not happen while the window is still on screen) and every
// reveal restores it — see specs/domains/tray.md (dock tile).
func (a *App) hideWindow() {
	ctx := a.wailsCtx()
	if a.windowHideFn != nil {
		a.windowHideFn(ctx)
		a.hideDockIcon()
		return
	}
	wailsRuntime.WindowHide(ctx)
	a.hideDockIcon()
}

// lookupActiveSessions returns the sessions with live background work for the
// close guard. Tests inject a.activeSessionsFn; production reads the backend
// application. Before Startup wires the application there is nothing to lose
// — and preventing close then would strand the user with no dialog to answer.
func (a *App) lookupActiveSessions() []session.ActiveSessionInfo {
	if a.activeSessionsFn != nil {
		return a.activeSessionsFn()
	}
	app := a.application()
	if app == nil {
		return nil
	}
	return app.Manager().ActiveSessions()
}

// ConfirmExit is the frontend-callable counterpart to an intercepted quit: it
// arms the exit-confirmed bypass and triggers a graceful Wails quit, which
// re-enters OnBeforeClose (allowed through by the flag) and runs the normal
// Shutdown sequence. See specs/contracts/desktop-frontend.md (ConfirmExit).
func (a *App) ConfirmExit() error {
	if a.wailsCtx() == nil {
		return errors.New("ConfirmExit: application context is not initialized")
	}
	a.exitConfirmed.Store(true)
	a.log().Info("quit confirmed by user despite active sessions")
	if a.quitFn != nil {
		a.quitFn(a.wailsCtx())
		return nil
	}
	wailsRuntime.Quit(a.wailsCtx())
	return nil
}
