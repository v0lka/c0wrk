//go:build darwin

package desktop

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation -framework AppKit

#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>
#import <dispatch/dispatch.h>

// c0wrkTrayRunMainFn is implemented in Go (see the //export below); the
// dispatch block calls it with the registry index of the pending closure.
extern void c0wrkTrayRunMainFn(int idx);

// c0wrkTrayDispatchMain enqueues idx onto the AppKit main queue. The block
// calls back into Go, which runs the registered closure. The main queue is
// FIFO, so the controller's call order (icon apply before Show, a refresh's
// SetMenu before a later Hide) is preserved. NEVER blocks the caller.
static void c0wrkTrayDispatchMain(int idx) {
	dispatch_async(dispatch_get_main_queue(), ^{
		c0wrkTrayRunMainFn(idx);
	});
}

// c0wrkTrayHostAvailable: the status bar exists (a GUI session). The tray
// library's own Create() failure is swallowed by its New(), so the host is
// probed here before the tray object is created.
static BOOL c0wrkTrayHostAvailable(void) {
	return [NSStatusBar systemStatusBar] != nil;
}

// c0wrkTrayAppearanceDark reports the menu bar's effective appearance.
// Main-thread only (AppKit state); call from inside trayOnMain.
static BOOL c0wrkTrayAppearanceDark(void) {
	NSApplication *app = [NSApplication sharedApplication];
	if (app == nil) {
		return NO;
	}
	NSAppearance *appearance = [app effectiveAppearance];
	if (appearance == nil) {
		return NO;
	}
	NSString *name = [appearance name];
	return name != nil && [name containsString:@"Dark"];
}

// c0wrkTrayResetActivationPolicy: creating the tray promotes the app to
// Accessory (no dock icon) before Wails launches, and Wails' own launch
// does not undo it — a regular dock-visible app resets the policy here.
// Main-thread only; call from inside trayOnMain.
static void c0wrkTrayResetActivationPolicy(void) {
	NSApplication *app = [NSApplication sharedApplication];
	if (app == nil) {
		return;
	}
	if ([app activationPolicy] == NSApplicationActivationPolicyAccessory) {
		[app setActivationPolicy:NSApplicationActivationPolicyRegular];
	}
}
*/
import "C"

import (
	"errors"
	"sync"
)

// The Go-side registry behind c0wrkTrayDispatchMain: dispatch blocks carry
// only an int, so closures are parked here and looked up (and removed) when
// the block runs on the main thread. Entries are never observable outside
// the registry; a block whose entry is gone (cannot happen — entries are
// only added by trayOnMain) is a no-op.
var (
	trayMainMu  sync.Mutex
	trayMainFns = map[int]func(){}
	trayMainSeq int
)

// c0wrkTrayRunMainFn is the C→Go callback the dispatched block invokes.
//
//export c0wrkTrayRunMainFn
func c0wrkTrayRunMainFn(idx C.int) {
	trayMainMu.Lock()
	fn := trayMainFns[int(idx)]
	delete(trayMainFns, int(idx))
	trayMainMu.Unlock()
	if fn != nil {
		fn()
	}
}

// trayOnMain runs fn on the AppKit main thread, asynchronously (the Wails
// run loop pumps the queue). The tray library's SetMenu/SetIcon/Show/Hide
// and status-item creation are not main-thread-safe on darwin — every
// controller mutation after the pre-Run construction rides this dispatch.
// The enqueue never blocks, so a goroutine can never deadlock against a
// click callback already running on the main thread.
func trayOnMain(fn func()) {
	trayMainMu.Lock()
	trayMainSeq++
	idx := trayMainSeq
	trayMainFns[idx] = fn
	trayMainMu.Unlock()
	C.c0wrkTrayDispatchMain(C.int(idx))
}

// trayHostProbe reports whether a native tray host exists. On darwin a
// Wails GUI session always has AppKit; the probe guards the degenerate
// no-status-bar case the library would otherwise swallow.
func trayHostProbe() error {
	if !bool(C.c0wrkTrayHostAvailable()) {
		return errors.New("NSStatusBar unavailable (no GUI session)")
	}
	return nil
}

// trayMountProbe is the per-mount host-liveness check: on darwin the
// construction-time NSStatusBar probe already covered the host and the
// status item exists from construction — nothing further to verify (the
// Linux SNI-watcher check is the reason the seam exists).
func trayMountProbe() error { return nil }

// trayAppearanceDark reports the menu bar's effective appearance. MUST be
// called on the main thread — i.e. from inside a trayOnMain closure.
func trayAppearanceDark() bool {
	return bool(C.c0wrkTrayAppearanceDark())
}

// trayResetActivationPolicy restores the Regular activation policy (dock
// icon) if the tray library's pre-Run creation left the app as Accessory.
// MUST be called on the main thread — i.e. from inside a trayOnMain closure.
func trayResetActivationPolicy() {
	C.c0wrkTrayResetActivationPolicy()
}
