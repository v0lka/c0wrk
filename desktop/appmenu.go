package desktop

// Platform-neutral application-menu construction and its click handlers.
//
// macOS replaces Wails' default App-menu role with a custom submenu (see
// appmenu_darwin.go): the native role only adds an "About" item when
// mac.Options.About is set, and that item hardcodes an NSAlert popup
// (WailsContext.m -About) with no callback hook — the only way to route
// "About c0wrk" through the app is to rebuild the submenu from Go and emit
// a global event the frontend acts on. Linux and Windows use the same frame
// without the darwin-only items and without the Edit/Window role items (see
// appmenu_other.go): Wails v2.16.0 expands roles only in its darwin menu
// code — the Linux processor skips nil-SubMenu entries, but the Windows one
// adds a popup for every top-level item, so role entries would render there
// as two dead empty menus; the roles are carried by the darwin composition
// (appmenu_darwin.go). A nil options.Menu on Linux/Windows means NO menu
// bar — Wails builds no default menu outside darwin. specs/domains/appmenu.md.

import (
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"errors"
	"log/slog"
	"os"

	"github.com/v0lka/c0wrk/backend/config"
)

// EventAppOpenSettings is emitted when the user picks "About <app>" in the
// application menu. The frontend opens the Settings modal at the tab named
// in the openSettingsPayload.
const EventAppOpenSettings = "app:open_settings"

// settingsTabAbout names the About tab of the Settings modal — the tab the
// app-menu About item opens.
const settingsTabAbout = "about"

// appMenuName is the application display name used by the app submenu
// labels (About <app> / Hide <app> / Quit <app>).
const appMenuName = "c0wrk"

// openSettingsPayload is the EventAppOpenSettings payload. Tab is a
// Settings modal tab id (settingsTabAbout for the app-menu About item).
type openSettingsPayload struct {
	Tab string `json:"tab"`
}

// appMenuHooks carries the click handlers buildAppMenu wires into its
// items. A nil hook leaves the click a no-op, so platform wiring may omit
// handlers it cannot implement without changing the menu shape. Tests
// drive the handlers directly.
type appMenuHooks struct {
	about      func() // About <app>: open the Settings modal at the About tab
	hide       func() // Hide <app>: NSApp hide:
	hideOthers func() // Hide Others: NSApp hideOtherApplications:
	showAll    func() // Show All: NSApp unhideAllApplications:
	quit       func() // Quit <app>: the same quit path as native Cmd+Q
}

// requestOpenSettings emits EventAppOpenSettings asking the frontend to
// open the Settings modal at the named tab.
func (a *App) requestOpenSettings(tab string) {
	a.emit(EventAppOpenSettings, openSettingsPayload{Tab: tab})
}

// appMenuQuit mirrors the native Cmd+Q quit path: wailsRuntime.Quit →
// Frontend.Quit → the close guard. It deliberately does not arm the tray
// exit intent (trayQuit does): the application menu Quit replicates the
// Wails default menu's Quit behavior, which never special-cased
// hide-to-tray, so both entries now behave identically.
func (a *App) appMenuQuit() {
	ctx := a.wailsCtx()
	if ctx == nil {
		a.log().Warn("app menu Quit clicked before the Wails context exists; ignoring")
		return
	}
	if a.quitFn != nil {
		a.quitFn(ctx)
		return
	}
	wailsRuntime.Quit(ctx)
}

// hideApplication performs NSApp hide: via wailsRuntime.Hide. Tests can
// replace the runtime call with hideAppFn.
func (a *App) hideApplication() {
	if a.hideAppFn != nil {
		a.hideAppFn()
		return
	}
	if ctx := a.wailsCtx(); ctx != nil {
		wailsRuntime.Hide(ctx)
	}
}

// clickFn wraps a hook into a menu.Callback; a nil hook stays a no-op so
// the built menu is identical wherever it is built and clicking never
// dereferences a nil handler.
func clickFn(fn func()) menu.Callback {
	return func(*menu.CallbackData) {
		if fn != nil {
			fn()
		}
	}
}

// buildAppMenu builds the application submenu: About / separator / Hide /
// separator / Quit, plus — on darwin only — the AppKit-model Hide Others /
// Show All pair between the two separators (the native App-menu shape,
// driven from Go instead of the hardcoded NSAlert role). Pure: no App state
// is touched; the hooks decide what each click does, and a nil hook leaves
// the click a no-op. darwinExtras gates exactly the two items with no
// non-darwin equivalent (specs/domains/appmenu.md); non-darwin builds pass
// false and never render dead menu entries.
func buildAppMenu(appName string, hooks appMenuHooks, darwinExtras bool) *menu.Menu {
	m := menu.NewMenu()
	m.AddText("About "+appName, nil, clickFn(hooks.about))
	m.AddSeparator()
	m.AddText("Hide "+appName, keys.CmdOrCtrl("h"), clickFn(hooks.hide))
	if darwinExtras {
		m.AddText("Hide Others", keys.Combo("h", keys.OptionOrAltKey, keys.CmdOrCtrlKey), clickFn(hooks.hideOthers))
		m.AddText("Show All", nil, clickFn(hooks.showAll))
	}
	m.AddSeparator()
	m.AddText("Quit "+appName, keys.CmdOrCtrl("q"), clickFn(hooks.quit))
	return m
}

// appMenuItem wraps the app submenu as the menu's first top-level entry:
// the "c0wrk" label with the buildAppMenu composition as its SubMenu;
// darwinExtras gates the AppKit-model items inside it.
func appMenuItem(hooks appMenuHooks, darwinExtras bool) *menu.MenuItem {
	return &menu.MenuItem{Label: appMenuName, SubMenu: buildAppMenu(appMenuName, hooks, darwinExtras)}
}

// newApplicationMenu composes the NON-darwin application menu: the app
// submenu alone — the EditMenu/WindowMenu roles are darwin composition
// (appmenu_darwin.go), since outside darwin Wails never expands them and
// the Windows processor would render them as dead empty menus
// (specs/domains/appmenu.md).
func newApplicationMenu(hooks appMenuHooks) *menu.Menu {
	return menu.NewMenuFromItems(appMenuItem(hooks, false))
}

// menuBarAgentDir is the seam over config.AgentDir so the enablement tests
// can point the fail-soft config read at a fixture directory. Untagged and
// test-referenced on every host (the mountinfo-parser pattern): its only
// production caller is the !darwin ApplicationMenu, but the enablement
// resolution is exercised by untagged tests on all platforms.
var menuBarAgentDir = config.AgentDir

// menuBarEnabled resolves the desktop.menu_bar knob for goos at launch
// time (before wails.Run, so the wails options can carry the menu): the
// config's explicit value wins, an unreadable config fails soft to the
// per-OS default — a config problem must never gate the menu shape away
// from what the platform default promises.
func menuBarEnabled(goos string, logger *slog.Logger) bool {
	if cfg, err := config.Load(config.ConfigPath(menuBarAgentDir())); err == nil {
		return cfg.Desktop.MenuBarEnabled(goos)
	} else if !errors.Is(err, os.ErrNotExist) {
		logger.Warn("application-menu flag unreadable; the per-OS default applies", "error", err)
	}
	return config.DesktopConfig{}.MenuBarEnabled(goos)
}
