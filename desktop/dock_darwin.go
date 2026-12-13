//go:build darwin

package desktop

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation -framework AppKit

#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>

// c0wrkDockSetIconHidden flips NSApplication's activation policy: Accessory
// removes the dock tile (with the menu bar) for a window hidden to the tray,
// Regular restores both on reveal. Main thread only.
static void c0wrkDockSetIconHidden(int hidden) {
	NSApplication *app = [NSApplication sharedApplication];
	if (app == nil) {
		return;
	}
	if (hidden) {
		[app setActivationPolicy:NSApplicationActivationPolicyAccessory];
	} else {
		[app setActivationPolicy:NSApplicationActivationPolicyRegular];
	}
}
*/
import "C"

// dockIconHide drops the dock tile for a hide-to-tray pass; dockIconRestore
// brings it back on reveal. Both dispatch to the AppKit main queue (trayOnMain
// — never block the caller, never touch AppKit on the calling goroutine, so
// the calls are inert without a pumping run loop, e.g. under `go test`).
// See specs/domains/tray.md (dock tile).
func dockIconHide() {
	trayOnMain(func() { C.c0wrkDockSetIconHidden(1) })
}

// dockIconRestore re-arms the Regular activation policy. Idempotent: a reveal
// of an already-Regular app (every startup reveal) changes nothing.
func dockIconRestore() {
	trayOnMain(func() { C.c0wrkDockSetIconHidden(0) })
}
