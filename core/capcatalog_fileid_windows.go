//go:build windows

package core

import (
	"os"

	"golang.org/x/sys/windows"
)

// fileIdentity is the Windows file identity — volume serial number and the
// file index — captured EAGERLY, at the moment the definition was observed.
// os.Stat's fast path (GetFileAttributesEx) does not load it, and os.SameFile
// loads it only lazily by re-opening the stale FileInfo's saved path at
// comparison time, so a replacement at the same path would compare equal to
// the stamp taken before the replacement. The zero value means the identity
// could not be resolved (see sameFileIdentity).
type fileIdentity struct {
	vol uint64
	idx uint64
}

// newFileIdentity resolves the identity of the file at path NOW, matching
// os.Stat's follow-symlinks semantics (FILE_FLAG_BACKUP_SEMANTICS without
// FILE_FLAG_OPEN_REPARSE_POINT).
func newFileIdentity(path string, _ os.FileInfo) fileIdentity {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fileIdentity{}
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fileIdentity{}
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fileIdentity{}
	}
	return fileIdentity{
		vol: uint64(info.VolumeSerialNumber),
		idx: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow),
	}
}

// sameFileIdentity compares the eagerly captured identities. An unresolved
// identity (open or query failure) defers the verdict to the size, mode and
// modification time comparison instead of forcing a rescan on every lookup.
func sameFileIdentity(a, b fileIdentity) bool {
	if a == (fileIdentity{}) || b == (fileIdentity{}) {
		return true
	}
	return a == b
}
