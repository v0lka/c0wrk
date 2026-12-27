# Application Menu

## Purpose

The native application menu — the app submenu (About / Hide / Quit, plus the AppKit-model Hide Others / Show All on macOS) with the Edit/Window Wails roles composed on macOS — built from Go for every platform, so the About affordance reaches the in-app Settings dialog through the `app:open_settings` event on all operating systems.

## Key Files

- `desktop/appmenu.go` — the platform-neutral frame: `appMenuItem`/`buildAppMenu` (parameterized by `darwinExtras`), `newApplicationMenu` (the non-darwin composition — the app submenu alone), `EventAppOpenSettings`, `openSettingsPayload`, `requestOpenSettings`, `appMenuQuit`, `hideApplication`, `menuBarEnabled` (the `desktop.menu_bar` resolver) and its `menuBarAgentDir` seam
- `desktop/appmenu_darwin.go` (`//go:build darwin`) — `ApplicationMenu` composes the full darwin menu (app submenu + the EditMenu/WindowMenu roles, expanded natively by Wails' darwin menu code) and wires the darwin hooks: About → event, Hide → `runtime.Hide`, Hide Others / Show All → one-line cgo AppKit helpers dispatched via `trayOnMain` (no Wails-runtime API exists for them)
- `desktop/appmenu_other.go` (`//go:build !darwin`) — `ApplicationMenu` builds the frame without the darwin-only items and without the role items (About / separator / Hide / separator / Quit), gated by the enablement resolution; nil when the knob turns the menu off
- `main.go` — the single wiring point: `Menu: desktop.ApplicationMenu(app)` in the `wails.Run` options
- `backend/config/desktop.go` — the `desktop:` section: `DesktopConfig.MenuBar` (pointer-bool) and the pure `MenuBarEnabled(goos)` default/override resolver
- `frontend/src/hooks/useOpenSettings.ts` — the event's single consumer (mounted once at the app root; validates the payload against the known Settings tabs)

## Behavior

**Menu shape.** `buildAppMenu` composes the app submenu: About / separator / Hide / separator / Quit, with the Hide Others / Show All pair inserted after Hide only when `darwinExtras` is set. The role items are darwin composition: the darwin `ApplicationMenu` builds the app submenu followed by `menu.EditMenu()` and `menu.WindowMenu()`, which Wails v2.16.0 expands natively in its darwin menu code. The non-darwin composition (`newApplicationMenu`) is the `c0wrk` submenu alone — no role items: Wails expands role entries only on darwin, the Linux menu processor adds only top-level items with a non-nil `SubMenu`, and the Windows processor unconditionally adds a popup for every top-level item, so composing the roles outside darwin would render two dead empty menus in the Windows bar while buying nothing anywhere. There is no Wails default menu outside darwin: `processMenus` builds one only on macOS, so a nil `options.Menu` on Linux/Windows means **no menu bar at all** — the pre-R9 state, which the Linux default preserves.

**Click semantics.** About → `requestOpenSettings(settingsTabAbout)` emits the global `app:open_settings` event (`{tab: "about"}`) — the only way to reach the in-app dialog, since outside the webview there is no callback into it. Hide → `runtime.Hide` (window hide; on macOS the Dock/tray reveal paths return, on Windows the tray reveal and the second-launch relay). Quit → `appMenuQuit`, mirroring the native Cmd+Q path (`runtime.Quit` → close guard), deliberately NOT arming the tray exit intent. Hide Others / Show All are darwin-only AppKit calls (cgo helpers on the AppKit main thread).

**Enablement (Linux/Windows).** The `desktop.menu_bar` knob resolves once per launch, before `wails.Run`, fail-soft:

- pointer tri-state per the configuration pointer doctrine — an explicit `true`/`false` wins everywhere the knob applies (an explicit `false` also silences the Windows default);
- `nil` (omitted) = per-OS default: **Windows on** (a menu bar is the platform idiom), **Linux off** (a menu bar is not characteristic of c0wrk-class apps — the default UX stays unchanged; the flag is the opt-in);
- darwin never consults the knob (its menu is always built);
- an unreadable or unparseable config warns once per read and falls back to the per-OS default; a missing config file (fresh install) falls back silently — a config problem must never change what the platform default promises.

## Error Handling

The menu is launch-time UI plumbing: every hook tolerates a nil Wails context (Warn + no-op), a nil hook leaves the click a no-op so a partially wired menu never panics, and the config read failing soft is the only error path (above).

## Invariants

- `buildAppMenu`/`newApplicationMenu` are pure: the menu shape is identical wherever it is built; hooks decide behavior; nil hooks are no-ops.
- The darwin submenu is always the 7-item shape; the non-darwin submenu is always the 5-item shape — Hide Others / Show All never render outside darwin.
- The EditMenu/WindowMenu roles are composed by the darwin build only; the non-darwin composition is the `c0wrk` submenu alone — role entries must never reach the Linux/Windows menu bar (the Windows processor would render them as dead empty menus).
- `app:open_settings` is emitted on every platform that shows the menu (darwin always; Linux/Windows while the knob enables it); the frontend consumer validates the payload and never guesses a fallback tab.
- The enablement is resolved once per launch before `wails.Run`; an in-session config edit does not touch the live menu (the app reads it again at the next start).
- On Linux the default is OFF: a fresh install must observe the same menu-less UX as before the feature landed.

## Configuration

- `desktop.menu_bar` (`*bool`, pointer tri-state; default: per-OS — Windows on, Linux off; darwin ignores it). See `config.example.yaml` and `specs/domains/configuration.md` (pointer doctrine).

## Related Specs

- [contracts/event-catalog.md](../contracts/event-catalog.md) — the `app:open_settings` event contract
- [domains/tray.md](tray.md) — the tray's separate Exit/quit surface and `trayQuit` (does not arm the tray exit intent; the menu Quit mirrors Cmd+Q)
- [domains/configuration.md](configuration.md) — the config domain and pointer-sentinel doctrine
