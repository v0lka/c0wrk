# System Tray

## Purpose

The native menu-bar/taskbar tray icon: a window-close alternative ("minimize to tray"), a live-session status surface (icon status fill + session menu), and a quit surface. The tray mounts while the persisted `minimize_to_tray` flag is on and dismounts when it goes off — live, without an app restart. The backend is isolated behind a controller seam so the whole lifecycle is unit-testable with a fake and no native tray: darwin uses a native AppKit controller (`desktop/tray_darwin.go`, direct objc through the cgo the Wails build already links — the gogpu/systray library it replaced never retained its status item, so every post-runloop-turn mutation messaged freed memory and aborted the process); Linux/Windows keep gogpu/systray v0.3.0. Decisions with architectural weight live in [ADR-153](../decisions/153-system-tray.md); this spec owns the behavior.

## Key Files

- `desktop/tray.go` — the controller seam (`trayController`), the production `systrayController` (gogpu, Linux/Windows) and the not-alive `failedTrayController`, the `trayManager` (flag state, refresh debounce, safety poll, click routing, the crash-loop self-heal), the `trayDeps` injection surface, the `traySurface`/`dispatch`/`trayAppearanceDarkFn` test seams (the gogpu surface, the main-thread dispatch and the darwin branch's bar-appearance read behind injectable seams, so the controller's icon/theme wiring is testable without a native tray), and the App seams (`InitTrayHost`, `initTrayRuntime`, `applyMinimizeToTray`, `stopTray`, `trayQuit`, `pendingHITLSessions`)
- `desktop/tray_status.go` — the pure derivation: `deriveTraySessionStatus` / `isLiveTraySession` / `buildTrayLiveRows` / `sortTrayLiveRows` / `aggregateTrayBadgeFlags` / `trayBadgeDot` / `buildTrayMenuModel` (with the ⏱/🔁 scheduled-kind label prefix) — the Go double of `frontend/src/lib/activeSessions.ts`
- `backend/session/persistence.go` — `SessionInfo` supplies both historical fields for the [scheduled-session](scheduled-tasks.md) label prefix.
- `desktop/tray_icon.go` — the icon composer: embedded monochrome glyphs + the runtime status fill painted over the icon's circle (`composeTrayIconPNG`), and the appearance→ink variant mapping (`trayVariantForAppearance`, the shared source for both darwin legs)
- `build/tray-glyph.svg` — the tray glyph source: a monochrome echo of the app icon (its composition mapped 1:1 from `build/appicon.svg` — the triangle behind the square plate, the circle over the plate's corner — with the under figure cut by a transparent moat along the over figure's outline so each contour reads in one color), carrying exactly two placeholders the regeneration script swaps per variant: the single fill color and the ink group's opacity
- `desktop/icon/tray-dark.png`, `desktop/icon/tray-light.png`, `desktop/icon/tray-template.png` — the 64×64 assets rasterized from `build/tray-glyph.svg`
- `scripts/regen-tray-icons.sh` — deterministic asset regeneration (rsvg-convert; any hex color beyond the placeholder fails loud)
- `desktop/tray_darwin.go` — the native darwin backend: `trayOnMain` (AppKit main-thread dispatch), the retained-status-item lifecycle, the NSMenu builder and click routing (the click actions hop OFF the AppKit main thread before any app code runs — see Main-thread Wails entry), the host probe, the appearance read (the item button's `effectiveAppearance`, wallpaper tint included) and its KVO observation
- `desktop/tray_other.go` — non-darwin: inline `trayOnMain`, the Linux session-bus host probe
- `desktop/tray_theme.go` — the Linux tray-theme following: the portal color-scheme → variant mapping, the `themeWatch` lifecycle (started at Mount, stopped — synchronously, the stop joining the delivery goroutine — at Unmount/Destroy), the `org.freedesktop.portal.Settings` watcher (bounded reads + arg-matched `SettingChanged`; every delivery — the initial read and each signal-triggered refresh — applies a fresh read on the watcher's single goroutine; fail-soft without a portal)
- `desktop/dock_darwin.go`, `desktop/dock_other.go` — the darwin dock-tile toggle (`NSApplication` activation policy Accessory/Regular, dispatched on the AppKit main queue) and its no-op non-darwin twins; the App seams are `App.hideDockIcon` / `App.restoreDockIcon` (`dockIconHideFn` / `dockIconRestoreFn`)
- `backend/frontend_api_tray.go` — the Settings RPCs `GetTraySettings` / `SetMinimizeToTray`, the crash-guard notice pull `GetTrayCrashGuardNotice` (the `TrayCrashGuardNoticeProvider` desktop seam), and the `TraySettings` / `TrayCrashGuardNotice` wire shapes
- `backend/window_state.go` — `WindowBounds.MinimizeToTray` and the `UpdateWindowState` read-modify-write funnel
- `desktop/exit_guard.go` — the close guard's hide-to-tray branch (`hideToTrayOnClose`, `hideWindow`) and the `trayExitIntent` marker consumed there
- `desktop/app.go` — the App fields (`trayController`, `trayMgr`, `trayEventObserver`, `minimizeToTray`, `trayExitIntent`, `trayCrashGuardNotice`, `windowHideFn`), the `emit` funnel's second observer slot, `applyMinimizeToTray`
- `main.go` — `InitTrayHost()` before `wails.Run` on the main OS thread (the library backend's only creation timing; the darwin backend probes the host there and creates the item at Mount)
- `desktop/startup.go`, `desktop/startup_phases.go` — `initTrayRuntime` after `buildFrontendAPI`, `seedMinimizeToTray`, the `OnMinimizeToTrayChanged` hook wiring, `stopTray` in Shutdown
- `frontend/src/api/tray.ts`, `frontend/src/components/settings/TraySettings.tsx` — the Settings → General block, plus `getTrayCrashGuardNotice` — the startup notice pull in `App.tsx` (mount + `backend:ready`) that makes the crash-loop guard toast race-proof (see [frontend/README.md](frontend/README.md))
- `frontend/src/components/settings/search/settingsSearchUnits.ts` — the `general:tray` search unit
- `desktop/tray_test.go`, `desktop/tray_darwin_test.go`, `desktop/tray_theme_test.go`, `desktop/tray_status_test.go`, `desktop/tray_icon_test.go`, `desktop/tray_other_compile_test.go`, `backend/frontend_api_tray_test.go`, `desktop/exit_guard_test.go` — the pins (see Invariants)

## Core Types

```go
// desktop/tray.go — the swappable seam over the backends. Production:
// darwinTrayController (native AppKit, tray_darwin.go) and
// systrayController (gogpu/systray, Linux/Windows); tests: fakes. The
// manager owns every decision; the controller only owns the native object.
type trayController interface {
    Alive() bool               // host accepted the controller?
    HostErr() error            // why not; nil when Alive
    Mount() error              // reveal the icon (idempotent)
    Unmount()                  // conceal: darwin removes+releases the item,
                               // a later Mount creates a fresh one; the
                               // library backend's Hide, a later Mount a
                               // plain Show. Idempotent.
    Apply(model trayMenuModel, dot trayDotStatus, hooks trayMenuHooks) error
    ReconcileAfterLaunch()     // vestigial: a no-op on every platform (the
                               // Accessory promotion it historically undid
                               // was the library's darwin Create; kept for
                               // the seam/compile contract)
    Destroy()                  // SHUTDOWN ONLY (App.Shutdown → stopTray)
}

// trayManager — the tray's decisions: mounted flag state, the debounced
// event-tap refresh, the safety poll, the click routing.
// Lock discipline: m.mu guards the flags/timers/handles; NO controller call
// is ever made while holding m.mu (darwin click callbacks re-enter through
// the emit funnel on the main thread — a goroutine waiting on the main
// thread while holding m.mu would deadlock). Poll joins happen outside the lock.
// transitionMu serializes the WHOLE mount/unmount/shutdown transition (check,
// controller calls, flag writes as one critical section): concurrent setEnabled
// calls — the RPC hook runs synchronously on each Wails binding goroutine —
// and a racing shutdown must not interleave their check-then-act (a double
// mount, an orphaned safety-poll loop, a Mount past Destroy).

// traySurface / systrayController.dispatch — the gogpu controller's own
// seams: the surface interface wraps the *systray.SystemTray calls (tests
// inject a recording fake), dispatch wraps trayOnMain (tests run it inline
// — the production Linux/Windows shape). Together they take the controller's
// icon/theme wiring — variant selection, the changed-guard, the
// dot-preservation re-compose, the watcher's Mount/Unmount/Destroy
// lifecycle — under test on every host.

// trayAppearanceDarkFn — the gogpu controller's darwin-branch appearance
// seam (the trayPlatform pattern): production resolves to the platform
// read (tray_darwin.go's AppKit query, main-thread only / tray_other.go's
// constant), tests flip the bar's answer; the appearance→ink mapping
// itself is trayVariantForAppearance (tray_icon.go), shared with the
// native controller's pushIcon.

// trayDeps — the injected surface (every field nil-tolerant): ListSessions
// (the cross-project DB snapshot), ActiveSessions (the session manager's
// live-work set), PendingSessions (the desktop HITL pending-map sweep),
// ProjectLabels (the project-id → display-name map, ONE list read per
// refresh), ShowWindow,
// EmitNotificationClick, Quit, EmitRuntimeError.

// desktop/tray_icon.go — the icon variant + status fill.
type trayIconVariant int // trayVariantDark | trayVariantLight | trayVariantTemplate
type trayDotStatus int   // trayDotNone | trayDotError | trayDotWarning | trayDotOK | trayDotIdle

// backend/window_state.go — the persisted state (window_state.json).
type WindowBounds struct {
    Width          int  `json:"width"`
    Height         int  `json:"height"`
    Maximized      bool `json:"maximized"`
    MinimizeToTray bool `json:"minimize_to_tray"` // default false (zero value)
}
```

## Architecture

### Controller and creation timing

**darwin runs the native AppKit controller** (`desktop/tray_darwin.go`, selected by the file's `init` override of `newTrayControllerFn`): the status item is created at `Mount` time, ON the AppKit main thread, and held through an **owned reference** (`objc_retain` of the `statusItemWithLength:` result) — the lifetime contract that replaces the library. The reference is released at `Unmount`/`Destroy` (`removeStatusItem:` + `objc_release`; removing an item never stops the application). A fresh `Mount` creates a fresh item and re-seeds the icon, tooltip and a placeholder menu in one dispatch, so the item never flashes empty. Nothing in this backend touches the activation policy, so no launch reconciliation is needed (`ReconcileAfterLaunch` is a no-op). The menu is an `NSMenu` rebuilt per `Apply` from the platform-neutral model; every item carries a tag routed through a runtime-registered target class back into a Go closure registry, and the tag ranges never repeat within a process — a click arriving from a menu instance older than the current build (a menu kept open across a refresh) misses the registry and becomes a no-op.

The **retained reference is load-bearing**: `statusItemWithLength:` hands back a pointer the caller does not own, and no other owner keeps it alive — the gogpu/systray backend this replaced stored it raw, the object was freed at the enclosing runloop turn's autorelease-pool drain, and every later mutation (a debounced refresh, the 60 s poll) messaged freed memory. On macOS 26+ the reused memory carried live foreign objects (`-[NSExtraMIData setMenu:]`, `-[OS_xpc_connection setMenu:]`) and the resulting `NSInvalidArgumentException` aborted the process — with the persisted flag on, on every launch. `InitTrayHost` still runs pre-`wails.Run` on the main OS thread (the constructor's AppKit host probe is the one native call) and stays a ONE-SHOT (an atomic CAS ignores repeat calls): the method rides the Wails binding surface, and a second invocation from a binding goroutine would re-probe AppKit off the main OS thread.

**Linux/Windows keep gogpu/systray** (`systrayController`, `desktop/tray.go`): the native tray object is created exactly once, **before `wails.Run`** on the main OS thread (`main.go` → `App.InitTrayHost` → `newSystrayController`), hidden — the constructor seeds a tooltip, the icon and a placeholder menu directly, and a later `Mount` → `Show` reveals exactly this state (Windows: `Shell_NotifyIconW` NIM_ADD re-carries the stored icon, tooltip and message wiring; Linux: the SNI registration holds everything and `Show` flips the Status property to Active — `Mount`'s tooltip re-assert is belt-and-braces, both backends keep the tip across a Hide→Show). Mount/unmount is `Show()`/`Hide()` — plain visibility flips (the SNI Status property Active/Passive on Linux; Shell_NotifyIcon add/delete on Windows) that touch nothing else — and `Remove()` runs only in `Destroy()`, from `App.Shutdown`, as the plain teardown it is on these platforms (release the SNI bus name and close the connection / delete the icon and close the message window).

The darwin-flavored caveats this seam was designed around — the Accessory activation-policy promotion in the library's `Create`/`Run`, the `[NSApp stop:]` its `Remove` sends into the live Cocoa loop, the status-item re-creation (and tooltip loss) in its `Show` — are behaviors of gogpu's darwin backend (`internal/platform_darwin.go`), which this app no longer runs anywhere: darwin uses the native controller, and the Linux/Windows backends have no activation-policy concept at all. `ReconcileAfterLaunch` is therefore a **vestigial no-op on every platform**: `trayResetActivationPolicy` no-ops in both `tray_other.go` and `tray_darwin.go` (the symbol exists for the compile contract — the library controller references it and is compiled on every platform), and the method stays on the `trayController` seam for the same reason. It is still called from `initTrayRuntime` regardless of the flag; nothing resets anything anywhere.

A host that is unavailable (the probe fails) yields the not-alive `failedTrayController` — a placeholder whose every `Mount` fails with the host error — never an error, never a panic: the app must boot regardless.

**Mount verifies host liveness per attempt, not only at construction**: `Mount` runs the platform's `trayMountProbe` before the native call. On Linux the construction probe only proves the session bus connects — gogpu ALSO swallows a failed SNI registration with the watcher (a Warn and a background re-register if a watcher ever starts), so the mount additionally verifies the `org.kde.StatusNotifierWatcher` name owner and fails closed when it is absent: the manager's `mounted` flag is what the close guard trusts before hiding the window, and with no watcher (stock GNOME without the AppIndicator extension, a bare WM) the icon would never appear — a hidden window with no tray to restore it from. Per-attempt (a bar starting after the app is picked up on the next flag flip or relaunch), never a one-shot boot decision.

Every post-launch native mutation rides `trayOnMain`: on darwin an async `dispatch_async` onto the AppKit main queue through a Go closure registry (FIFO order preserved; never blocks the caller); on Linux/Windows it runs inline (the SNI/godbus and Shell_NotifyIcon backends are thread-tolerant). The enqueue never blocks, so a goroutine can never deadlock against a click callback already running on the main thread.

### State and lifecycle

```
window_state.json (minimize_to_tray, default false)
        │  LoadWindowBounds (fail-soft)
        ▼
App.minimizeToTray  ── seeded by seedMinimizeToTray (Startup, buildFrontendAPI)
   (atomic mirror)   ── flipped by applyMinimizeToTray (the RPC hook)
        │                    │
        │                    ▼
        │            trayManager.setEnabled ──► Mount/Unmount (Show/Hide)
        ▼                    │                  + refresh + safety poll
ShouldPreventClose ──────────┘ (hideToTrayOnClose reads the mirror
                               AND the manager's isMounted)
```

- The persisted flag is the authority; the App mirror (`App.minimizeToTray`, `atomic.Bool`) is what the close path reads — no state-file read on the quit path.
- The RPC hook `OnMinimizeToTrayChanged` (`backend.FrontendAPIConfig`, wired in `buildFrontendAPI` next to `OnExperimentalChanged`) fires **only after a successful persist** and drives `applyMinimizeToTray`, which updates the mirror and calls `trayManager.setEnabled` — mount/dismount live, without a restart. A failed persist skips the hook (Warn + error), so the live tray never diverges from the file. The hook runs INSIDE the persist's `windowStateMu` critical section (`UpdateWindowStateNotifying`): Wails runs each binding call on its own goroutine, and two concurrent opposite flips must not let the apply order diverge from the persist order — the last applied value always matches the file.
- `trayManager.setEnabled` is idempotent in both directions: re-asserting the current state is a no-op, so the RPC hook can fire freely. Silent skip when off; mounting is silent on success. The transition is SERIALIZED (`transitionMu`, held by `shutdown` too): Wails dispatches each binding call on its own goroutine, so two concurrent `SetMinimizeToTray` RPCs — or an RPC racing shutdown — must not interleave their mounted check with another caller's Mount; the loser re-checks into a no-op. The safety-poll handle slots are single-occupancy by construction (`startPollLoop` joins any prior loop before replacing them), so no poll goroutine can be orphaned behind overwritten handles.
- `initTrayRuntime` (Startup, after `buildFrontendAPI`) completes the wiring: the manager over the real data/action seams, the emit-funnel observer, the vestigial no-op launch reconciliation (`ReconcileAfterLaunch`), and the initial mount when the seeded flag is on. A missing controller (`InitTrayHost` never called — every test fixture) leaves the whole subsystem inert.
- **Crash-loop self-heal**: `initTrayRuntime` reads the verdict of `crashlog.ReportUncleanShutdown` (stored on the App at the early startup phase) — when the previous run died with its liveness marker armed AND the seeded flag is on, the mount is skipped, the flag is persisted off through the `SetMinimizeToTray` funnel (file, mirror and live state stay one serialized step), and one `runtime_error` toast (`error_code: "tray_crash_loop_guard"`) tells the user why. The toast is **emitted mid-Startup and stored backend-side**: Wails drops events emitted before the webview subscribes (the `toolSplashTotal` drop class), so the stored notice is what the frontend can rely on — it pulls it via `GetTrayCrashGuardNotice` on mount and again on `backend:ready` (the update checker's raced-event pattern, `getLastUpdateCheck`); a delivered emit and a pull both feed the same single banner slot, so the user sees the notice exactly once. One crash degrades to a windowed launch instead of a boot loop; the user re-enables the tray from Settings once the underlying crash is fixed. A failed persist still disarms the live mirror for this run (the close path never trusts a tray that is not mounted).
- Shutdown: `stopTray` stops the debounce and the safety poll (joined), then `Destroy` removes the native object — under the same transition lock, so an in-flight `setEnabled` completes first and nothing Mounts past `Destroy`.

### Dock tile (darwin)

The macOS dock icon belongs to the application (the `NSApplication` activation policy), not to the window — a plain `WindowHide` leaves the tile in the dock, and a tile click on the hidden app goes nowhere (Wails v2 implements no `applicationShouldHandleReopen`). With minimize-to-tray the tile must follow the window: `hideWindow` drops it (`setActivationPolicy: Accessory`, dispatched on the AppKit main queue AFTER the window hide — the flip also strips the menu bar, which must not happen while the window is still on screen) and every `showWindow` reveal restores it (`Regular`, idempotent — the startup reveals of an already-Regular app change nothing). The toggle lives in `desktop/dock_darwin.go` behind the `App.hideDockIcon` / `App.restoreDockIcon` seams; it is a no-op on Linux/Windows, where the task-bar button belongs to the window and already vanishes with `WindowHide`. Accepted tradeoff: while hidden, an Accessory app has no menu bar and no Cmd+Tab entry — the tray IS the resting place, and its Exit item is the quit surface.

### Main-thread Wails entry (wails#6214)

Darwin `make build` (including release) and `make dev-desktop` use `scripts/wails-darwin.py`. It checks the module version and `Application.m` digest before applying a Clang file overlay: only `ExecJS` switches to an owned `alloc/initWithUTF8String:` result, balancing the explicit release independently of block capture and caller pool lifetime. Remove the overlay after verifying an upstream fix. Direct `wails` and `go` commands bypass it.

Unpatched Wails v2.16's darwin `ExecJS` (the sink under `EventsEmit`) over-releases its script `NSString` when the runtime is entered from the AppKit main thread: the string is autoreleased, the always-dispatched block retains it, the block body releases it, and the block's dispose helper releases it once more — on the main thread the run loop's autorelease pool drains the string between the dispatch and the block, so the dispose release touches freed memory (`SIGSEGV` in `objc_release` during the main-queue drain — the launch-after-tray-exit crash class, `wails#6214`). A goroutine hop does not balance ownership; the thread rule remains as a precaution for unpatched builds. The rule: **no Wails runtime call is ever made synchronously from the AppKit main thread**. The main-thread entries hop first: the tray menu click callback (`c0wrkTrayMenuClicked` runs the clicked action on a goroutine — the map lookup itself stays on the main thread, its only writer is main-thread too) and the close guard's intercepted-quit emit (`ShouldPreventClose` runs on the main thread; its `app:exit_requested` emit rides `go a.emit`). The notification click callback needs no hop (Wails invokes it on its own goroutine), and `emit`'s doc comment carries the contract for future call sites.

### Refresh — the event tap and the safety poll

The tray refreshes from three sources folded per refresh: the cross-project DB snapshot (`ListAllSessions`), the session manager's live-work set (running task or in-flight manual compaction), and the desktop HITL pending-map sweep (`pendingHITLSessions` — the Go double of the frontend's `GetPendingActions` override sweep over the seven pending maps; knowledge the message store cannot supply for sessions whose chat was never loaded).

Two refresh triggers:

- **The event tap** — the tray's observer on the `App.emit` funnel (`trayEventObserver`, the second observer slot beside the web-access tap, both through `invokeEventTap`'s panic isolation): every session event rides `c0wrk:events:batch` envelopes, and the global `sessions:changed` push mirrors task lifecycle. Either name arms a **500 ms debounce** (burst-collapsing `time.AfterFunc`); irrelevant event names are dropped before touching the timer; the debounce arms only while mounted, and a disable or shutdown **stops an armed timer** (a late fire never reaches an unmounted or destroyed tray — `refresh` re-checks the mounted/closed gate).
- **The 60 s safety poll** — a ticker while mounted; the backstop for anything the tap could miss (a dropped batch, a rename outside the funnel).

`refresh` is lock-free by design and re-derives everything: rows → aggregate flags → the fill status → the menu model → `Apply` (full menu rebuild + icon push).

### Icons and the status fill

The base glyphs are three monochrome 64×64 PNGs rasterized from `build/tray-glyph.svg` — black ink at 0.85 opacity for a light tray surface, white ink at 0.92 for a dark one, black at full opacity for the template variant (the alpha-mask source). The ink targets the contrast of the OS's own tray icons: Apple renders template menu-bar images black on a light bar and white on a dark one, and the baked weights match that rendering as measured on real hardware (net-meter's hardware-tuned values for non-template menu-bar images) — one step short of opaque, so the ink sits in translucent tray surfaces (the wallpaper-tinted macOS menu bar, Windows taskbar materials) the way the system's own icons do. The variant table (color and ink opacity) lives in `scripts/regen-tray-icons.sh` and is pinned by `tray_icon_test.go` — a dedicated single-color source, NOT the color app icon. The glyph is the app icon's own composition mapped 1:1 onto the glyph canvas (every figure at the original's exact geometry: the triangle path with its outline stroke, the 240×240 rounded square, the corner disk) and layered as the original draws it — the triangle BEHIND the plate (its apex wedge over the plate's top edge and its sliver outside the left edge are the visible parts), the circle over the plate's bottom-right corner. A 3-unit transparent moat is cut from the under figure along the over figure's outline, so the plate's contour reads across the triangle and the circle against the plate: the shapes stay distinguishable even though the whole glyph is one color (the separation lives in the alpha mask, never in a second color). `composeTrayIconPNG(variant, dot)` composes the status fill over the icon's circle in pure Go (`image/draw`, stateless, embedded bytes never mutated) and returns PNG bytes: a status-colored disk concentric with the circle, at the app icon's own fill-disk geometry (the green r48 disk's zone — canvas center (48.6442, 47.575), fill radius 5.9885 on the 64px asset, inside the dark contour disk's radius 8.0345), fully covering the circle's fill while the contour ring between the two radii and the moat around the circle stay the glyph's own ink — the icon never carries a separate status badge elsewhere on the canvas.

The icon carries **one** status — rendered as that fill, the fold of the aggregate badge flags in the radar badge cluster's color order: error (red `#E45649`) > warning (yellow `#C18401`) > ok (green `#50A14F`) > idle/paused (gray `#696C77`) > no fill (the plain glyph). The colors are the default light-theme semantic tokens, fixed (the tray renders on OS chrome whose theme the app cannot follow; the set reads on both light and dark menu bars). Unknown status values draw no fill (fail-soft).

Per-platform icon strategy (`trayPlatform`, a package var — the darwin branch reading the bar's appearance through the `trayAppearanceDarkFn` seam — so any-platform tests exercise every branch):

- **darwin** — a NON-template icon (the status fill must keep its color; a template image renders as a monochrome mask) whose dark/light variant follows the menu bar's OWN appearance: since Big Sur a status item follows neither the app's nor the system's appearance, and the item BUTTON's `effectiveAppearance` reports the bar's rendering — `VibrantDark`/`VibrantLight`, wallpaper tint included. The controller reads it on every `Apply` AND observes it: a KVO observer on `button.effectiveAppearance` (registered at mount, removed at item removal) re-composes and re-pushes the icon immediately when the bar flips (a system theme change, a wallpaper change, a dynamic wallpaper shift), with the same status fill. The template variant exists for completeness (the asset contract) but is not pushed on darwin.
- **Windows** — the auto-switching pair: `SetIcon` carries the light-theme glyph (dark ink) and `SetDarkModeIcon` the dark-theme one (light ink), assigned SetIcon-first — gogpu applies `SetIcon` unconditionally but `SetDarkModeIcon` (which re-reads the theme registry, `HKCU\...\Themes\Personalize\SystemUsesLightTheme`) only when the system is currently dark, so the pair's order is what re-applies the current theme's ink; `Show` corrects for the theme at reveal. A theme flip between refreshes is picked up by the NEXT `Apply` — the event tap's debounced rebuild or the 60 s safety poll: bounded, self-healing staleness, never a permanent wrong ink. gogpu's own live flip (`WM_SETTINGCHANGE` with lParam `ImmersiveColorSet` in its tray WndProc) does not fire in this app: the tray window is a message-only window (`HWND_MESSAGE`), which broadcast messages do not reach, and the app never starts gogpu's `Run()` message loop.
- **Linux (SNI)** — the XDG settings portal's color-scheme drives the variant (`desktop/tray_theme.go`): prefer-light (2) takes the dark ink, prefer-dark (1) and no preference (0) keep the light ink (the dark-panel default the single-glyph era shipped). A watcher started at Mount subscribes to the portal's `SettingChanged` signal (arg-matched to the appearance color-scheme alone), then performs the initial read — bounded (a wedged portal cannot hold the mount hostage), post-subscription (a flip landing between the liveness probe and the match registration is covered), and completed before the watcher is reported up, so the first frame is right. The read prefers `ReadOne` (portal interface version 2, xdg-desktop-portal 1.17.1) and falls back to the deprecated `Read` — whose reply wraps the value in an extra variant layer, unwrapped client-side — when the bus answers `UnknownMethod`, so portals on the pre-2023 LTS releases (Ubuntu 22.04, Debian 12) follow live too. ALL deliveries — that initial read and every signal-triggered refresh — are sequenced on the watcher's single delivery goroutine, and every one applies the preference as READ NOW (read-through: a signal is a trigger, never a value source), so a signal queued before a newer read can never regress the applied variant — the live-following guarantee does not depend on delivery order. Unmount and Destroy stop it: the stop cancels the lifecycle (aborting an in-flight bounded read), closes the connection (terminating the signal channel) and JOINS the delivery goroutine — no re-push can race the teardown (gogpu's Linux SetIcon would panic on the removed tray's closed connection). A machine without the portal (a bare WM, a portal-less session) fails soft to the fixed light glyph at Debug level — a normal Linux configuration, never a Warn.

A composition failure (an unknown variant — impossible with the constants) degrades to keeping the previous icon with a Warn.

### Menu

```
┌─────────────────────────────┐
│ Open c0wrk                  │  ── reveal + raise the window
├─────────────────────────────┤
│ Project • Session           │  ── live session rows, urgent-first,
│ ⏱ Project • Session         │     then most recent activity;
│ 🔁 Project • Session        │     a session a scheduled task's firing
│ …                           │     spawned carries the kind glyph prefix;
│ (No active sessions)        │     click → reveal + navigate
├─────────────────────────────┤
│ Exit                        │  ── quit through the exit guard
└─────────────────────────────┘
```

The rows mirror the sidebar radar dropdown's rows: every live session (`isLiveTraySession` — the Go double of the frontend's `isLiveSession`), sorted urgent-first (pending/failed) then by recency, labeled `Project • Session` (the bare session name for CHAT/No-Project sessions, unknown projects, and lookup failures — fail-soft, like the radar's fallback). `buildTrayMenuModel` reads the `SessionInfo` snapshot directly. With a nonempty `scheduled_task_id`, prefix the label with 🔁 when `scheduled_task_recurring` is true and ⏱ otherwise; ordinary sessions have no prefix. These fields describe the creating firing and survive task edits and deletion. Like the webview’s `ScheduledSessionGlyph`, the tray needs no task lookup. The empty label "No active sessions" is the radar's empty state verbatim.

Every `Apply` rebuilds the whole menu (`SetMenu` with a fresh `*systray.Menu`) — the spike's strategy C: the row set is structural state, and a full rebuild avoids gogpu's "ghost item" trap (`Menu.Add` after `SetMenu` without a re-attach stays invisible until the next `SetMenu`). The hooks arrive fresh with every Apply (the rebuild re-binds them); nil hooks are tolerated (a click becomes a no-op) — the constructor's placeholder menu relies on it.

### Click matrix

| Surface | Action |
| ------- | ------ |
| Icon click | opens the menu (a menu is always attached — there is no bare `OnClick` handler; on SNI `ItemIsMenu=true` does the same). The darwin spike: left-click with a menu opens the menu and does NOT fire `OnClick`; right-click fires no callback ever. |
| **Open c0wrk** | `showWindow` — reveal + raise + focus (the shared funnel). On darwin every menu action first hops OFF the AppKit main thread (`c0wrkTrayMenuClicked` runs the action on a goroutine — the wails#6214 rule, see Main-thread Wails entry). |
| **Session row** | `showWindow` FIRST (reveal-before-notify — the same contract as the system-notification click path: a busy or reloaded webview may drop the event), then emit the EXISTING `notification_clicked` global event with `{session_id, project_id}` — the same payload and event the notification click path emits, so the frontend navigates identically from either surface |
| **Exit** | `trayQuit` — arms the `trayExitIntent` one-shot marker, then a graceful `runtime.Quit` that funnels through `ShouldPreventClose` (the exit guard), never bypassing it. No live Wails context (a click before Startup finished): the click is ignored with a Warn. |

While `minimize_to_tray` is on, the tray's **Exit** item is the app's quit surface (see [ADR-153](../decisions/153-system-tray.md) D4); every tray click (and the second-instance relay, [ADR-075](../decisions/075-single-instance-lock.md)) reveals a hidden window again.

### Platform matrix

| | darwin | Windows | Linux (SNI) |
| - | ------ | ------- | ----------- |
| Backend | native AppKit controller (`tray_darwin.go`, direct objc through the cgo the Wails build already links; retained status item) | gogpu/systray (Shell_NotifyIcon) | gogpu/systray SNI client on a private D-Bus connection |
| Host probe | `NSStatusBar systemStatusBar` exists | always ok | session bus connects at construction (the library's `New()` swallows Create errors — without the probe a headless session would silently mount nothing), PLUS the `org.kde.StatusNotifierWatcher` name owner verified per mount attempt (gogpu swallows a failed SNI registration too — a missing watcher must fail the mount closed, not leave an invisible icon the close guard would trust) |
| Post-launch mutations | `trayOnMain` (AppKit main queue, async, FIFO) | inline | inline (godbus self-dispatches) |
| Icon | non-template, bar-appearance-driven variant (the item button's `effectiveAppearance`, read per Apply + KVO flip re-push) | auto-switching pair (`SetIcon` + `SetDarkModeIcon`, SetIcon-first; gogpu re-reads the theme registry per `SetDarkModeIcon` call and both halves re-compose per Apply — a flip lands at the next refresh, the OS broadcast does not reach the message-only tray window) | portal color-scheme variant (watcher at Mount, fail-soft to light ink) |
| Click surface | menu (left-click with a menu opens it) | menu | menu (`ItemIsMenu=true`) |
| Headless / no host | failedTrayController → not-live + one `runtime_error` toast (`tray_unavailable`) per mount attempt | n/a | failedTrayController → not-live + toast |

The darwin backend (`tray_darwin.go`) is direct objc through the cgo the Wails build already links (Foundation/AppKit; no new frameworks); on other platforms the file is build-tag-excluded, and `tray_other.go` carries the library backend's platform shims.

### Fail-safes

- **Crash-loop self-heal** — a previous run that crashed with the tray flag on never repeats the crash on the next launch: the mount is skipped, the flag is persisted off, and the `tray_crash_loop_guard` toast explains the auto-disable. The verdict comes from the crash-log liveness marker (`crashlog.ReportUncleanShutdown`'s dead-pid branch); a live-pid marker (concurrent instance) or an unparsable one never triggers it. The toast's delivery cannot be lost to the startup race: the emit happens mid-Startup (before the webview subscribes — Wails drops pre-subscription events), so the notice is stored on the App and pulled by the frontend on mount and on `backend:ready` (`GetTrayCrashGuardNotice`, the `getLastUpdateCheck` pattern); a webview reload re-pulls it, which is correct — the tray really is off for that launch.

- **Host unavailable at mount time** (the darwin/windows construction probe, or Linux's per-mount SNI-watcher check — stock GNOME without the AppIndicator extension, a bare WM) → the manager stays unmounted, logs a Warn, and raises exactly one `runtime_error` toast (`error_code: "tray_unavailable"`) per attempt — no panic, the app keeps running; a later flag flip re-attempts the mount. The toast rides the nil-tolerant `EmitRuntimeError` seam: a missing seam degrades to the Warn alone (the trayDeps nil-tolerance contract), never a panic.
- **Corrupt / missing `window_state.json`** → the load resolves to the defaults (flag off), never an error — a corrupt state file must not take the Settings surface or startup down; the next `SetMinimizeToTray` heals the file.
- **Fail-soft refresh sources** — a store error contributes an empty session list; a project-list lookup failure renders the bare session names (Warn). A refresh is never worth an interruption.
- **The observer can never break an emit** — the tray's event tap rides `invokeEventTap`'s panic isolation (the web-access tap's contract: never block, alter, or fail the emit); a panicking observer is logged and the emit continues.
- **Deadlock rule** — no controller call while holding the manager mutex; the safety poll is joined outside the lock. The transition mutex is taken before the manager mutex (never the reverse) and nothing on the click path takes it, so serializing transitions across controller calls cannot deadlock.
- **Icon/menu apply failures** degrade (previous icon kept + Warn; the manager logs an Apply error) — never a crash.
- **Close-guard fallback** — with the flag on but the tray NOT live (host unavailable, or the manager not yet wired), a window close falls back to today's exit-guard behavior: the window is never hidden with no way back (see [desktop-frontend.md](../contracts/desktop-frontend.md) Close guard).
- **The tray never bypasses the exit guard** — `Exit` quits through `runtime.Quit` → `ShouldPreventClose`; an intercepted quit with live sessions opens the confirmation modal like every other quit path.
- **Shutdown ordering** — the tray stops after the event-batcher flush (the final events still refresh it if they land) and before the notification cleanup; `Remove` runs there per the controller contract's shutdown-only placement (a plain teardown on Linux/Windows — see Architecture).

## Flow

```
main.go: InitTrayHost ──────────► controller built (darwin: AppKit host probe;
        │                          Linux/Windows: native tray created hidden, seeded)
wails.Run ──► App.Startup
        │      ├─ buildFrontendAPI: seedMinimizeToTray + OnMinimizeToTrayChanged hook
        │      ├─ initTrayRuntime: manager + emit-funnel observer
        │      │      ├─ ReconcileAfterLaunch (vestigial no-op — see above)
        │      │      ├─ prevRunCrashed? ──► guard: persist flag off + toast
        │      │      │    (emitted + stored for the frontend pull), no mount
        │      │      └─ flag on ──► setEnabled(true) ──► Mount (darwin: create+retain
        │      │         the item; library: Show) + refresh + poll
        │
  runtime: emit funnel ──► trayEventObserver ──► 500 ms debounce ─┐
  (c0wrk:events:batch / sessions:changed)                          ├──► refresh
  safety poll (60 s, while mounted) ───────────────────────────────┘
        │  ListAllSessions + ActiveSessions + pendingHITLSessions
        ▼  buildTrayLiveRows → aggregateTrayBadgeFlags → trayBadgeDot → buildTrayMenuModel
        Apply(model, dot, hooks) ── trayOnMain ──► SetMenu + icon push

  Settings flip: SetMinimizeToTray RPC ──► persist (RMW) ──► hook ──► applyMinimizeToTray
        ──► setEnabled ──► Mount/Unmount (live)

  Window close: ShouldPreventClose ──► hideToTrayOnClose? ──► hideWindow (WindowHide
        (flag on ∧ tray live ∧ no quit intent)         + dock tile drop, darwin)
                                                     else ──► today's exit guard
                                                              (modal emit hopped — wails#6214)

  Tray Exit: menu click ──► (goroutine hop) ──► trayQuit (trayExitIntent one-shot)
        ──► runtime.Quit ──► ShouldPreventClose ──► exit guard (modal on live work /
        hide-skip bypass)

  Shutdown: stopEventBatcher ──► stopTray (debounce+poll join, Destroy/Remove)
```

## Invariants

- The tray icon follows the tray surface's theme on every platform — never only at startup: darwin re-composes on the `button.effectiveAppearance` KVO flip (the bar's own appearance, wallpaper tint included; the KVO observer is registered at mount and removed before the item is released), Windows re-applies the OS-managed `SetIcon`/`SetDarkModeIcon` pair on every refresh (gogpu re-reads the theme registry per `SetDarkModeIcon` call; a flip lands at the next rebuild, since the OS broadcast does not reach the message-only tray window), and Linux re-composes on the portal `color-scheme` change (a missing portal degrades to the fixed light ink, never an error). The glyph ink matches the OS's own tray icons (black at 0.85 on light surfaces, white at 0.92 on dark ones).
- On darwin the status item is held by an OWNED reference (`objc_retain` at creation, `removeStatusItem:` + `objc_release` at unmount/destroy) and every mutation runs on the AppKit main thread — the raw pointer the `statusItemWithLength:` result hands back has no other owner, and a backend that stores it unretained will message freed memory after the first runloop turn. On Linux/Windows the native tray object is created exactly once, before `wails.Run`, on the main OS thread, never `Remove()`d while the app is live (mount/unmount is `Show()`/`Hide()`, `Remove()` only at shutdown).
- The darwin dock tile follows the window through the close-guard funnel: `hideWindow` drops it (after the window hide — the Accessory flip strips the menu bar, never while the window is on screen) and every `showWindow` reveal restores it (idempotent `Regular`). No other platform has a dock tile to toggle.
- No Wails runtime call is ever made synchronously from the AppKit main thread (wails#6214 — the darwin `ExecJS` over-release). The tray menu click callback and the close guard's intercepted-quit emit hop onto a goroutine before touching the runtime; `App.emit`'s doc comment carries the contract for future main-thread call sites.
- Every post-launch native mutation rides `trayOnMain`; the enqueue never blocks.
- No controller call is ever made while holding the tray manager's mutex; the safety poll is joined outside the lock.
- The mount/unmount/shutdown transitions are serialized (`transitionMu`) and the safety-poll handle slots are single-occupancy: exactly one poll loop exists at any time, nothing Mounts past `Destroy`, and no transition goroutine is orphaned.
- The tray's emit-funnel observer never blocks, alters, or fails an emit (panic-isolated through `invokeEventTap`).
- The tray never bypasses the exit guard: the Exit item's quit funnels through `ShouldPreventClose`.
- `minimize_to_tray` defaults to false (the on-disk zero value); a missing, malformed or below-minimum `window_state.json` reads as a plain off and never blocks startup or the Settings surface.
- Every `window_state.json` writer funnels through `UpdateWindowState` (the locked read-modify-write) — a geometry persist can neither clobber the flag nor be clobbered by it.
- The tray RPC's persist and its live-apply hook are ONE serialized step (`UpdateWindowStateNotifying`, the same `windowStateMu` critical section): the apply order equals the persist order, so the live tray never diverges from the file even under concurrent opposite flips.
- The tray's status derivation stays the Go double of `frontend/src/lib/activeSessions.ts` (the parity tables in `tray_status_test.go` mirror `activeSessions.test.ts`; drift between the two tables is a spec-level finding in this file).
- The session-row click emits the same `notification_clicked` event and payload shape as the system-notification click path (reveal-before-notify in both).
- A tray host failure degrades: the app boots, the Settings toggle keeps working, the mount re-attempts on the next flag flip; the close path falls back to the exit guard when the tray is not live. A tray CRASH degrades too: the next launch's self-heal guard starts windowed with the flag turned off (one `tray_crash_loop_guard` toast — emitted mid-Startup AND pulled on mount/`backend:ready` via `GetTrayCrashGuardNotice`, so the pre-subscription event drop cannot lose it), never a boot loop.
- No test ever creates a native status item or makes a native call: both controllers are compiled (the gogpu one on every platform, the native one on darwin), the manager and RPC paths are exercised through the `trayController` seam with fakes, the gogpu controller's icon/theme wiring (variant selection, the changed-guard, the dot-preserving re-compose, the watcher's Mount/Unmount/Destroy lifecycle — `tray_theme_test.go`, with `trayPlatform` flipped to linux, windows and darwin (the darwin leg's bar appearance injected through the `trayAppearanceDarkFn` seam) so every branch runs on any host) through the `traySurface` and `dispatch` seams, and the one direct construction — the darwin fail-closed probe test (`tray_darwin_test.go`) — swaps `trayMountProbeFn` so the failing probe precedes any native dispatch.
- The local gates compile only the host platform's file set, so `tray_other_compile_test.go` guards the excluded contexts directly: the single-file cross-builds (`tray_other.go`; `tray_theme.go` + `tray_icon.go`) type-check the build-tag-excluded files' import usage for linux/windows, and `TestPackageDeclsDisjointPerBuildContext` enumerates the build contexts with `go list` (both non-darwin legs, both darwin arches, the in-repo `dev` tag's file partition — cgo on, so `import "C"` files belong to the sets) and asserts every package-level name is declared at most once per context: a cross-context redeclaration (an untagged file taking a platform file's name — the `dbusDialSessionBus` regression) breaks only that platform's CI leg, and a full-package cross-build cannot catch it locally (onnxruntime_go has no cgo-free build, so the desktop package cross-compiles from no dev host).
- No tray menu action mutates model state directly; every action routes through the `trayDeps` seams (`ShowWindow`, `EmitNotificationClick`, `Quit`, `EmitRuntimeError`).

## Configuration

The tray owns no `config.yaml` section. The single knob is the persisted `minimize_to_tray` boolean in `~/.c0wrk/window_state.json` (`WindowBounds.MinimizeToTray`) — the desktop state-file boundary is [ADR-153](../decisions/153-system-tray.md) D8. Read through `GetTraySettings`, written through `SetMinimizeToTray` (a bool carries no value validation — the wire contract is the JSON boolean), applied live by the desktop hook. Timing knobs (`trayDebounceDelay` 500 ms, `traySafetyPoll` 60 s) are compile-time constants, not operator tunables.

## Extension Points

- **A new menu action** — add a `trayMenuHooks` field, a row in `buildNativeMenuSpec` (darwin) / `buildSystrayMenu` (library), and the routing closure in `trayManager.menuHooks`; the rebuild re-binds hooks automatically.
- **A new data source for the rows** — add a `trayDeps` field (nil-tolerant by convention) and fold it in `refresh` / `buildTrayLiveRows`.
- **A new status fill color** — extend `trayDotStatus` + `trayDotPalette` + the `trayBadgeDot` fold; the icon composer is status-generic.
- **A new icon asset** — regenerate via `scripts/regen-tray-icons.sh` (requires librsvg; edit `build/tray-glyph.svg`, keeping exactly its two placeholders — the fill color and the ink group's opacity; any other hex color fails the regeneration loud; `tray_icon_test.go` pins the asset contract, including the separated shapes with the original layering, so a drifted asset fails the build).
- **Swapping a tray backend** — implement `trayController`; everything above the seam (manager, status derivation, click routing, spec) is backend-agnostic. The darwin backend is itself the precedent (a native replacement for a library whose status-item ownership was broken); the recorded library fallback for the non-darwin legs is energye/systray v1.0.3 ([ADR-153](../decisions/153-system-tray.md) Alternatives).

## Related Specs

- [decisions/153-system-tray.md](../decisions/153-system-tray.md) — the tray decisions (library, close-to-tray semantics, quit intent, state-file boundary)
- [contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — `GetTraySettings` / `SetMinimizeToTray` RPCs and the close-guard amendment
- [contracts/event-catalog.md](../contracts/event-catalog.md) — `notification_clicked` (the tray as second emitter), `app:exit_requested`, `runtime_error` (`tray_unavailable`, `tray_crash_loop_guard`), `c0wrk:events:batch`
- [frontend/README.md](frontend/README.md) — the Settings → General tray toggle block
- [frontend/settings-search.md](frontend/settings-search.md) — the `general:tray` corpus unit
- [frontend/system-notifications.md](frontend/system-notifications.md) — the shared `notification_clicked` click path and the reveal-before-notify contract
- [configuration.md](configuration.md) — the desktop state-file boundary (`window_state.json`)
- [decisions/075-single-instance-lock.md](../decisions/075-single-instance-lock.md) — the second-instance relay that reveals a hidden window
- [webview-gpu-policy.md](webview-gpu-policy.md) — the sibling desktop state-file domain (`webview_state.json`) whose RMW discipline `UpdateWindowState` mirrors
