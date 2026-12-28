//go:build windows

package toolmanager

import (
	"log/slog"
	"os"

	"golang.org/x/sys/windows"
)

// checkDiskSpace verifies minFree bytes available to the caller on path's
// volume. Best-effort, one-to-one with the unix statfs guard: a missing path
// is skipped silently, and other stat or API errors are logged, not fatal —
// a real shortage fails later with a clearer download error. The free count
// is GetDiskFreeSpaceEx's freeBytesAvailableToCaller, the quota-aware
// counterpart of unix statfs Bavail. See specs/domains/tool-manager.md.
func checkDiskSpace(path string, minFree int64, logger *slog.Logger) error {
	if _, statErr := os.Stat(path); statErr != nil {
		if !os.IsNotExist(statErr) && logger != nil {
			logger.Warn("disk space check unavailable", "path", path, "error", statErr)
		}
		return nil //nolint:nilerr // best-effort check, non-fatal
	}
	free, err := volumeFreeBytesToCaller(path)
	if err != nil {
		if logger != nil {
			logger.Warn("disk space check unavailable", "path", path, "error", err)
		}
		return nil //nolint:nilerr // best-effort check, non-fatal
	}
	return diskSpaceShortageError(free, minFree)
}

// volumeFreeBytesToCaller reports the bytes the calling user may still
// allocate on path's volume. A UTF16 or GetDiskFreeSpaceEx failure surfaces
// as the returned error and stays best-effort at the caller.
func volumeFreeBytesToCaller(path string) (int64, error) {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var freeAvailable, total, freeTotal uint64
	if err := windows.GetDiskFreeSpaceEx(pathPtr, &freeAvailable, &total, &freeTotal); err != nil {
		return 0, err
	}
	return int64(freeAvailable), nil
}
