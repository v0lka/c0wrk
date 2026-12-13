# System Tray

## Purpose

The native menu-bar/taskbar tray icon: a window-close alternative ("minimize to tray"), a live-session status surface (icon dot + session menu), and a quit surface. The tray mounts while the persisted `minimize_to_tray` flag is on and dismounts when it goes off — live, without an app restart. The tray library ([gogpu/systray](https://github.com/gogpu/systray) v0.3.0) is isolated behind a controller seam so the whole lifecycle is unit-testable with a fake and no native tray. Decisions with architectural weight live in [ADR-153](../decisions/153-system-tray.md); this spec owns the behavior.

## Key Files

- `desktop/tray.go` — the controller seam (`trayController`), the production `systrayController` (gogpu) and the not-alive `failedTrayController`, the `trayManager` (flag state, refresh debounce, safety poll, click routing), the `trayDeps` injection surface, and the App seams (`InitTrayHost`, `initTrayRuntime`, `applyMinimizeToTray`, `stopTray`, `trayQuit`, `pendingHITLSessions`)
- `desktop/tray_status.go` — the pure derivation: `deriveTraySessionStatus` / `isLiveTraySession` / `buildTrayLiveRows` / `sortTrayLiveRows` / `aggregateTrayBadgeFlags` / `trayBadgeDot` / `buildTrayMenuModel` — the Go double of `frontend/src/lib/activeSessions.ts`
- `desktop/tray_icon.go` — the icon composer: embedded monochrome glyphs + the runtime status dot (`composeTrayIconPNG`)
- `build/tray-glyph.svg` — the tray glyph source: a monochrome echo of the app icon (its composition mapped 1:1 from `build/appicon.svg` — the triangle behind the square plate, the circle over the plate's corner — with the under figure cut by a transparent moat along the over figure's outline so each contour reads in one color), carrying exactly one placeholder fill color
- `desktop/icon/tray-dark.png`, `desktop/icon/tray-light.png`, `desktop/icon/tray-template.png` — the 64×64 assets rasterized from `build/tray-glyph.svg`
- `scripts/regen-tray-icons.sh` — deterministic asset regeneration (rsvg-convert; any hex color beyond the placeholder fails loud)
- `desktop/tray_darwin.go` — `trayOnMain` (AppKit main-thread dispatch), the host probe, the appearance read, the activation-policy reset
- `desktop/tray_other.go` — non-darwin: inline `trayOnMain`, the Linux session-bus host probe
- `backend/frontend_api_tray.go` — the Settings RPCs `GetTraySettings` / `SetMinimizeToTray` and the `TraySettings` wire shape
- `backend/window_state.go` — `WindowBounds.MinimizeToTray` and the `UpdateWindowState` read-modify-write funnel
- `desktop/exit_guard.go` — the close guard's hide-to-tray branch (`hideToTrayOnClose`, `hideWindow`) and the `trayExitIntent` marker consumed there
- `desktop/app.go` — the App fields (`trayController`, `trayMgr`, `trayEventObserver`, `minimizeToTray`, `trayExitIntent`, `windowHideFn`), the `emit` funnel's second observer slot, `applyMinimizeToTray`
- `main.go` — `InitTrayHost()` before `wails.Run` (the only creation timing the darwin status item accepts)
- `desktop/startup.go`, `desktop/startup_phases.go` — `initTrayRuntime` after `buildFrontendAPI`, `seedMinimizeToTray`, the `OnMinimizeToTrayChanged` hook wiring, `stopTray` in Shutdown
- `frontend/src/api/tray.ts`, `frontend/src/components/settings/TraySettings.tsx` — the Settings → General block (see [frontend/README.md](frontend/README.md))
- `frontend/src/components/settings/search/settingsSearchUnits.ts` — the `general:tray` search unit
- `desktop/tray_test.go`, `desktop/tray_status_test.go`, `desktop/tray_icon_test.go`, `backend/frontend_api_tray_test.go`, `desktop/exit_guard_test.go` — the pins (see Invariants)

## Core Types

```go
// desktop/tray.go — the swappable seam over the tray library. Production:
// systrayController (gogpu/systray); tests: fakes. The manager owns every
// decision; the controller only owns the native object.
type trayController interface {
    Alive() bool               // host accepted the controller?
    HostErr() error            // why not; nil when Alive
    Mount() error              // reveal the icon (idempotent)
    Unmount()                  // conceal without destroying (idempotent)
    Apply(model trayMenuModel, dot trayDotStatus, hooks trayMenuHooks) error
    ReconcileAfterLaunch()     // darwin: restore the Regular activation policy
    Destroy()                  // SHUTDOWN ONLY (removing the last tray stops the AppKit loop)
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

// trayDeps — the injected surface (every field nil-tolerant): ListSessions
// (the cross-project DB snapshot), ActiveSessions (the session manager's
// live-work set), PendingSessions (the desktop HITL pending-map sweep),
// ProjectLabels (the project-id → display-name map, ONE list read per
// refresh), ShowWindow, EmitNotificationClick, Quit, EmitRuntimeError.

// desktop/tray_icon.go — the icon variant + status dot.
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

The native tray object is created exactly once, **before `wails.Run`** on the main OS thread (`main.go` → `App.InitTrayHost` → `newSystrayController`): creating it later leaves a collapsed darwin status item, and gogpu's creation legitimately performs the NSApplication `finishLaunching` dance there. The tray starts **hidden** — the constructor seeds a tooltip, the icon and a placeholder menu directly (on the main thread, pre-Run) so a later `Mount` → `Show` restores exactly this state and the item never flashes empty — `Mount` re-seeds the tooltip itself, because gogpu's `Show` re-creates the status item and restores the stored icon, menu and click wiring but NOT the tooltip. A host that is unavailable (the probe fails) yields the not-alive `failedTrayController` — a placeholder whose every `Mount` fails with the host error — never an error, never a panic: the app must boot regardless. `InitTrayHost` is a ONE-SHOT (an atomic CAS ignores repeat calls): the method rides the Wails binding surface (the generator exports every `App` method), and a second invocation from a binding goroutine would re-create the tray off the main OS thread — a hard darwin crash — and orphan the first status item.

**Mount verifies host liveness per attempt, not only at construction**: `systrayController.Mount` runs the platform's `trayMountProbe` before the native `Show`. On Linux the construction probe only proves the session bus connects — gogpu ALSO swallows a failed SNI registration with the watcher (a Warn and a background re-register if a watcher ever starts), so the mount additionally verifies the `org.kde.StatusNotifierWatcher` name owner and fails closed when it is absent: the manager's `mounted` flag is what the close guard trusts before hiding the window, and with no watcher (stock GNOME without the AppIndicator extension, a bare WM) the icon would never appear — a hidden window with no tray to restore it from. Per-attempt (a bar starting after the app is picked up on the next flag flip or relaunch), never a one-shot boot decision.

**Mount/unmount is `Show()`/`Hide()`** — never `Remove()` while the app is live: removing the only tray sends `[NSApp stop:]` and kills the Wails run loop. `Remove()` runs only in `Destroy()`, from `App.Shutdown` (`stopTray`, right after the event-batcher flush) — the one moment it is safe (the AppKit loop is already ending).

Every post-launch native mutation rides `trayOnMain`: on darwin an async `dispatch_async` onto the AppKit main queue through a Go closure registry (FIFO order preserved; never blocks the caller); on Linux/Windows it runs inline (the SNI/godbus and Shell_NotifyIcon backends are thread-tolerant). The enqueue never blocks, so a goroutine can never deadlock against a click callback already running on the main thread.

gogpu's pre-Run creation unconditionally promotes the app to the Accessory activation policy (no dock icon) and Wails' launch does not undo it — `ReconcileAfterLaunch` (called from `initTrayRuntime` once the Wails loop pumps) resets the policy to Regular so the dock icon stays. It runs regardless of the flag: the native object exists either way.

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
- `initTrayRuntime` (Startup, after `buildFrontendAPI`) completes the wiring: the manager over the real data/action seams, the emit-funnel observer, the activation-policy reconciliation, and the initial mount when the seeded flag is on. A missing controller (`InitTrayHost` never called — every test fixture) leaves the whole subsystem inert.
- Shutdown: `stopTray` stops the debounce and the safety poll (joined), then `Destroy` removes the native object — under the same transition lock, so an in-flight `setEnabled` completes first and nothing Mounts past `Destroy`.

### Refresh — the event tap and the safety poll

The tray refreshes from three sources folded per refresh: the cross-project DB snapshot (`ListAllSessions`), the session manager's live-work set (running task or in-flight manual compaction), and the desktop HITL pending-map sweep (`pendingHITLSessions` — the Go double of the frontend's `GetPendingActions` override sweep over the seven pending maps; knowledge the message store cannot supply for sessions whose chat was never loaded).

Two refresh triggers:

- **The event tap** — the tray's observer on the `App.emit` funnel (`trayEventObserver`, the second observer slot beside the web-access tap, both through `invokeEventTap`'s panic isolation): every session event rides `c0wrk:events:batch` envelopes, and the global `sessions:changed` push mirrors task lifecycle. Either name arms a **500 ms debounce** (burst-collapsing `time.AfterFunc`); irrelevant event names are dropped before touching the timer; the debounce arms only while mounted, and a disable or shutdown **stops an armed timer** (a late fire never reaches an unmounted or destroyed tray — `refresh` re-checks the mounted/closed gate).
- **The 60 s safety poll** — a ticker while mounted; the backstop for anything the tap could miss (a dropped batch, a rename outside the funnel).

`refresh` is lock-free by design and re-derives everything: rows → aggregate flags → the dot → the menu model → `Apply` (full menu rebuild + icon push).

### Icons and the status dot

The base glyphs are three monochrome 64×64 PNGs (dark `#1F242A` for a light OS theme, light `#B3BBC7` for a dark OS theme, and the black template variant) rasterized from `build/tray-glyph.svg` — a dedicated single-color source, NOT the color app icon. The glyph is the app icon's own composition mapped 1:1 onto the glyph canvas (every figure at the original's exact geometry: the triangle path with its outline stroke, the 240×240 rounded square, the corner disk) and layered as the original draws it — the triangle BEHIND the plate (its apex wedge over the plate's top edge and its sliver outside the left edge are the visible parts), the circle over the plate's bottom-right corner. A 3-unit transparent moat is cut from the under figure along the over figure's outline, so the plate's contour reads across the triangle and the circle against the plate: the shapes stay distinguishable even though the whole glyph is one color (the separation lives in the alpha mask, never in a second color). The glyph leaves the bottom-left corner transparent. `composeTrayIconPNG(variant, dot)` composes the dot over that corner in pure Go (`image/draw`, stateless, embedded bytes never mutated) and returns PNG bytes.

The icon carries **one** status dot — the fold of the aggregate badge flags in the radar badge cluster's color order: error (red `#E45649`) > warning (yellow `#C18401`) > ok (green `#50A14F`) > idle/paused (gray `#696C77`) > no dot. The colors are the default light-theme semantic tokens, fixed (the tray renders on OS chrome whose theme the app cannot follow; the set reads on both light and dark menu bars). Unknown status values draw no dot (fail-soft).

Per-platform icon strategy (`trayPlatform`, a package var so any-platform tests exercise every branch):

- **darwin** — a NON-template icon (the status dot must keep its color; a template image renders as a monochrome mask) whose dark/light variant follows the menu bar's effective appearance, re-read on every `Apply` — a mid-session OS theme flip heals on the next refresh (≤ the safety poll). The template variant exists for completeness (the asset contract) but is not pushed on darwin.
- **Windows** — the auto-switching pair: `SetIcon` carries the light-theme glyph (dark variant) and `SetDarkModeIcon` the dark-theme one; the OS flips them on `WM_SETTINGCHANGE`.
- **Linux (SNI)** — best-effort single light glyph (reads on the dark panels mainstream environments ship).

A composition failure (an unknown variant — impossible with the constants) degrades to keeping the previous icon with a Warn.

### Menu

```
┌─────────────────────────────┐
│ Open c0wrk                  │  ── reveal + raise the window
├─────────────────────────────┤
│ Project • Session           │  ── live session rows, urgent-first,
│ Project • Session           │     then most recent activity;
│ …                           │     click → reveal + navigate
│ (No active sessions)        │  ── disabled placeholder when zero rows
├─────────────────────────────┤
│ Exit                        │  ── quit through the exit guard
└─────────────────────────────┘
```

The rows mirror the sidebar radar dropdown's rows: every live session (`isLiveTraySession` — the Go double of the frontend's `isLiveSession`), sorted urgent-first (pending/failed) then by recency, labeled `Project • Session` (the bare session name for CHAT/No-Project sessions, unknown projects, and lookup failures — fail-soft, like the radar's fallback). The empty label "No active sessions" is the radar's empty state verbatim.

Every `Apply` rebuilds the whole menu (`SetMenu` with a fresh `*systray.Menu`) — the spike's strategy C: the row set is structural state, and a full rebuild avoids gogpu's "ghost item" trap (`Menu.Add` after `SetMenu` without a re-attach stays invisible until the next `SetMenu`). The hooks arrive fresh with every Apply (the rebuild re-binds them); nil hooks are tolerated (a click becomes a no-op) — the constructor's placeholder menu relies on it.

### Click matrix

| Surface | Action |
| ------- | ------ |
| Icon click | opens the menu (a menu is always attached — there is no bare `OnClick` handler; on SNI `ItemIsMenu=true` does the same). The darwin spike: left-click with a menu opens the menu and does NOT fire `OnClick`; right-click fires no callback ever. |
| **Open c0wrk** | `showWindow` — reveal + raise + focus (the shared funnel) |
| **Session row** | `showWindow` FIRST (reveal-before-notify — the same contract as the system-notification click path: a busy or reloaded webview may drop the event), then emit the EXISTING `notification_clicked` global event with `{session_id, project_id}` — the same payload and event the notification click path emits, so the frontend navigates identically from either surface |
| **Exit** | `trayQuit` — arms the `trayExitIntent` one-shot marker, then a graceful `runtime.Quit` that funnels through `ShouldPreventClose` (the exit guard), never bypassing it. No live Wails context (a click before Startup finished): the click is ignored with a Warn. |

While `minimize_to_tray` is on, the tray's **Exit** item is the app's quit surface (see [ADR-153](../decisions/153-system-tray.md) D4); every tray click (and the second-instance relay, [ADR-075](../decisions/075-single-instance-lock.md)) reveals a hidden window again.

### Platform matrix

| | darwin | Windows | Linux (SNI) |
| - | ------ | ------- | ----------- |
| Backend | gogpu/systray over goffi FFI (pure Go, no added cgo) | gogpu/systray (Shell_NotifyIcon) | gogpu/systray SNI client on a private D-Bus connection |
| Host probe | `NSStatusBar systemStatusBar` exists | always ok | session bus connects at construction (the library's `New()` swallows Create errors — without the probe a headless session would silently mount nothing), PLUS the `org.kde.StatusNotifierWatcher` name owner verified per mount attempt (gogpu swallows a failed SNI registration too — a missing watcher must fail the mount closed, not leave an invisible icon the close guard would trust) |
| Post-launch mutations | `trayOnMain` (AppKit main queue, async, FIFO) | inline | inline (godbus self-dispatches) |
| Icon | non-template, appearance-driven variant (re-read per Apply) | auto-switching pair (`SetIcon` + `SetDarkModeIcon`) | best-effort single light glyph |
| Click surface | menu (left-click with a menu opens it) | menu | menu (`ItemIsMenu=true`) |
| Headless / no host | failedTrayController → not-live + one `runtime_error` toast (`tray_unavailable`) per mount attempt | n/a | failedTrayController → not-live + toast |

The cgo darwin integration (`tray_darwin.go`) follows the `powerstate_darwin.go` pattern: desktop already links Foundation/AppKit on darwin; on other platforms the file is build-tag-excluded (`tray_other.go`).

### Fail-safes

- **Host unavailable at mount time** (the darwin/windows construction probe, or Linux's per-mount SNI-watcher check — stock GNOME without the AppIndicator extension, a bare WM) → the manager stays unmounted, logs a Warn, and raises exactly one `runtime_error` toast (`error_code: "tray_unavailable"`) per attempt — no panic, the app keeps running; a later flag flip re-attempts the mount. The toast rides the nil-tolerant `EmitRuntimeError` seam: a missing seam degrades to the Warn alone (the trayDeps nil-tolerance contract), never a panic.
- **Corrupt / missing `window_state.json`** → the load resolves to the defaults (flag off), never an error — a corrupt state file must not take the Settings surface or startup down; the next `SetMinimizeToTray` heals the file.
- **Fail-soft refresh sources** — a store error contributes an empty session list; a project-list lookup failure renders the bare session names (Warn). A refresh is never worth an interruption.
- **The observer can never break an emit** — the tray's event tap rides `invokeEventTap`'s panic isolation (the web-access tap's contract: never block, alter, or fail the emit); a panicking observer is logged and the emit continues.
- **Deadlock rule** — no controller call while holding the manager mutex; the safety poll is joined outside the lock. The transition mutex is taken before the manager mutex (never the reverse) and nothing on the click path takes it, so serializing transitions across controller calls cannot deadlock.
- **Icon/menu apply failures** degrade (previous icon kept + Warn; the manager logs an Apply error) — never a crash.
- **Close-guard fallback** — with the flag on but the tray NOT live (host unavailable, or the manager not yet wired), a window close falls back to today's exit-guard behavior: the window is never hidden with no way back (see [desktop-frontend.md](../contracts/desktop-frontend.md) Close guard).
- **The tray never bypasses the exit guard** — `Exit` quits through `runtime.Quit` → `ShouldPreventClose`; an intercepted quit with live sessions opens the confirmation modal like every other quit path.
- **Shutdown ordering** — the tray stops after the event-batcher flush (the final events still refresh it if they land) and before the notification cleanup; `Remove` is only safe there.

## Flow

```
main.go: InitTrayHost ──────────► native tray created (hidden, seeded)     [pre-wails.Run]
        │
wails.Run ──► App.Startup
        │      ├─ buildFrontendAPI: seedMinimizeToTray + OnMinimizeToTrayChanged hook
        │      ├─ initTrayRuntime: manager + emit-funnel observer
        │      │      ├─ ReconcileAfterLaunch (darwin dock restore)
        │      │      └─ flag on ──► setEnabled(true) ──► Mount (Show) + refresh + poll
        │
  runtime: emit funnel ──► trayEventObserver ──► 500 ms debounce ─┐
  (c0wrk:events:batch / sessions:changed)                          ├──► refresh
  safety poll (60 s, while mounted) ───────────────────────────────┘
        │  ListAllSessions + ActiveSessions + pendingHITLSessions
        ▼  buildTrayLiveRows → aggregateTrayBadgeFlags → trayBadgeDot → buildTrayMenuModel
        Apply(model, dot, hooks) ── trayOnMain ──► SetMenu + icon push

  Settings flip: SetMinimizeToTray RPC ──► persist (RMW) ──► hook ──► applyMinimizeToTray
        ──► setEnabled ──► Mount/Unmount (live)

  Window close: ShouldPreventClose ──► hideToTrayOnClose? ──► hideWindow (WindowHide)
        (flag on ∧ tray live ∧ no quit intent)     else ──► today's exit guard

  Tray Exit: menu click ──► trayQuit (trayExitIntent one-shot) ──► runtime.Quit
        ──► ShouldPreventClose ──► exit guard (modal on live work / hide-skip bypass)

  Shutdown: stopEventBatcher ──► stopTray (debounce+poll join, Destroy/Remove)
```

## Invariants

- The native tray object is created exactly once, before `wails.Run`, on the main OS thread; it is never created or `Remove()`d while the app is live — mount/unmount is `Show()`/`Hide()`, `Remove()` runs only at shutdown.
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
- A tray host failure degrades: the app boots, the Settings toggle keeps working, the mount re-attempts on the next flag flip; the close path falls back to the exit guard when the tray is not live.
- The tray library is never constructed in tests — the production controller is compiled but only exercised through the `trayController` seam with fakes.
- No tray menu action mutates model state directly; every action routes through the `trayDeps` seams (`ShowWindow`, `EmitNotificationClick`, `Quit`, `EmitRuntimeError`).

## Configuration

The tray owns no `config.yaml` section. The single knob is the persisted `minimize_to_tray` boolean in `~/.c0wrk/window_state.json` (`WindowBounds.MinimizeToTray`) — the desktop state-file boundary is [ADR-153](../decisions/153-system-tray.md) D8. Read through `GetTraySettings`, written through `SetMinimizeToTray` (a bool carries no value validation — the wire contract is the JSON boolean), applied live by the desktop hook. Timing knobs (`trayDebounceDelay` 500 ms, `traySafetyPoll` 60 s) are compile-time constants, not operator tunables.

## Extension Points

- **A new menu action** — add a `trayMenuHooks` field, a row in `buildSystrayMenu`, and the routing closure in `trayManager.menuHooks`; the rebuild re-binds hooks automatically.
- **A new data source for the rows** — add a `trayDeps` field (nil-tolerant by convention) and fold it in `refresh` / `buildTrayLiveRows`.
- **A new status dot color** — extend `trayDotStatus` + `trayDotPalette` + the `trayBadgeDot` fold; the icon composer is status-generic.
- **A new icon asset** — regenerate via `scripts/regen-tray-icons.sh` (requires librsvg; edit `build/tray-glyph.svg`, keeping exactly its one placeholder fill — any other hex color fails the regeneration loud; `tray_icon_test.go` pins the asset contract, including the separated shapes with the original layering, so a drifted asset fails the build).
- **Swapping the tray library** — implement `trayController`; everything above the seam (manager, status derivation, click routing, spec) is library-agnostic. The recorded fallback is energye/systray v1.0.3 ([ADR-153](../decisions/153-system-tray.md) Alternatives).

## Related Specs

- [decisions/153-system-tray.md](../decisions/153-system-tray.md) — the tray decisions (library, close-to-tray semantics, quit intent, state-file boundary)
- [contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — `GetTraySettings` / `SetMinimizeToTray` RPCs and the close-guard amendment
- [contracts/event-catalog.md](../contracts/event-catalog.md) — `notification_clicked` (the tray as second emitter), `app:exit_requested`, `runtime_error` (`tray_unavailable`), `c0wrk:events:batch`
- [frontend/README.md](frontend/README.md) — the Settings → General tray toggle block
- [frontend/settings-search.md](frontend/settings-search.md) — the `general:tray` corpus unit
- [frontend/system-notifications.md](frontend/system-notifications.md) — the shared `notification_clicked` click path and the reveal-before-notify contract
- [configuration.md](configuration.md) — the desktop state-file boundary (`window_state.json`)
- [decisions/075-single-instance-lock.md](../decisions/075-single-instance-lock.md) — the second-instance relay that reveals a hidden window
- [webview-gpu-policy.md](webview-gpu-policy.md) — the sibling desktop state-file domain (`webview_state.json`) whose RMW discipline `UpdateWindowState` mirrors
