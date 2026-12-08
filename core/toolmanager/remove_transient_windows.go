//go:build windows

package toolmanager

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// isTransientRemoveError reports whether a removal failure is the kernel's
// transient refusal to delete an executable an antivirus or other
// short-lived holder still has open without FILE_SHARE_DELETE — the deletion
// sibling of isTransientSpawnError (probe_transient_windows.go): a runner
// probing an exe and deleting it microseconds later hits the same window.
// Retrying is safe — a delete that never happened has no side effect to
// repeat, and a permanently undeletable binary fails every attempt
// identically.
func isTransientRemoveError(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch errno {
	case windows.ERROR_ACCESS_DENIED,
		windows.ERROR_SHARING_VIOLATION,
		windows.ERROR_LOCK_VIOLATION:
		return true
	default:
		return false
	}
}
