//go:build darwin

package desktop

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation -framework AppKit

#import <stdlib.h>
#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>
#import <dispatch/dispatch.h>
#import <objc/objc.h>
#import <objc/runtime.h>

// objc_retain/objc_release are exported by libobjc but not declared by
// the SDK's public headers (they sit behind availability gating), so the
// ownership calls below declare them manually.
extern void* objc_retain(void* obj);
extern void objc_release(void* obj);

// c0wrkTrayRunMainFn is implemented in Go (see the //export below); the
// dispatch block calls it with the registry index of the pending closure.
extern void c0wrkTrayRunMainFn(int idx);

// c0wrkTrayMenuClicked is implemented in Go (see the //export below); the
// menu target's IMP calls it with the clicked item's tag.
extern void c0wrkTrayMenuClicked(long tag);

// c0wrkTrayAppearanceFlip is implemented in Go (see the //export below);
// the KVO observer's IMP calls it on a menu bar appearance flip.
extern void c0wrkTrayAppearanceFlip(void);

// c0wrkTrayDispatchMain enqueues idx onto the AppKit main queue. The block
// calls back into Go, which runs the registered closure. The main queue is
// FIFO, so the controller's call order (icon apply before a menu swap, a
// refresh's menu before a later unmount) is preserved. NEVER blocks the
// caller.
static void c0wrkTrayDispatchMain(int idx) {
	dispatch_async(dispatch_get_main_queue(), ^{
		c0wrkTrayRunMainFn(idx);
	});
}

// c0wrkTrayHostAvailable: the status bar exists (a GUI session).
static BOOL c0wrkTrayHostAvailable(void) {
	return [NSStatusBar systemStatusBar] != nil;
}

// c0wrkTrayAppearanceDark reports the appearance a status item should
// draw for — the item button's effectiveAppearance, the application's as
// the NULL-p fallback (specs/domains/tray.md, "Icons and the status
// fill"). Main-thread only; call inside trayOnMain.
static BOOL c0wrkTrayAppearanceDark(void* p) {
	NSAppearance *appearance = nil;
	if (p != NULL) {
		NSStatusItem* item = (NSStatusItem*)p;
		NSStatusBarButton* btn = [item button];
		if (btn != nil) {
			appearance = [btn effectiveAppearance];
		}
	}
	if (appearance == nil) {
		NSApplication *app = [NSApplication sharedApplication];
		if (app != nil) {
			appearance = [app effectiveAppearance];
		}
	}
	if (appearance == nil) {
		return NO;
	}
	NSString *name = [appearance name];
	return name != nil && [name containsString:@"Dark"];
}

// c0wrkTrayAppearanceObserverIMP is C0wrkTrayTarget's KVO delivery IMP
// (the "v@:@@@^v" encoding of
// observeValueForKeyPath:ofObject:change:context:); only
// button.effectiveAppearance is ever observed, and the flip forwards to
// Go on the AppKit main thread.
static void c0wrkTrayAppearanceObserverIMP(id self, SEL _cmd, NSString* keyPath, id object, NSDictionary* change, void* context) {
	(void)self; (void)_cmd; (void)object; (void)change; (void)context;
	if (keyPath != nil && [keyPath isEqualToString:@"button.effectiveAppearance"]) {
		c0wrkTrayAppearanceFlip();
	}
}

// c0wrkMenuClickedIMP is the IMP for C0wrkTrayTarget's c0wrkMenuClicked:.
// Menu tracking runs it on the main thread; the tag routes to the Go
// registry. Signature "v@:@".
static void c0wrkMenuClickedIMP(id self, SEL _cmd, id sender) {
	(void)self; (void)_cmd;
	if (sender != nil) {
		c0wrkTrayMenuClicked((long)[(NSMenuItem*)sender tag]);
	}
}

// c0wrkTrayTargetShared is the single menu target instance. NSMenuItem does
// NOT retain its target, so this +1 reference is the lifetime owner; it is
// never released (one tray per process, InitTrayHost's one-shot).
static id c0wrkTrayTargetShared = nil;

// c0wrkTrayEnsureTarget registers the menu-target class once and creates
// the shared instance. Called from menu building and appearance
// observation on the main thread; the class carries both IMPs the tray
// needs (menu click, KVO delivery).
static void c0wrkTrayEnsureTarget(void) {
	static dispatch_once_t once;
	dispatch_once(&once, ^{
		Class cls = objc_allocateClassPair([NSObject class], "C0wrkTrayTarget", 0);
		if (cls == NULL) {
			return;
		}
		class_addMethod(cls, @selector(c0wrkMenuClicked:), (IMP)c0wrkMenuClickedIMP, "v@:@");
		class_addMethod(cls, @selector(observeValueForKeyPath:ofObject:change:context:), (IMP)c0wrkTrayAppearanceObserverIMP, "v@:@@@^v");
		objc_registerClassPair(cls);
		c0wrkTrayTargetShared = [[cls alloc] init];
	});
}

// c0wrkTrayObserveAppearance registers the shared target as a KVO
// observer of the item's button.effectiveAppearance. MUST be balanced by
// c0wrkTrayUnobserveAppearance before the item is released (a dangling
// KVO observer crashes). Main thread only.
static void c0wrkTrayObserveAppearance(void* p) {
	if (p == NULL) {
		return;
	}
	c0wrkTrayEnsureTarget();
	[(NSStatusItem*)p addObserver:c0wrkTrayTargetShared
	               forKeyPath:@"button.effectiveAppearance"
	                  options:NSKeyValueObservingOptionNew
	                  context:NULL];
}

// c0wrkTrayUnobserveAppearance removes the observer registered by
// c0wrkTrayObserveAppearance. Main thread only; nil-tolerant.
static void c0wrkTrayUnobserveAppearance(void* p) {
	if (p == NULL) {
		return;
	}
	@autoreleasepool {
		[(NSStatusItem*)p removeObserver:c0wrkTrayTargetShared
		                     forKeyPath:@"button.effectiveAppearance"];
	}
}

// c0wrkTrayCreateItem creates a status item and RETURNS AN OWNED
// REFERENCE (+1 via objc_retain). The caller must eventually pass it to
// c0wrkTrayRemoveItem. The retain is load-bearing: statusItemWithLength:
// hands back a pointer the caller does not own, and nobody else keeps it
// alive — without the retain the object is freed at the enclosing
// autorelease-pool drain and every later mutation (menu, icon, tooltip)
// messages a dangling pointer (the crash this controller replaced).
// Main thread only.
static void* c0wrkTrayCreateItem(void) {
	id bar = [NSStatusBar systemStatusBar];
	if (bar == nil) {
		return NULL;
	}
	id item = [bar statusItemWithLength:NSVariableStatusItemLength];
	if (item == nil) {
		return NULL;
	}
	return objc_retain(item);
}

// c0wrkTrayRemoveItem removes the item from the status bar (releases the
// bar's association; the menu and icon it held go with it) and drops the
// caller's reference. Removing an item does NOT stop the application —
// unlike the library Destroy this never touches [NSApp stop:].
// Main thread only; nil-tolerant.
static void c0wrkTrayRemoveItem(void* p) {
	if (p == NULL) {
		return;
	}
	id item = (id)p;
	[[NSStatusBar systemStatusBar] removeStatusItem:item];
	objc_release(item);
}

// c0wrkTraySetTooltip sets the status-item button's hover tooltip.
// Main thread only.
static void c0wrkTraySetTooltip(void* p, const char* text) {
	if (p == NULL || text == NULL) {
		return;
	}
	NSStatusItem* item = (NSStatusItem*)p;
	id btn = [item button];
	if (btn == nil) {
		return;
	}
	NSString* s = [NSString stringWithUTF8String:text];
	[btn setToolTip:s];
}

// c0wrkTraySetIcon sets the status-item button's image from PNG bytes
// (composited by composeTrayIconPNG; a template image is deliberately NOT
// used — the status fill must keep its color). Main thread only.
static void c0wrkTraySetIcon(void* p, const void* bytes, long len) {
	if (p == NULL || bytes == NULL || len <= 0) {
		return;
	}
	NSStatusItem* item = (NSStatusItem*)p;
	id btn = [item button];
	if (btn == nil) {
		return;
	}
	NSData* data = [NSData dataWithBytes:bytes length:(NSUInteger)len];
	NSImage* img = [[NSImage alloc] initWithData:data];
	if (img == nil) {
		return;
	}
	[img setSize:NSMakeSize(22, 22)];
	[btn setImage:img];
	[img release];
}

// c0wrkTrayMenuNew returns an owned NSMenu reference (+1). The caller adds
// items and hands the menu to c0wrkTraySetMenu, which balances the
// reference. Autoenabling is OFF: with it on (the NSMenu default), menu
// validation re-enables every item whose target responds to its action —
// our shared target responds to all of them, so the disabled
// "No active sessions" placeholder row would render enabled no matter
// what setEnabled: said. Main thread only.
static void* c0wrkTrayMenuNew(void) {
	NSMenu* menu = [[NSMenu alloc] init];
	[menu setAutoenablesItems:NO];
	return menu;
}

// c0wrkTrayMenuAddItem appends a titled, tag-carrying item routed to the
// shared target. The menu retains the item; the local alloc reference is
// released here. Main thread only.
static void c0wrkTrayMenuAddItem(void* m, const char* title, long tag, int enabled) {
	if (m == NULL || title == NULL) {
		return;
	}
	c0wrkTrayEnsureTarget();
	NSString* s = [NSString stringWithUTF8String:title];
	NSMenuItem* it = [[NSMenuItem alloc] initWithTitle:s action:@selector(c0wrkMenuClicked:) keyEquivalent:@""];
	[it setTag:(NSInteger)tag];
	[it setEnabled:(BOOL)enabled];
	[it setTarget:c0wrkTrayTargetShared];
	[(NSMenu*)m addItem:it];
	[it release];
}

// c0wrkTrayMenuAddSeparator appends a separator item. Main thread only.
static void c0wrkTrayMenuAddSeparator(void* m) {
	if (m == NULL) {
		return;
	}
	[(NSMenu*)m addItem:[NSMenuItem separatorItem]];
}

// c0wrkTraySetMenu attaches the menu (the item retains it) and releases the
// caller's construction reference. A nil item just releases the menu —
// the pre-mount Apply no-op. Main thread only.
static void c0wrkTraySetMenu(void* item, void* menu) {
	if (item == NULL) {
		if (menu != NULL) {
			objc_release(menu);
		}
		return;
	}
	[(NSStatusItem*)item setMenu:(NSMenu*)menu];
	if (menu != NULL) {
		objc_release(menu);
	}
}
*/
import "C" //nolint:gocritic // dupImport false positive: the C pseudo-package import alongside the Go imports below

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"unsafe" //nolint:gocritic // dupImport false positive (cgo import mangling)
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
// run loop pumps the queue). Every native mutation after the pre-Run
// constructor rides this dispatch. The enqueue never blocks, so a goroutine
// can never deadlock against a click callback already running on the main
// thread.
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
// no-status-bar case. Called by InitTrayHost pre-Run on the main thread.
func trayHostProbe() error {
	if !bool(C.c0wrkTrayHostAvailable()) {
		return errors.New("NSStatusBar unavailable (no GUI session)")
	}
	return nil
}

// trayMountProbe is the per-mount host-liveness check. On darwin the
// construction-time NSStatusBar probe already covered the host, and the
// AppKit read is not safe off the main thread (the caller is a Wails
// binding goroutine); a bar that vanishes between construction and mount
// surfaces instead as mountItem's createItem failure Warn. The Linux
// SNI-watcher check is the reason the seam exists.
func trayMountProbe() error { return nil }

// trayAppearanceDark reports the appearance a status item should draw
// for (the C helper's doc; specs/domains/tray.md, "Icons and the status
// fill"). MUST be called on the main thread — from inside a trayOnMain
// closure.
func trayAppearanceDark(item unsafe.Pointer) bool {
	return bool(C.c0wrkTrayAppearanceDark(item))
}

// trayAppearanceFlipFn is the current appearance-flip callback,
// registered at mount and cleared at item removal; the mutex keeps the
// swap correct under any future calling pattern.
var (
	trayAppearanceMu     sync.Mutex
	trayAppearanceFlipFn func()
)

func setTrayAppearanceFlipFn(fn func()) {
	trayAppearanceMu.Lock()
	trayAppearanceFlipFn = fn
	trayAppearanceMu.Unlock()
}

// c0wrkTrayAppearanceFlip is the C→Go callback the KVO observer invokes
// on a bar appearance flip: it re-dispatches the registered callback
// through trayOnMain (never-blocking; the re-compose path touches no
// Wails runtime entry, so no goroutine hop is needed).
//
//export c0wrkTrayAppearanceFlip
func c0wrkTrayAppearanceFlip() {
	trayAppearanceMu.Lock()
	fn := trayAppearanceFlipFn
	trayAppearanceMu.Unlock()
	if fn != nil {
		fn()
	}
}

// trayResetActivationPolicy is a no-op on this backend: nothing here ever
// changes the activation policy (the replaced library did, pre-Run). The
// symbol stays because tray.go's library controller — compiled on darwin
// though only constructed elsewhere — references it through its own
// ReconcileAfterLaunch.
func trayResetActivationPolicy() {}

// trayMenuActions maps menu tags to their click closures, and
// trayMenuTagSeq hands out tag ranges that never repeat within a process:
// Apply swaps the whole map in one main-thread step, and a click arriving
// from a menu instance older than the current build (a menu kept open
// across a refresh) misses the map and becomes a no-op. Both are touched
// only on the AppKit main thread (the dispatch closures write, the target
// IMP reads during menu tracking).
var (
	trayMenuActions = map[int]func(){}
	trayMenuTagSeq  int
)

// c0wrkTrayMenuClicked is the C→Go callback the menu target invokes with
// the clicked item's tag. The action runs on a goroutine, never inline: the
// click callback arrives on the AppKit main thread, and the hooks reach the
// Wails runtime (WindowShow, EventsEmit, Quit) — a runtime entry from that
// thread double-releases ExecJS's script NSString on wails v2.16
// (wails#6214), the launch-after-tray-exit crash class. The map lookup
// stays on the main thread, serialized with menu swaps and teardown.
//
//export c0wrkTrayMenuClicked
func c0wrkTrayMenuClicked(tag C.long) {
	if fn := trayMenuActions[int(tag)]; fn != nil {
		go fn()
	}
}

// nativeMenuEntry is one row of the native menu spec: a titled action row,
// a disabled row, or a separator.
type nativeMenuEntry struct {
	separator bool
	title     string
	enabled   bool
	action    func()
}

// buildNativeMenuSpec renders the platform-neutral model as the flat spec
// the AppKit builder consumes: Open / separator / session rows (or the
// disabled empty placeholder) / separator / Exit. Nil hook fields are
// tolerated (a click becomes a no-op), mirroring buildSystrayMenu.
func buildNativeMenuSpec(model trayMenuModel, hooks trayMenuHooks) []nativeMenuEntry {
	spec := make([]nativeMenuEntry, 0, len(model.Rows)+5)
	spec = append(spec,
		nativeMenuEntry{title: trayMenuOpenItemLabel, enabled: true, action: hooks.OnOpen},
		nativeMenuEntry{separator: true},
	)
	if len(model.Rows) == 0 {
		spec = append(spec, nativeMenuEntry{title: trayMenuEmptyLabel, enabled: false})
	} else {
		for _, row := range model.Rows {
			sessionID, projectID := row.SessionID, row.ProjectID
			spec = append(spec, nativeMenuEntry{
				title:   row.Label,
				enabled: true,
				action: func() {
					if hooks.OnSession != nil {
						hooks.OnSession(sessionID, projectID)
					}
				},
			})
		}
	}
	spec = append(spec,
		nativeMenuEntry{separator: true},
		nativeMenuEntry{title: trayMenuExitItemLabel, enabled: true, action: hooks.OnExit},
	)
	return spec
}

// darwinTrayController is the native AppKit tray behind trayController:
// the status item is created at Mount on the AppKit main thread and held
// by an OWNED reference (the lifetime contract that replaces the library's
// unretained pointer — the freed-item crash class cannot recur here).
// Unmount removes and releases the item; a later Mount creates a fresh
// one and re-seeds icon, tooltip and a placeholder menu.
type darwinTrayController struct {
	log *slog.Logger
	// item is the owned NSStatusItem reference; nil = unmounted. Every
	// access rides trayOnMain (or the pre-Run constructor's goroutine,
	// which only builds the struct).
	item unsafe.Pointer
	// dot is the status fill last pushed to the item; an appearance flip
	// re-composes with it (the status derivation is
	// appearance-independent). Main-thread only.
	dot trayDotStatus
}

// init installs the darwin controller as the production constructor:
// tray.go keeps the library controller for Linux/Windows, and the
// build-tagged override here selects the native backend. Package var
// initialization runs before init functions, so the seam's default is
// replaced deterministically before any caller can observe it.
func init() {
	newTrayControllerFn = newDarwinTrayController
}

// newDarwinTrayController builds the native controller. A host that is
// unavailable yields the not-alive placeholder — never an error, never a
// panic: the app must boot regardless.
func newDarwinTrayController(log *slog.Logger) trayController {
	if log == nil {
		log = slog.Default()
	}
	err := trayHostProbe()
	if err != nil {
		log.Warn("system tray host unavailable; tray will not mount", "error", err)
		return &failedTrayController{err: err}
	}
	return &darwinTrayController{log: log}
}

func (c *darwinTrayController) Alive() bool    { return true }
func (c *darwinTrayController) HostErr() error { return nil }

// ReconcileAfterLaunch is a no-op for this backend: nothing in it ever
// changes the activation policy (the replaced library did, pre-Run), so
// Wails' Regular launch is final.
func (c *darwinTrayController) ReconcileAfterLaunch() {}

// Mount creates the status item on the AppKit main thread: the retained
// reference, the icon, the tooltip and a placeholder menu are seeded in
// one dispatch so the item never appears empty; the Apply that follows
// replaces the placeholder menu.
func (c *darwinTrayController) Mount() error {
	err := trayMountProbeFn()
	if err != nil {
		return fmt.Errorf("system tray host unavailable: %w", err)
	}
	trayOnMain(func() {
		c.mountItem()
	})
	return nil
}

// mountItem creates the item and seeds its content. Main thread only;
// idempotent (a second call while mounted is a no-op).
func (c *darwinTrayController) mountItem() {
	if c.item != nil {
		return
	}
	item := C.c0wrkTrayCreateItem()
	if item == nil {
		// The construction probe passed but the bar refused the item (a
		// degenerate race: the GUI session dying between probe and
		// mount). The manager already recorded the mount as successful;
		// the icon is simply absent and every later mutation no-ops on a
		// nil item — the next flag flip or relaunch retries.
		c.log.Warn("tray mount failed; staying unmounted", "error", errors.New("NSStatusBar refused a new status item"))
		return
	}
	c.item = item
	// The flip handler arms before the observer goes live and the item
	// shows an icon: a flip in between is covered, and a flip with no
	// handler is a harmless no-op.
	setTrayAppearanceFlipFn(func() {
		trayOnMain(func() { c.pushIcon(c.dot) })
	})
	C.c0wrkTrayObserveAppearance(c.item)
	tooltip := C.CString(trayTooltip)
	C.c0wrkTraySetTooltip(c.item, tooltip)
	C.free(unsafe.Pointer(tooltip))
	c.applyMenu(buildNativeMenuSpec(trayMenuModel{}, trayMenuHooks{}))
	c.pushIcon(trayDotNone)
}

// Unmount conceals the icon: removeStatusItem releases the bar's
// association and our owned reference dies with it — a fresh Mount creates
// a fresh item. Main thread only; idempotent.
func (c *darwinTrayController) Unmount() {
	trayOnMain(func() { c.removeItem() })
}

// Destroy is shutdown's teardown: identical to Unmount (remove + release).
// Unlike the library backend it replaces, this never sends [NSApp stop:] —
// removing the last tray does not stop the live Wails loop.
func (c *darwinTrayController) Destroy() {
	trayOnMain(func() { c.removeItem() })
}

// removeItem drops the owned reference and clears the field. Main thread
// only; idempotent. The flip handler is disarmed and the KVO observer
// removed FIRST (the balance AppKit requires before the release; a late
// delivery is a no-op, not a push onto a dead item).
func (c *darwinTrayController) removeItem() {
	trayMenuActions = nil // Invalidate tracked menu clicks before native teardown.
	if c.item == nil {
		return
	}
	setTrayAppearanceFlipFn(nil)
	C.c0wrkTrayUnobserveAppearance(c.item)
	C.c0wrkTrayRemoveItem(c.item)
	c.item = nil
}

// Apply swaps the whole menu (a structural rebuild — the row set changes
// with session state) and pushes the composed icon. Composition and the
// appearance read happen inside the dispatch (trayAppearanceDark is
// main-thread-only); the PNG composer itself is pure Go.
func (c *darwinTrayController) Apply(model trayMenuModel, dot trayDotStatus, hooks trayMenuHooks) error {
	spec := buildNativeMenuSpec(model, hooks)
	trayOnMain(func() {
		c.applyMenu(spec)
		c.pushIcon(dot)
	})
	return nil
}

// applyMenu builds the NSMenu from the spec and attaches it. Tags are
// allocated from a monotonic range so stale clicks miss the registry; the
// registry is swapped in the same main-thread step. Main thread only.
func (c *darwinTrayController) applyMenu(spec []nativeMenuEntry) {
	if c.item == nil {
		return
	}
	menu := C.c0wrkTrayMenuNew()
	base := trayMenuTagSeq
	trayMenuTagSeq += len(spec) + 16
	actions := make(map[int]func(), len(spec))
	for i, e := range spec {
		if e.separator {
			C.c0wrkTrayMenuAddSeparator(menu)
			continue
		}
		tag := base + i
		title := C.CString(e.title)
		var enabled C.int
		if e.enabled {
			enabled = 1
		}
		C.c0wrkTrayMenuAddItem(menu, title, C.long(tag), enabled)
		C.free(unsafe.Pointer(title))
		if e.action != nil {
			actions[tag] = e.action
		}
	}
	C.c0wrkTraySetMenu(c.item, menu)
	trayMenuActions = actions
}

// pushIcon composes the icon with the variant following the bar's own
// appearance, re-read here and on every KVO flip (non-template: the fill
// keeps its color — specs/domains/tray.md, "Icons and the status fill").
// Main thread only.
func (c *darwinTrayController) pushIcon(dot trayDotStatus) {
	c.dot = dot
	variant := trayVariantForAppearance(trayAppearanceDark(c.item))
	png, err := composeTrayIconPNG(variant, dot)
	if err != nil {
		c.log.Warn("composing tray icon failed; keeping the previous icon", "error", err)
		return
	}
	if len(png) > 0 {
		C.c0wrkTraySetIcon(c.item, unsafe.Pointer(&png[0]), C.long(len(png)))
	}
}

// compile-time interface conformance for the native darwin controller,
// mirroring tray.go's block for the library controllers.
var _ trayController = (*darwinTrayController)(nil)
