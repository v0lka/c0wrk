//go:build linux

package storageprobe

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Linux-CI tests (P2): the real syscall leg plus the sync-root containment,
// exercised on the platform that runs them. The FUSE/mountinfo production
// path is covered by the untagged fixture tests (no FUSE mount is
// arrangeable on a CI runner).

// TestStatfsVolume_LocalVolumesAreNotNetwork is the false-positive guard
// from the acceptance criteria: "/" and the test temp dir on the runner's
// local volumes (ext4/xfs/overlayfs/btrfs — whatever the runner uses) must
// produce no network verdict, so the advisory stays silent for ordinary
// local projects.
func TestStatfsVolume_LocalVolumesAreNotNetwork(t *testing.T) {
	for _, path := range []string{"/", t.TempDir()} {
		vc, err := statfsVolume(path)
		if err != nil {
			t.Fatalf("statfsVolume(%q): %v", path, err)
		}
		if vc.Network {
			t.Errorf("local volume %q reported Network=true (%s), want false", path, vc.NetworkDetail)
		}
		if vc.Placeholder {
			t.Errorf("local volume %q reported Placeholder=true (%s), want false", path, vc.PlaceholderDetail)
		}
	}
}

// TestProbeWorkspace_RealLocalDirSilent runs the full probe over a real
// local directory (seam left at the real reader) — the acceptance criteria's
// "no network findings on the runner's local volumes", end to end.
func TestProbeWorkspace_RealLocalDirSilent(t *testing.T) {
	if findings := ProbeWorkspace(t.TempDir()); findings != nil {
		t.Fatalf("real local dir findings = %+v, want none", findings)
	}
}

// withHomeFake replaces userHomeDir for the duration of t so the sync-root
// containment runs against a synthetic home.
func withHomeFake(t *testing.T, home string) {
	t.Helper()
	orig := userHomeDir
	userHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHomeDir = orig })
}

// TestLinuxSyncRoots_CoversClientDefaults pins the documented root set.
func TestLinuxSyncRoots_CoversClientDefaults(t *testing.T) {
	roots := linuxSyncRoots("/home/u")
	want := []string{"Dropbox", "OneDrive", "Nextcloud", "ownCloud", "Seafile"}
	if len(roots) != len(want) {
		t.Fatalf("linuxSyncRoots = %v, want the %d client-default roots", roots, len(want))
	}
	for i, name := range want {
		if filepath.Base(roots[i]) != name || !strings.HasPrefix(roots[i], "/home/u/") {
			t.Errorf("root %d = %q, want the %s client default under /home/u", i, roots[i], name)
		}
	}
}

// TestConfigDirFindings_UnderSyncRoot covers the happy leg: a config dir
// resolving under a client-default sync root produces exactly one
// synced_config_dir finding naming the provider directory.
func TestConfigDirFindings_UnderSyncRoot(t *testing.T) {
	home := t.TempDir()
	withHomeFake(t, home)

	dir := filepath.Join(home, "Dropbox", "c0wrk")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	findings := configDirFindings(dir)
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want exactly one", findings)
	}
	if findings[0].Kind != KindSyncedConfigDir {
		t.Errorf("finding kind = %q, want %q", findings[0].Kind, KindSyncedConfigDir)
	}
	if !strings.Contains(findings[0].Detail, "Dropbox") || strings.Contains(findings[0].Detail, "FileProvider") {
		t.Errorf("finding detail %q, want the linux wording (client root, no darwin phrasing)", findings[0].Detail)
	}
}

// TestConfigDirFindings_SymlinkedConfigDirCaught pins the resolution step: a
// ~/.c0wrk symlinked INTO a sync root must still be caught.
func TestConfigDirFindings_SymlinkedConfigDirCaught(t *testing.T) {
	home := t.TempDir()
	withHomeFake(t, home)

	synced := filepath.Join(home, "Nextcloud", "c0wrk")
	if err := os.MkdirAll(synced, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	link := filepath.Join(home, "c0wrk-link")
	if err := os.Symlink(synced, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	findings := configDirFindings(link)
	if len(findings) != 1 || findings[0].Kind != KindSyncedConfigDir {
		t.Fatalf("findings = %+v, want one synced_config_dir (resolved path inside the root)", findings)
	}
}

// TestConfigDirFindings_LocalHomeSilent pins the negative half: an ordinary
// config dir outside the sync roots must produce nothing, and a
// similarly-named sibling must not match either.
func TestConfigDirFindings_LocalHomeSilent(t *testing.T) {
	home := t.TempDir()
	withHomeFake(t, home)

	dir := filepath.Join(home, ".c0wrk")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	decoy := filepath.Join(home, "Dropbox-Backup", "c0wrk")
	if err := os.MkdirAll(decoy, 0o755); err != nil {
		t.Fatalf("MkdirAll decoy: %v", err)
	}

	if findings := configDirFindings(dir); findings != nil {
		t.Fatalf("local config dir findings = %+v, want none", findings)
	}
	if findings := configDirFindings(decoy); findings != nil {
		t.Fatalf("sync-root sibling findings = %+v, want none", findings)
	}
}

// TestConfigDirFindings_CaseFoldMatch pins the fold: a path spelled with
// different casing than the sync root still matches (pathutil.IsWithinPathFold).
func TestConfigDirFindings_CaseFoldMatch(t *testing.T) {
	home := t.TempDir()
	withHomeFake(t, home)

	if err := os.MkdirAll(filepath.Join(home, "OneDrive", "c0wrk"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	if findings := configDirFindings(filepath.Join(home, "onedrive", "c0wrk")); len(findings) != 1 {
		t.Fatalf("findings = %+v, want exactly one (containment folds case)", findings)
	}
}

// TestConfigDirFindings_HomeErrorSilent pins the seam-failure behavior: an
// unreadable home must produce nothing, never a guess.
func TestConfigDirFindings_HomeErrorSilent(t *testing.T) {
	orig := userHomeDir
	userHomeDir = func() (string, error) { return "", os.ErrPermission }
	t.Cleanup(func() { userHomeDir = orig })

	if findings := configDirFindings("/any/.c0wrk"); findings != nil {
		t.Fatalf("findings = %+v, want none", findings)
	}
}

// TestStatfsVolume_FuseLegUsesMountinfoSeam drives the FUSE branch end to
// end through both seams (statfsFn, readMountinfo): a FUSE-shaped f_type
// plus a fixture table yields the fstype-named detail, an unreadable procfs
// degrades to the generic wording, and a failing statfs propagates its
// error — no real mount table is consulted, so the test stays hermetic on
// any host.
func TestStatfsVolume_FuseLegUsesMountinfoSeam(t *testing.T) {
	origStatfs, origMountinfo := statfsFn, readMountinfo
	t.Cleanup(func() { statfsFn, readMountinfo = origStatfs, origMountinfo })

	statfsFn = func(_ string, st *syscall.Statfs_t) error {
		st.Type = fuseMagic
		return nil
	}
	readMountinfo = func() (string, error) {
		return "22 1 0:21 / / rw - ext4 /dev/sda1 rw\n71 22 0:60 /ws /mnt/ws rw - fuse.sshfs vk@host:/media rw\n", nil
	}

	vc, err := statfsVolume("/mnt/ws/repo")
	if err != nil {
		t.Fatalf("statfsVolume: %v", err)
	}
	if !vc.Network || vc.Placeholder {
		t.Fatalf("FUSE verdict = %+v, want Network only", vc)
	}
	if !strings.Contains(vc.NetworkDetail, "fuse.sshfs") {
		t.Errorf("detail %q, want the fstype-named wording", vc.NetworkDetail)
	}

	readMountinfo = func() (string, error) { return "", os.ErrPermission }
	vc, err = statfsVolume("/mnt/ws/repo")
	if err != nil {
		t.Fatalf("statfsVolume (unreadable procfs): %v", err)
	}
	if !vc.Network || !strings.Contains(vc.NetworkDetail, "user-space filesystem") {
		t.Errorf("generic-FUSE verdict = %+v, want Network with the generic wording", vc)
	}

	statfsFn = func(_ string, _ *syscall.Statfs_t) error { return os.ErrPermission }
	if _, err := statfsVolume("/mnt/ws/repo"); !errors.Is(err, os.ErrPermission) {
		t.Errorf("statfsVolume error = %v, want the fixture statfs error verbatim", err)
	}
}
