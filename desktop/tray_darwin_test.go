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
