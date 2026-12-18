package desktop

// Platform-neutral application-menu construction and its click handlers.
//
// macOS replaces Wails' default App-menu role with a custom submenu (see
// appmenu_darwin.go): the native role only adds an "About" item when
// mac.Options.About is set, and that item hardcodes an NSAlert popup
// (WailsContext.m -About) with no callback hook — the only way to route
// "About c0wrk" through the app is to rebuild the submenu from Go and emit
// a global event the frontend acts on. Non-darwin platforms keep the Wails
// default menu (appmenu_other.go returns nil, which leaves options.Menu
// unset so Wails builds its own).

import (
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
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
// Hide Others / Show All / separator / Quit — the native App-menu shape,
// driven from Go instead of the hardcoded NSAlert role. Pure: no App state
// is touched; the hooks decide what each click does.
func buildAppMenu(appName string, hooks appMenuHooks) *menu.Menu {
	m := menu.NewMenu()
	m.AddText("About "+appName, nil, clickFn(hooks.about))
	m.AddSeparator()
	m.AddText("Hide "+appName, keys.CmdOrCtrl("h"), clickFn(hooks.hide))
	m.AddText("Hide Others", keys.Combo("h", keys.OptionOrAltKey, keys.CmdOrCtrlKey), clickFn(hooks.hideOthers))
	m.AddText("Show All", nil, clickFn(hooks.showAll))
	m.AddSeparator()
	m.AddText("Quit "+appName, keys.CmdOrCtrl("q"), clickFn(hooks.quit))
	return m
}

// newApplicationMenu composes the full application menu, mirroring the
// Wails default menu shape (options.processMenus): the app submenu first,
// then the EditMenu and WindowMenu roles.
func newApplicationMenu(hooks appMenuHooks) *menu.Menu {
	return menu.NewMenuFromItems(
		&menu.MenuItem{Label: appMenuName, SubMenu: buildAppMenu(appMenuName, hooks)},
		menu.EditMenu(),
		menu.WindowMenu(),
	)
}
