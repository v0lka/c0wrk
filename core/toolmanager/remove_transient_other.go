//go:build !windows

package toolmanager

import (
	"errors"
	"syscall"
)

// isTransientRemoveError reports whether a removal failure is Unix ETXTBSY
// — deleting a binary an exiting process still maps — the deletion sibling
// of isTransientSpawnError (probe_transient_other.go). A missing or
// permission-denied binary is a real answer, returned unchanged. The
// Windows dialect lives in remove_transient_windows.go.
func isTransientRemoveError(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == syscall.ETXTBSY
}
