//go:build linux

package storageprobe

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/v0lka/fl1nt/pathutil"
)

// procMountinfoPath is the kernel-generated mount table the FUSE detail
// resolves through.
const procMountinfoPath = "/proc/self/mountinfo"

// fuseMagic is FUSE_SUPER_MAGIC (uapi linux/magic.h): the f_type of every
// user-space filesystem mount.
const fuseMagic = 0x65735546

// readMountinfo is the seam over the procfs read so linux-tagged tests can
// feed fixture text without a real FUSE mount.
var readMountinfo = func() (string, error) {
	b, err := os.ReadFile(procMountinfoPath)
	return string(b), err
}

// statfsFn is the seam over syscall.Statfs so linux-tagged tests can drive
// the magic classification hermetically — a real statfs(2) against a
// fixture path would make the test depend on the host's mount table.
var statfsFn = syscall.Statfs

// userHomeDir is a test seam over os.UserHomeDir so the sync-root
// containment can run against a fake home without touching the real one.
var userHomeDir = os.UserHomeDir

// statfsVolume classifies path's volume from statfs f_type (the filesystem
// magic): a magic in the network set means a network or shared filesystem;
// FUSE is ambiguous (f_type says only "user-space filesystem"), so the
// covering mount's fstype is resolved from /proc/self/mountinfo to name the
// cause — and any FUSE mount is reported network-ish: its I/O rides a
// daemon that can stall, whatever the backing store (conservative advisory;
// a locally-backed FUSE costs one note, a wedged sshfs costs the hang the
// note exists for). No shelling-out — the statfs_other.go rationale stays
// in force for other platforms — but that buys no hang-freedom: a real
// syscall.Statfs blocks until the filesystem answers, so on a wedged mount
// (a hung FUSE daemon is exactly what this probe looks for) it can block
// indefinitely and, unlike a df subprocess, cannot be killed by a timeout —
// an accepted residual limit for the fire-and-forget advisory goroutine
// that runs the probe (one leaked goroutine per switch onto such a mount).
// Only the procfs read is kernel-generated text that cannot block on
// mounted filesystems.
func statfsVolume(path string) (volumeClass, error) {
	var st syscall.Statfs_t
	if err := statfsFn(path, &st); err != nil {
		return volumeClass{}, err
	}
	if name, ok := linuxMagicName(st.Type); ok {
		return volumeClass{
			Network:       true,
			NetworkDetail: fmt.Sprintf("statfs f_type 0x%x reports %s (network or shared filesystem)", st.Type, name),
		}, nil
	}
	if st.Type == fuseMagic {
		return volumeClass{
			Network:       true,
			NetworkDetail: fuseDetail(path),
		}, nil
	}
	return volumeClass{}, nil
}

// fuseDetail names the FUSE mount covering path: the covering mount's
// fstype from /proc/self/mountinfo when readable, a generic user-space
// wording when not. The verdict is already decided (Network=true) — the
// lookup only improves the sentence.
func fuseDetail(path string) string {
	if entries, err := readMountinfo(); err == nil {
		if fstype, ok := coveringFSType(parseMountinfo(entries), path); ok {
			return fmt.Sprintf("FUSE mount (%s): I/O rides a user-space daemon that can stall", fstype)
		}
	}
	return "FUSE mount (user-space filesystem): I/O rides a daemon that can stall"
}

// linuxSyncRoots returns the cloud-sync client containment roots inside
// home. Linux has no canonical "CloudStorage" location (the darwin
// FileProvider mount point has no counterpart); the set is the client-
// created default sync folders of the desktop sync clients, advisory and
// deliberately conservative — a user directory that merely shares the name
// costs one note, never behavior. FUSE-based mounts (rclone,
// google-drive-ocamlfuse, sshfs) are caught by the statfs leg instead.
func linuxSyncRoots(home string) []string {
	return []string{
		filepath.Join(home, "Dropbox"),
		filepath.Join(home, "OneDrive"),
		filepath.Join(home, "Nextcloud"),
		filepath.Join(home, "ownCloud"),
		filepath.Join(home, "Seafile"),
	}
}

// resolveRealPath resolves symlinks (a ~/.c0wrk symlinked into a synced
// root must still be caught) and falls back to the cleaned path when the
// target does not exist or the walk fails.
func resolveRealPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// configDirFindings is the Linux config-dir check: does the directory
// resolve under a cloud-sync client root? Containment mirrors the darwin
// reader — pathutil.IsWithinPathFold over resolved paths (client defaults
// are case-sensitive, but the fold keeps the two shims interchangeable).
func configDirFindings(path string) []Finding {
	home, err := userHomeDir()
	if err != nil || home == "" {
		return nil
	}
	resolved := resolveRealPath(path)
	for _, root := range linuxSyncRoots(home) {
		within, err := pathutil.IsWithinPathFold(resolveRealPath(root), resolved)
		if err == nil && within {
			return []Finding{{
				Kind:   KindSyncedConfigDir,
				Detail: fmt.Sprintf("config dir resolves under %s (cloud-sync client root)", filepath.Base(root)),
			}}
		}
	}
	return nil
}
