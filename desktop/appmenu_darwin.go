//go:build darwin

package desktop

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa
#import <Cocoa/Cocoa.h>

static void c0wrkHideOtherApplications(void) {
	[[NSApplication sharedApplication] hideOtherApplications:nil];
}

static void c0wrkUnhideAllApplications(void) {
	[[NSApplication sharedApplication] unhideAllApplications:nil];
}
*/
import "C"

import (
	"github.com/wailsapp/wails/v2/pkg/menu"
)

// ApplicationMenu builds the macOS application menu, replacing the Wails
// default so "About c0wrk" emits EventAppOpenSettings instead of popping
// the hardcoded NSAlert (see appmenu.go). The composition mirrors the Wails
// darwin default shape: the app submenu first, then the EditMenu/WindowMenu
// roles, which Wails expands natively on darwin (the non-darwin menu is the
// app submenu alone — newApplicationMenu). Hide Others / Show All have no
// wails runtime API, so they dispatch one-line cgo helpers onto the AppKit
// main thread via trayOnMain. Menu click callbacks run on a Wails-spawned
// goroutine, so the hooks may call a.emit directly.
func ApplicationMenu(a *App) *menu.Menu {
	return menu.NewMenuFromItems(
		appMenuItem(appMenuHooks{
			about:      func() { a.requestOpenSettings(settingsTabAbout) },
			hide:       a.hideApplication,
			hideOthers: func() { trayOnMain(func() { hideOtherApplications() }) },
			showAll:    func() { trayOnMain(func() { unhideAllApplications() }) },
			quit:       a.appMenuQuit,
		}, true),
		menu.EditMenu(),
		menu.WindowMenu(),
	)
}

// hideOtherApplications performs [NSApp hideOtherApplications:]; call only
// on the AppKit main thread (trayOnMain).
func hideOtherApplications() {
	C.c0wrkHideOtherApplications()
}

// unhideAllApplications performs [NSApp unhideAllApplications:]; call only
// on the AppKit main thread (trayOnMain).
func unhideAllApplications() {
	C.c0wrkUnhideAllApplications()
}
