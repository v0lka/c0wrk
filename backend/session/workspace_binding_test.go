package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
)

func bindingTestProject(t *testing.T, s *SQLiteSessionStore) string {
	t.Helper()
	root := t.TempDir()
	if _, err := s.db.ExecContext(context.Background(), `UPDATE projects SET workspace_path = ? WHERE id = ?`, root, testProjectID); err != nil {
		t.Fatal(err)
	}
	return root
}

func managedTestBinding(t *testing.T, root, name, branch string) *WorkspaceBinding {
	t.Helper()
	path, err := config.ManagedWorktreePath(root, name)
	if err != nil {
		t.Fatal(err)
	}
	return &WorkspaceBinding{Kind: WorkspaceManagedWorktree, WorkspacePath: path, WorktreeName: name, Branch: branch}
}

func TestWorkspaceBindingRoundTripAndFork(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	root := bindingTestProject(t, s)
	ctx := context.Background()
	binding := managedTestBinding(t, root, "source", "feature/topic")
	info := SessionInfo{ID: "source", ProjectID: testProjectID, Name: "Source", CreatedAt: "2026-01-01T00:00:00Z", WorkspaceBinding: binding}
	if err := s.SaveSession(ctx, info); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.LoadSession(ctx, info.ID)
	if err != nil || !reflect.DeepEqual(loaded.WorkspaceBinding, binding) {
		t.Fatalf("load: %+v %v", loaded, err)
	}
	for _, list := range []func(context.Context) ([]SessionInfo, error){s.ListSessions, func(ctx context.Context) ([]SessionInfo, error) { return s.ListSessionsByProject(ctx, testProjectID) }} {
		rows, err := list(ctx)
		if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0].WorkspaceBinding, binding) {
			t.Fatalf("list: %+v %v", rows, err)
		}
	}
	if _, err := s.ForkSession(ctx, info.ID, nil); err == nil {
		t.Fatal("managed fork shared source binding")
	}
	forkBinding := managedTestBinding(t, root, "source-fork-12345678", "source-fork-12345678")
	fork, err := s.ForkSessionWithBinding(ctx, info.ID, "fork", forkBinding, nil)
	if err != nil || !reflect.DeepEqual(fork.WorkspaceBinding, forkBinding) {
		t.Fatalf("fork: %+v %v", fork, err)
	}
	forkLoaded, err := s.LoadSession(ctx, fork.ID)
	if err != nil || !reflect.DeepEqual(forkLoaded.WorkspaceBinding, forkBinding) {
		t.Fatalf("reload fork: %+v %v", forkLoaded, err)
	}
	info.Name = "Renamed"
	if err := s.SaveSession(ctx, info); err != nil {
		t.Fatal(err)
	}
	if err := s.ArchiveSession(ctx, info.ID, true); err != nil {
		t.Fatal(err)
	}
	loaded, err = s.LoadSession(ctx, info.ID)
	if err != nil || !loaded.Archived || !reflect.DeepEqual(loaded.WorkspaceBinding, binding) {
		t.Fatalf("archive: %+v %v", loaded, err)
	}
}

// CS #29: BindSessionWorkspace's atomic UPDATE must pin project_id — the one
// API that mutates binding identity must not let a mismatched project
// argument persist a cross-project binding. The second project carries the
// SAME workspace root so the pre-UPDATE validation passes and the WHERE pin
// itself is what fails the write closed.
func TestBindSessionWorkspacePinsProject(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	root := bindingTestProject(t, s)
	ctx := context.Background()
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT INTO projects (id, name, workspace_path, created_at) VALUES ('other-project', 'Other', ?, ?)`,
		root, "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	// Fresh session, not yet bound — the BindSessionWorkspace window.
	info := SessionInfo{ID: "fresh", ProjectID: testProjectID, CreatedAt: "2026-01-01T00:00:00Z"}
	if err := s.SaveSession(ctx, info); err != nil {
		t.Fatal(err)
	}
	binding := managedTestBinding(t, root, "owned", "topic")

	if err := s.BindSessionWorkspace(ctx, "fresh", "other-project", binding); !errors.Is(err, ErrSessionNotFresh) {
		t.Fatalf("cross-project bind err = %v, want ErrSessionNotFresh", err)
	}
	// The fresh session's normalized LOCAL binding (a nil proposal becomes
	// local for a CODE session) must be untouched by the rejected call.
	localBinding := &WorkspaceBinding{Kind: WorkspaceLocal, WorkspacePath: root}
	loaded, err := s.LoadSession(ctx, "fresh")
	if err != nil || !reflect.DeepEqual(loaded.WorkspaceBinding, localBinding) {
		t.Fatalf("binding leaked through a mismatched project: %+v %v", loaded, err)
	}

	// Positive control: the owning project binds normally.
	if err := s.BindSessionWorkspace(ctx, "fresh", testProjectID, binding); err != nil {
		t.Fatal(err)
	}
	if loaded, err = s.LoadSession(ctx, "fresh"); err != nil || !reflect.DeepEqual(loaded.WorkspaceBinding, binding) {
		t.Fatalf("owning-project bind: %+v %v", loaded, err)
	}
}

func TestWorkspaceBindingRejectsInvalidAndMutation(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	root := bindingTestProject(t, s)
	ctx := context.Background()
	base := SessionInfo{ID: "session", ProjectID: testProjectID, CreatedAt: "2026-01-01T00:00:00Z", WorkspaceBinding: managedTestBinding(t, root, "owned", "topic")}
	if err := s.SaveSession(ctx, base); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*SessionInfo){
		func(i *SessionInfo) { i.WorkspaceBinding.Branch = "other" },
		func(i *SessionInfo) { i.WorkspaceBinding.WorktreeName = "../escape" },
		func(i *SessionInfo) { i.WorkspaceBinding.Kind = "unknown" },
		func(i *SessionInfo) { i.ProjectID = "missing" },
		func(i *SessionInfo) { i.ID = "" },
		func(i *SessionInfo) { i.WorkspaceBinding = nil },
	} {
		i := base
		i.WorkspaceBinding = cloneWorkspaceBinding(base.WorkspaceBinding)
		change(&i)
		if err := s.SaveSession(ctx, i); err == nil {
			t.Fatalf("accepted invalid mutation: %+v", i)
		}
	}
	// A tampered stored path is refused rather than relocated silently.
	tampered := base
	tampered.WorkspaceBinding = cloneWorkspaceBinding(base.WorkspaceBinding)
	tampered.WorkspaceBinding.WorkspacePath = root
	if err := s.SaveSession(ctx, tampered); err == nil {
		t.Error("SaveSession(tampered workspace path) = nil, want rejection")
	}
	canonical, err := s.LoadSession(ctx, base.ID)
	if err != nil || !reflect.DeepEqual(canonical.WorkspaceBinding, base.WorkspaceBinding) {
		t.Fatalf("canonical path not restored: %+v %v", canonical, err)
	}
	// The historical one-session-per-tree ownership rule is gone (shared
	// managed worktrees): two sessions bound to the same tree are covered by
	// TestWorkspaceBindingSharedTree below.
	insertTestProject(t, s.db, "other-project")
	changed := base
	changed.ProjectID = "other-project"
	changed.WorkspaceBinding = nil
	if err := s.SaveSession(ctx, changed); err == nil {
		t.Fatal("changed owning project")
	}
	loaded, err := s.LoadSession(ctx, base.ID)
	if err != nil || !reflect.DeepEqual(loaded.WorkspaceBinding, base.WorkspaceBinding) {
		t.Fatalf("mutation changed source: %+v %v", loaded, err)
	}
}

func TestWorkspaceBindingMigrationPreservesData(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	root := bindingTestProject(t, s)
	ctx := context.Background()
	insertTestProject(t, s.db, project.NoProjectID)
	for _, info := range []SessionInfo{
		{ID: "legacy-code", ProjectID: testProjectID, Name: "Code", CreatedAt: "2026-01-01T00:00:00Z", TotalInputTokens: 42, Archived: true, Pinned: true},
		{ID: "legacy-chat", ProjectID: project.NoProjectID, Name: "Chat", CreatedAt: "2026-01-02T00:00:00Z"},
	} {
		if err := s.SaveSession(ctx, info); err != nil {
			t.Fatal(err)
		}
	}
	msg := ChatMessage{SessionID: "legacy-code", Role: "user", Content: "preserved", Metadata: json.RawMessage(`{"marker":true}`), CreatedAt: "2026-01-01T00:00:00Z"}
	if err := s.SaveMessage(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTerminalCommand(ctx, "legacy-code", "pwd"); err != nil {
		t.Fatal(err)
	}
	before, err := s.LoadMessages(ctx, "legacy-code")
	if err != nil {
		t.Fatal(err)
	}
	commands, err := s.LoadTerminalCommands(ctx, "legacy-code", 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP INDEX idx_session_managed_workspace; ALTER TABLE sessions DROP COLUMN workspace_binding`); err != nil {
		t.Fatal(err)
	}
	upgraded, err := NewSQLiteSessionStore(s.db)
	if err != nil {
		t.Fatal(err)
	}
	code, err := upgraded.LoadSession(ctx, "legacy-code")
	if err != nil {
		t.Fatal(err)
	}
	if code.WorkspaceBinding == nil || code.WorkspaceBinding.Kind != WorkspaceLocal || code.WorkspaceBinding.WorkspacePath != root || code.TotalInputTokens != 42 || !code.Archived || !code.Pinned {
		t.Fatalf("migration lost metadata: %+v", code)
	}
	chat, err := upgraded.LoadSession(ctx, "legacy-chat")
	if err != nil || chat.WorkspaceBinding != nil {
		t.Fatalf("CHAT changed: %+v %v", chat, err)
	}
	after, err := upgraded.LoadMessages(ctx, "legacy-code")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("messages changed: %+v %v", after, err)
	}
	afterCommands, err := upgraded.LoadTerminalCommands(ctx, "legacy-code", 10)
	if err != nil || !reflect.DeepEqual(commands, afterCommands) {
		t.Fatalf("terminal commands changed: %+v %v", afterCommands, err)
	}
	if _, err := NewSQLiteSessionStore(s.db); err != nil {
		t.Fatalf("migration not idempotent: %v", err)
	}
	fork, err := upgraded.ForkSession(ctx, "legacy-code", nil)
	if err != nil || !reflect.DeepEqual(code.WorkspaceBinding, fork.WorkspaceBinding) {
		t.Fatalf("local fork: %+v %v", fork, err)
	}
}

func TestWorkspaceBindingValidation(t *testing.T) {
	root := t.TempDir()
	for _, branch := range []string{"", "HEAD", "-option", "a..b", "a.lock", "a/.hidden", "a@{b", "a b", "a\\b"} {
		b := managedTestBinding(t, root, "safe", "valid")
		b.Branch = branch
		if _, err := NormalizeWorkspaceBinding(testProjectID, root, b); err == nil {
			t.Fatalf("accepted branch %q", branch)
		}
	}
	for _, name := range []string{"", "..", "../escape", "a/b", "a\\b", "-option", "NUL", "COM1.txt", ".hidden"} {
		if _, err := config.ManagedWorktreePath(root, name); err == nil {
			t.Fatalf("accepted name %q", name)
		}
	}
	b := managedTestBinding(t, root, "safe", "valid")
	if _, err := NormalizeWorkspaceBinding(project.NoProjectID, root, b); err == nil {
		t.Fatal("CHAT accepted binding")
	}
	if err := os.MkdirAll(config.ManagedWorktreesDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(config.ManagedWorktreesDir(root), "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := config.ManagedWorktreePath(root, "escape"); err == nil {
		t.Fatal("accepted escaping symlink")
	}
}

// TestWorkspaceBindingSharedTree pins the shared managed-worktree semantics:
// several sessions bind to the SAME tree (same derived workspace path), and
// CountManagedWorktreeSessions reports the LIVE co-owners — archived rows
// excluded (an archived row holds no tree claim, ADR-169 D2: archiving drops
// the claim, so the last live owner's archive or deletion releases the tree)
// and other-project rows included (tree names are globally unique, and a
// repository registered as several projects binds one tree across those
// project rows); a different tree name never counts.
func TestWorkspaceBindingSharedTree(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	root := bindingTestProject(t, s)
	ctx := context.Background()
	binding := managedTestBinding(t, root, "shared", "feature/topic")
	for _, info := range []SessionInfo{
		{ID: "session-a", ProjectID: testProjectID, Name: "A", CreatedAt: "2026-01-01T00:00:00Z"},
		{ID: "session-b", ProjectID: testProjectID, Name: "B", CreatedAt: "2026-01-02T00:00:00Z", Archived: true},
	} {
		info.WorkspaceBinding = cloneWorkspaceBinding(binding)
		if err := s.SaveSession(ctx, info); err != nil {
			t.Fatalf("save %s: %v", info.ID, err)
		}
	}
	for _, id := range []string{"session-a", "session-b"} {
		loaded, err := s.LoadSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded.WorkspaceBinding, binding) {
			t.Fatalf("session %s binding: %+v, want %+v", id, loaded.WorkspaceBinding, binding)
		}
	}
	for _, tc := range []struct {
		exclude string
		want    int
	}{
		{exclude: "session-a", want: 0},
		{exclude: "session-b", want: 1},
		{exclude: "missing", want: 1},
	} {
		got, err := s.CountManagedWorktreeSessions(ctx, "shared", tc.exclude)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("count(exclude=%s) = %d, want %d (archived co-owners hold no claim)", tc.exclude, got, tc.want)
		}
	}
	// A binding from ANOTHER project counts too: tree names are globally
	// unique, and a repository registered as two projects binds the same
	// tree from both rows — every LIVE binding must hold the tree open (a
	// project-scoped count would let one project's last-owner deletion
	// release a tree the other still executes in).
	insertTestProject(t, s.db, "other-project")
	otherRoot := t.TempDir()
	if _, err := s.db.ExecContext(ctx, `UPDATE projects SET workspace_path = ? WHERE id = 'other-project'`, otherRoot); err != nil {
		t.Fatal(err)
	}
	other := SessionInfo{ID: "session-c", ProjectID: "other-project", CreatedAt: "2026-01-03T00:00:00Z", WorkspaceBinding: managedTestBinding(t, otherRoot, "shared", "feature/topic")}
	if err := s.SaveSession(ctx, other); err != nil {
		t.Fatal(err)
	}
	got, err := s.CountManagedWorktreeSessions(ctx, "shared", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != 2 {
		t.Fatalf("cross-project live co-owner must count: got = %d, want 2", got)
	}
	// A different tree name never counts.
	if got, err := s.CountManagedWorktreeSessions(ctx, "other-tree", ""); err != nil || got != 0 {
		t.Fatalf("count(other-tree) = %d, %v; want 0, nil", got, err)
	}
}

// TestWorkspaceBindingCountSkipsEmptyBindingRows pins the empty-binding guard
// of CountManagedWorktreeSessions: no-project CHAT rows carry the schema's
// DEFAULT empty binding (the binding backfill deliberately leaves
// __no_project__ rows empty, so such rows exist on every real install), and
// json_extract on an empty binding raises "malformed JSON" in SQLite — one
// such row must never fail the co-owner count, or every managed-worktree
// session deletion wedges.
func TestWorkspaceBindingCountSkipsEmptyBindingRows(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	root := bindingTestProject(t, s)
	ctx := context.Background()
	binding := managedTestBinding(t, root, "shared", "feature/topic")
	info := SessionInfo{ID: "session-a", ProjectID: testProjectID, Name: "A", CreatedAt: "2026-01-01T00:00:00Z", WorkspaceBinding: cloneWorkspaceBinding(binding)}
	if err := s.SaveSession(ctx, info); err != nil {
		t.Fatal(err)
	}
	// A no-project CHAT row in its legacy shape: workspace_binding left at
	// the column's DEFAULT ''.
	insertTestProject(t, s.db, "__no_project__")
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sessions (id, project_id, name, created_at) VALUES ('no-project-chat', '__no_project__', 'Chat', '2026-01-03T00:00:00Z')`); err != nil {
		t.Fatalf("seed empty-binding row: %v", err)
	}
	got, err := s.CountManagedWorktreeSessions(ctx, "shared", "")
	if err != nil {
		t.Fatalf("count must skip the '' binding row, got error: %v", err)
	}
	if got != 1 {
		t.Fatalf("count = %d, want 1 (only session-a binds the tree)", got)
	}
}

// TestManagedWorktreeIndexMigrationDropsUniqueness simulates an install from
// before the shared-tree revision (UNIQUE idx_session_managed_workspace in
// place) and pins that reopening the store rewrites it to the plain index,
// after which a second session may bind to the same tree. The rewrite is
// idempotent.
func TestManagedWorktreeIndexMigrationDropsUniqueness(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	root := bindingTestProject(t, s)
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, `DROP INDEX idx_session_managed_workspace`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE UNIQUE INDEX idx_session_managed_workspace ON sessions(json_extract(workspace_binding, '$.workspace_path')) WHERE workspace_binding <> '' AND json_extract(workspace_binding, '$.kind') = 'managed_worktree'`); err != nil {
		t.Fatal(err)
	}
	first := SessionInfo{ID: "owner", ProjectID: testProjectID, CreatedAt: "2026-01-01T00:00:00Z", WorkspaceBinding: managedTestBinding(t, root, "owned", "feature/topic")}
	if err := s.SaveSession(ctx, first); err != nil {
		t.Fatal(err)
	}

	if _, err := NewSQLiteSessionStore(s.db); err != nil {
		t.Fatalf("reopen with unique index: %v", err)
	}
	var sqlText string
	if err := s.db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_session_managed_workspace'`).Scan(&sqlText); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToUpper(sqlText), "UNIQUE") {
		t.Fatalf("unique index survived the shared-tree migration: %s", sqlText)
	}

	second := SessionInfo{ID: "sharer", ProjectID: testProjectID, CreatedAt: "2026-01-02T00:00:00Z", WorkspaceBinding: cloneWorkspaceBinding(first.WorkspaceBinding)}
	if err := s.SaveSession(ctx, second); err != nil {
		t.Fatalf("shared tree rejected after migration: %v", err)
	}
	if _, err := NewSQLiteSessionStore(s.db); err != nil {
		t.Fatalf("migration not idempotent: %v", err)
	}
}
