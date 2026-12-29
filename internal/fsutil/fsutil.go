// SPDX-License-Identifier: Apache-2.0

// Package fsutil holds filesystem primitives for c0wrk-owned on-disk state
// that the standard library's plain removal cannot take down.
package fsutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ownerWrite is the permission bit a DIRECTORY needs for its children to be
// unlinked. A directory without it (0555 — the layout the Go module cache
// writes, and the shape a tool run leaves behind under a session's temp
// directory) refuses every unlink inside it with EACCES/EPERM regardless of
// the children's own modes.
const ownerWrite fs.FileMode = 0o200

// chmodWritable restores the owner-write bit on one directory entry. WalkDir's
// DirEntry carries the lstat result (no symlink followed), so d.Info() is the
// cached mode; an entry that changed under the walk is re-stat-ed without
// following before the chmod.
func chmodWritable(p string, d fs.DirEntry) error {
	fi, err := d.Info()
	if err != nil {
		if fi, err = os.Lstat(p); err != nil {
			return err
		}
	}
	return os.Chmod(p, fi.Mode()|ownerWrite)
}

// RemoveAll removes path and everything under it, like os.RemoveAll, but
// overcomes READ-ONLY directories: a plain os.RemoveAll fails with
// "permission denied" on a tree whose directories lack the owner-write bit
// (the Go module cache writes directories 0555 and files 0444, and a tool
// run may leave exactly that shape under a session's temp directory), so a
// session/project purge must not depend on it.
//
// The contract:
//
//   - a missing path is a settled no-op (nil), exactly like os.RemoveAll;
//   - the fast path is os.RemoveAll — a writable tree pays one walk and
//     nothing else;
//   - on failure the tree is walked WITHOUT following symlinks
//     (filepath.WalkDir's lstat semantics), every directory — the root
//     included — gets its owner-write bit restored, and os.RemoveAll is
//     retried once; the retry's error is what a failure returns.
//
// Symlinks are unlinked as links and never followed: os.Chmod follows
// symlinks on most platforms, and a link pointing at a read-only tree
// OUTSIDE path must not be made writable — d.IsDir() is false for a
// symlink to a directory (lstat type bits), so no link is ever chmod-ed.
// The PARENT of path is never chmod-ed either: unlinking path itself needs
// write permission on the parent, which the caller owns.
func RemoveAll(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil // fast path: a writable tree (or an already-gone path)
	}

	// Slow path: restore the owner-write bit on every directory below (and
	// including) path, then retry once. Chmod and walk failures never abort
	// the pass — the retry is the verdict, and the diagnostics are joined
	// into its error.
	var chmodErr error
	walkErr := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			// An unreadable directory (no read bit) stops the walk at that
			// entry; chmod it anyway so the retry can take it down, and keep
			// walking the siblings. A root that cannot even be lstat-ed has
			// no entry to fix: end the walk and let the retry report.
			if d == nil {
				return err
			}
			if d.IsDir() {
				if ce := chmodWritable(p, d); ce != nil && chmodErr == nil {
					chmodErr = ce
				}
			}
		case d.IsDir():
			if ce := chmodWritable(p, d); ce != nil && chmodErr == nil {
				chmodErr = ce
			}
		}
		return nil
	})
	retryErr := os.RemoveAll(path)
	if retryErr == nil {
		return nil
	}
	return fmt.Errorf("fsutil: remove %q after restoring directory write bits: %w",
		path, errors.Join(retryErr, errors.Join(walkErr, chmodErr)))
}
