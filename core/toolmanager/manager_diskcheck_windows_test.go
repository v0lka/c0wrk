//go:build windows

package toolmanager

import (
	"log/slog"
	"path/filepath"
	"regexp"
	"testing"
)

// TestCheckDiskSpace pins the real Windows preflight (T1.1/R1 of the
// OS-parity roadmap — GetDiskFreeSpaceEx replacing the unix statfs
// equivalent): the temp volume has room,
// a threshold beyond any runner volume reports the canonical shortage text,
// and a missing path skips the best-effort check. The free-byte count is
// runner-specific, so the shortage case pins the text shape and the known
// minFree half exactly (2^41 bytes = 2^21 MiB = 2097152 MB).
func TestCheckDiskSpace(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	t.Run("temp dir with a tiny threshold passes", func(t *testing.T) {
		dir := t.TempDir()
		if err := checkDiskSpace(dir, 1, logger); err != nil {
			t.Fatalf("checkDiskSpace(%q, 1) = %v, want nil", dir, err)
		}
	})

	t.Run("threshold above the actual free space fails with the canonical text", func(t *testing.T) {
		dir := t.TempDir()
		const beyondAnyVolume = int64(1) << 41
		err := checkDiskSpace(dir, beyondAnyVolume, logger)
		if err == nil {
			t.Fatalf("checkDiskSpace(%q, %d) = nil, want shortage error", dir, beyondAnyVolume)
		}
		want := regexp.MustCompile(`^only \d+ MB free \(need at least 2097152 MB\)$`)
		if !want.MatchString(err.Error()) {
			t.Errorf("checkDiskSpace(%q, %d) = %q, want text matching %v", dir, beyondAnyVolume, err.Error(), want)
		}
	})

	t.Run("missing path skips the check", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "no-such-subdir")
		if err := checkDiskSpace(missing, 200*1024*1024, logger); err != nil {
			t.Fatalf("checkDiskSpace(%q, %d) = %v, want nil", missing, 200*1024*1024, err)
		}
	})
}
