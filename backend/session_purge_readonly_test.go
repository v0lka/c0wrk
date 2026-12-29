package backend

// Read-only residue tests for the session purge paths: a tool run can leave
// a Go-module-cache-shaped tree under a session's temp directory
// (directories 0555, files 0444 — what `go mod download` writes into
// GOMODCACHE), and the stock os.RemoveAll refuses it with "permission
// denied". Every purge path — the legacy archive sweep, the archive teardown
// (purgeSessionArtifacts) and the delete teardown (purgeSessionDir) — goes
// through internal/fsutil.RemoveAll (specs/domains/session-lifecycle.md §
// Session Archival), so each must take the tree down whole and log no Warn.

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
)

// restoreAgentDirWritable puts the owner-write bit back on every directory
// under the harness's agent dir so t.TempDir()'s own cleanup can remove the
// read-only fixtures. Registered BEFORE the tree is tightened: cleanups are
// LIFO, so it runs ahead of TempDir's RemoveAll.
func restoreAgentDirWritable(t *testing.T, agentDir string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.WalkDir(agentDir, func(p string, d os.DirEntry, err error) error {
			// lstat-based: a symlink to a directory is never chmod-ed.
			if err == nil && d.IsDir() {
				return os.Chmod(p, 0o755)
			}
			return nil
		})
	})
}

// tightenReadOnly walks root and sets every directory 0555 and every file
// 0444 — the Go module cache's layout.
func tightenReadOnly(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		mode := os.FileMode(0o444)
		if d.IsDir() {
			mode = 0o555
		}
		return os.Chmod(p, mode)
	})
	if err != nil {
		t.Fatalf("tighten %s: %v", root, err)
	}
}

// assertStockRemoveAllRefuses proves, on a probe copy, that the fixture
// reproduces the bug the purge paths must survive: the stock os.RemoveAll
// fails with a permission error. Root bypasses permission checks and
// Windows' own os.Remove clears the read-only attribute on files, so the
// premise cannot hold there — the tests still assert their OUTCOME, only
// this fixture check is skipped.
func assertStockRemoveAllRefuses(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return
	}
	probe := t.TempDir()
	restoreAgentDirWritable(t, probe)
	cache := filepath.Join(probe, "cache", "mod")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "v1.2.3.zip"), []byte("zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	tightenReadOnly(t, probe)
	if err := os.RemoveAll(probe); err == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("fixture: os.RemoveAll on the 0555/0444 tree = %v, want a permission error (the premise of this test)", err)
	}
}

// seedReadOnlyTempCache plants a read-only Go-module-cache-shaped tree in the
// session's temp directory and returns the temp dir path. The SessionDir
// must already exist (the production paths create it on session creation).
func seedReadOnlyTempCache(t *testing.T, h *wtHarness, sessionID, projectID string) string {
	t.Helper()
	restoreAgentDirWritable(t, h.agentDir)
	assertStockRemoveAllRefuses(t)
	temp := config.SessionTempDir(h.agentDir, projectID, sessionID)
	cache := filepath.Join(temp, "go-mod-cache", "cache", "download", "mod")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatalf("mkdir temp cache: %v", err)
	}
	for name, content := range map[string]string{
		"v1.2.3.zip": "zip",
		"v1.2.3.mod": "module example.com/pkg",
	} {
		if err := os.WriteFile(filepath.Join(cache, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	tightenReadOnly(t, temp)
	return temp
}

// TestLegacyArchiveMigration_PurgesReadOnlyTempCache pins the sweep on the
// residue the stock removal could not take: an archived CHAT session with a
// read-only cache in temp migrates (migrated=1, failed=0), the temp dir is
// gone, the workspace survives, and the sweep logs no per-session failure.
func TestLegacyArchiveMigration_PurgesReadOnlyTempCache(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	var logBuf bytes.Buffer
	h.api.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	chat, workspaceFile := legacyArchivedChatSession(t, h)
	temp := seedReadOnlyTempCache(t, h, chat.ID, project.NoProjectID)

	res, err := h.api.RunLegacyArchiveMigration()
	if err != nil {
		t.Fatalf("cleanup run: %v", err)
	}
	if res.Migrated != 1 || res.Failed != 0 || res.Blocked != 0 {
		t.Fatalf("sweep result = %+v, want migrated=1 failed=0 blocked=0", res)
	}
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the read-only temp cache must be purged (stat err=%v)", err)
	}
	if _, err := os.Stat(workspaceFile); err != nil {
		t.Fatalf("chat workspace file must survive the sweep: %v", err)
	}
	if out := logBuf.String(); strings.Contains(out, "session failed") || strings.Contains(out, "level=WARN") {
		t.Fatalf("a clean sweep over a read-only cache must log no Warn, got:\n%s", out)
	}
}

// TestManagerArchive_PurgesReadOnlyTempCacheWithoutWarn pins the archive
// teardown leg (teardownSession purgeSessionArtifacts →
// config.RemoveSessionArtifactsExceptWorkspace): the read-only temp tree is
// removed and the "failed to remove session artifacts" Warn is never written.
func TestManagerArchive_PurgesReadOnlyTempCacheWithoutWarn(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	var logBuf bytes.Buffer
	h.manager.SetLogger(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	fresh := newFreshLocalSession(t, h)
	temp := seedReadOnlyTempCache(t, h, fresh.ID, fresh.ProjectID)

	if err := h.manager.ArchiveSession(fresh.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the read-only temp cache must be purged on archive (stat err=%v)", err)
	}
	if out := logBuf.String(); strings.Contains(out, "failed to remove session artifacts") || strings.Contains(out, "level=WARN") {
		t.Fatalf("archiving over a read-only cache must log no Warn, got:\n%s", out)
	}
}

// TestManagerDelete_PurgesReadOnlyTempCacheWithoutWarn pins the delete
// teardown leg (teardownSession purgeSessionDir): the whole SessionDir —
// the read-only temp tree included — is removed and the "failed to remove
// session directory" Warn is never written.
func TestManagerDelete_PurgesReadOnlyTempCacheWithoutWarn(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	var logBuf bytes.Buffer
	h.manager.SetLogger(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	fresh := newFreshLocalSession(t, h)
	seedReadOnlyTempCache(t, h, fresh.ID, fresh.ProjectID)
	sessionDir := config.SessionDir(h.agentDir, fresh.ProjectID, fresh.ID)

	if err := h.manager.DeleteSession(fresh.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(sessionDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the whole session dir must be gone after delete (stat err=%v)", err)
	}
	if out := logBuf.String(); strings.Contains(out, "failed to remove session directory") || strings.Contains(out, "level=WARN") {
		t.Fatalf("deleting over a read-only cache must log no Warn, got:\n%s", out)
	}
}
