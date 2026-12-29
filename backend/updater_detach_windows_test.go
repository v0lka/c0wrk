//go:build windows

package backend

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	// stagedUpdaterHelperGateEnv turns the test binary into the stand-in
	// staged updater (the launch helper starts it through the real
	// launchStagedUpdater, so the child inherits exactly what the real
	// updater would).
	stagedUpdaterHelperGateEnv = "C0WRK_TEST_STAGED_UPDATER_HELPER"
	// stagedUpdaterHelperCWDOutEnv names the file the stand-in records its
	// working directory in.
	stagedUpdaterHelperCWDOutEnv = "C0WRK_TEST_STAGED_UPDATER_CWD_OUT"
)

// TestStagedUpdaterHelperProcess is not a test: it is the stand-in staged
// updater that TestLaunchStagedUpdater_WindowsWorkingDirectoryIsOutsideInstallRoot
// starts through launchStagedUpdater. It records the working directory it was
// given and then outlives the launcher's liveness window before exiting like a
// healthy updater would.
func TestStagedUpdaterHelperProcess(t *testing.T) {
	if os.Getenv(stagedUpdaterHelperGateEnv) != "1" {
		// Normal run: the stand-in only exists inside the re-executed child.
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		os.Exit(3)
	}
	if err := os.WriteFile(os.Getenv(stagedUpdaterHelperCWDOutEnv), []byte(cwd), 0o600); err != nil {
		os.Exit(4)
	}
	// Outlive the launcher's liveness probe so the launch is reported as
	// successful; a timer keeps the child alive without sleeping.
	timer := time.NewTimer(updaterStartProbeDelay + time.Second)
	<-timer.C
}

// TestLaunchStagedUpdater_WindowsWorkingDirectoryIsOutsideInstallRoot guards
// the Windows self-update failure where the app closed on "Restart" and never
// updated: the staged updater inherited the app's working directory, which on
// Windows is normally the install folder (a double-clicked exe, or a shortcut
// whose "Start in" is the install dir). Windows refuses to rename a directory
// that is the working directory of ANY live process, so the swap's
// install→.old rename failed with a sharing violation and ApplySelfUpdate
// aborted — after the app had already quit, leaving the user with a closed app
// and an unmodified install tree.
func TestLaunchStagedUpdater_WindowsWorkingDirectoryIsOutsideInstallRoot(t *testing.T) {
	root, err := os.MkdirTemp(nonTempBaseDir(t), "c0wrk-updater-launch-*")
	if err != nil {
		t.Fatalf("create install parent: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	install := filepath.Join(root, "install")
	if err := os.MkdirAll(install, 0o750); err != nil {
		t.Fatalf("create install root: %v", err)
	}
	// The install marker DiscoverInstallRoot requires on Windows.
	if err := os.WriteFile(filepath.Join(install, "c0wrk-desktop.exe"), []byte("stub"), 0o600); err != nil {
		t.Fatalf("write install marker: %v", err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("read test working directory: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	// The app runs from its install folder, so that is the working directory
	// the staged updater is launched from.
	if err := os.Chdir(install); err != nil {
		t.Fatalf("enter install root: %v", err)
	}

	cwdOut := filepath.Join(root, "updater-cwd.txt")
	t.Setenv(stagedUpdaterHelperGateEnv, "1")
	t.Setenv(stagedUpdaterHelperCWDOutEnv, cwdOut)

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := launchStagedUpdater(exe, []string{"-test.run=^TestStagedUpdaterHelperProcess$"}, io.Discard, io.Discard, log); err != nil {
		t.Fatalf("launchStagedUpdater: %v", err)
	}

	// The old app has quit by the time the swap runs, so its own working
	// directory no longer pins the install root — only the staged updater's
	// does.
	if err := os.Chdir(origWD); err != nil {
		t.Fatalf("leave install root: %v", err)
	}

	recorded, err := os.ReadFile(cwdOut)
	if err != nil {
		t.Fatalf("read staged updater working directory: %v", err)
	}
	gotCWD := strings.TrimSpace(string(recorded))
	if samePath(gotCWD, install) {
		t.Fatalf("staged updater was launched with the install root as its working directory (%q); "+
			"Windows cannot rename a directory that is a live process's working directory", gotCWD)
	}

	// The invariant that actually matters: with the staged updater running,
	// the install tree can be moved aside for the swap.
	if err := os.Rename(install, install+".old"); err != nil {
		t.Fatalf("install tree is not renamable while the staged updater (cwd %q) runs: %v", gotCWD, err)
	}
}

// nonTempBaseDir returns a writable base directory outside the OS temporary
// directory, so the install root under test is not inside the directory the
// launcher picks as the updater's neutral working directory.
func nonTempBaseDir(t *testing.T) string {
	t.Helper()
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		return wd
	}
	t.Skip("no writable base directory outside the OS temp directory")
	return ""
}
