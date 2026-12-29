//go:build !windows

package core

import "os"

// fileIdentity holds the FileInfo whose device and inode were captured by
// the os.Stat that observed the definition. os.SameFile on Unix compares
// exactly those stat-time values, so a stale identity is the one observed
// when the stamp was taken and a same-path replacement (new inode) compares
// unequal. The Windows dialect — where the identity must be resolved
// eagerly by opening the file — lives in capcatalog_fileid_windows.go.
type fileIdentity struct {
	info os.FileInfo
}

// newFileIdentity keeps the stat-time FileInfo; the path argument is unused
// on Unix.
func newFileIdentity(_ string, info os.FileInfo) fileIdentity {
	return fileIdentity{info: info}
}

// sameFileIdentity compares the stat-time identities.
func sameFileIdentity(a, b fileIdentity) bool {
	return os.SameFile(a.info, b.info)
}
