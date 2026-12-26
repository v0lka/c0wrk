//go:build windows

package crashlog

import (
	"fmt"
	"log/slog"
	"os"

	"golang.org/x/sys/windows"
)

// redirectStdio is the Windows partial analog of the unix dup2
// (redirect_unix.go), applied by install() before wails.Run: attach the
// parent console best-effort, fill every empty std-handle slot with an
// inheritable duplicate of the capture file, and always rewire the
// Go-level variables onto the capture file. Filling the slots is what makes
// runtime panic dumps land in the file (the runtime resolves fd 2 through
// the std-handle slot at write time) and what native children spawned after
// Install (WebView2, ONNX) inherit. Partial by construction — C runtimes
// that cached their fds before the redirect, console-targeted native writes
// and preserved operator handles (a console start keeps children on the
// console) still bypass the capture; the full limitation inventory lives in
// specs/domains/crash-logging.md. Every step is fail-soft: a partial
// redirect never disarms the capture, so the error is always nil.
func redirectStdio(f *os.File) error {
	attachParentConsole()
	for _, slot := range []struct {
		name string
		id   uint32
	}{
		{"stdout", windows.STD_OUTPUT_HANDLE},
		{"stderr", windows.STD_ERROR_HANDLE},
	} {
		if _, _, err := adoptStdSlot(slot.id, f); err != nil {
			slog.Warn("crashlog: std handle not redirected; native children may not inherit the capture file",
				"slot", slot.name, "error", err)
		}
	}
	os.Stdout = f
	os.Stderr = f
	return nil
}

// attachParentConsole best-effort re-attaches a GUI-subsystem process
// launched from a terminal to that terminal's console, so a console start
// keeps its operator surface reachable. Silent by design: failure means
// there is no parent console (a GUI launch) or the process already owns one
// (every console-subsystem run, including `go test`). It sets no handles
// itself — a successful attach populates the std slots with console
// handles, and adoptStdSlot then preserves them as operator handles.
func attachParentConsole() {
	// x/sys/windows does not wrap AttachConsole; kernel32!AttachConsole with
	// ATTACH_PARENT_PROCESS ((DWORD)-1) is the whole contract.
	attach := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole")
	if err := attach.Find(); err != nil {
		return
	}
	_, _, _ = attach.Call(uintptr(0xFFFFFFFF))
}

// adoptStdSlot fills one Windows std-handle slot the dup2 way: an existing
// valid handle is preserved (an operator console or redirection is never
// overwritten — the same operator-semantics rule as the env override in the
// NVIDIA workaround), a NULL/INVALID slot receives an inheritable DUPLICATE
// of the capture file's handle, so the capture handle itself keeps Go's
// non-inheritable-by-default invariant. The duplicate is process-lifetime:
// like fd 1/2 on unix it is never closed. Returns the handle now stored in
// the slot and whether the slot was preserved.
func adoptStdSlot(slot uint32, f *os.File) (windows.Handle, bool, error) {
	// GetStdHandle reports NULL as (0, nil) and INVALID_HANDLE_VALUE as a
	// non-nil error; both mean "no usable handle" and both get filled.
	if h, err := windows.GetStdHandle(slot); err == nil && h != 0 {
		return h, true, nil
	}
	var dup windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(f.Fd()),
		windows.CurrentProcess(), &dup, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return 0, false, fmt.Errorf("duplicate the capture-file handle for the std slot: %w", err)
	}
	if err := windows.SetStdHandle(slot, dup); err != nil {
		return 0, false, fmt.Errorf("install the std slot handle: %w", err)
	}
	return dup, false, nil
}

// reraise: the signal line is already written by the caller; Windows has no
// signal-delivery semantics, so terminate with a conventional exit code.
func reraise(_ os.Signal) {
	os.Exit(1)
}
