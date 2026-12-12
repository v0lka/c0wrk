package desktop

import (
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/gogpu/systray"
	"github.com/google/uuid"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
)

// System tray: the native menu-bar icon with live-session state, mounted
// while the minimize_to_tray flag is on (desktop/tray_settings seam,
// backend/frontend_api_tray.go). The tray LIBRARY (gogpu/systray) is
// isolated behind the trayController interface so the whole lifecycle —
// flag flips, refresh debounce, safety poll, click routing — is unit-testable
// with a fake controller and no native tray (the library itself is pure-Go
// FFI, but its darwin calls must run on the AppKit main thread and would
// crash a test binary). Spec: specs/domains/tray.md (step 7 of the tray
// roadmap); the creation-timing and menu-rebuild recipes come from the
// step-1 tray spike (temp/tray-harness, ADR-NOTES.md).
//
// Lifecycle shape (spike-proven):
//   - the native tray object is created ONCE, before wails.Run on the main
//     OS thread (creating it later leaves a collapsed status item on
//     darwin); mount/unmount is Show()/Hide(), never Remove() — removing
//     the only tray stops the AppKit loop while the app is live;
//   - every post-launch mutation goes through trayOnMain (dispatch to the
//     AppKit main thread; inline on Linux/Windows);
//   - Remove() runs only at shutdown (App.Shutdown → stopTray).

// Tray timing knobs: the event-tap refresh debounce (~500 ms collapses a
// streaming burst into one menu rebuild) and the safety poll (60 s backstop
// for any event the tap could miss — a dropped batch, a session renamed
// outside the funnel).
const (
	trayDebounceDelay = 500 * time.Millisecond
	traySafetyPoll    = 60 * time.Second
)

// trayErrorCode is the runtime_error toast code for a tray host that is
// unavailable at mount time (headless Linux, a degenerate darwin session).
const trayErrorCode = "tray_unavailable"

// trayTooltip is the tray icon's hover text, seeded by the constructor and
// RE-seeded by Mount: gogpu's Show restores the icon, menu and click wiring
// of a re-created status item but NOT its tooltip, so a Hide→Show cycle
// would silently drop it without the re-seed.
const trayTooltip = "c0wrk"

// trayMenuHooks routes the controller's menu clicks back into the app.
// The controller stores the closures inside the native menu items; hooks
// arrive fresh with every Apply (the full menu rebuild re-binds them).
type trayMenuHooks struct {
	OnOpen    func()
	OnSession func(sessionID, projectID string)
	OnExit    func()
}

// trayController is the swappable seam over the tray library. Production
// uses the gogpu/systray implementation below; tests inject fakes. The
// manager owns every decision (flag state, refresh cadence, menu content);
// the controller only owns the native object.
type trayController interface {
	// Alive reports whether the native tray host accepted the controller.
	Alive() bool
	// HostErr describes why the host is unavailable; nil when Alive.
	HostErr() error
	// Mount reveals the tray icon. Idempotent.
	Mount() error
	// Unmount conceals the tray icon without destroying the native object,
	// so a later Mount is a plain Show. Idempotent.
	Unmount()
	// Apply swaps in the full menu (structural rebuild — the row set changes
	// with session state) and pushes the composed icon for the status dot.
	Apply(model trayMenuModel, dot trayDotStatus, hooks trayMenuHooks) error
	// ReconcileAfterLaunch runs once the Wails loop is pumping: on darwin it
	// restores the Regular activation policy (dock icon) the tray library's
	// pre-Run creation may have left as Accessory. No-op elsewhere.
	ReconcileAfterLaunch()
	// Destroy tears the native tray down. SHUTDOWN ONLY — removing the last
	// tray stops the AppKit run loop, killing the live app.
	Destroy()
}

// ── gogpu/systray controller (production) ───────────────────────────────

// trayPlatform selects the controller's icon strategy per OS — a package
// var (not a build tag) so any-platform tests exercise every branch, like
// showWindowPlatform. Production reads runtime.GOOS.
var trayPlatform = runtime.GOOS

// trayMountProbeFn is Mount's per-attempt host-liveness seam — a package
// var (same rationale as trayPlatform) so any-platform tests exercise the
// fail-closed branch without a native tray. Production resolves to the
// platform default (tray_darwin.go / tray_other.go).
var trayMountProbeFn = trayMountProbe

// newTrayControllerFn is InitTrayHost's constructor seam — a package var so
// the one-shot guard is testable without touching the native tray (which
// the tests must never construct). Production: newSystrayController.
var newTrayControllerFn = newSystrayController

// newSystrayController builds the production controller. MUST run on the
// main OS thread BEFORE wails.Run (main.go → InitTrayHost): the darwin
// status item collapses when created after launch, and gogpu's creation
// legitimately performs the NSApplication finishLaunching dance there.
// The tray starts HIDDEN (the flag may be off); the manager's Mount is a
// plain Show. A host that is unavailable yields a not-alive placeholder —
// never an error, never a panic: the app must boot regardless.
func newSystrayController(log *slog.Logger) trayController {
	if log == nil {
		log = slog.Default()
	}
	if err := trayHostProbe(); err != nil {
		log.Warn("system tray host unavailable; tray will not mount", "error", err)
		return &failedTrayController{err: err}
	}
	t := systray.New()
	c := &systrayController{tray: t, log: log}
	// Seed tooltip, icon and a placeholder menu directly (we are on the
	// main thread, pre-Run): a later Mount→Show restores exactly this state
	// (Show re-creates the status item and re-attaches the stored icon and
	// menu), so the item never flashes empty.
	t.SetTooltip(trayTooltip)
	c.pushIcons(trayDotNone)
	c.tray.SetMenu(buildSystrayMenu(trayMenuModel{}, trayMenuHooks{}))
	c.tray.Hide()
	return c
}

// systrayController adapts gogpu/systray to trayController. All mutations
// after the constructor ride trayOnMain (AppKit main thread on darwin);
// none of them block the caller, so the manager can never deadlock against
// a click callback that is already running on the main thread.
type systrayController struct {
	tray *systray.SystemTray
	log  *slog.Logger
}

func (c *systrayController) Alive() bool    { return true }
func (c *systrayController) HostErr() error { return nil }

// Mount reveals the tray icon. gogpu's Show re-creates the status item and
// restores the icon, menu and click target stored by the constructor and
// the last Apply; already-visible is a no-op.
func (c *systrayController) Mount() error {
	// Per-mount host liveness — the construction probe's blind spot: on
	// Linux gogpu also swallows a failed SNI-watcher registration (the
	// icon silently never appears), so a connectable session bus is not
	// proof an icon will exist. The manager's mounted flag is what the
	// close guard trusts before hiding the window — a missing watcher
	// fails the mount closed (Warn + toast) instead of leaving the guard
	// trusting an icon the bar will never show.
	if err := trayMountProbeFn(); err != nil {
		return fmt.Errorf("system tray host unavailable: %w", err)
	}
	trayOnMain(func() {
		c.tray.Show()
		// Show re-creates the status item and restores the stored icon,
		// menu and click wiring — but gogpu leaves the tooltip behind; the
		// re-seed keeps the constructor's "restores exactly this state"
		// contract across a Hide→Show cycle.
		c.tray.SetTooltip(trayTooltip)
	})
	return nil
}

// Unmount conceals the icon (removeStatusItem). Idempotent, and never
// Remove(): removing the only tray sends [NSApp stop:] and kills the live
// Wails loop (tray spike).
func (c *systrayController) Unmount() {
	trayOnMain(func() { c.tray.Hide() })
}

// Apply rebuilds the whole menu (strategy C of the tray spike — the row set
// is structural state) and re-composes the icon with the status dot. The
// gogpu API swallows per-call errors, so Apply reports none; composition
// failures (an unknown variant — impossible with the constants) degrade to
// keeping the previous icon with a Warn.
func (c *systrayController) Apply(model trayMenuModel, dot trayDotStatus, hooks trayMenuHooks) error {
	menu := buildSystrayMenu(model, hooks)
	trayOnMain(func() {
		c.tray.SetMenu(menu)
		c.pushIcons(dot)
	})
	return nil
}

func (c *systrayController) ReconcileAfterLaunch() {
	trayOnMain(trayResetActivationPolicy)
}

func (c *systrayController) Destroy() {
	// Shutdown runs after the AppKit loop stops; the spike verified a clean
	// exit with Remove() here (the [NSApp stop:] it sends is harmless once
	// the loop is already ending).
	c.tray.Remove()
}

// pushIcons composes and pushes the icon set for the platform. Main-thread
// only on darwin — call from inside trayOnMain or the main-thread
// constructor.
//
// The icon strategy per platform (base glyphs from desktop/tray_icon.go):
//   - darwin: a NON-template icon (the status dot must keep its color; a
//     template image is rendered as a monochrome mask) whose dark/light
//     variant follows the menu bar's effective appearance, re-read on every
//     Apply — a mid-session theme flip heals on the next refresh (≤ the
//     60 s safety poll);
//   - Windows: the pair with auto-switching — SetIcon carries the
//     light-theme glyph (dark variant), SetDarkModeIcon the dark-theme one
//     (light variant); the OS flips them on WM_SETTINGCHANGE;
//   - Linux (SNI): best-effort single glyph — the light variant, which
//     reads on the dark panels the mainstream environments ship.
func (c *systrayController) pushIcons(dot trayDotStatus) {
	switch trayPlatform {
	case "darwin":
		variant := trayVariantDark
		if trayAppearanceDark() {
			variant = trayVariantLight
		}
		if png, err := composeTrayIconPNG(variant, dot); err != nil {
			c.log.Warn("composing tray icon failed; keeping the previous icon", "error", err)
		} else {
			c.tray.SetIcon(png)
		}
	case "windows":
		lightTheme, lerr := composeTrayIconPNG(trayVariantDark, dot)
		darkTheme, derr := composeTrayIconPNG(trayVariantLight, dot)
		if lerr != nil {
			c.log.Warn("composing tray icon (light theme) failed", "error", lerr)
		} else {
			c.tray.SetIcon(lightTheme)
		}
		if derr != nil {
			c.log.Warn("composing tray icon (dark theme) failed", "error", derr)
		} else {
			c.tray.SetDarkModeIcon(darkTheme)
		}
	default:
		if png, err := composeTrayIconPNG(trayVariantLight, dot); err != nil {
			c.log.Warn("composing tray icon failed; keeping the previous icon", "error", err)
		} else {
			c.tray.SetIcon(png)
		}
	}
}

// failedTrayController is the not-alive placeholder for an unavailable tray
// host: every mount attempt fails with the host error (the manager turns
// that into a Warn + runtime_error toast), everything else is a no-op, and
// Destroy is a no-op because no native object was ever created.
type failedTrayController struct {
	err error
}

func (f *failedTrayController) Alive() bool    { return false }
func (f *failedTrayController) HostErr() error { return f.err }
func (f *failedTrayController) Mount() error {
	return fmt.Errorf("system tray host unavailable: %w", f.err)
}
func (f *failedTrayController) Unmount()              {}
func (f *failedTrayController) ReconcileAfterLaunch() {}
func (f *failedTrayController) Destroy()              {}
func (f *failedTrayController) Apply(trayMenuModel, trayDotStatus, trayMenuHooks) error {
	return f.err
}

// buildSystrayMenu renders the platform-neutral model as a gogpu menu:
// [Open c0wrk] / separator / live session rows (or the disabled
// "No active sessions" placeholder) / separator / [Exit]. Nil hooks are
// tolerated (a click becomes a no-op) — the constructor's placeholder menu
// relies on it.
func buildSystrayMenu(model trayMenuModel, hooks trayMenuHooks) *systray.Menu {
	menu := systray.NewMenu()
	menu.Add(trayMenuOpenItemLabel, func() {
		if hooks.OnOpen != nil {
			hooks.OnOpen()
		}
	})
	menu.AddSeparator()
	if len(model.Rows) == 0 {
		empty := menu.Add(trayMenuEmptyLabel, nil)
		empty.SetDisabled(true)
	} else {
		for _, row := range model.Rows {
			menu.Add(row.Label, func() {
				if hooks.OnSession != nil {
					hooks.OnSession(row.SessionID, row.ProjectID)
				}
			})
		}
	}
	menu.AddSeparator()
	menu.Add(trayMenuExitItemLabel, func() {
		if hooks.OnExit != nil {
			hooks.OnExit()
		}
	})
	return menu
}

// ── Tray manager ────────────────────────────────────────────────────────

// trayDeps is the manager's injected surface: the data sources for the
// refresh and the actions for the clicks. Every field is nil-tolerant (a
// missing source contributes nothing; a missing action is a no-op) so the
// manager unit-tests with plain closures and the app wiring never panics
// on a partially initialized fixture.
type trayDeps struct {
	Log *slog.Logger
	// ListSessions is the cross-project DB snapshot (ListAllSessions).
	ListSessions func() []session.SessionInfo
	// ActiveSessions is the session manager's live-work set, keyed by
	// session id (running task or in-flight compaction).
	ActiveSessions func() map[string]bool
	// PendingSessions is the desktop HITL pending-map sweep, keyed by
	// session id (at least one unresolved prompt).
	PendingSessions func() map[string]bool
	// ProjectLabels resolves the project-id → display-name map in ONE
	// call per refresh (the menu model consults it per row): a "" or
	// missing entry renders the bare session name (CHAT/No Project,
	// unknown project, failure).
	ProjectLabels func() map[string]string
	// ShowWindow reveals and raises the main window (a.showWindow).
	ShowWindow func()
	// EmitNotificationClick emits notification_clicked with the session
	// routing payload — the SAME event the notification click path emits,
	// so the frontend navigates identically from either surface.
	EmitNotificationClick func(sessionID, projectID string)
	// Quit triggers the graceful Wails quit; it must funnel through the
	// exit guard (OnBeforeClose), NOT bypass it.
	Quit func()
	// EmitRuntimeError raises the user-visible runtime_error toast.
	EmitRuntimeError func(message string)
}

// trayManager owns the tray's decisions: the mounted flag state, the
// debounced event-tap refresh, the safety poll, and the click routing. It
// is deliberately dumb about the native side — everything goes through the
// trayController seam.
//
// Lock discipline: m.mu guards the mounted/closed flags, the debounce
// timer and the poll handles. NO controller call is ever made while
// holding m.mu: on darwin click callbacks run on the AppKit main thread and
// re-enter notifyEvent through the emit funnel, so a goroutine waiting on
// the main thread while holding m.mu would deadlock. Poll joins also
// happen outside the lock (the loop's refresh must be free to run).
// transitionMu serializes the WHOLE mount/unmount/shutdown transition —
// the state check, the controller calls and the flag writes as one
// critical section. The RPC hook runs synchronously on each Wails binding
// goroutine, so concurrent setEnabled calls could otherwise both pass the
// mounted check and double-mount, orphan the safety poll's handles, or
// Mount past a concurrent shutdown's Destroy. Nothing on the click path
// (notifyEvent, refresh, the hooks) ever takes it, so holding it across
// controller calls cannot deadlock.
type trayManager struct {
	deps trayDeps
	ctl  trayController

	// transitionMu is taken before m.mu, never the reverse — the only
	// ordering rule; see the lock discipline above.
	transitionMu sync.Mutex

	mu       sync.Mutex
	mounted  bool
	closed   bool
	debounce *time.Timer
	pollStop chan struct{}
	pollDone chan struct{}
}

// newTrayManager wires the manager over a controller. The manager starts
// unmounted; setEnabled drives the rest.
func newTrayManager(deps trayDeps, ctl trayController) *trayManager {
	return &trayManager{deps: deps, ctl: ctl}
}

// setEnabled applies the minimize_to_tray flag live. Mounting is silent on
// success; a mount failure (tray host unavailable) keeps the manager
// unmounted, logs a Warn and raises at most one runtime_error toast per
// attempt (best-effort — a missing EmitRuntimeError seam skips it, per the
// trayDeps nil-tolerance contract) — no panic, and the app keeps running.
// Idempotent: re-asserting the current state is a no-op, so the RPC hook
// can fire freely. The whole transition holds transitionMu: concurrent
// callers (Wails runs each binding call on its own goroutine) serialize,
// and the loser re-checks into a no-op instead of double-mounting.
func (m *trayManager) setEnabled(enabled bool) {
	m.transitionMu.Lock()
	defer m.transitionMu.Unlock()

	m.mu.Lock()
	if m.closed || enabled == m.mounted {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	if !enabled {
		m.ctl.Unmount()
		m.stopPollLoop()
		m.mu.Lock()
		m.mounted = false
		// An event inside the debounce window when the flag flipped leaves
		// the timer armed — stop it so the unmounted tray really does no
		// further background work (the SafetyPollStopsOnUnmount contract,
		// held for the poll; the debounce owed the same discipline).
		if m.debounce != nil {
			m.debounce.Stop()
			m.debounce = nil
		}
		m.mu.Unlock()
		return
	}

	if err := m.ctl.Mount(); err != nil {
		m.log().Warn("tray mount failed; staying unmounted", "error", err)
		if m.deps.EmitRuntimeError != nil {
			m.deps.EmitRuntimeError("System tray is unavailable on this machine — the app will keep running without a tray icon. Cause: " + err.Error())
		}
		return
	}
	m.mu.Lock()
	m.mounted = true
	m.mu.Unlock()
	m.refresh()
	m.startPollLoop()
}

// notifyEvent is the emit-funnel observer: session events (task lifecycle,
// HITL prompts, renames) all ride c0wrk:events:batch envelopes, and the
// global sessions:changed push mirrors task lifecycle — either name arms
// the debounce. Irrelevant events are dropped before touching the timer;
// bursts collapse into one refresh, trayDebounceDelay after the last event.
func (m *trayManager) notifyEvent(name string) {
	if name != backend.EventBatchEventName && name != backend.EventSessionsChanged {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.mounted || m.closed {
		return
	}
	if m.debounce != nil {
		m.debounce.Stop()
	}
	m.debounce = time.AfterFunc(trayDebounceDelay, m.refresh)
}

// refresh re-reads the sources, re-derives the rows and pushes the menu
// and icon. Lock-free by design (see the type comment); every source is
// nil-tolerant. Called from the debounce timer, the safety poll, and right
// after a successful mount. The mounted/closed gate keeps every late or
// racing caller inert: a debounce that slipped past a disable or a
// shutdown (Timer.Stop does not recall a callback already running) must
// not push a menu onto an unmounted or destroyed tray — the poll is
// joined and the debounce stopped, this gate is the belt-and-braces.
func (m *trayManager) refresh() {
	m.mu.Lock()
	eligible := m.mounted && !m.closed
	m.mu.Unlock()
	if !eligible {
		return
	}
	var sessions []session.SessionInfo
	if m.deps.ListSessions != nil {
		sessions = m.deps.ListSessions()
	}
	var active, pending map[string]bool
	if m.deps.ActiveSessions != nil {
		active = m.deps.ActiveSessions()
	}
	if m.deps.PendingSessions != nil {
		pending = m.deps.PendingSessions()
	}
	rows := buildTrayLiveRows(sessions, trayLiveSnapshot{RunningTask: active, PendingHITL: pending})
	dot := trayBadgeDot(aggregateTrayBadgeFlags(rows))
	var labels map[string]string
	if m.deps.ProjectLabels != nil {
		labels = m.deps.ProjectLabels()
	}
	model := buildTrayMenuModel(rows, labels)
	if err := m.ctl.Apply(model, dot, m.menuHooks()); err != nil {
		m.log().Warn("tray apply failed; menu/icon not updated", "error", err)
	}
}

// menuHooks builds the click routing. OnOpen and OnSession both reveal the
// window first — the same reveal-before-notify contract as the system
// notification click path (a busy or reloaded webview may drop the event).
// OnSession then emits the shared notification_clicked event with the
// session routing payload; OnExit quits THROUGH the exit guard (never a
// bypass: an intercepted quit with live sessions must open the
// confirmation modal, not kill background work).
func (m *trayManager) menuHooks() trayMenuHooks {
	return trayMenuHooks{
		OnOpen: func() {
			if m.deps.ShowWindow != nil {
				m.deps.ShowWindow()
			}
		},
		OnSession: func(sessionID, projectID string) {
			if m.deps.ShowWindow != nil {
				m.deps.ShowWindow()
			}
			if m.deps.EmitNotificationClick != nil {
				m.deps.EmitNotificationClick(sessionID, projectID)
			}
		},
		OnExit: func() {
			if m.deps.Quit != nil {
				m.deps.Quit()
			}
		},
	}
}

// startPollLoop arms the safety poll while mounted. Started after a
// successful mount; the handles are stored under m.mu (the goroutine itself
// takes no locks — refresh is lock-free). SINGLE-OCCUPANCY by construction:
// any loop still living in the slots is stop-joined BEFORE they are
// replaced, so a second arm can never orphan a poll goroutine behind
// overwritten handles — belt-and-braces behind setEnabled's transition
// serialization (a future caller reaching this method twice must not
// regress the leak).
func (m *trayManager) startPollLoop() {
	m.stopPollLoop()
	stop := make(chan struct{})
	done := make(chan struct{})
	m.mu.Lock()
	m.pollStop, m.pollDone = stop, done
	m.mu.Unlock()
	go func() {
		defer close(done)
		ticker := time.NewTicker(traySafetyPoll)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.refresh()
			case <-stop:
				return
			}
		}
	}()
}

// stopPollLoop stops the safety poll and JOINS it — outside m.mu, per the
// lock discipline (the loop may be mid-refresh). Safe when never started.
func (m *trayManager) stopPollLoop() {
	m.mu.Lock()
	stop, done := m.pollStop, m.pollDone
	m.pollStop, m.pollDone = nil, nil
	m.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
}

// shutdown stops the debounce and the poll, then destroys the native tray
// (Remove — safe only now, with the AppKit loop ending). Idempotent. Holds
// transitionMu like every transition: an in-flight setEnabled finishes
// first, so nothing Mounts onto a tray this method is about to Destroy
// (the closed re-check under m.mu turns the loser into a no-op).
func (m *trayManager) shutdown() {
	m.transitionMu.Lock()
	defer m.transitionMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	if m.debounce != nil {
		m.debounce.Stop()
		m.debounce = nil
	}
	m.mu.Unlock()
	m.stopPollLoop()
	m.ctl.Destroy()
}

func (m *trayManager) log() *slog.Logger {
	if m.deps.Log != nil {
		return m.deps.Log
	}
	return slog.Default()
}

// isMounted reports whether the tray icon is currently live — the flag on
// and the last mount succeeded (a host unavailable at mount time never sets
// it). The close guard's hide-to-tray branch reads this as its tray-live
// gate: with the icon gone, a window close must fall back to today's exit
// guard instead of vanishing the window with no way back.
func (m *trayManager) isMounted() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mounted && !m.closed
}

// ── App seams ───────────────────────────────────────────────────────────

// InitTrayHost creates the native tray object. Called by main.go BEFORE
// wails.Run, on the main OS thread — the only creation timing the darwin
// status item accepts (a later creation leaves a collapsed item; tray
// spike). The tray starts hidden; Startup's initTrayRuntime mounts it when
// the minimize_to_tray flag is on. A missing host degrades to a not-alive
// controller and one Warn — never a boot failure. Never called from tests
// (they swap newTrayControllerFn for the guard test instead); tests inject
// fake controllers directly.
//
// ONE-SHOT: the method rides the Wails binding surface (the generator
// exports every App method — see frontend/wailsjs/go/desktop/App.js), and
// a second invocation from a binding goroutine would re-create the native
// tray OFF the main OS thread (a hard darwin crash: systray.New/SetMenu
// are main-thread-only, spike-proven) and orphan the first status item.
// An atomic CAS ignores repeat calls.
func (a *App) InitTrayHost() {
	if !a.trayHostInit.CompareAndSwap(false, true) {
		a.log().Debug("InitTrayHost: the tray host is already initialized; ignoring the repeat call")
		return
	}
	ctl := newTrayControllerFn(a.log())
	// Plain write, published before wails.Run can spawn any goroutine —
	// the same publication contract as webviewGpuWatchdog.
	a.trayController = ctl
}

// initTrayRuntime completes the tray wiring during Startup, once the Wails
// context, the FrontendAPI and the project manager exist: it builds the
// manager with the real data/action seams, registers the emit-funnel
// observer, reconciles the darwin activation policy, and mounts if the
// persisted flag is on. A missing controller (InitTrayHost was never
// called — every test fixture) leaves the whole subsystem inert.
func (a *App) initTrayRuntime(projectMgr *project.Manager, log *slog.Logger) {
	ctl := a.trayController
	if ctl == nil {
		return
	}
	mgr := newTrayManager(trayDeps{
		Log:             log,
		ListSessions:    a.trayListAllSessions,
		ActiveSessions:  a.trayActiveSessionIDs,
		PendingSessions: a.pendingHITLSessions,
		ProjectLabels:   a.trayProjectLabels(projectMgr, log),
		ShowWindow: func() {
			if ctx := a.wailsCtx(); ctx != nil {
				a.showWindow(ctx)
			}
		},
		EmitNotificationClick: func(sessionID, projectID string) {
			a.emit(EventNotificationClicked, notificationClickedPayload{
				SessionID: sessionID,
				ProjectID: projectID,
			})
		},
		Quit: a.trayQuit,
		EmitRuntimeError: func(message string) {
			a.emit(backend.EventRuntimeError, map[string]string{
				"id":         uuid.New().String(),
				"message":    message,
				"error_code": trayErrorCode,
			})
		},
	}, ctl)
	a.trayMgr.Store(mgr)
	// The tray's event tap — the second observer slot on the emit funnel
	// (eventTap itself belongs to the web-access sidecar). Reuses
	// invokeEventTap's panic isolation: the observer must never block,
	// alter, or fail an emit.
	observer := func(name string, _ []interface{}) { mgr.notifyEvent(name) }
	a.trayEventObserver.Store(&observer)
	// Wails' launch does not undo the Accessory policy gogpu's pre-Run
	// creation may have set — restore the dock icon once the loop pumps.
	ctl.ReconcileAfterLaunch()
	if a.minimizeToTray.Load() {
		mgr.setEnabled(true)
	}
}

// stopTray tears the tray down during Shutdown (after the batcher flush):
// the debounce and safety poll stop, then the native tray is Removed —
// the one moment Remove is safe (the AppKit loop is already ending).
func (a *App) stopTray() {
	if m := a.trayMgr.Load(); m != nil {
		m.shutdown()
	}
}

// trayListAllSessions reads the cross-project snapshot, failing soft: an
// error (store unavailable, mid-shutdown) contributes an empty list — a
// refresh is never worth an interruption.
func (a *App) trayListAllSessions() []session.SessionInfo {
	sessions, err := a.frontendAPI().ListAllSessions()
	if err != nil {
		return nil
	}
	return sessions
}

// trayActiveSessionIDs folds the session manager's live-work list (running
// task or in-flight compaction — the work that dies with the process) into
// the id set the derivation consumes.
func (a *App) trayActiveSessionIDs() map[string]bool {
	app := a.application()
	if app == nil || app.Manager() == nil {
		return nil
	}
	out := make(map[string]bool)
	for _, s := range app.Manager().ActiveSessions() {
		out[s.ID] = true
	}
	return out
}

// trayProjectLabels resolves the project-id → display-name map for the
// menu rows with ONE ListProjects read per refresh — the per-row resolver
// this replaces performed a full list read per row (an N+1 that scaled
// with the live-session count on every debounced refresh and every safety
// poll). No Project (CHAT) entries and lookup failures contribute nothing —
// those rows render the bare session name, the radar dropdown's fallback
// behavior.
func (a *App) trayProjectLabels(projectMgr *project.Manager, log *slog.Logger) func() map[string]string {
	return func() map[string]string {
		if projectMgr == nil {
			return nil
		}
		projects, err := projectMgr.ListProjects()
		if err != nil {
			if log != nil {
				log.Warn("tray: project list unavailable; rows fall back to session names", "error", err)
			}
			return nil
		}
		labels := make(map[string]string, len(projects))
		for i := range projects {
			if projects[i].IsNoProject {
				continue
			}
			labels[projects[i].ID] = projects[i].Name
		}
		return labels
	}
}

// trayQuit is the menu's Exit action: a graceful runtime.Quit that funnels
// through ShouldPreventClose (OnBeforeClose) — the exit guard intercepts
// the quit when sessions have live background work and opens the
// confirmation modal, exactly like every other quit path. It deliberately
// does NOT arm the exitConfirmed bypass. The trayExitIntent marker it arms
// instead keeps this quit on the guard's normal path even when
// minimize_to_tray is on (the flag is necessarily on whenever this menu is
// reachable): without it, the guard's hide-to-tray branch would swallow the
// Exit click into a plain window hide.
func (a *App) trayQuit() {
	ctx := a.wailsCtx()
	if ctx == nil {
		a.log().Warn("tray Exit clicked before the Wails context exists; ignoring")
		return
	}
	a.trayExitIntent.Store(true)
	if a.quitFn != nil {
		a.quitFn(ctx)
		return
	}
	wailsRuntime.Quit(ctx)
}

// pendingHITLSessions sweeps every desktop HITL pending map and returns the
// set of session ids with at least one unresolved prompt — the Go double
// of the frontend's GetPendingActions override sweep (mergePendingOverride
// in activeSessions.ts): knowledge the message store cannot supply for
// sessions whose chat was never loaded. A type-switch sweep over the seven
// maps keeps this in one place beside their common reader,
// GetPendingActions.
func (a *App) pendingHITLSessions() map[string]bool {
	out := make(map[string]bool)
	sweep := func(v any) {
		switch e := v.(type) {
		case *pendingConfirmData:
			out[e.sessionID] = true
		case *pendingAskUserEntry:
			out[e.sessionID] = true
		case *pendingMCPInputEntry:
			out[e.sessionID] = true
		case *pendingStepLimitEntry:
			out[e.sessionID] = true
		case *pendingPlanApprovalEntry:
			out[e.sessionID] = true
		case *pendingGoalProposalEntry:
			out[e.sessionID] = true
		case *pendingGoalSuggestionEntry:
			out[e.sessionID] = true
		}
	}
	a.pendingConfirmations.Range(func(_, v any) bool { sweep(v); return true })
	a.pendingAskUser.Range(func(_, v any) bool { sweep(v); return true })
	a.pendingMCPInput.Range(func(_, v any) bool { sweep(v); return true })
	a.pendingStepLimit.Range(func(_, v any) bool { sweep(v); return true })
	a.pendingPlanApprovals.Range(func(_, v any) bool { sweep(v); return true })
	a.pendingGoalProposals.Range(func(_, v any) bool { sweep(v); return true })
	a.pendingGoalSuggestions.Range(func(_, v any) bool { sweep(v); return true })
	return out
}

// compile-time interface conformance for the production controllers.
var (
	_ trayController = (*systrayController)(nil)
	_ trayController = (*failedTrayController)(nil)
)
