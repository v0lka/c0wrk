// SPDX-License-Identifier: Apache-2.0
//
// tray_darwin_test.go — darwin-only tests for the native AppKit tray
// controller (tray_darwin.go). The build tag is what makes the test legal:
// darwinTrayController is defined in a darwin-tagged file, so an untagged
// test file referencing it would break the desktop test binary's
// compilation on Linux and Windows. The controller is still only exercised
// through fail-closed paths that precede any native call — no test ever
// constructs a real status item (the tray_test.go contract).

//go:build darwin

package desktop

import (
	"errors"
	"testing"
	"time"
)

// TestDarwinTrayController_MountProbeFailsClosed: the native controller
// honors the same fail-closed contract as the library controller — the
// probe error precedes any native call, so the fixture needs no AppKit
// session.
func TestDarwinTrayController_MountProbeFailsClosed(t *testing.T) {
	prev := trayMountProbeFn
	trayMountProbeFn = func() error { return errors.New("NSStatusBar unavailable") }
	t.Cleanup(func() { trayMountProbeFn = prev })

	c := &darwinTrayController{}
	if err := c.Mount(); err == nil {
		t.Fatal("a failing host-liveness probe must fail the mount (fail-closed)")
	}
}

// TestTrayMenuClickedRunsActionOffTheAppKitThread pins the wails#6214 hop:
// the menu target's IMP invokes c0wrkTrayMenuClicked ON the AppKit main
// thread, and the action must not run inline there — its hooks reach the
// Wails runtime (WindowShow, EventsEmit, Quit), and a runtime entry from
// that thread double-releases ExecJS's script NSString on wails v2.16 (the
// launch-after-tray-exit crash class). The delivery still happens; the
// bounded receive makes a lost action fail the test instead of hanging it.
func TestTrayMenuClickedRunsActionOffTheAppKitThread(t *testing.T) {
	done := make(chan struct{}, 1)
	prev := trayMenuActions
	trayMenuActions = map[int]func(){1: func() { done <- struct{}{} }}
	t.Cleanup(func() { trayMenuActions = prev })

	c0wrkTrayMenuClicked(1)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the clicked action never ran — the hop lost the click")
	}

	// A tag that misses the registry (a click from a menu older than the
	// current build) must stay a no-op.
	c0wrkTrayMenuClicked(999)
	select {
	case <-done:
		t.Fatal("an unknown tag must not run an action")
	default:
	}
}

// TestTrayAppearanceFlipDispatchesToRegisteredHandler pins the KVO flip
// delivery contract: the observer's Go entry invokes the registered
// handler, and with no handler registered (unmounted, or between removal
// and release) the entry is a no-op instead of a panic.
func TestTrayAppearanceFlipDispatchesToRegisteredHandler(t *testing.T) {
	// No handler registered: a late KVO delivery (the window between
	// removeItem disarming the handler and the observer removal) must be
	// inert.
	setTrayAppearanceFlipFn(nil)
	c0wrkTrayAppearanceFlip()

	done := make(chan struct{}, 1)
	setTrayAppearanceFlipFn(func() { done <- struct{}{} })
	t.Cleanup(func() { setTrayAppearanceFlipFn(nil) })

	c0wrkTrayAppearanceFlip()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the appearance flip never reached the registered handler")
	}
}

func TestDarwinTrayDetachedMenu(t *testing.T) {
	prev, seq := trayMenuActions, trayMenuTagSeq
	t.Cleanup(func() { trayMenuActions, trayMenuTagSeq = prev, seq })
	trayMenuActions = map[int]func(){7: func() {}}
	var c darwinTrayController
	c.removeItem()
	if got := len(trayMenuActions); got != 0 {
		t.Fatalf("removeItem retained %d actions, want 0", got)
	}
	c.applyMenu([]nativeMenuEntry{{title: "Open", action: func() {}}})
	if len(trayMenuActions) != 0 || trayMenuTagSeq != seq {
		t.Errorf("detached applyMenu registered %d actions, advanced tags by %d; want neither", len(trayMenuActions), trayMenuTagSeq-seq)
	}
}
