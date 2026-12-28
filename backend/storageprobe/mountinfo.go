package storageprobe

// /proc/self/mountinfo parsing for the Linux shim: the statfs f_type of a
// FUSE mount says only "user-space filesystem", so the covering mount's
// fstype string (fuse.sshfs, fuse.rclone, …) is what names the cause in the
// advisory detail. Pure functions over the procfs text — fixture-tested on
// any host; only the linux shim calls them in production. The read itself
// never shells out and never blocks on a wedged mount: procfs is
// kernel-generated (the statfs_other.go no-shelling-out rationale stays).

import (
	"strings"

	"github.com/v0lka/fl1nt/pathutil"
)

// mountInfoEntry is the part of one /proc/self/mountinfo record the probe
// consumes: where the mount is rooted and what filesystem it carries.
type mountInfoEntry struct {
	// MountPoint is the path the filesystem is mounted at.
	MountPoint string
	// FSType is the filesystem type field after the "-" separator
	// ("ext4", "fuse.sshfs", "nfs4", …).
	FSType string
}

// parseMountinfo extracts the (mount point, fstype) pair of every
// well-formed record. Malformed records are skipped, never errored: the
// caller is an advisory probe degrading to a nameless FUSE detail, and one
// garbled line must not cost the whole classification. The optional fields
// between the mount options and the "-" separator (shared:/N, master:N,
// …) are consumed per the format's own rules — the separator is the first
// field that is literally "-".
func parseMountinfo(content string) []mountInfoEntry {
	var entries []mountInfoEntry
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		// Fixed head: ID parent major:minor root mount-point mount-options…
		// then optional fields, "-", fstype, source, super-options.
		if len(fields) < 9 {
			continue
		}
		sep, tail := -1, -1
		for i := 5; i < len(fields); i++ {
			if fields[i] == "-" {
				sep, tail = i, i+1
				break
			}
		}
		if sep < 0 || len(fields)-tail < 2 {
			continue // no separator, or fstype/source missing
		}
		entries = append(entries, mountInfoEntry{
			MountPoint: unescapeMountinfoPath(fields[4]),
			FSType:     fields[tail],
		})
	}
	return entries
}

// unescapeMountinfoPath decodes the octal escapes mountinfo uses for
// whitespace, tab and newline (\040, \011, \012) — a mount point under a
// "Google Drive" directory spells as Google\040Drive. Unknown escapes are
// left verbatim.
func unescapeMountinfoPath(p string) string {
	if !strings.Contains(p, "\\") {
		return p
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] == '\\' && i+3 < len(p) {
			if v, ok := parseOctal3(p[i+1 : i+4]); ok {
				b.WriteByte(v)
				i += 3
				continue
			}
		}
		b.WriteByte(p[i])
	}
	return b.String()
}

// parseOctal3 decodes exactly three octal digits.
func parseOctal3(s string) (byte, bool) {
	if len(s) != 3 {
		return 0, false
	}
	v := 0
	for i := 0; i < 3; i++ {
		if s[i] < '0' || s[i] > '7' {
			return 0, false
		}
		v = v*8 + int(s[i]-'0')
	}
	return byte(v), true
}

// coveringFSType returns the fstype of the deepest mount whose mount point
// contains path, via pathutil.IsWithinPath (component-boundary containment
// — a mount at /foo does not cover /foobar). Depth wins: the entry with the
// longest mount point shadows shallower ones, so a FUSE mount nested inside
// an ext4 tree is reported as the FUSE one. ok is false when no entry
// covers the path (or the mountinfo was unreadable — callers degrade).
func coveringFSType(entries []mountInfoEntry, path string) (fstype string, ok bool) {
	best := ""
	for _, e := range entries {
		if e.MountPoint == "" || e.FSType == "" {
			continue
		}
		within, err := pathutil.IsWithinPath(e.MountPoint, path)
		if err != nil || !within {
			continue
		}
		if len(e.MountPoint) > len(best) {
			best, fstype, ok = e.MountPoint, e.FSType, true
		}
	}
	return fstype, ok
}
