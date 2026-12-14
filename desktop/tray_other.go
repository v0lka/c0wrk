//go:build !darwin

package desktop

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"github.com/godbus/dbus/v5"
)

// trayOnMain runs fn inline. Only the darwin tray needs a main-thread
// dispatch (AppKit): the Linux backend is an SNI client on its own private
// D-Bus connection (godbus dispatches internally, thread-agnostic), and the
// Windows backend posts to its own message window. Keeping the seam means
// the controller code in tray.go stays platform-uniform.
func trayOnMain(fn func()) {
	fn()
}

// trayHostProbe reports whether a native tray host exists. Windows always
// has one (Shell_NotifyIcon). Linux is the real case: the tray is an SNI
// client on the session bus, and the library's New() swallows Create
// errors — without this probe a headless session would silently mount
// nothing. The probe opens a private connection and closes it immediately;
// the tray's own connection is created later by the library.
func trayHostProbe() error {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return fmt.Errorf("system tray unsupported on %s", runtime.GOOS)
	}
	if runtime.GOOS != "linux" {
		return nil
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("session D-Bus unavailable: %w", err)
	}
	return conn.Close()
}

// trayMountProbe is the per-mount host-liveness check — what the
// construction-time probe cannot see. On Linux the SNI registration rides
// the tray's own connection, and gogpu swallows a failed registration with
// the watcher (a Warn and a background re-register if a watcher ever
// starts): a connectable session bus is therefore NOT proof an icon will
// appear, while the manager's mounted flag is exactly what the close guard
// trusts before hiding the window. The check verifies the
// org.kde.StatusNotifierWatcher name owner per mount attempt and fails the
// mount closed when it is absent (stock GNOME without the AppIndicator
// extension, a bare WM): Warn + the tray_unavailable toast, and a window
// close falls back to the exit guard instead of vanishing behind an icon
// that does not exist. Per attempt, not once at construction: a bar that
// starts after the app is picked up on the next flag flip or relaunch.
func trayMountProbe() error {
	if runtime.GOOS != "linux" {
		return nil
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("session D-Bus unavailable: %w", err)
	}
	defer func() { _ = conn.Close() }()
	// NameHasOwner is a bus-daemon METHOD, not a Conn convenience in
	// godbus v5 (Conn has no such method): call it on the bus object and
	// store the reply. This file is build-tag-excluded on the dev host
	// (darwin), so a wrong API here only surfaces in a windows/linux
	// build — tray_other_compile_test.go pins it with a cross-compile.
	var owned bool
	if err := conn.BusObject().Call(
		"org.freedesktop.DBus.NameHasOwner", 0,
		"org.kde.StatusNotifierWatcher",
	).Store(&owned); err != nil {
		return fmt.Errorf("querying the status notifier watcher: %w", err)
	}
	if !owned {
		return errors.New("no org.kde.StatusNotifierWatcher owner (no tray host running)")
	}
	return nil
}

// trayAppearanceDark is the darwin-only appearance read; on other
// platforms the variant is fixed or OS-driven (see
// systrayController.pushIcons), so the answer is a constant false.
func trayAppearanceDark(_ unsafe.Pointer) bool { return false }

// trayResetActivationPolicy is the darwin-only activation-policy
// reconciliation; nothing to do elsewhere.
func trayResetActivationPolicy() {}
