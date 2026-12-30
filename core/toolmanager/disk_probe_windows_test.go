//go:build windows

package toolmanager

import (
	"testing"

	"golang.org/x/sys/windows"
)

// TestDiskProbeGetDiskFreeSpaceEx is the T0.2 feasibility probe behind the
// Windows disk-space preflight (R1, T1.1): windows.GetDiskFreeSpaceEx must
// report real free/total byte counts for a directory on the runner's temp
// volume. Every check is hard — a call error, a zero count, or free bytes
// exceeding the total fails the test (the negative result reopens the phase
// design instead of weakening the probe). Executed on the windows CI leg
// only; the build tag keeps it out of macOS/Linux runs. OS-parity roadmap
// probe (T0.2): proves GetDiskFreeSpaceEx answers for the temp volume.
func TestDiskProbeGetDiskFreeSpaceEx(t *testing.T) {
	dir := t.TempDir()
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatalf("UTF16PtrFromString(%q): %v", dir, err)
	}

	var freeAvailable, total, freeTotal uint64
	if err := windows.GetDiskFreeSpaceEx(path, &freeAvailable, &total, &freeTotal); err != nil {
		t.Fatalf("GetDiskFreeSpaceEx(%q): %v", dir, err)
	}
	if freeAvailable == 0 {
		t.Errorf("freeBytesAvailableToCaller = 0, want > 0 (%q)", dir)
	}
	if total == 0 {
		t.Errorf("totalNumberOfBytes = 0, want > 0 (%q)", dir)
	}
	if freeTotal == 0 {
		t.Errorf("totalNumberOfFreeBytes = 0, want > 0 (%q)", dir)
	}
	if freeAvailable > total {
		t.Errorf("freeBytesAvailableToCaller (%d) exceeds totalNumberOfBytes (%d)", freeAvailable, total)
	}
	if freeTotal > total {
		t.Errorf("totalNumberOfFreeBytes (%d) exceeds totalNumberOfBytes (%d)", freeTotal, total)
	}
}
