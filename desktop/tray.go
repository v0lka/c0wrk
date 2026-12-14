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
// backend/frontend_api_tray.go). The backend is isolated behind the
// trayController interface so the whole lifecycle — flag flips, refresh
// debounce, safety poll, click routing — is unit-testable with a fake
// controller and no native tray. Production backends: darwin uses the
// native AppKit controller (desktop/tray_darwin.go — the gogpu/systray
// library it replaced never retained the status item, so every mutation
// after the first runloop turn messaged freed memory and aborted the
// process); Linux/Windows use gogpu/systray (tray.go, inline trayOnMain
// via tray_other.go). Spec: specs/domains/tray.md.
//
// Lifecycle shape:
//   - every native mutation rides trayOnMain (dispatch to the AppKit main
//     thread on darwin; inline on Linux/Windows);
//   - darwin: Mount creates a RETAINED status item on the main thread,
//     Unmount/Destroy remove and release it (removing an item never stops
//     the AppKit loop — the replaced library's Remove did, and was the
//     reason it was never called while live);
//   - Linux/Windows: the library controller keeps its pre-Run creation
//     (main.go → InitTrayHost), Show()/Hide() mount semantics (plain
//     visibility flips — the SNI Status property on Linux,
//     Shell_NotifyIcon add/delete on Windows), and Remove() at shutdown
//     as the plain teardown it is on these platforms. The darwin-library
//     caveats of the era this seam was designed around — the Accessory
//     promotion in Create, the [NSApp stop:] Remove sends into the live
//     loop, the status-item re-creation in Show — are behaviors of
//     gogpu's darwin backend (internal/platform_darwin.go), which this
//     app no longer runs on any platform; see the controller docs below.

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

// trayCrashGuardCode is the runtime_error toast code for the startup
// crash-loop self-heal: the previous run crashed with the tray flag on, so
// this launch starts windowed with the preference turned off.
const trayCrashGuardCode = "tray_crash_loop_guard"

// trayTooltip is the tray icon's hover text, seeded at mount: the native
// controller sets it on every fresh item; the library controller
// re-asserts it after Show as belt-and-braces — both non-darwin backends
// keep the tip across a Hide→Show (Windows re-carries the stored tip in
// the NIM_ADD, Linux's SNI Title property is untouched by visibility),
// the historical drop being the library's darwin Show, which this app no
// longer runs.
const trayTooltip = "c0wrk"

// trayMenuHooks routes the controller's menu clicks back into the app.
// The controller stores the closures inside the native menu items; hooks
// arrive fresh with every Apply (the full menu rebuild re-binds them).
type trayMenuHooks struct {
	OnOpen    func()
	OnSession func(sessionID, projectID string)
	OnExit    func()
}

// trayController is the swappable seam over the tray backends. Production
// uses the native darwin controller (tray_darwin.go) and the gogpu/systray
// implementation below (Linux/Windows); tests inject fakes. The manager
// owns every decision (flag state, refresh cadence, menu content); the
// controller only owns the native object.
type trayController interface {
	// Alive reports whether the native tray host accepted the controller.
	Alive() bool
	// HostErr describes why the host is unavailable; nil when Alive.
	HostErr() error
	// Mount reveals the tray icon. Idempotent.
	Mount() error
	// Unmount conceals the tray icon (darwin: remove + release the item, a
	// later Mount creates a fresh one; elsewhere: the library's Hide, a
	// later Mount a plain Show). Idempotent.
	Unmount()
	// Apply swaps in the full menu (structural rebuild — the row set changes
	// with session state) and pushes the composed icon for the status fill.
	Apply(model trayMenuModel, dot trayDotStatus, hooks trayMenuHooks) error
	// ReconcileAfterLaunch runs once the Wails loop is pumping. VESTIGIAL
	// today — a no-op on every platform: the Accessory-policy promotion it
	// historically undid was the library's darwin Create (and darwin now
	// runs the native controller, which never touches the policy), while
	// the Linux/Windows backends have no activation-policy concept at
	// all. trayResetActivationPolicy no-ops in both tray_other.go and
	// tray_darwin.go; the method stays on the seam because the library
	// controller's implementation (compiled on every platform) references
	// that symbol — see tray_darwin.go's note on why it exists.
	ReconcileAfterLaunch()
	// Destroy tears the native tray down. SHUTDOWN ONLY (App.Shutdown →
	// stopTray). On Linux/Windows the library's Remove is a plain teardown
	// (release the SNI bus name and close the connection / delete the icon
	// and close the message window); the AppKit-loop coupling that once
	// made Remove a shutdown-only moment was the library's darwin backend,
	// and the native darwin controller's remove never stops the loop
	// either — shutdown-only is the seam's uniform contract.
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

// trayAppearanceDarkFn is the gogpu controller's darwin-branch appearance
// seam — a package var (the trayPlatform pattern) so any-platform tests
// flip the bar's answer and pin the appearance→ink mapping (the branch is
// production-dormant: darwin installs the native controller, the other
// platforms never enter the case). Production resolves to the platform
// default (tray_darwin.go / tray_other.go).
var trayAppearanceDarkFn = trayAppearanceDark

// newTrayControllerFn is InitTrayHost's constructor seam — a package var so
// the one-shot guard is testable without touching the native tray (which
// the tests must never construct). Production: newSystrayController on
// Linux/Windows; tray_darwin.go's init overrides it with the native
// controller on darwin.
var newTrayControllerFn = newSystrayController

// newSystrayController builds the production controller for Linux/Windows
// (darwin overrides the seam with tray_darwin.go's native controller).
// MUST run on the main OS thread BEFORE wails.Run (main.go →
// InitTrayHost). The tray starts HIDDEN (the flag may be off); the
// manager's Mount is a plain Show. A host that is unavailable yields a
// not-alive placeholder — never an error, never a panic: the app must
// boot regardless.
func newSystrayController(log *slog.Logger) trayController {
	if log == nil {
		log = slog.Default()
	}
	if err := trayHostProbe(); err != nil {
		log.Warn("system tray host unavailable; tray will not mount", "error", err)
		return &failedTrayController{err: err}
	}
	t := systray.New()
	c := &systrayController{tray: t, log: log, dispatch: trayOnMain}
	// The theme watcher's production start (the Linux portal watcher; see
	// tray_theme.go). Mount starts it on Linux only (the trayPlatform
	// guard), and darwin never constructs this controller — the seam stays
	// dormant elsewhere.
	c.themeWatch.startFn = func(onScheme func(scheme uint32)) (stop func(), ok bool) {
		return startLinuxThemeWatcher(log, onScheme)
	}
	// Seed tooltip, icon and a placeholder menu directly (we are on the
	// main thread, pre-Run): a later Mount→Show reveals exactly this state
	// (Windows: Show re-adds the icon from the stored NIM state — icon,
	// tooltip and message wiring included; Linux: the SNI registration
	// holds everything and Show flips the Status property to Active), so
	// the item never flashes empty.
	t.SetTooltip(trayTooltip)
	c.pushIcons(trayDotNone)
	c.tray.SetMenu(buildSystrayMenu(trayMenuModel{}, trayMenuHooks{}))
	c.tray.Hide()
	return c
}

// traySurface is the gogpu surface the controller drives, as an
// interface seam (the trayController pattern one level down): production
// wires the *systray.SystemTray from New(); tests inject a recording
// fake, so the controller's wiring — lifecycle, icon and theme pushes —
// is exercised without a native tray (the invariant that no test ever
// constructs a native item; specs/domains/tray.md, "Invariants"). The
// chaining returns are the library's; the controller discards them.
type traySurface interface {
	Show() *systray.SystemTray
	Hide() *systray.SystemTray
	Remove()
	SetTooltip(text string) *systray.SystemTray
	SetIcon(png []byte) *systray.SystemTray
	SetDarkModeIcon(png []byte) *systray.SystemTray
	SetMenu(menu *systray.Menu) *systray.SystemTray
}

// systrayController adapts gogpu/systray to trayController. All mutations
// after the constructor ride dispatch (trayOnMain in production, the
// AppKit main thread on darwin); none of them block the caller, so the
// manager can never deadlock against a click callback that is already
// running on the main thread.
type systrayController struct {
	tray traySurface
	log  *slog.Logger

	// dot is the status fill last pushed; a theme change re-composes with
	// it (the status derivation is theme-independent).
	dot trayDotStatus
	// iconMu serializes icon pushes and the dot/scheme bookkeeping they
	// share (trayOnMain runs inline on Linux/Windows, so Apply's push and
	// the watcher's re-push can interleave).
	iconMu sync.Mutex
	// scheme is the cached portal color-scheme; the watcher updates it,
	// pushIcons consults it.
	scheme uint32
	// themeWatch manages the Linux portal watcher's lifecycle (Mount to
	// Unmount/Destroy — specs/domains/tray.md, "Icons and the status
	// fill"); the zero value is inert.
	themeWatch themeWatch
	// dispatch runs a mutation on the tray's thread: the constructor
	// wires trayOnMain; the traySurface seam's tests run it inline (the
	// darwin dispatch needs the Wails-pumped main loop, which a test
	// process never has — and production Linux/Windows is inline anyway).
	dispatch func(fn func())
}

func (c *systrayController) Alive() bool    { return true }
func (c *systrayController) HostErr() error { return nil }

// Mount reveals the tray icon. gogpu's Show re-adds the icon from the
// stored state (Windows: Shell_NotifyIconW NIM_ADD re-carries the icon,
// tooltip and message wiring; Linux: the SNI Status property flips to
// Active — the registration, menu and tooltip all persisted); already
// visible is a no-op.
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
	// The watcher starts before the reveal and its initial read completes
	// inside Start, so the first frame carries the color-scheme variant; a
	// re-Mount re-reads a theme that flipped while unmounted
	// (specs/domains/tray.md, "Icons and the status fill").
	if trayPlatform == "linux" {
		c.themeWatch.Start(c.onColorScheme)
	}
	c.dispatch(func() {
		c.tray.Show()
		// Belt-and-braces tooltip re-assert after Show: both non-darwin
		// backends keep the tip across a Hide→Show (Windows re-carries the
		// stored tip in NIM_ADD; Linux's SNI Title property is untouched by
		// visibility) — the historical drop was the library's darwin Show
		// (status-item re-creation), which this app no longer runs.
		c.tray.SetTooltip(trayTooltip)
	})
	return nil
}

// Unmount conceals the icon and stops the Linux portal watcher (the stop
// joins the watcher's delivery goroutine, so nothing pushes onto the
// concealed tray; a later Mount restarts it with a fresh read). Idempotent,
// and never Remove() while the app is live — mount/unmount semantics and
// the shutdown-only teardown are specified in specs/domains/tray.md
// ("Architecture").
func (c *systrayController) Unmount() {
	c.themeWatch.Stop()
	c.dispatch(func() { c.tray.Hide() })
}

// Apply rebuilds the whole menu (strategy C of the tray spike — the row set
// is structural state) and re-composes the icon with the status fill. The
// gogpu API swallows per-call errors, so Apply reports none; composition
// failures (an unknown variant — impossible with the constants) degrade to
// keeping the previous icon with a Warn.
func (c *systrayController) Apply(model trayMenuModel, dot trayDotStatus, hooks trayMenuHooks) error {
	menu := buildSystrayMenu(model, hooks)
	c.dispatch(func() {
		c.tray.SetMenu(menu)
		c.pushIcons(dot)
	})
	return nil
}

func (c *systrayController) ReconcileAfterLaunch() {
	c.dispatch(trayResetActivationPolicy)
}

func (c *systrayController) Destroy() {
	// The Linux portal watcher stops first (the stop joins the delivery
	// goroutine, so no push races Remove's connection close — see
	// specs/domains/tray.md, "Icons and the status fill").
	c.themeWatch.Stop()
	c.tray.Remove()
}

// pushIcons composes and pushes the icon set: the status fill over the
// base glyph, in the ink variant the tray surface's theme calls for
// (per-platform variant strategy: specs/domains/tray.md, "Icons and the
// status fill"). Main-thread only on darwin — call from inside trayOnMain
// or the main-thread constructor.
func (c *systrayController) pushIcons(dot trayDotStatus) {
	c.iconMu.Lock()
	defer c.iconMu.Unlock()
	c.dot = dot
	c.pushIconsLocked()
}

// repushIcons re-composes from the CURRENT scheme and status under one
// iconMu hold — the theme watcher's path; a racing Apply's newer status
// can never be overwritten by an older one.
func (c *systrayController) repushIcons() {
	c.iconMu.Lock()
	defer c.iconMu.Unlock()
	c.pushIconsLocked()
}

// pushIconsLocked is pushIcons' body; iconMu must be held.
func (c *systrayController) pushIconsLocked() {
	switch trayPlatform {
	case "darwin":
		variant := trayVariantForAppearance(trayAppearanceDarkFn(nil))
		if png, err := composeTrayIconPNG(variant, c.dot); err != nil {
			c.log.Warn("composing tray icon failed; keeping the previous icon", "error", err)
		} else {
			c.tray.SetIcon(png)
		}
	case "windows":
		lightTheme, lerr := composeTrayIconPNG(trayVariantDark, c.dot)
		darkTheme, derr := composeTrayIconPNG(trayVariantLight, c.dot)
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
		variant := trayVariantForColorScheme(c.scheme)
		if png, err := composeTrayIconPNG(variant, c.dot); err != nil {
			c.log.Warn("composing tray icon failed; keeping the previous icon", "error", err)
		} else {
			c.tray.SetIcon(png)
		}
	}
}

// onColorScheme is the theme watcher's delivery: cache the scheme and,
// on a change, re-compose the icon with the current status (a theme
// change swaps the ink variant only) through dispatch.
func (c *systrayController) onColorScheme(scheme uint32) {
	c.iconMu.Lock()
	changed := c.scheme != scheme
	if changed {
		c.scheme = scheme
	}
	c.iconMu.Unlock()
	if changed {
		c.dispatch(c.repushIcons)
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
// (Remove — the shutdown-only teardown of the controller contract; a
// plain teardown on Linux/Windows, see systrayController.Destroy).
// Idempotent. Holds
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

// InitTrayHost builds the platform tray controller. Called by main.go
// BEFORE wails.Run, on the main OS thread — the library backend's only
// creation timing (it constructs its tray object here, inside the pre-Run
// window); the darwin backend only probes the host here and creates the
// status item later, at Mount, on the AppKit main thread with an owned
// reference (the spike's "a later creation leaves a collapsed item"
// reading was the library's use-after-free, not a timing constraint —
// ADR-153's amendment). The tray starts hidden; Startup's initTrayRuntime
// mounts it when the minimize_to_tray flag is on. A missing host degrades
// to a not-alive controller and one Warn — never a boot failure. Never
// called from tests (they swap newTrayControllerFn for the guard test
// instead); tests inject fake controllers directly.
//
// ONE-SHOT: the method rides the Wails binding surface (the generator
// exports every App method — see frontend/wailsjs/go/desktop/App.js), so
// a repeat invocation from a binding goroutine is reachable after
// startup. Binding-surface hygiene, not a crash guard: a second run would
// re-execute the platform constructor off the main OS thread — breaking
// the library backend's pre-Run contract — and orphan the controller the
// first call published (or swap it out from under the manager once
// initTrayRuntime has built around it). An atomic CAS ignores repeat
// calls.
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
// observer, runs the vestigial no-op ReconcileAfterLaunch (see the
// trayController doc), and mounts if the persisted flag is on — or runs
// the crash-loop self-heal when the previous run crashed with the flag
// on. A missing controller (InitTrayHost was never called — every test
// fixture) leaves the whole subsystem inert.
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
	// The launch reconciliation: a vestigial no-op on every platform — the
	// Accessory promotion it historically undid was the library's darwin
	// Create, and darwin now runs the native controller (see the
	// trayController doc). Still called unconditionally, per the seam
	// contract (and pinned by TestInitTrayRuntime_FlagOffMountsNothing).
	ctl.ReconcileAfterLaunch()
	if a.minimizeToTray.Load() {
		if a.prevRunCrashed.Load() {
			// Crash-loop self-heal: the previous run died with its liveness
			// marker armed while this flag was on — the odds are the tray
			// took the process down. Skip the mount and persist the flag
			// off (through the SetMinimizeToTray funnel, so the file, the
			// mirror and any live state stay one serialized step): ONE
			// crash degrades to a normal windowed launch instead of a boot
			// loop the user cannot escape. The user re-enables the tray
			// from Settings once the underlying crash is fixed.
			log.Warn("tray crash-loop guard: the previous run crashed with the tray flag on; starting without the tray and turning the preference off")
			// The notice is BOTH emitted and stored. The emit is the fast
			// path when the webview is already subscribed — but it races
			// the subscription (Wails drops events emitted before the
			// webview subscribes, the toolSplashTotal drop class), so the
			// stored copy is the authoritative one the frontend pulls on
			// mount and on backend:ready (GetTrayCrashGuardNotice — the
			// update checker's raced-event pattern, getLastUpdateCheck).
			// The struct marshals to the runtime_error payload shape
			// (id/message/error_code) the toast consumes.
			notice := &backend.TrayCrashGuardNotice{
				ID:        uuid.New().String(),
				Message:   "The previous c0wrk run crashed while the system tray was enabled. The tray has been turned off for this launch so the app can start — re-enable it in Settings → General.",
				ErrorCode: trayCrashGuardCode,
			}
			a.trayCrashGuardNotice.Store(notice)
			a.emit(backend.EventRuntimeError, notice)
			if _, err := a.frontendAPI().SetMinimizeToTray(false); err != nil {
				// A failed persist skips the funnel's hook, so flip the
				// mirror here: THIS run's close path must never trust a
				// tray that is not mounted.
				a.minimizeToTray.Store(false)
				log.Warn("tray crash-loop guard: persisting minimize_to_tray=false failed; the live mirror is off regardless", "error", err)
			}
		} else {
			mgr.setEnabled(true)
		}
	}
}

// stopTray tears the tray down during Shutdown (after the batcher flush):
// the debounce and safety poll stop, then the native tray is Removed —
// the shutdown-only teardown of the controller contract (a plain teardown
// on Linux/Windows; see systrayController.Destroy).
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
