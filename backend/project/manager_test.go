package project

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/fl1nt/pathutil"
)

// setupTestManager creates a Manager backed by an in-memory SQLite store and a temp agent dir.
func setupTestManager(t *testing.T) (mgr *Manager, agentDir string) {
	t.Helper()
	return setupTestManagerAt(t, t.TempDir())
}

// setupTestManagerAt is setupTestManager over a caller-chosen agent dir
// (e.g. a path reached through a symlink, to pin registration
// canonicalization).
func setupTestManagerAt(t *testing.T, agentDir string) (mgr *Manager, dir string) {
	t.Helper()

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.ExecContext(context.Background(), "PRAGMA journal_mode=WAL"); err != nil {
		t.Fatalf("failed to enable WAL: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA foreign_keys=ON"); err != nil {
		t.Fatalf("failed to enable foreign keys: %v", err)
	}

	store, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("failed to create project store: %v", err)
	}

	return NewManager(store, agentDir, nil), agentDir
}

// TestManager_CreateProject_InternalCanonicalizesSymlinkedAgentDir pins the
// internal registration invariant: the stored workspace path is the
// symlink-resolved form even when the agent dir is reached through a
// symlink (a symlinked ~/.c0wrk is a supported operator layout). The stored
// root is compared against resolved forms by security containment, the
// vector registry identity, and the git worktree primitives — a
// non-canonical stored path would silently fail every one of those
// comparisons, mirroring the rationale documented on the external branch.
func TestManager_CreateProject_InternalCanonicalizesSymlinkedAgentDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory symlinks on Windows require elevated privileges; the canonicalization invariant itself is covered by TestManager_CreateProject_Internal on every platform")
	}
	realAgentDir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "agent")
	if err := os.Symlink(realAgentDir, alias); err != nil {
		t.Fatalf("create agent dir symlink alias: %v", err)
	}

	mgr, _ := setupTestManagerAt(t, alias)
	proj, err := mgr.CreateProject("Symlinked", "")
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	resolvedAlias, err := filepath.EvalSymlinks(alias)
	if err != nil {
		t.Fatalf("resolve agent dir alias: %v", err)
	}
	want := config.ProjectWorkspacePath(resolvedAlias, proj.ID)
	if proj.WorkspacePath != want {
		t.Errorf("WorkspacePath = %q, want canonical %q", proj.WorkspacePath, want)
	}
	info, err := os.Stat(want)
	if err != nil {
		t.Fatalf("workspace directory does not exist: %v", err)
	}
	if !info.IsDir() {
		t.Error("workspace path should be a directory")
	}
}

func TestManager_CreateProject_Internal(t *testing.T) {
	mgr, agentDir := setupTestManager(t)

	proj, err := mgr.CreateProject("My Project", "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	if proj.ID == "" {
		t.Error("ID should not be empty")
	}
	if proj.Name != "My Project" {
		t.Errorf("Name = %q, want %q", proj.Name, "My Project")
	}
	if proj.IsExternal {
		t.Error("internal project should have IsExternal=false")
	}
	if proj.CreatedAt == "" {
		t.Error("CreatedAt should not be empty")
	}
	if proj.LastActiveAt == "" {
		t.Error("LastActiveAt should not be empty")
	}

	// Verify workspace directory was created (under projects/<id>/Workspace)
	// and is stored in its canonical (symlink-resolved) form — the stored
	// workspace path participates in containment, vector identity, and git
	// worktree comparisons against resolved forms, mirroring external
	// registration.
	expectedWorkspace, err := filepath.EvalSymlinks(config.ProjectWorkspacePath(agentDir, proj.ID))
	if err != nil {
		t.Fatalf("resolve expected workspace: %v", err)
	}
	if proj.WorkspacePath != expectedWorkspace {
		t.Errorf("WorkspacePath = %q, want %q", proj.WorkspacePath, expectedWorkspace)
	}
	info, err := os.Stat(expectedWorkspace)
	if err != nil {
		t.Fatalf("workspace directory does not exist: %v", err)
	}
	if !info.IsDir() {
		t.Error("workspace path should be a directory")
	}

	// Verify project is persisted
	loaded, err := mgr.GetProject(proj.ID)
	if err != nil {
		t.Fatalf("GetProject failed: %v", err)
	}
	if loaded == nil {
		t.Fatal("persisted project should not be nil")
	}
	if loaded.ID != proj.ID {
		t.Errorf("ID mismatch: got %q, want %q", loaded.ID, proj.ID)
	}
}

func TestManager_CreateProject_External(t *testing.T) {
	mgr, agentDir := setupTestManager(t)

	// Create an external directory to point to
	externalDir := t.TempDir()

	proj, err := mgr.CreateProject("External", externalDir)
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	if !proj.IsExternal {
		t.Error("external project should have IsExternal=true")
	}
	// WorkspacePath is canonicalized (symlink-resolved), so compare against the
	// resolved form of the temp dir (macOS resolves /var → /private/var).
	expected, err := filepath.EvalSymlinks(externalDir)
	if err != nil {
		t.Fatalf("EvalSymlinks failed: %v", err)
	}
	if proj.WorkspacePath != expected {
		t.Errorf("WorkspacePath = %q, want %q", proj.WorkspacePath, expected)
	}

	// Verify NO directory was created under agentDir for external projects
	projectDir := config.ProjectDir(agentDir, proj.ID)
	if _, err := os.Stat(projectDir); !os.IsNotExist(err) {
		t.Errorf("no directory should be created under agentDir for external projects, but %q exists", projectDir)
	}
}

func TestManager_CreateProject_ExternalPathNotExist(t *testing.T) {
	mgr, _ := setupTestManager(t)

	_, err := mgr.CreateProject("Bad External", "/non/existent/path/that/does/not/exist")
	if err == nil {
		t.Fatal("expected error for non-existent external path")
	}
}

// TestManager_CreateProject_ExternalStoresOnDiskCase pins the letter-case
// half of registration canonicalization: on a case-insensitive filesystem
// the user may pick "…/flawgate" while the directory was created as
// "…/Flawgate" — git reports the on-disk spelling in worktree listings and
// .git pointers, so the stored root must be that spelling or every exact
// comparison against git's output silently fails (the reported vector-index
// "not a registered project checkout" and the worktree trust miss).
func TestManager_CreateProject_ExternalStoresOnDiskCase(t *testing.T) {
	if !pathutil.DetectCaseInsensitive(t.TempDir()) {
		t.Skip("filesystem is case-sensitive: a differently-cased spelling denotes a different directory here")
	}
	mgr, _ := setupTestManager(t)
	// CanonicalPath also resolves the temp root's symlink prefix (macOS
	// /var → /private/var), so state the expectation in the resolved form.
	resolvedTemp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	onDisk := filepath.Join(resolvedTemp, "Flawgate")
	if err := os.MkdirAll(onDisk, 0o755); err != nil {
		t.Fatal(err)
	}
	aliased := filepath.Join(filepath.Dir(onDisk), "fLAWGATE")

	proj, err := mgr.CreateProject("Case Alias", aliased)
	if err != nil {
		t.Fatalf("CreateProject(case-aliased path): %v", err)
	}
	if proj.WorkspacePath != onDisk {
		t.Errorf("WorkspacePath = %q, want the on-disk spelling %q", proj.WorkspacePath, onDisk)
	}
	// A second registration through the other spelling lands on the same
	// stored root (no case-forked project rows).
	twin, err := mgr.CreateProject("Case Twin", onDisk)
	if err != nil {
		t.Fatalf("CreateProject(on-disk path): %v", err)
	}
	if twin.WorkspacePath != proj.WorkspacePath {
		t.Errorf("second registration = %q, want the same stored root %q", twin.WorkspacePath, proj.WorkspacePath)
	}
}

func TestManager_DeleteProject_Internal(t *testing.T) {
	mgr, agentDir := setupTestManager(t)

	proj, err := mgr.CreateProject("ToDelete", "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	// Verify directory exists before delete
	projectDir := config.ProjectDir(agentDir, proj.ID)
	if _, err := os.Stat(projectDir); err != nil {
		t.Fatalf("project directory should exist before delete: %v", err)
	}

	if err := mgr.DeleteProject(proj.ID); err != nil {
		t.Fatalf("DeleteProject failed: %v", err)
	}

	// Verify directory is removed
	if _, err := os.Stat(projectDir); !os.IsNotExist(err) {
		t.Error("project directory should be removed after deleting internal project")
	}

	// Verify project is removed from store
	loaded, err := mgr.GetProject(proj.ID)
	if err != nil {
		t.Fatalf("GetProject failed: %v", err)
	}
	if loaded != nil {
		t.Error("deleted project should not be loadable")
	}
}

func TestManager_DeleteProject_External(t *testing.T) {
	mgr, _ := setupTestManager(t)

	externalDir := t.TempDir()

	// Put a file in the external dir to verify it survives
	testFile := filepath.Join(externalDir, "important.txt")
	if err := os.WriteFile(testFile, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}

	proj, err := mgr.CreateProject("External", externalDir)
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	if err := mgr.DeleteProject(proj.ID); err != nil {
		t.Fatalf("DeleteProject failed: %v", err)
	}

	// Verify external directory is untouched
	if _, err := os.Stat(testFile); err != nil {
		t.Errorf("external workspace file should survive deletion: %v", err)
	}
}

func TestManager_DeleteProject_NotFound(t *testing.T) {
	mgr, _ := setupTestManager(t)

	err := mgr.DeleteProject("non-existent-id")
	if err == nil {
		t.Error("expected error when deleting non-existent project")
	}
}

// TestManager_ArchiveProject_FlagToggle verifies the manager-level archive
// toggle (ADR-169 D1): the flag flips both ways through the manager, an
// unknown project refuses, and the No Project pseudo-project is never
// archivable.
func TestManager_ArchiveProject_FlagToggle(t *testing.T) {
	mgr, agentDir := setupTestManager(t)

	proj, err := mgr.CreateProject("Archivable", "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	if err := mgr.ArchiveProject(proj.ID, true); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}
	loaded, err := mgr.GetProject(proj.ID)
	if err != nil || loaded == nil {
		t.Fatalf("GetProject failed: %v %v", loaded, err)
	}
	if !loaded.Archived {
		t.Error("project must read archived=true after the manager flip")
	}

	// Archiving keeps the internal workspace on disk (D3) — the manager
	// owns only the flag.
	if _, err := os.Stat(config.ProjectWorkspacePath(agentDir, proj.ID)); err != nil {
		t.Errorf("internal Workspace/ must survive archiving: %v", err)
	}

	if err := mgr.ArchiveProject(proj.ID, false); err != nil {
		t.Fatalf("unarchive failed: %v", err)
	}
	loaded, err = mgr.GetProject(proj.ID)
	if err != nil || loaded == nil {
		t.Fatalf("GetProject failed: %v %v", loaded, err)
	}
	if loaded.Archived {
		t.Error("project must read archived=false after unarchive")
	}

	if err := mgr.ArchiveProject(NoProjectID, true); err == nil {
		t.Error("the No Project pseudo-project must refuse archiving")
	}

	if err := mgr.ArchiveProject("non-existent-id", true); err == nil {
		t.Error("an unknown project id must refuse archiving")
	}
}

func TestManager_RenameProject(t *testing.T) {
	mgr, _ := setupTestManager(t)

	proj, err := mgr.CreateProject("Original", "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	if err := mgr.RenameProject(proj.ID, "Renamed"); err != nil {
		t.Fatalf("RenameProject failed: %v", err)
	}

	loaded, err := mgr.GetProject(proj.ID)
	if err != nil {
		t.Fatalf("GetProject failed: %v", err)
	}
	if loaded.Name != "Renamed" {
		t.Errorf("Name = %q, want %q", loaded.Name, "Renamed")
	}
}

func TestManager_ListProjects(t *testing.T) {
	mgr, _ := setupTestManager(t)

	// Empty list
	projects, err := mgr.ListProjects()
	if err != nil {
		t.Fatalf("ListProjects failed: %v", err)
	}
	if len(projects) != 0 {
		t.Errorf("expected 0 projects, got %d", len(projects))
	}

	// Create some projects
	_, err = mgr.CreateProject("First", "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}
	_, err = mgr.CreateProject("Second", "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	projects, err = mgr.ListProjects()
	if err != nil {
		t.Fatalf("ListProjects failed: %v", err)
	}
	if len(projects) != 2 {
		t.Errorf("expected 2 projects, got %d", len(projects))
	}
}

func TestManager_GetProject(t *testing.T) {
	mgr, _ := setupTestManager(t)

	// Non-existent
	proj, err := mgr.GetProject("nope")
	if err != nil {
		t.Fatalf("GetProject failed: %v", err)
	}
	if proj != nil {
		t.Error("non-existent project should return nil")
	}

	// Create and retrieve
	created, err := mgr.CreateProject("Get Test", "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	proj, err = mgr.GetProject(created.ID)
	if err != nil {
		t.Fatalf("GetProject failed: %v", err)
	}
	if proj == nil {
		t.Fatal("project should not be nil")
	}
	if proj.ID != created.ID {
		t.Errorf("ID mismatch: got %q, want %q", proj.ID, created.ID)
	}
}

// ctxCaptureStore records whether the manager handed the store a context
// carrying a deadline (#136: every Manager store call must be bounded, or a
// contended shared SQLite pool parks the caller indefinitely).
type ctxCaptureStore struct {
	ProjectStore
	hasDeadline bool
}

func (s *ctxCaptureStore) ListProjects(ctx context.Context) ([]ProjectInfo, error) {
	_, s.hasDeadline = ctx.Deadline()
	return nil, errors.New("captured")
}

func TestManager_StoreCallsAreDeadlineBounded(t *testing.T) {
	store := &ctxCaptureStore{}
	mgr := &Manager{store: store, agentDir: t.TempDir()}

	_, _ = mgr.ListProjects()
	if !store.hasDeadline {
		t.Fatal("ListProjects handed the store a context with no deadline: a contended pool would park the RPC indefinitely")
	}
}

// A PRE-EXISTING symlinked projects root resolves as operator intent (the
// revised #101 contract — the macOS /var → /private/var class), so NewManager
// succeeds and the project/session subtree writes land inside the link's REAL
// target. A dangling link still fails NewManager closed (#101): os.MkdirAll
// would create through it, redirecting every workspaces/logs/dumps/temp/plans
// write outside the agent dir.
func TestManager_NewManager_ResolvesSymlinkedProjectsDir(t *testing.T) {
	agentDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "resolved")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir link target: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(agentDir, "projects")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	mgr := NewManager(store, agentDir, nil)
	if mgr.initErr != nil {
		t.Fatalf("NewManager refused an operator-symlinked projects dir: %v", mgr.initErr)
	}
	if _, err := mgr.ListProjects(); err != nil {
		t.Fatalf("ListProjects must work through the resolved root: %v", err)
	}
	// The subtree is created lazily; CreateProject is the creator that must
	// land inside the link's resolved target.
	if _, err := mgr.CreateProject("P", ""); err != nil {
		t.Fatalf("CreateProject through the resolved root: %v", err)
	}

	// The projects tree was created inside the link's resolved target.
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("read link target: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("expected the projects tree inside the symlink's resolved target")
	}
}

// A DANGLING link at the projects root is still refused closed: there is no
// operator target to resolve to, and creating through it would adopt a path
// the operator left broken (#101).
func TestManager_NewManager_RefusesDanglingProjectsDir(t *testing.T) {
	agentDir := t.TempDir()
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), filepath.Join(agentDir, "projects")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	mgr := NewManager(store, agentDir, nil)
	if mgr.initErr == nil {
		t.Fatal("NewManager accepted a dangling projects directory")
	}
	// Every operation fails closed instead of creating through the link.
	if _, err := mgr.ListProjects(); err == nil {
		t.Fatal("ListProjects must fail closed on an unusable projects root")
	}
	if _, err := mgr.EnsureNoProject(); err == nil {
		t.Fatal("EnsureNoProject must fail closed on an unusable projects root")
	}
}
