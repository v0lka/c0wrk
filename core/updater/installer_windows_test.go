//go:build windows

package updater

import (
	"path/filepath"
	"testing"
)

// TestRelaunchCommand_PinsInstallRootWorkingDirectory guards that the relaunched
// app starts in the install root (what a normal launch from the install folder
// gives) instead of inheriting the updater's own working directory, which
// backend pins to the temp root precisely so the install tree can be renamed.
func TestRelaunchCommand_PinsInstallRootWorkingDirectory(t *testing.T) {
	targetDir := filepath.Join(t.TempDir(), "c0wrk")
	exe := filepath.Join(targetDir, "c0wrk-desktop.exe")

	cmd := relaunchCommand(exe, targetDir)
	if cmd.Dir != targetDir {
		t.Errorf("cmd.Dir = %q, want the install root %q", cmd.Dir, targetDir)
	}
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&detachedProcess == 0 {
		t.Errorf("relaunch must carry DETACHED_PROCESS so it survives the updater, got %+v", cmd.SysProcAttr)
	}
}
