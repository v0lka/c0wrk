//go:build windows

package desktop

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// TestDiagnosticsEventProbeRoundTrip is the T0.2 feasibility probe behind the
// Windows on-demand diagnostics channel (R5, T3.1): a named kernel event must
// round-trip CreateEvent → OpenEvent → SetEvent → WaitForSingleObject through
// the golang.org/x/sys/windows wrappers. Every check is hard — a failed call
// or a wait state other than expected fails the test (the negative result
// reopens the phase design instead of weakening the probe). Executed on the
// windows CI leg only; the build tag keeps it out of macOS/Linux runs.
// OS-parity roadmap probe (T0.2): proves the named-event round-trip the
// diagnostics signal channel needs.
func TestDiagnosticsEventProbeRoundTrip(t *testing.T) {
	// A per-process name — the event is created and closed inside this test —
	// so parallel package test binaries never collide.
	name := fmt.Sprintf("c0wrk-diagnostics-probe-%d", os.Getpid())
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatalf("UTF16PtrFromString(%q): %v", name, err)
	}

	// Auto-reset, initially nonsignaled: the listener blocks until a SetEvent
	// delivers one wake-up.
	created, err := windows.CreateEvent(nil, 0, 0, namePtr)
	if err != nil {
		t.Fatalf("CreateEvent(%q): %v", name, err)
	}
	t.Cleanup(func() {
		if cerr := windows.CloseHandle(created); cerr != nil {
			t.Errorf("CloseHandle(created): %v", cerr)
		}
	})

	opened, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE|windows.SYNCHRONIZE, false, namePtr)
	if err != nil {
		t.Fatalf("OpenEvent(%q): %v", name, err)
	}
	t.Cleanup(func() {
		if cerr := windows.CloseHandle(opened); cerr != nil {
			t.Errorf("CloseHandle(opened): %v", cerr)
		}
	})

	// Unsignaled before any SetEvent: a zero-timeout wait must time out.
	state, err := windows.WaitForSingleObject(created, 0)
	if err != nil {
		t.Fatalf("WaitForSingleObject(created, 0) before SetEvent: %v", err)
	}
	if state != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("WaitForSingleObject(created, 0) before SetEvent = %d, want WAIT_TIMEOUT (%d)", state, uint32(windows.WAIT_TIMEOUT))
	}

	// Signal through the separately opened handle — the CLI side of the
	// contract — and wake the listener side waiting on the created handle.
	if err := windows.SetEvent(opened); err != nil {
		t.Fatalf("SetEvent(opened): %v", err)
	}
	state, err = windows.WaitForSingleObject(created, 5000)
	if err != nil {
		t.Fatalf("WaitForSingleObject(created, 5000) after SetEvent: %v", err)
	}
	if state != windows.WAIT_OBJECT_0 {
		t.Fatalf("WaitForSingleObject(created, 5000) after SetEvent = %d, want WAIT_OBJECT_0 (%d)", state, windows.WAIT_OBJECT_0)
	}

	// Auto-reset consumed the signal: the next zero-timeout wait on the opened
	// handle sees it as nonsignaled again.
	state, err = windows.WaitForSingleObject(opened, 0)
	if err != nil {
		t.Fatalf("WaitForSingleObject(opened, 0) after wake: %v", err)
	}
	if state != uint32(windows.WAIT_TIMEOUT) {
		t.Errorf("WaitForSingleObject(opened, 0) after wake = %d, want WAIT_TIMEOUT (%d) — auto-reset signal not consumed", state, uint32(windows.WAIT_TIMEOUT))
	}

	// Negative path: opening a name that was never created must fail — the
	// CLI's "instance not found" error relies on this error, not a silent zero.
	missingNamePtr, err := windows.UTF16PtrFromString(name + "-absent")
	if err != nil {
		t.Fatalf("UTF16PtrFromString(absent): %v", err)
	}
	missing, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, missingNamePtr)
	if err == nil {
		_ = windows.CloseHandle(missing)
		t.Fatal("OpenEvent on a nonexistent event succeeded, want an error")
	}
	if missing != 0 {
		t.Errorf("OpenEvent on a nonexistent event returned handle %v, want 0", missing)
	}
}
