//go:build !darwin

package desktop

import (
	"runtime"

	"github.com/wailsapp/wails/v2/pkg/menu"
)

// ApplicationMenu builds the Linux/Windows application menu: the same
// platform-neutral frame as darwin (appmenu_darwin.go) minus the
// AppKit-only items — About (→ app:open_settings), Hide, Quit — and minus
// the Edit/Window role items, which only darwin's menu code expands: the
// Linux menu processor skips nil-SubMenu entries, but the Windows one adds
// a popup for every top-level item, so the roles would render there as two
// dead empty menus (newApplicationMenu composes the submenu alone).
// Enabled by the desktop.menu_bar knob resolved per platform: on by
// default on Windows (a menu bar is the platform idiom), off on Linux
// (specs/domains/appmenu.md). nil leaves options.Menu unset — on these
// platforms that means NO menu bar (Wails builds its default menu only on
// darwin), the pre-R9 behavior the Linux default preserves.
func ApplicationMenu(a *App) *menu.Menu {
	if !menuBarEnabled(runtime.GOOS, a.log()) {
		return nil
	}
	return newApplicationMenu(appMenuHooks{
		about: func() { a.requestOpenSettings(settingsTabAbout) },
		hide:  a.hideApplication,
		quit:  a.appMenuQuit,
	})
}
