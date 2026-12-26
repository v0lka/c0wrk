//go:build windows

package crashlog

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// redirectTestSlots enumerates the two std-handle slots the redirect owns.
func redirectTestSlots() []struct {
	name string
	id   uint32
} {
	return []struct {
		name string
		id   uint32
	}{
		{"stdout", windows.STD_OUTPUT_HANDLE},
		{"stderr", windows.STD_ERROR_HANDLE},
	}
}

// stdSlotValue returns the handle currently stored in a std slot, or 0 when
// the slot is empty (NULL/INVALID).
func stdSlotValue(t *testing.T, slot uint32) windows.Handle {
	t.Helper()
	h, err := windows.GetStdHandle(slot)
	if err == nil && h != 0 {
		return h
	}
	return 0
}

// setStdSlot stores h in a std slot; the test process's own slots are
// process-global state, so every write is paired with a cleanup restore.
func setStdSlot(t *testing.T, slot uint32, h windows.Handle) {
	t.Helper()
	if err := windows.SetStdHandle(slot, h); err != nil {
		t.Fatalf("set std handle slot %d: %v", slot, err)
	}
}

// getHandleFlags reads the kernel handle flags via kernel32 directly —
// x/sys/windows does not wrap GetHandleInformation. Pins the inheritability
// of the handles the redirect installs.
func getHandleFlags(t *testing.T, h windows.Handle) uint32 {
	t.Helper()
	get := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")
	if err := get.Find(); err != nil {
		t.Fatalf("GetHandleInformation: %v", err)
	}
	var flags uint32
	if r, _, _ := get.Call(uintptr(h), uintptr(unsafe.Pointer(&flags))); r == 0 {
		t.Fatalf("GetHandleInformation failed for handle %v", h)
	}
	return flags
}

// openCapture opens a capture file shaped like the one install() creates.
func openCapture(t *testing.T, dir string) *os.File {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, stderrLogName),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		t.Fatalf("open capture file: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// TestAdoptStdSlot_FillsEmptySlotWithInheritableCaptureHandle pins the
// dup2-analog core: an empty (NULL) std slot receives an inheritable
// duplicate of the capture file's handle, a write through a handle reopened
// from the slot lands in the capture file (the child-side view of the
// redirect), a second adopt on the filled slot preserves it, and the
// capture handle itself keeps Go's non-inheritable-by-default invariant.
func TestAdoptStdSlot_FillsEmptySlotWithInheritableCaptureHandle(t *testing.T) {
	dir := t.TempDir()
	capture := openCapture(t, dir)

	for _, slot := range redirectTestSlots() {
		saved := stdSlotValue(t, slot.id)
		setStdSlot(t, slot.id, 0)
		t.Cleanup(func() { setStdSlot(t, slot.id, saved) })

		h, preserved, err := adoptStdSlot(slot.id, capture)
		if err != nil {
			t.Fatalf("adopt %s slot: %v", slot.name, err)
		}
		if preserved {
			t.Errorf("%s slot: empty slot was reported preserved", slot.name)
		}
		if h == 0 || h == windows.InvalidHandle {
			t.Fatalf("%s slot: no usable handle installed", slot.name)
		}
		if got := stdSlotValue(t, slot.id); got != h {
			t.Errorf("%s slot: GetStdHandle = %v, want the installed %v", slot.name, got, h)
		}

		if flags := getHandleFlags(t, h); flags&windows.HANDLE_FLAG_INHERIT == 0 {
			t.Errorf("%s slot: installed handle not inheritable, flags=0x%x", slot.name, flags)
		}
		if flags := getHandleFlags(t, windows.Handle(capture.Fd())); flags&windows.HANDLE_FLAG_INHERIT != 0 {
			t.Errorf("%s slot: the capture handle itself became inheritable, flags=0x%x", slot.name, flags)
		}

		// A handle reopened from the slot writes into the capture file —
		// this is how native children see the redirect.
		reopened := os.NewFile(uintptr(h), "reopened-std")
		if reopened == nil {
			t.Fatalf("%s slot: os.NewFile failed", slot.name)
		}
		t.Cleanup(func() { _ = reopened.Close() })
		if _, err := reopened.Seek(0, io.SeekEnd); err != nil {
			t.Fatalf("%s slot: seek reopened handle: %v", slot.name, err)
		}
		if _, err := reopened.WriteString("reopened " + slot.name + "\n"); err != nil {
			t.Fatalf("%s slot: write reopened handle: %v", slot.name, err)
		}

		// A second adopt on the now-filled slot preserves the installed
		// handle instead of duplicating another one.
		h2, preserved2, err := adoptStdSlot(slot.id, capture)
		if err != nil {
			t.Fatalf("second adopt %s slot: %v", slot.name, err)
		}
		if !preserved2 || h2 != h {
			t.Errorf("%s slot: filled slot not preserved (h2=%v, preserved=%v)", slot.name, h2, preserved2)
		}
	}

	data, err := os.ReadFile(filepath.Join(dir, stderrLogName))
	if err != nil {
		t.Fatalf("read capture file: %v", err)
	}
	for _, slot := range redirectTestSlots() {
		if !strings.Contains(string(data), "reopened "+slot.name+"\n") {
			t.Errorf("%s slot: write through the reopened handle missing from the capture file: %q", slot.name, data)
		}
	}
}

// TestAdoptStdSlot_PreservesValidOperatorHandle pins the operator semantics:
// an existing valid handle is kept untouched — the redirect neither
// overwrites it nor redirects its writes into the capture file.
func TestAdoptStdSlot_PreservesValidOperatorHandle(t *testing.T) {
	dir := t.TempDir()
	capture := openCapture(t, dir)
	operator, err := os.OpenFile(filepath.Join(dir, "operator.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		t.Fatalf("open operator file: %v", err)
	}
	t.Cleanup(func() { _ = operator.Close() })
	operatorHandle := windows.Handle(operator.Fd())

	for _, slot := range redirectTestSlots() {
		saved := stdSlotValue(t, slot.id)
		setStdSlot(t, slot.id, operatorHandle)
		t.Cleanup(func() { setStdSlot(t, slot.id, saved) })

		h, preserved, err := adoptStdSlot(slot.id, capture)
		if err != nil {
			t.Fatalf("adopt %s slot: %v", slot.name, err)
		}
		if !preserved {
			t.Errorf("%s slot: valid operator handle was replaced", slot.name)
		}
		if h != operatorHandle {
			t.Errorf("%s slot: slot handle = %v, want the operator's %v", slot.name, h, operatorHandle)
		}
	}

	if _, err := operator.WriteString("operator write\n"); err != nil {
		t.Fatalf("write operator file: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, stderrLogName))
	if err != nil {
		t.Fatalf("read capture file: %v", err)
	}
	if strings.Contains(string(data), "operator write") {
		t.Errorf("operator write landed in the capture file: %q", data)
	}
}

// TestRedirectStdio_RewiresGoVars pins the Go-level step: the variables are
// always rewired onto the capture file regardless of the slot states the
// runner provided, writes through them land in the file, and the call never
// fails the capture (the Windows path is fail-soft by construction).
func TestRedirectStdio_RewiresGoVars(t *testing.T) {
	dir := t.TempDir()
	capture := openCapture(t, dir)

	savedOut := stdSlotValue(t, windows.STD_OUTPUT_HANDLE)
	savedErr := stdSlotValue(t, windows.STD_ERROR_HANDLE)
	t.Cleanup(func() {
		setStdSlot(t, windows.STD_OUTPUT_HANDLE, savedOut)
		setStdSlot(t, windows.STD_ERROR_HANDLE, savedErr)
	})
	oldOut, oldErr := os.Stdout, os.Stderr
	t.Cleanup(func() { os.Stdout, os.Stderr = oldOut, oldErr })

	if err := redirectStdio(capture); err != nil {
		t.Fatalf("redirectStdio: %v", err)
	}
	if os.Stdout != capture || os.Stderr != capture {
		t.Fatalf("Go-level stdio not rewired onto the capture file")
	}
	if _, err := os.Stderr.WriteString("go-level write\n"); err != nil {
		t.Fatalf("write through rewired os.Stderr: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, stderrLogName))
	if err != nil {
		t.Fatalf("read capture file: %v", err)
	}
	if !strings.Contains(string(data), "go-level write\n") {
		t.Errorf("write through rewired os.Stderr missing from the capture file: %q", data)
	}
}
