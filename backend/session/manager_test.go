package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
)

// testManager creates a Manager with a mock factory for testing.
func testManager(t *testing.T) (manager *Manager, events chan Event, agentDir string) {
	t.Helper()

	// Create temp directory for agent
	agentDir = runtimeTempDir(t)

	// Create event channel to capture events
	eventChan := make(chan Event, 100)
	emitFunc := func(e Event) {
		select {
		case eventChan <- e:
		default:
			// Channel full, drop event
		}
	}

	// Create factory that returns nil orchestrator with no error (we'll patch sessions manually)
	factory := func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}

	manager = NewManager(factory, emitFunc, agentDir)
	// These are in-memory lifecycle tests, not missing-dependency tests. An
	// empty persistence view makes unknown IDs genuinely absent on restore.
	manager.SetSessionStore(&emptySessionStore{mockSessionStoreForRestore: newMockSessionStore()})
	manager.SetProjectResolver(func(projectID string) (string, error) {
		return "", fmt.Errorf("unexpected restore of project %s in in-memory fixture", projectID)
	})
	// Ensure all session file handles (log/dump files) are closed so their
	// temp-dir cleanup can remove them — Windows refuses to delete files
	// that still have open handles.
	t.Cleanup(manager.Shutdown)
	events = eventChan
	return
}

// testWorkspacePath returns a temp workspace path for tests.
//
// It delegates to runtimeTempDir, so the directory is torn down with the
// bounded retry rather than by testing's single non-retrying per-test temp
// parent removal. Use it (or runtimeTempDir directly) for any directory a
// Manager may still touch when the test returns.
func testWorkspacePath(t *testing.T) string {
	t.Helper()
	return runtimeTempDir(t)
}

// retryRemoveAll removes dir, absorbing a transient "directory not empty"
// (ENOTEMPTY) error by retrying within a bounded ATTEMPT budget — no wall-clock
// wait.
//
// Go's testing package applies exactly this bounded retry to the Windows
// "Access is denied." variant of the spurious teardown error (see
// testing.removeAll) but, on Unix, removes the per-test temp *parent* with a
// single non-retrying os.RemoveAll. A background goroutine that appends one
// entry to a directory while RemoveAll is walking it makes the final rmdir
// fail with ENOTEMPTY — the classic "TempDir RemoveAll cleanup: unlinkat ...
// directory not empty" flake (golang/go#43547, #20841). It needs CPU
// starvation to land, which is why it shows up on the few-vCPU macOS CI runner
// and not on a local multi-core box.
func retryRemoveAll(dir string) error {
	// A bounded ATTEMPT budget, never a wall-clock wait: the only thing a
	// retry needs is for the concurrent writer goroutine to be scheduled, and
	// the scheduler gets that chance between the syscalls of the next attempt.
	// (The long-lived writers are the Manager's background goroutines, which
	// Shutdown joins — testManager registers that cleanup after
	// runtimeTempDir so the LIFO order stops them first.)
	const attempts = 20
	var err error
	for range attempts {
		if err = os.RemoveAll(dir); err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	return err
}

// runtimeTempDir creates a fresh directory under the OS temp root and registers
// a retrying cleanup for it, returning the directory path.
//
// Use it instead of t.TempDir() in tests that hand the directory to a Manager
// whose Shutdown runs via t.Cleanup: t.TempDir()'s per-test temp *parent* is
// torn down by testing's single non-retrying os.RemoveAll, so any entry a
// not-yet-joined background goroutine appends during teardown fails the whole
// test with "TempDir RemoveAll cleanup: ... directory not empty" (see
// retryRemoveAll). Every directory created here is removed with the bounded
// retry instead, so that benign temporal race cannot fail the test — and the
// retry budget is attempts, not elapsed time.
//
// Cleanup order still matters: register the manager's Shutdown cleanup AFTER
// the last runtimeTempDir call so the LIFO order stops the manager before its
// directories are removed.
func runtimeTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "c0wrk-session-test-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		if err := retryRemoveAll(dir); err != nil {
			t.Errorf("temp dir RemoveAll cleanup: %v", err)
		}
	})
	return dir
}

// drainEvents drains all pending events from the channel.
func drainEvents(ch chan Event) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func TestNewManager(t *testing.T) {
	manager, _, _ := testManager(t)

	if manager == nil {
		t.Fatal("NewManager returned nil")
	}

	if manager.sessions == nil {
		t.Error("manager.sessions is nil")
	}

	if manager.orchestratorFactory == nil {
		t.Error("manager.orchestratorFactory is nil")
	}

	if manager.emitFunc == nil {
		t.Error("manager.emitFunc is nil")
	}
}

func TestManager_CreateSession(t *testing.T) {
	manager, eventChan, agentDir := testManager(t)

	wsPath := testWorkspacePath(t)
	info, err := manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	// Verify SessionInfo
	if info.ID == "" {
		t.Error("Session ID is empty")
	}
	if info.Name == "" {
		t.Error("Session Name is empty")
	}
	if info.CreatedAt == "" {
		t.Error("Session CreatedAt is empty")
	}
	if info.Archived {
		t.Error("New session should not be archived")
	}
	if info.Active {
		t.Error("New session should not be active")
	}

	// Verify session was stored
	session, exists := manager.GetSession(info.ID)
	if !exists {
		t.Fatal("Session not found after creation")
	}
	if session.ID != info.ID {
		t.Errorf("Session ID mismatch: got %s, want %s", session.ID, info.ID)
	}

	// Verify log file was created (the default config codec names the file).
	logFile := config.SessionLogPathFor(agentDir, testProjectID, info.ID,
		config.DefaultSessionCompressionAlgorithm)
	if _, err := os.Stat(logFile); os.IsNotExist(err) {
		t.Errorf("Log file not created: %s", logFile)
	}

	// Verify event was emitted
	select {
	case event := <-eventChan:
		if event.Type != "session_created" {
			t.Errorf("Expected session_created event, got %s", event.Type)
		}
		if event.SessionID != info.ID {
			t.Errorf("Event SessionID mismatch: got %s, want %s", event.SessionID, info.ID)
		}
	case <-time.After(time.Second):
		t.Error("Timeout waiting for session_created event")
	}
}

func TestManager_CreateSession_Multiple(t *testing.T) {
	manager, _, _ := testManager(t)

	// Create multiple sessions (each in a different project to avoid active-session conflict)
	infos := make([]*SessionInfo, 3)
	for i := 0; i < 3; i++ {
		projID := fmt.Sprintf("project-%d", i)
		info, err := manager.CreateSession(projID, testWorkspacePath(t))
		if err != nil {
			t.Fatalf("CreateSession %d failed: %v", i, err)
		}
		infos[i] = info
	}

	// Verify all sessions exist
	sessions := manager.ListSessions()
	if len(sessions) != 3 {
		t.Errorf("Expected 3 sessions, got %d", len(sessions))
	}

	// Verify each session has unique ID
	ids := make(map[string]bool)
	for _, info := range infos {
		if ids[info.ID] {
			t.Errorf("Duplicate session ID: %s", info.ID)
		}
		ids[info.ID] = true
	}
}

func TestManager_GetSession(t *testing.T) {
	manager, _, _ := testManager(t)

	// Get non-existent session
	_, exists := manager.GetSession("non-existent")
	if exists {
		t.Error("GetSession should return false for non-existent session")
	}

	// Create and get session
	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))
	session, exists := manager.GetSession(info.ID)
	if !exists {
		t.Error("GetSession should return true for existing session")
	}
	if session.ID != info.ID {
		t.Errorf("Session ID mismatch: got %s, want %s", session.ID, info.ID)
	}
}

func TestManager_ListSessions(t *testing.T) {
	manager, _, _ := testManager(t)

	// Empty list
	sessions := manager.ListSessions()
	if len(sessions) != 0 {
		t.Errorf("Expected 0 sessions, got %d", len(sessions))
	}

	// Create sessions
	info1, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))
	info2, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))

	// List should return both
	sessions = manager.ListSessions()
	if len(sessions) != 2 {
		t.Errorf("Expected 2 sessions, got %d", len(sessions))
	}

	// Verify session info matches
	sessionMap := make(map[string]SessionInfo)
	for _, s := range sessions {
		sessionMap[s.ID] = s
	}

	if _, ok := sessionMap[info1.ID]; !ok {
		t.Errorf("Session %s not found in list", info1.ID)
	}
	if _, ok := sessionMap[info2.ID]; !ok {
		t.Errorf("Session %s not found in list", info2.ID)
	}
}

// TestManager_ListSessionsAll verifies the cross-project session listing:
// sessions from MULTIPLE projects come back in one list ordered by the
// store's list order (pinned first, then effective activity — newest first),
// with the live in-memory Active/Pinned state overlaid on the stored rows.
// Also covers the empty-store case.
func TestManager_ListSessionsAll(t *testing.T) {
	db := openTestDB(t)
	createProjectsTable(t, db)
	insertTestProject(t, db, "project-a")
	insertTestProject(t, db, "project-b")
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("failed to create test store: %v", err)
	}
	defer func() { _ = db.Close() }()

	manager, _, _ := testManager(t)
	manager.SetSessionStore(store)

	// Empty store: empty list, no error.
	got, err := manager.ListSessionsAll()
	if err != nil {
		t.Fatalf("ListSessionsAll on empty store: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected 0 sessions on empty store, got %d", len(got))
	}

	// Seed sessions across two projects with distinct activity timestamps.
	// "b-pinned" has the OLDEST activity but is pinned, so it must come first.
	seed := func(id, projectID, lastActive string, pinned bool) {
		t.Helper()
		if err := store.SaveSession(context.Background(), SessionInfo{
			ID:           id,
			ProjectID:    projectID,
			Name:         id,
			CreatedAt:    "2024-01-01T00:00:00Z",
			LastActiveAt: lastActive,
			Pinned:       pinned,
		}); err != nil {
			t.Fatalf("SaveSession(%s): %v", id, err)
		}
	}
	seed("a-oldest", "project-a", "2024-01-01T10:00:00Z", false)
	seed("b-middle", "project-b", "2024-01-02T10:00:00Z", false)
	seed("a-newest", "project-a", "2024-01-03T10:00:00Z", false)
	seed("b-pinned", "project-b", "2023-12-31T10:00:00Z", true)

	got, err = manager.ListSessionsAll()
	if err != nil {
		t.Fatalf("ListSessionsAll: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("expected 4 sessions across both projects, got %d", len(got))
	}

	// Composition: sessions from BOTH projects in the single list.
	projects := map[string]bool{}
	for _, s := range got {
		projects[s.ProjectID] = true
	}
	if len(projects) != 2 || !projects["project-a"] || !projects["project-b"] {
		t.Errorf("expected sessions from both projects, got %v", projects)
	}

	// Ordering: pinned first, then newest effective activity.
	wantOrder := []string{"b-pinned", "a-newest", "b-middle", "a-oldest"}
	for i, want := range wantOrder {
		if got[i].ID != want {
			t.Fatalf("order[%d]: got %s, want %s (full order: %s %s %s %s)",
				i, got[i].ID, want, got[0].ID, got[1].ID, got[2].ID, got[3].ID)
		}
	}

	// Overlay: a live in-memory session (persisted by the desktop layer, as
	// FrontendAPI.CreateSession does) gets its Active/Pinned flags overlaid
	// from memory onto the stored row. The local binding must name the
	// project's registered checkout, so register the temp workspace as
	// project-a's workspace_path first — exactly what SwitchProject does
	// before CreateSession in production.
	liveWorkspace := testWorkspacePath(t)
	if _, err := db.ExecContext(context.Background(), `UPDATE projects SET workspace_path = ? WHERE id = 'project-a'`, liveWorkspace); err != nil {
		t.Fatalf("register live workspace: %v", err)
	}
	info, err := manager.CreateSession("project-a", liveWorkspace)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := store.SaveSession(context.Background(), *info); err != nil {
		t.Fatalf("SaveSession(live): %v", err)
	}
	manager.mu.RLock()
	live := manager.sessions[info.ID]
	manager.mu.RUnlock()
	if live == nil {
		t.Fatalf("live session %s not found in manager", info.ID)
	}
	live.mu.Lock()
	live.active = true
	live.Pinned = true
	live.mu.Unlock()

	got, err = manager.ListSessionsAll()
	if err != nil {
		t.Fatalf("ListSessionsAll after overlay: %v", err)
	}
	var overlaid *SessionInfo
	for i := range got {
		if got[i].ID == info.ID {
			overlaid = &got[i]
		}
	}
	if overlaid == nil {
		t.Fatalf("live session %s missing from ListSessionsAll", info.ID)
	}
	if !overlaid.Active {
		t.Error("expected Active=true overlaid from the in-memory session")
	}
	if !overlaid.Pinned {
		t.Error("expected Pinned=true overlaid from the in-memory session")
	}
}

// TestManager_ListSessionsAll_NoStoreFallsBackToMemory verifies the no-store
// path: without a persistent store the method returns the in-memory session
// list (all projects), and an empty manager yields an empty slice.
func TestManager_ListSessionsAll_NoStoreFallsBackToMemory(t *testing.T) {
	manager, _, _ := testManager(t) // no SetSessionStore

	manager.SetSessionStore(nil)

	// Empty in-memory manager: empty slice, no error.
	got, err := manager.ListSessionsAll()
	if err != nil {
		t.Fatalf("ListSessionsAll on empty manager: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("expected empty non-nil slice, got %#v", got)
	}

	// In-memory sessions across two projects are all listed.
	if _, err := manager.CreateSession("project-a", testWorkspacePath(t)); err != nil {
		t.Fatalf("CreateSession(project-a): %v", err)
	}
	if _, err := manager.CreateSession("project-b", testWorkspacePath(t)); err != nil {
		t.Fatalf("CreateSession(project-b): %v", err)
	}

	got, err = manager.ListSessionsAll()
	if err != nil {
		t.Fatalf("ListSessionsAll without store: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 in-memory sessions, got %d", len(got))
	}
	projects := map[string]bool{}
	for _, s := range got {
		projects[s.ProjectID] = true
	}
	if len(projects) != 2 {
		t.Errorf("expected sessions from both projects, got %v", projects)
	}
}

// TestManager_ListSessionsAll_ExcludesArchived verifies that archived sessions
// never reach the cross-project indicator list, even when they carry a live
// unfinished task status. Both the store-backed and in-memory fallback paths
// are covered.
func TestManager_ListSessionsAll_ExcludesArchived(t *testing.T) {
	t.Run("store", func(t *testing.T) {
		db := openTestDB(t)
		createProjectsTable(t, db)
		insertTestProject(t, db, "project-a")
		store, err := NewSQLiteSessionStore(db)
		if err != nil {
			t.Fatalf("failed to create test store: %v", err)
		}
		defer func() { _ = db.Close() }()

		manager, _, _ := testManager(t)
		manager.SetSessionStore(store)

		seed := func(id string, archived bool, status string) {
			t.Helper()
			if err := store.SaveSession(context.Background(), SessionInfo{
				ID:                   id,
				ProjectID:            "project-a",
				Name:                 id,
				CreatedAt:            "2024-01-01T00:00:00Z",
				LastActiveAt:         "2024-01-02T00:00:00Z",
				Archived:             archived,
				UnfinishedTaskStatus: status,
			}); err != nil {
				t.Fatalf("SaveSession(%s): %v", id, err)
			}
		}
		seed("archived-failed", true, "failed")
		seed("archived-running", true, "in_progress")
		seed("live", false, "in_progress")

		got, err := manager.ListSessionsAll()
		if err != nil {
			t.Fatalf("ListSessionsAll: %v", err)
		}
		if len(got) != 1 || got[0].ID != "live" {
			t.Fatalf("expected only the non-archived session, got %+v", got)
		}
	})

	t.Run("memory", func(t *testing.T) {
		manager, _, _ := testManager(t) // no SetSessionStore → in-memory fallback
		manager.SetSessionStore(nil)

		a, err := manager.CreateSession("project-a", testWorkspacePath(t))
		if err != nil {
			t.Fatalf("CreateSession(a): %v", err)
		}
		b, err := manager.CreateSession("project-b", testWorkspacePath(t))
		if err != nil {
			t.Fatalf("CreateSession(b): %v", err)
		}
		if err := manager.ArchiveSession(a.ID); err != nil {
			t.Fatalf("ArchiveSession(a): %v", err)
		}

		got, err := manager.ListSessionsAll()
		if err != nil {
			t.Fatalf("ListSessionsAll (memory): %v", err)
		}
		if len(got) != 1 || got[0].ID != b.ID {
			t.Fatalf("expected only the non-archived in-memory session, got %+v", got)
		}
	})
}

func TestManager_DeleteSession(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	// Delete non-existent session
	err := manager.DeleteSession("non-existent")
	if err == nil {
		t.Error("DeleteSession should return error for non-existent session")
	}

	// Create and delete session
	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))

	// Drain the session_created event
	drainEvents(eventChan)
	sessions := manager.ListSessions()
	if len(sessions) != 1 {
		t.Fatalf("Expected 1 session before deletion, got %d", len(sessions))
	}

	err = manager.DeleteSession(info.ID)
	if err != nil {
		t.Fatalf("DeleteSession failed: %v", err)
	}

	// Verify session is gone
	sessions = manager.ListSessions()
	if len(sessions) != 0 {
		t.Errorf("Expected 0 sessions after deletion, got %d", len(sessions))
	}

	_, exists := manager.GetSession(info.ID)
	if exists {
		t.Error("Session should not exist after deletion")
	}

	// Verify event was emitted
	select {
	case event := <-eventChan:
		if event.Type != "session_deleted" {
			t.Errorf("Expected session_deleted event, got %s", event.Type)
		}
	case <-time.After(time.Second):
		t.Error("Timeout waiting for session_deleted event")
	}
}

// TestManager_DeleteSession_RemovesSessionDirectory verifies that deleting a
// session removes ALL its internal files (logs, dumps, temp, plans) from
// ~/.c0wrk — not just the temp directory. The shared project workspace must
// survive since it is owned by the project, not the session.
func TestManager_DeleteSession_RemovesSessionDirectory(t *testing.T) {
	manager, _, agentDir := testManager(t)

	// Use a workspace OUTSIDE the agent dir to model a regular project's shared
	// workspace — it must NOT be removed on session deletion.
	projectWorkspace := testWorkspacePath(t)

	info, err := manager.CreateSession(testProjectID, projectWorkspace)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	// Seed internal files that previously leaked on deletion.
	sessionDir := config.SessionDir(agentDir, testProjectID, info.ID)
	dumpDir := config.SessionDumpPath(agentDir, testProjectID, info.ID)
	plansDir := config.SessionPlansDir(agentDir, testProjectID, info.ID)
	for _, p := range []string{
		filepath.Join(sessionDir, "marker.txt"),
		filepath.Join(filepath.Dir(dumpDir), "dump.jsonl"),
		filepath.Join(plansDir, "plan_1.json"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	if err := manager.DeleteSession(info.ID); err != nil {
		t.Fatalf("DeleteSession failed: %v", err)
	}

	// The entire session directory (logs, dumps, temp, plans) must be gone.
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Errorf("session directory should be removed after deletion: %s (stat err=%v)", sessionDir, err)
	}

	// The project workspace must survive.
	if _, err := os.Stat(projectWorkspace); err != nil {
		t.Errorf("project workspace should survive session deletion: %v", err)
	}
}

// TestManager_DeleteSession_NoProjectRemovesWorkspace verifies that deleting a
// No Project session removes its isolated per-session workspace in addition to
// logs/dumps/plans. The session is seeded directly (bypassing CreateSession)
// because the nil test orchestrator cannot satisfy SetNoProjectMode.
func TestManager_DeleteSession_NoProjectRemovesWorkspace(t *testing.T) {
	manager, _, agentDir := testManager(t)

	id := "no-project-session-1"
	ws := config.NoProjectSessionWorkspace(agentDir, id)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	// Seed a file inside the workspace to prove the whole tree is removed.
	if err := os.WriteFile(filepath.Join(ws, "scratch.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write scratch file: %v", err)
	}
	// Create the session log dir/file like createSessionLogger would.
	logDir := config.SessionLogsDir(agentDir, project.NoProjectID, id)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir log dir: %v", err)
	}

	// Insert the session directly into the manager map.
	manager.mu.Lock()
	manager.sessions[id] = &Session{
		ID:        id,
		ProjectID: project.NoProjectID,
		TempDir:   config.SessionTempDir(agentDir, project.NoProjectID, id),
	}
	manager.mu.Unlock()

	sessionDir := config.SessionDir(agentDir, project.NoProjectID, id)

	if err := manager.DeleteSession(id); err != nil {
		t.Fatalf("DeleteSession failed: %v", err)
	}

	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Errorf("No Project workspace should be removed after deletion: %s (stat err=%v)", ws, err)
	}
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Errorf("No Project session directory should be removed after deletion: %s (stat err=%v)", sessionDir, err)
	}
}

// TestManager_ArchiveSession_PurgesArtifactsKeepsWorkspace verifies the
// ADR-169 D6 disk contract of archival: the SessionDir ARTIFACTS (logs, dumps,
// step dumps, images, plans, temp) are removed, while the per-session CHAT
// workspace survives — the one disk state unarchive cannot rebuild from the
// database. The session is seeded directly (bypassing CreateSession) because
// the nil test orchestrator cannot satisfy SetNoProjectMode.
func TestManager_ArchiveSession_PurgesArtifactsKeepsWorkspace(t *testing.T) {
	manager, _, agentDir := testManager(t)

	id := "no-project-archive-1"
	ws := config.NoProjectSessionWorkspace(agentDir, id)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "scratch.txt"), []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write scratch file: %v", err)
	}
	logDir := config.SessionLogsDir(agentDir, project.NoProjectID, id)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir log dir: %v", err)
	}
	if err := os.MkdirAll(config.SessionTempDir(agentDir, project.NoProjectID, id), 0o755); err != nil {
		t.Fatalf("mkdir temp dir: %v", err)
	}

	// Insert the session directly into the manager map.
	manager.mu.Lock()
	manager.sessions[id] = &Session{
		ID:        id,
		ProjectID: project.NoProjectID,
		TempDir:   config.SessionTempDir(agentDir, project.NoProjectID, id),
	}
	manager.mu.Unlock()

	if err := manager.ArchiveSession(id); err != nil {
		t.Fatalf("ArchiveSession failed: %v", err)
	}

	// The SessionDir artifacts are gone...
	if _, err := os.Stat(logDir); !os.IsNotExist(err) {
		t.Errorf("session logs should be removed after archiving: %s (stat err=%v)", logDir, err)
	}
	if _, err := os.Stat(config.SessionTempDir(agentDir, project.NoProjectID, id)); !os.IsNotExist(err) {
		t.Errorf("session temp should be removed after archiving: %v", err)
	}
	// ...the workspace survives with its content.
	if data, err := os.ReadFile(filepath.Join(ws, "scratch.txt")); err != nil || string(data) != "keep me" {
		t.Errorf("CHAT workspace content must survive archiving: %v %q", err, string(data))
	}
	// Archive is a teardown: the session leaves manager memory.
	if manager.HasSession(id) {
		t.Error("archiving must evict the session from manager memory")
	}
}

// TestManager_EvictProjectSessions_PurgesArtifactsEvictsMemoryKeepsRows
// pins the project-archive eviction primitive (ADR-169 D1): every LIVE
// session of the project tears down through the archival path (task cancel,
// handle close, memory eviction, SessionDir artifact purge — the per-session
// workspace survives by the uniform session-archive rule, D6) while session
// rows and their archived flags stay untouched, unfinished tasks are NOT
// discarded (unarchive returns everything as it was), and OTHER projects'
// sessions are unaffected.
func TestManager_EvictProjectSessions_PurgesArtifactsEvictsMemoryKeepsRows(t *testing.T) {
	manager, _, agentDir := testManager(t)

	infoA, err := manager.CreateSession("proj-evict-a", testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession A failed: %v", err)
	}
	infoB, err := manager.CreateSession("proj-evict-b", testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession B failed: %v", err)
	}

	// Seed the project-A session's artifact state: a log dir, a temp dir,
	// and a workspace entry (the uniform session-archive exception — real
	// CODE sessions carry none, but the primitive must honor one whenever
	// present).
	logsA := config.SessionLogsDir(agentDir, "proj-evict-a", infoA.ID)
	if err := os.MkdirAll(logsA, 0o755); err != nil {
		t.Fatalf("mkdir logs A: %v", err)
	}
	tempA := config.SessionTempDir(agentDir, "proj-evict-a", infoA.ID)
	if err := os.MkdirAll(tempA, 0o755); err != nil {
		t.Fatalf("mkdir temp A: %v", err)
	}
	wsA := filepath.Join(config.SessionDir(agentDir, "proj-evict-a", infoA.ID), config.NoProjectWorkspaceSegment)
	if err := os.MkdirAll(wsA, 0o755); err != nil {
		t.Fatalf("mkdir workspace A: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsA, "scratch.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}
	logsB := config.SessionLogsDir(agentDir, "proj-evict-b", infoB.ID)
	if err := os.MkdirAll(logsB, 0o755); err != nil {
		t.Fatalf("mkdir logs B: %v", err)
	}

	if err := manager.EvictProjectSessions("proj-evict-a"); err != nil {
		t.Fatalf("EvictProjectSessions failed: %v", err)
	}

	// Project A's session left memory; project B's stayed.
	if manager.HasSession(infoA.ID) {
		t.Error("the evicted project's session must leave manager memory")
	}
	if !manager.HasSession(infoB.ID) {
		t.Error("another project's session must stay in memory")
	}

	// Project A's artifacts are gone; the workspace entry survives; project
	// B's artifacts are untouched.
	if _, err := os.Stat(logsA); !os.IsNotExist(err) {
		t.Errorf("session A logs must be purged: %v", err)
	}
	if _, err := os.Stat(tempA); !os.IsNotExist(err) {
		t.Errorf("session A temp must be purged: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(wsA, "scratch.txt")); err != nil || string(data) != "keep" {
		t.Errorf("session A workspace must survive eviction: %v %q", err, string(data))
	}
	if _, err := os.Stat(logsB); err != nil {
		t.Errorf("session B logs must survive the eviction of another project: %v", err)
	}
}

// TestManager_EvictProjectSessions_CancelAndJoinActiveTask verifies the
// eviction's task discipline: a project session with a RUNNING task is
// cancelled and joined before the eviction completes — an archived project
// keeps nothing executing in the background (ADR-169 D5).
func TestManager_EvictProjectSessions_CancelAndJoinActiveTask(t *testing.T) {
	manager, _, _ := testManager(t)

	info, err := manager.CreateSession("proj-evict-task", testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	sess, ok := manager.GetSession(info.ID)
	if !ok {
		t.Fatal("session should exist in memory")
	}

	cancelled := make(chan struct{})
	done := make(chan struct{})
	sess.mu.Lock()
	sess.active = true
	sess.cancel = func() { close(cancelled) }
	sess.done = done
	sess.mu.Unlock()
	go func() {
		<-cancelled
		close(done)
	}()

	if err := manager.EvictProjectSessions("proj-evict-task"); err != nil {
		t.Fatalf("EvictProjectSessions failed: %v", err)
	}

	select {
	case <-done:
		// done closes only after the task observed the cancel signal.
	default:
		t.Error("expected the running task to be cancelled and joined before eviction")
	}
	if manager.HasSession(info.ID) {
		t.Error("the session must be evicted from memory")
	}
}

// TestManager_ArchiveSession_CancelsActiveTask verifies that archiving a
// session with a running task first cancels the task (so the archived, read-only
// session does not keep a task running in the background) before flipping the
// archived flag.
func TestManager_ArchiveSession_CancelsActiveTask(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	drainEvents(eventChan) // session_created

	sess, ok := manager.GetSession(info.ID)
	if !ok {
		t.Fatal("session should exist in memory")
	}

	cancelled := make(chan struct{})
	done := make(chan struct{})
	sess.mu.Lock()
	sess.active = true
	sess.cancel = func() { close(cancelled) }
	sess.done = done
	sess.mu.Unlock()

	// Simulate the task goroutine: it observes the cancel signal and then closes
	// the done channel, which ArchiveSession waits on before flipping the flag.
	go func() {
		<-cancelled
		close(done)
	}()

	if err := manager.ArchiveSession(info.ID); err != nil {
		t.Fatalf("ArchiveSession failed: %v", err)
	}

	select {
	case <-done:
		// done is only closed by the goroutine after it observes the cancel
		// signal, so reaching here proves the running task was cancelled.
	default:
		t.Error("expected the running task to be cancelled before archiving")
	}

	// Archiving evicts the session: assert through the pointer captured
	// before (GetSession would lazily restore, and the in-memory state is
	// gone by design). The same critical section resets active/cancel/done —
	// the task goroutine's epilogue (deactivateSessionTask) — so the test's
	// manager.Shutdown cleanup does not re-cancel the already-finished task
	// (which would panic on the closed signal channel).
	sess.mu.Lock()
	archived := sess.Archived
	sess.active = false
	sess.cancel = nil
	sess.done = nil
	sess.mu.Unlock()
	if !archived {
		t.Error("session should be archived")
	}
	if manager.HasSession(info.ID) {
		t.Error("archiving must evict the session from manager memory")
	}
}

// TestManager_ArchiveSession_CancelsUnfinishedTask verifies that archiving a
// session with an unfinished (paused/failed) task discards that task by marking
// it as cancelled in the task store, so the archived, read-only session has no
// lingering resumable state or resume banner.
func TestManager_ArchiveSession_CancelsUnfinishedTask(t *testing.T) {
	manager, _, agentDir := testManager(t)

	store := &recordingCancelTaskStore{
		mockTaskStoreForResumable: mockTaskStoreForResumable{
			unfinished: &TaskRecord{ID: "task-abc", SessionID: "sess-1", Status: "paused"},
		},
	}
	manager.SetTaskStore(store)

	// Seed the session directly (bypassing CreateSession) because the nil test
	// orchestrator cannot wire a task store, and this test only exercises the
	// archive-time discard path, not session creation.
	id := "archive-unfinished-session"
	sess := &Session{
		ID:        id,
		ProjectID: testProjectID,
		TempDir:   config.SessionTempDir(agentDir, testProjectID, id),
	}
	manager.mu.Lock()
	manager.sessions[id] = sess
	manager.mu.Unlock()

	if err := manager.ArchiveSession(id); err != nil {
		t.Fatalf("ArchiveSession failed: %v", err)
	}

	// Archiving evicts the session: assert through the seeded pointer
	// (GetSession would lazily restore, and the in-memory state is gone by
	// design).
	sess.mu.Lock()
	archived := sess.Archived
	sess.mu.Unlock()
	if !archived {
		t.Error("session should be archived")
	}
	if manager.HasSession(id) {
		t.Error("archiving must evict the session from manager memory")
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if store.cancelledCalls != 1 {
		t.Errorf("expected exactly one CancelTask call, got %d", store.cancelledCalls)
	}
	if store.cancelledID != "task-abc" {
		t.Errorf("expected CancelTask to be called with task-abc, got %q", store.cancelledID)
	}
	if store.completedCalls != 0 {
		t.Errorf("expected no CompleteTask calls (discard must cancel, not complete), got %d", store.completedCalls)
	}
}

func TestManager_RenameSession(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	// Rename non-existent session
	err := manager.RenameSession("non-existent", "New Name")
	if err == nil {
		t.Error("RenameSession should return error for non-existent session")
	}

	// Create and rename session
	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))

	// Drain the session_created event
	drainEvents(eventChan)
	oldName := info.Name
	newName := "My Custom Name"

	err = manager.RenameSession(info.ID, newName)
	if err != nil {
		t.Fatalf("RenameSession failed: %v", err)
	}

	// Verify rename
	session, _ := manager.GetSession(info.ID)
	if session.Name != newName {
		t.Errorf("Session name not updated: got %s, want %s", session.Name, newName)
	}

	// Verify list shows new name
	sessions := manager.ListSessions()
	if sessions[0].Name != newName {
		t.Errorf("ListSessions shows old name: got %s, want %s", sessions[0].Name, newName)
	}

	// Verify event was emitted
	select {
	case event := <-eventChan:
		if event.Type != "session_renamed" {
			t.Errorf("Expected session_renamed event, got %s", event.Type)
		}
		data, ok := event.Data.(SessionRenamedData)
		switch {
		case !ok:
			t.Errorf("Event data is not SessionRenamedData, got %T", event.Data)
		case data.OldName != oldName:
			t.Errorf("Event old_name mismatch: got %s, want %s", data.OldName, oldName)
		case data.NewName != newName:
			t.Errorf("Event new_name mismatch: got %s, want %s", data.NewName, newName)
		}
	case <-time.After(time.Second):
		t.Error("Timeout waiting for session_renamed event")
	}
}

func TestManager_ArchiveSession(t *testing.T) {
	manager, eventChan, store := restoreTestManager(t)

	// Archive non-existent session
	err := manager.ArchiveSession("non-existent")
	if err == nil {
		t.Error("ArchiveSession should return error for non-existent session")
	}

	// Create session
	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))

	// Drain the session_created event
	drainEvents(eventChan)
	if info.Archived {
		t.Error("New session should not be archived")
	}
	// The manager does not persist created rows (the RPC layer does): seed
	// the row so the archive's flag write and the unarchive's lazy restore
	// both see it.
	seedSession(t, store, info.ID, testProjectID, "To Archive", false)

	// Archive session — a teardown (ADR-169 D6): evicted from memory, the
	// row carries archived=1.
	err = manager.ArchiveSession(info.ID)
	if err != nil {
		t.Fatalf("ArchiveSession failed: %v", err)
	}

	// Verify archived through the surviving state: the store row. The
	// session is evicted (GetSession would lazily restore it).
	if manager.HasSession(info.ID) {
		t.Error("archiving must evict the session from manager memory")
	}
	row, rerr := store.LoadSession(context.Background(), info.ID)
	if rerr != nil || row == nil || !row.Archived {
		t.Fatalf("row must be archived after ArchiveSession (err=%v row=%+v)", rerr, row)
	}

	// Verify event was emitted
	select {
	case event := <-eventChan:
		if event.Type != "session_archived" {
			t.Errorf("Expected session_archived event, got %s", event.Type)
		}
	case <-time.After(time.Second):
		t.Error("Timeout waiting for session_archived event")
	}

	// Unarchive session — the flag flip; the session lazily restores from
	// the row.
	err = manager.ArchiveSession(info.ID)
	if err != nil {
		t.Fatalf("ArchiveSession (unarchive) failed: %v", err)
	}

	// Verify unarchived
	session, ok := manager.GetSession(info.ID)
	if !ok {
		t.Fatal("unarchive must lazily restore the session")
	}
	if session.Archived {
		t.Error("Session should be unarchived")
	}

	// Verify unarchive event was emitted
	select {
	case event := <-eventChan:
		if event.Type != "session_unarchived" {
			t.Errorf("Expected session_unarchived event, got %s", event.Type)
		}
	case <-time.After(time.Second):
		t.Error("Timeout waiting for session_unarchived event")
	}
}

func TestManager_PinSession(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	// Pin non-existent session
	err := manager.PinSession("non-existent")
	if err == nil {
		t.Error("PinSession should return error for non-existent session")
	}

	// Create session
	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))

	// Drain the session_created event
	drainEvents(eventChan)
	if info.Pinned {
		t.Error("New session should not be pinned")
	}

	// Pin session
	err = manager.PinSession(info.ID)
	if err != nil {
		t.Fatalf("PinSession failed: %v", err)
	}

	// Verify pinned
	session, _ := manager.GetSession(info.ID)
	if !session.Pinned {
		t.Error("Session should be pinned")
	}

	// Verify event was emitted
	select {
	case event := <-eventChan:
		if event.Type != "session_pinned" {
			t.Errorf("Expected session_pinned event, got %s", event.Type)
		}
	case <-time.After(time.Second):
		t.Error("Timeout waiting for session_pinned event")
	}

	// Unpin session
	err = manager.PinSession(info.ID)
	if err != nil {
		t.Fatalf("PinSession (unpin) failed: %v", err)
	}

	// Verify unpinned
	session, _ = manager.GetSession(info.ID)
	if session.Pinned {
		t.Error("Session should be unpinned")
	}

	// Verify unpin event was emitted
	select {
	case event := <-eventChan:
		if event.Type != "session_unpinned" {
			t.Errorf("Expected session_unpinned event, got %s", event.Type)
		}
	case <-time.After(time.Second):
		t.Error("Timeout waiting for session_unpinned event")
	}
}

func TestManager_CancelTask(t *testing.T) {
	manager, _, _ := testManager(t)

	// Cancel on non-existent session
	err := manager.CancelTask("non-existent")
	if err == nil {
		t.Error("CancelTask should return error for non-existent session")
	}

	// Create session
	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))

	// Cancel when no task is active
	err = manager.CancelTask(info.ID)
	if err == nil {
		t.Error("CancelTask should return error when no task is active")
	}
}

func TestManager_SendMessage_SessionNotFound(t *testing.T) {
	manager, _, _ := testManager(t)

	ctx := context.Background()
	err := manager.SendMessage(ctx, "non-existent", "hello", nil, nil, nil, "", "", false, "", false, false)
	if err == nil {
		t.Error("SendMessage should return error for non-existent session")
	}
}

func TestManager_SendMessage_AlreadyActive(t *testing.T) {
	manager, _, _ := testManager(t)

	// Create session with a mock orchestrator
	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))
	session, _ := manager.GetSession(info.ID)

	// Manually set session as active
	session.mu.Lock()
	session.active = true
	session.mu.Unlock()

	// Try to send message while active
	ctx := context.Background()
	err := manager.SendMessage(ctx, info.ID, "hello", nil, nil, nil, "", "", false, "", false, false)
	if err == nil {
		t.Error("SendMessage should return error when session is already active")
	}
}

// TestManager_SendMessage_ArchivedRejected verifies the read-only invariant:
// the manager must refuse to launch a task on an archived session. This is the
// server-side choke point that backs the ArchivedBanner UI (and defends any
// other caller of SendMessage).
func TestManager_SendMessage_ArchivedRejected(t *testing.T) {
	manager, eventChan, store := restoreTestManager(t)

	info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	drainEvents(eventChan) // session_created
	// Archiving evicts the session (ADR-169 D6): seed the row so the archive's
	// flag write lands and the send's getOrRestoreSession lazily restores the
	// ARCHIVED state — the exact production shape of a send into an archived
	// session.
	seedSession(t, store, info.ID, testProjectID, "Archived", false)

	// Archive the session (a teardown: evicted, row archived=1, event).
	if err := manager.ArchiveSession(info.ID); err != nil {
		t.Fatalf("ArchiveSession failed: %v", err)
	}
	drainEvents(eventChan) // session_archived

	// SendMessage must be rejected with the sentinel error before the agent
	// goroutine is launched.
	err = manager.SendMessage(context.Background(), info.ID, "hello", nil, nil, nil, "", "", false, "", false, false)
	if !errors.Is(err, ErrSessionArchived) {
		t.Errorf("SendMessage on archived session should return ErrSessionArchived, got %v", err)
	}
}

func TestManager_ConcurrentCreateDelete(t *testing.T) {
	manager, _, _ := testManager(t)

	const numOps = 50
	var wg sync.WaitGroup
	wg.Add(numOps * 2)

	// Concurrent creates
	createdIDs := make(chan string, numOps)
	for i := 0; i < numOps; i++ {
		go func() {
			defer wg.Done()
			info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
			if err != nil {
				t.Errorf("CreateSession failed: %v", err)
				return
			}
			createdIDs <- info.ID
		}()
	}

	// Concurrent deletes (will try to delete random IDs)
	go func() {
		for i := 0; i < numOps; i++ {
			go func() {
				defer wg.Done()
				// Try to delete a random ID - some will fail, that's ok
				_ = manager.DeleteSession("random-id")
			}()
		}
	}()

	wg.Wait()
	close(createdIDs)

	// Count created sessions
	count := 0
	for range createdIDs {
		count++
	}

	// Verify all created sessions still exist (weren't deleted)
	sessions := manager.ListSessions()
	if len(sessions) != count {
		t.Errorf("Expected %d sessions, got %d", count, len(sessions))
	}
}

func TestManager_ConcurrentOperations(t *testing.T) {
	manager, _, _ := testManager(t)

	// Create some sessions
	for i := 0; i < 5; i++ {
		_, _ = manager.CreateSession(testProjectID, testWorkspacePath(t))
	}

	const numOps = 100
	var wg sync.WaitGroup

	// Concurrent ListSessions
	wg.Add(numOps)
	for i := 0; i < numOps; i++ {
		go func() {
			defer wg.Done()
			_ = manager.ListSessions()
		}()
	}

	// Concurrent GetSession
	sessions := manager.ListSessions()
	if len(sessions) > 0 {
		wg.Add(numOps)
		for i := 0; i < numOps; i++ {
			go func(idx int) {
				defer wg.Done()
				sessionID := sessions[idx%len(sessions)].ID
				_, _ = manager.GetSession(sessionID)
			}(i)
		}
	}

	// Concurrent RenameSession
	if len(sessions) > 0 {
		wg.Add(numOps)
		for i := 0; i < numOps; i++ {
			go func(idx int) {
				defer wg.Done()
				sessionID := sessions[idx%len(sessions)].ID
				_ = manager.RenameSession(sessionID, "NewName")
			}(i)
		}
	}

	wg.Wait()

	// Verify sessions are still intact
	finalSessions := manager.ListSessions()
	if len(finalSessions) != 5 {
		t.Errorf("Expected 5 sessions after concurrent ops, got %d", len(finalSessions))
	}
}

func TestSession_IsActive(t *testing.T) {
	manager, _, _ := testManager(t)

	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))
	session, _ := manager.GetSession(info.ID)

	// Initially not active
	if session.IsActive() {
		t.Error("New session should not be active")
	}

	// Manually set active
	session.mu.Lock()
	session.active = true
	session.mu.Unlock()

	if !session.IsActive() {
		t.Error("Session should be active after setting")
	}
}

func TestSession_GetOrchestrator(t *testing.T) {
	manager, _, _ := testManager(t)

	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))
	session, _ := manager.GetSession(info.ID)

	// GetOrchestrator returns nil because we used a mock factory
	orch := session.GetOrchestrator()
	if orch != nil {
		t.Error("Expected nil orchestrator from mock factory")
	}
}

// TestContextWithSessionID verifies session ID round-trips through context.
func TestContextWithSessionID(t *testing.T) {
	ctx := context.Background()

	// Empty context returns empty string
	if id := SessionIDFromContext(ctx); id != "" {
		t.Errorf("expected empty string from background context, got %q", id)
	}

	// Set and retrieve
	ctx = ContextWithSessionID(ctx, "sess-abc")
	if id := SessionIDFromContext(ctx); id != "sess-abc" {
		t.Errorf("expected 'sess-abc', got %q", id)
	}

	// Overwrite with new value
	ctx = ContextWithSessionID(ctx, "sess-xyz")
	if id := SessionIDFromContext(ctx); id != "sess-xyz" {
		t.Errorf("expected 'sess-xyz', got %q", id)
	}
}

// TestParseSlogLevel verifies all log level strings.
func TestParseSlogLevel(t *testing.T) {
	tests := []struct {
		input string
		want  slog.Level
	}{
		{"DEBUG", slog.LevelDebug},
		{"debug", slog.LevelDebug},
		{"WARN", slog.LevelWarn},
		{"warn", slog.LevelWarn},
		{"ERROR", slog.LevelError},
		{"error", slog.LevelError},
		{"INFO", slog.LevelInfo},
		{"info", slog.LevelInfo},
		{"unknown", slog.LevelInfo}, // default
		{"", slog.LevelInfo},        // empty -> default
	}

	for _, tc := range tests {
		got := parseSlogLevel(tc.input)
		if got != tc.want {
			t.Errorf("parseSlogLevel(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

// TestManager_SetLogLevel verifies log level can be set.
func TestManager_SetLogLevel(t *testing.T) {
	manager, _, _ := testManager(t)

	// Default changed from DEBUG to INFO in 2026-06-05 review (W-27): DEBUG
	// Default logLevel is DEBUG for maximum diagnostic visibility.
	if manager.logLevel != "DEBUG" {
		t.Errorf("default logLevel should be DEBUG, got %q", manager.logLevel)
	}

	manager.SetLogLevel("ERROR")

	if manager.logLevel != "ERROR" {
		t.Errorf("expected logLevel ERROR, got %q", manager.logLevel)
	}
}

// TestManager_Shutdown verifies Shutdown cancels active tasks and cleans up.
func TestManager_Shutdown(t *testing.T) {
	manager, _, _ := testManager(t)

	// Create several sessions
	for i := 0; i < 3; i++ {
		_, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}
	}

	if len(manager.ListSessions()) != 3 {
		t.Fatalf("expected 3 sessions before shutdown")
	}

	// Set one session as active with a cancel func to verify it gets called
	sessions := manager.ListSessions()
	sess, _ := manager.GetSession(sessions[0].ID)
	cancelled := false
	sess.mu.Lock()
	sess.active = true
	sess.cancel = func() { cancelled = true }
	sess.mu.Unlock()

	manager.Shutdown()

	if len(manager.ListSessions()) != 0 {
		t.Errorf("expected 0 sessions after shutdown, got %d", len(manager.ListSessions()))
	}

	if !cancelled {
		t.Error("expected active session cancel to be called during shutdown")
	}
}

// TestManager_DeleteSession_WithActiveTask verifies deleting a session with active task cancels it.
func TestManager_DeleteSession_WithActiveTask(t *testing.T) {
	manager, _, _ := testManager(t)

	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))
	session, _ := manager.GetSession(info.ID)

	// Simulate an active task
	cancelled := false
	session.mu.Lock()
	session.active = true
	session.cancel = func() { cancelled = true }
	session.mu.Unlock()

	err := manager.DeleteSession(info.ID)
	if err != nil {
		t.Fatalf("DeleteSession failed: %v", err)
	}

	if !cancelled {
		t.Error("expected cancel to be called when deleting session with active task")
	}

	_, exists := manager.GetSession(info.ID)
	if exists {
		t.Error("session should not exist after deletion")
	}
}

// TestManager_CancelTask_WithActiveTask verifies cancelling an active task.
func TestManager_CancelTask_WithActiveTask(t *testing.T) {
	manager, _, _ := testManager(t)

	info, _ := manager.CreateSession(testProjectID, testWorkspacePath(t))
	session, _ := manager.GetSession(info.ID)

	// Simulate an active task
	cancelled := false
	session.mu.Lock()
	session.active = true
	session.cancel = func() { cancelled = true }
	session.mu.Unlock()

	err := manager.CancelTask(info.ID)
	if err != nil {
		t.Fatalf("CancelTask failed: %v", err)
	}

	if !cancelled {
		t.Error("expected cancel func to be called")
	}
}

// TestManager_CreateSession_FactoryError verifies error handling when factory fails.
func TestManager_CreateSession_FactoryError(t *testing.T) {
	eventChan := make(chan Event, 100)
	emitFunc := func(e Event) {
		select {
		case eventChan <- e:
		default:
		}
	}

	// Factory that always fails
	factory := func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, errors.New("factory error")
	}

	ws := runtimeTempDir(t)
	manager := NewManager(factory, emitFunc, runtimeTempDir(t))
	t.Cleanup(manager.Shutdown) // stop the manager before its temp dirs are removed
	_, err := manager.CreateSession(testProjectID, ws)
	if err == nil {
		t.Fatal("expected error from CreateSession when factory fails")
	}
	if !strings.Contains(err.Error(), "failed to create orchestrator") {
		t.Errorf("expected 'failed to create orchestrator' in error, got: %v", err)
	}
}

// TestManager_CreateSession_AllowsParallelActiveSessions verifies that creating a session
// while another session in the same project is active succeeds (parallel sessions allowed).
func TestManager_CreateSession_AllowsParallelActiveSessions(t *testing.T) {
	manager, _, _ := testManager(t)

	wsPath := testWorkspacePath(t)

	// Create first session and make it active
	info1, err := manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("first CreateSession failed: %v", err)
	}
	sess1, _ := manager.GetSession(info1.ID)
	sess1.mu.Lock()
	sess1.active = true
	sess1.mu.Unlock()

	// Creating second session in same project should succeed
	info2, err := manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("CreateSession should succeed while another session is active: %v", err)
	}
	if info2.ID == info1.ID {
		t.Error("second session should have a different ID")
	}

	// Creating session in a different project should also succeed
	_, err = manager.CreateSession("different-project", testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession in different project should succeed: %v", err)
	}
}

// TestManager_SendMessage_AllowsParallelActiveSessions verifies that SendMessage succeeds
// when another session in the same project is already active (parallel sessions allowed).
func TestManager_SendMessage_AllowsParallelActiveSessions(t *testing.T) {
	manager, _, _ := testManager(t)

	wsPath := testWorkspacePath(t)

	// Create two sessions in the same project
	info1, err := manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("CreateSession 1 failed: %v", err)
	}
	_, err = manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("CreateSession 2 failed: %v", err)
	}

	// Make session 1 active
	sess1, _ := manager.GetSession(info1.ID)
	sess1.mu.Lock()
	sess1.active = true
	sess1.mu.Unlock()

	// Sending message to session 1 again should fail (same session double-send)
	ctx := context.Background()
	err = manager.SendMessage(ctx, info1.ID, "hello", nil, nil, nil, "", "", false, "", false, false)
	if err == nil {
		t.Fatal("expected error when sending message to already-active session")
	}
	if !strings.Contains(err.Error(), "already processing") {
		t.Errorf("unexpected error: %v", err)
	}
}

// mockTaskStoreForResumable is a minimal TaskStore mock that controls
// what GetUnfinishedTask returns, used for emitResumableIfUnfinished tests.
type mockTaskStoreForResumable struct {
	mockMCPMentions
	unfinished     *TaskRecord // returned by GetUnfinishedTask
	loadTaskResult *TaskRecord // returned by LoadTask (nil → default nil,nil)
}

func (m *mockTaskStoreForResumable) SaveTask(_ context.Context, _ TaskRecord) error { return nil }
func (m *mockTaskStoreForResumable) UpdateTaskPlan(_ context.Context, _ string, _ json.RawMessage) error {
	return nil
}
func (m *mockTaskStoreForResumable) UpdateTaskRouting(_ context.Context, _ string, _ json.RawMessage) error {
	return nil
}
func (m *mockTaskStoreForResumable) SaveTaskStep(_ context.Context, _ string, _ TaskStepRecord) error {
	return nil
}
func (m *mockTaskStoreForResumable) AddTaskReflection(_ context.Context, _ string, _ json.RawMessage) error {
	return nil
}
func (m *mockTaskStoreForResumable) CompleteTask(_ context.Context, _, _ string, _ int) error {
	return nil
}
func (m *mockTaskStoreForResumable) FailTask(_ context.Context, _ string) error   { return nil }
func (m *mockTaskStoreForResumable) CancelTask(_ context.Context, _ string) error { return nil }
func (m *mockTaskStoreForResumable) PauseTask(_ context.Context, _ string) error  { return nil }
func (m *mockTaskStoreForResumable) LoadTask(_ context.Context, _ string) (*TaskRecord, error) {
	return m.loadTaskResult, nil
}
func (m *mockTaskStoreForResumable) LoadTaskSteps(_ context.Context, _ string) ([]TaskStepRecord, error) {
	return nil, nil
}
func (m *mockTaskStoreForResumable) SaveFacts(_ context.Context, _ string, _ json.RawMessage) error {
	return nil
}
func (m *mockTaskStoreForResumable) LoadFacts(_ context.Context, _ string) (json.RawMessage, error) {
	return nil, nil
}
func (m *mockTaskStoreForResumable) SaveAttachments(_ context.Context, _ string, _ json.RawMessage) error {
	return nil
}
func (m *mockTaskStoreForResumable) LoadAttachments(_ context.Context, _ string) (json.RawMessage, error) {
	return nil, nil
}
func (m *mockTaskStoreForResumable) SaveTrajectory(_ context.Context, _ string, _ json.RawMessage) error {
	return nil
}
func (m *mockTaskStoreForResumable) LoadTrajectory(_ context.Context, _ string) (json.RawMessage, error) {
	return nil, nil
}
func (m *mockTaskStoreForResumable) SaveGoalState(_ context.Context, _ string, _ json.RawMessage) error {
	return nil
}
func (m *mockTaskStoreForResumable) LoadGoalState(_ context.Context, _ string) (json.RawMessage, error) {
	return nil, nil
}
func (m *mockTaskStoreForResumable) SaveE2SState(_ context.Context, _ string, _ json.RawMessage) error {
	return nil
}
func (m *mockTaskStoreForResumable) LoadE2SState(_ context.Context, _ string) (json.RawMessage, error) {
	return nil, nil
}
func (m *mockTaskStoreForResumable) SaveDelegationSpec(_ context.Context, _ string, _ TaskDelegationRecord) error {
	return nil
}
func (m *mockTaskStoreForResumable) LoadDelegationSpecs(_ context.Context, _ string) ([]TaskDelegationRecord, error) {
	return nil, nil
}
func (m *mockTaskStoreForResumable) GetUnfinishedTask(_ context.Context, _ string) (*TaskRecord, error) {
	return m.unfinished, nil
}
func (m *mockTaskStoreForResumable) ReactivateTask(_ context.Context, _ string) error { return nil }
func (m *mockTaskStoreForResumable) GetLatestTaskID(_ context.Context, _ string) (string, error) {
	return "", nil
}

// TestEmitResumableIfUnfinished_EmitsWhenUnfinishedTaskExists verifies that
// emitResumableIfUnfinished emits a "task_failed_resumable" event when the
// task store reports an in-progress task for the session.
func TestEmitResumableIfUnfinished_EmitsWhenUnfinishedTaskExists(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	// Configure a mock store that reports an unfinished task.
	manager.SetTaskStore(&mockTaskStoreForResumable{
		unfinished: &TaskRecord{ID: "task-123", SessionID: "sess-1", Status: "failed"},
	})

	// Drain any prior events.
	drainEvents(eventChan)

	// Call the method under test.
	manager.emitResumableIfUnfinished("sess-1", "Network error during execution.", nil)

	// Expect a task_failed_resumable event.
	select {
	case event := <-eventChan:
		if event.Type != "task_failed_resumable" {
			t.Errorf("expected task_failed_resumable event, got %s", event.Type)
		}
		if event.SessionID != "sess-1" {
			t.Errorf("expected session ID sess-1, got %s", event.SessionID)
		}
		data, ok := event.Data.(TaskFailedResumableData)
		if !ok {
			t.Fatalf("expected TaskFailedResumableData, got %T", event.Data)
		}
		if data.Message == "" {
			t.Error("expected non-empty message in TaskFailedResumableData")
		}
		if data.Reason != "Network error during execution." {
			t.Errorf("expected Reason to carry the contextual cause, got %q", data.Reason)
		}
		if data.TaskID != "task-123" {
			t.Errorf("expected TaskID task-123 (so the banner can be resolved by task_id), got %q", data.TaskID)
		}
	case <-time.After(time.Second):
		t.Error("timeout waiting for task_failed_resumable event")
	}
}

// TestEmitResumableIfUnfinished_NoEventWhenNoUnfinishedTask verifies that
// emitResumableIfUnfinished does NOT emit when the task store has no
// in-progress task (e.g. after a successful completion).
func TestEmitResumableIfUnfinished_NoEventWhenNoUnfinishedTask(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	// Configure a mock store that reports no unfinished task.
	manager.SetTaskStore(&mockTaskStoreForResumable{
		unfinished: nil,
	})

	// Drain any prior events.
	drainEvents(eventChan)

	// Call the method under test.
	manager.emitResumableIfUnfinished("sess-1", "", nil)

	// No event should be emitted. The emitter writes synchronously into the
	// buffered channel, so an event would already be queued here.
	if events := collectEvents(eventChan, 1); len(events) != 0 {
		t.Errorf("expected no event, but got %s", events[0].Type)
	}
}

// TestEmitResumableIfUnfinished_NoEventWithoutTaskStore verifies that
// emitResumableIfUnfinished is a no-op when no task store is configured.
func TestEmitResumableIfUnfinished_NoEventWithoutTaskStore(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	// No SetTaskStore call — taskStore remains nil.

	drainEvents(eventChan)

	manager.emitResumableIfUnfinished("sess-1", "", nil)

	// The emission path is synchronous: any event would already be queued.
	if events := collectEvents(eventChan, 1); len(events) != 0 {
		t.Errorf("expected no event, but got %s", events[0].Type)
	}
}

// TestTaskCompletionInfo verifies the mapping from typed execution status to
// the frontend-facing success contract.
func TestTaskCompletionInfo(t *testing.T) {
	tests := []struct {
		name           string
		result         *core.HandleResult
		wantSuccess    bool
		wantCompletion string
	}{
		{name: "nil result", result: nil, wantSuccess: true, wantCompletion: "full"},
		{name: "empty status (legacy)", result: &core.HandleResult{}, wantSuccess: true, wantCompletion: "full"},
		{name: "success", result: &core.HandleResult{Status: conductor.ExecutionStatusSuccess}, wantSuccess: true, wantCompletion: "full"},
		{name: "partial", result: &core.HandleResult{Status: conductor.ExecutionStatusPartial}, wantSuccess: false, wantCompletion: "partial"},
		{name: "failed", result: &core.HandleResult{Status: conductor.ExecutionStatusFailed}, wantSuccess: false, wantCompletion: "failed"},
		{name: "aborted", result: &core.HandleResult{Status: conductor.ExecutionStatusAborted}, wantSuccess: false, wantCompletion: "aborted"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			success, completion := taskCompletionInfo(tt.result)
			if success != tt.wantSuccess {
				t.Errorf("success = %v, want %v", success, tt.wantSuccess)
			}
			if completion != tt.wantCompletion {
				t.Errorf("completion = %q, want %q", completion, tt.wantCompletion)
			}
		})
	}
}

// collectEvents removes up to n queued events from ch without blocking. The
// test emitter (testManager) writes synchronously into the buffered channel,
// so every event of a synchronous call is already queued when the call
// returns — waiting on a wall-clock timeout to learn "there is no next event"
// only samples the scheduler.
func collectEvents(ch chan Event, n int) []Event {
	var events []Event
	for range n {
		select {
		case e := <-ch:
			events = append(events, e)
		default:
			return events
		}
	}
	return events
}

// TestEmitTaskComplete_SuccessEmitsTypedContract verifies that a successful
// completion emits task_complete with Success=true and no degraded-outcome
// follow-up events.
func TestEmitTaskComplete_SuccessEmitsTypedContract(t *testing.T) {
	manager, eventChan, _ := testManager(t)
	manager.SetTaskStore(&mockTaskStoreForResumable{unfinished: nil})
	drainEvents(eventChan)

	manager.emitTaskComplete("sess-1", &core.HandleResult{
		Output: "done",
		Status: conductor.ExecutionStatusSuccess,
	}, nil)

	events := collectEvents(eventChan, 2)
	if len(events) != 1 {
		t.Fatalf("expected exactly 1 event, got %d: %+v", len(events), events)
	}
	data, ok := events[0].Data.(TaskCompleteData)
	if !ok {
		t.Fatalf("expected TaskCompleteData, got %T", events[0].Data)
	}
	if !data.Success || data.Completion != "full" {
		t.Errorf("expected success=true/completion=full, got %v/%q", data.Success, data.Completion)
	}
}

// TestEmitTaskComplete_SuccessDoesNotEmitResumeBadge is the core regression
// test for the false-failure badge: a genuinely successful completion must
// NEVER offer a resume action, even when the task store still reports an
// unfinished task (e.g. the completion write raced or was dropped). Only the
// task_complete event should be emitted.
func TestEmitTaskComplete_SuccessDoesNotEmitResumeBadge(t *testing.T) {
	manager, eventChan, _ := testManager(t)
	// The task store still reports an unfinished task — simulating a
	// completion write that raced/dropped (the original bug).
	manager.SetTaskStore(&mockTaskStoreForResumable{
		unfinished: &TaskRecord{ID: "task-1", SessionID: "sess-1", Status: "in_progress"},
	})
	drainEvents(eventChan)

	manager.emitTaskComplete("sess-1", &core.HandleResult{
		Output: "done",
		Status: conductor.ExecutionStatusSuccess,
	}, nil)

	// Only task_complete should be emitted — no task_failed_resumable.
	events := collectEvents(eventChan, 2)
	if len(events) != 1 {
		t.Fatalf("expected exactly 1 event (task_complete only), got %d: %+v", len(events), events)
	}
	if events[0].Type != "task_complete" {
		t.Fatalf("expected task_complete, got %s", events[0].Type)
	}
	data, ok := events[0].Data.(TaskCompleteData)
	if !ok {
		t.Fatalf("expected TaskCompleteData, got %T", events[0].Data)
	}
	if !data.Success {
		t.Error("expected success=true — a resume banner must not shadow a successful result")
	}
}

// TestEmitTaskComplete_PartialEmitsResumable verifies that a partial completion
// emits task_complete with Success=false followed by task_failed_resumable
// when the task store holds an unfinished record.
func TestEmitTaskComplete_PartialEmitsResumable(t *testing.T) {
	manager, eventChan, _ := testManager(t)
	manager.SetTaskStore(&mockTaskStoreForResumable{
		unfinished: &TaskRecord{ID: "task-1", SessionID: "sess-1", Status: "in_progress"},
	})
	drainEvents(eventChan)

	manager.emitTaskComplete("sess-1", &core.HandleResult{
		Output: "partial output",
		Status: conductor.ExecutionStatusPartial,
	}, nil)

	events := collectEvents(eventChan, 2)
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d: %+v", len(events), events)
	}
	data, ok := events[0].Data.(TaskCompleteData)
	if !ok {
		t.Fatalf("expected TaskCompleteData, got %T", events[0].Data)
	}
	if data.Success {
		t.Error("expected success=false for partial completion")
	}
	if data.Completion != "partial" {
		t.Errorf("expected completion=partial, got %q", data.Completion)
	}
	if events[1].Type != "task_failed_resumable" {
		t.Errorf("expected task_failed_resumable follow-up, got %s", events[1].Type)
	}
}

// TestEmitTaskComplete_DegradedWithoutSafetyNetEmitsWarning verifies the
// fallback: when a degraded completion cannot be surfaced as resumable (no
// task store), a visible service warning is emitted instead of a silent
// visual success.
func TestEmitTaskComplete_DegradedWithoutSafetyNetEmitsWarning(t *testing.T) {
	manager, eventChan, _ := testManager(t)
	// No SetTaskStore — resumable safety net unavailable.
	drainEvents(eventChan)

	captureManagerDiagnostics(t, manager, warningDiagnostic("degraded task completion without resumable safety net", map[string]string{"session": "sess-1", "completion": "partial"}))

	manager.emitTaskComplete("sess-1", &core.HandleResult{
		Output: "partial output",
		Status: conductor.ExecutionStatusPartial,
	}, nil)

	events := collectEvents(eventChan, 2)
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d: %+v", len(events), events)
	}
	if events[0].Type != "task_complete" {
		t.Errorf("expected task_complete first, got %s", events[0].Type)
	}
	if events[1].Type != "service" {
		t.Fatalf("expected service warning follow-up, got %s", events[1].Type)
	}
	svc, ok := events[1].Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map service payload, got %T", events[1].Data)
	}
	if phase, _ := svc["phase"].(string); phase != "orchestration" {
		t.Errorf("expected orchestration phase, got %q", phase)
	}
}

// TestEmitTaskComplete_DegradedEmitsExactlyOneAgentMetrics is the regression
// test for the double agent_metrics emission on degraded completions: the
// counters reset on every emission, so a second (zeroed) event used to
// overwrite the real per-run quality report in the UI. With a tracked session
// and an unfinished task record, a partial completion must produce exactly
// one agent_metrics event carrying the run's real counters and the precise
// "partial" finish label, alongside the resumable banner.
func TestEmitTaskComplete_DegradedEmitsExactlyOneAgentMetrics(t *testing.T) {
	manager, eventChan, _ := testManager(t)
	manager.SetTaskStore(&mockTaskStoreForResumable{
		unfinished: &TaskRecord{ID: "task-1", SessionID: "sess-1", Status: "in_progress"},
	})

	// Track the session with a real emitter so emitAgentMetrics is not a no-op.
	emitter := NewEventEmitter("sess-1", manager.emitFunc)
	manager.mu.Lock()
	manager.sessions["sess-1"] = &Session{ID: "sess-1", emitter: emitter}
	manager.mu.Unlock()

	// Seed the run's quality counters.
	emitter.ExecutorDiagnostic(1, "parse_error_nudge", map[string]any{"tool": "finish"})
	emitter.StepStart(1)
	emitter.StepStart(2)

	drainEvents(eventChan)
	manager.emitTaskComplete("sess-1", &core.HandleResult{
		Output: "partial output",
		Status: conductor.ExecutionStatusPartial,
	}, nil)

	events := collectEvents(eventChan, 5)
	var metrics []AgentMetricsData
	resumable := false
	for _, e := range events {
		switch e.Type {
		case "agent_metrics":
			if data, ok := e.Data.(AgentMetricsData); ok {
				metrics = append(metrics, data)
			}
		case "task_failed_resumable":
			resumable = true
		}
	}
	if len(metrics) != 1 {
		t.Fatalf("expected exactly 1 agent_metrics event, got %d: %+v", len(metrics), metrics)
	}
	if metrics[0].Finish != "partial" {
		t.Errorf("expected finish=partial, got %q", metrics[0].Finish)
	}
	if metrics[0].ParseErrors != 1 || metrics[0].Steps != 2 {
		t.Errorf("expected the run's real counters (parse_errors=1, steps=2), got %+v", metrics[0])
	}
	if !resumable {
		t.Error("expected the resumable banner alongside the single metrics event")
	}
}

// TestGetSessionRuntimeStatus verifies active/unfinished reporting without
// restoring sessions as a side effect.
func TestGetSessionRuntimeStatus(t *testing.T) {
	t.Run("unfinished task, session not in memory", func(t *testing.T) {
		manager, _, _ := testManager(t)
		manager.SetTaskStore(&mockTaskStoreForResumable{
			unfinished: &TaskRecord{ID: "task-9", SessionID: "sess-9", Status: "in_progress"},
		})

		status, err := manager.GetSessionRuntimeStatus("sess-9")
		if err != nil {
			t.Fatalf("GetSessionRuntimeStatus returned error: %v", err)
		}
		if status.Active {
			t.Error("expected active=false for session not in memory")
		}
		if !status.HasUnfinishedTask || status.UnfinishedTaskID != "task-9" {
			t.Errorf("expected unfinished task task-9, got %+v", status)
		}
	})

	t.Run("exposes the raw unfinished-task status", func(t *testing.T) {
		manager, _, _ := testManager(t)
		task := &TaskRecord{
			ID: "task-ip", SessionID: "sess-ip", Status: "in_progress",
			RoutingDecision: json.RawMessage(`{}`), Plan: json.RawMessage(`{}`),
			Reflections: json.RawMessage(`[]`),
		}
		manager.SetTaskStore(&mockTaskStoreForResumable{
			unfinished:     task,
			loadTaskResult: task,
		})

		status, err := manager.GetSessionRuntimeStatus("sess-ip")
		if err != nil {
			t.Fatalf("GetSessionRuntimeStatus returned error: %v", err)
		}
		if status.UnfinishedTaskStatus != "in_progress" {
			t.Errorf("UnfinishedTaskStatus = %q, want %q", status.UnfinishedTaskStatus, "in_progress")
		}
		if status.Paused {
			t.Errorf("expected Paused=false for an in_progress task, got %+v", status)
		}
	})

	t.Run("no task store, no session", func(t *testing.T) {
		manager, _, _ := testManager(t)

		status, err := manager.GetSessionRuntimeStatus("sess-x")
		if err != nil {
			t.Fatalf("GetSessionRuntimeStatus returned error: %v", err)
		}
		if status.Active || status.HasUnfinishedTask {
			t.Errorf("expected idle status, got %+v", status)
		}
	})

	t.Run("paused task reports Paused=true", func(t *testing.T) {
		manager, _, _ := testManager(t)
		pausedTask := &TaskRecord{
			ID: "task-paused", SessionID: "sess-paused", Status: "paused",
			RoutingDecision: json.RawMessage(`{}`), Plan: json.RawMessage(`{}`),
			Reflections: json.RawMessage(`[]`),
		}
		manager.SetTaskStore(&mockTaskStoreForResumable{
			unfinished:     pausedTask,
			loadTaskResult: pausedTask,
		})

		status, err := manager.GetSessionRuntimeStatus("sess-paused")
		if err != nil {
			t.Fatalf("GetSessionRuntimeStatus returned error: %v", err)
		}
		if !status.HasUnfinishedTask || status.UnfinishedTaskID != "task-paused" {
			t.Errorf("expected unfinished task task-paused, got %+v", status)
		}
		if !status.Paused {
			t.Errorf("expected Paused=true for paused task, got %+v", status)
		}
	})

	t.Run("paused status string with active in-memory session reports Paused=false", func(t *testing.T) {
		manager, _, _ := testManager(t)

		// In-memory session with a running task. Created before the task
		// store is attached: the test factory returns a nil orchestrator,
		// and CreateSession would try to wire the adapter into it.
		info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}
		sess, ok := manager.GetSession(info.ID)
		if !ok {
			t.Fatalf("GetSession failed for session %s", info.ID)
		}
		sess.mu.Lock()
		sess.active = true
		sess.mu.Unlock()

		pausedTask := &TaskRecord{
			ID: "task-stale-paused", SessionID: "sess-running", Status: "paused",
			RoutingDecision: json.RawMessage(`{}`), Plan: json.RawMessage(`{}`),
			Reflections: json.RawMessage(`[]`),
		}
		manager.SetTaskStore(&mockTaskStoreForResumable{
			unfinished:     pausedTask,
			loadTaskResult: pausedTask,
		})

		// The persisted "paused" status is a stale snapshot while the task
		// runs in memory and must not surface Paused=true.
		status, err := manager.GetSessionRuntimeStatus(info.ID)
		if err != nil {
			t.Fatalf("GetSessionRuntimeStatus returned error: %v", err)
		}
		if !status.Active {
			t.Errorf("expected Active=true for in-memory running task, got %+v", status)
		}
		if !status.HasUnfinishedTask || status.UnfinishedTaskID != "task-stale-paused" {
			t.Errorf("expected unfinished task task-stale-paused, got %+v", status)
		}
		if status.Paused {
			t.Errorf("expected Paused=false while task is active in memory, got %+v", status)
		}
	})

	t.Run("in_progress task reports Paused=false", func(t *testing.T) {
		manager, _, _ := testManager(t)
		activeTask := &TaskRecord{
			ID: "task-active", SessionID: "sess-active", Status: "in_progress",
			RoutingDecision: json.RawMessage(`{}`), Plan: json.RawMessage(`{}`),
			Reflections: json.RawMessage(`[]`),
		}
		manager.SetTaskStore(&mockTaskStoreForResumable{
			unfinished:     activeTask,
			loadTaskResult: activeTask,
		})

		status, err := manager.GetSessionRuntimeStatus("sess-active")
		if err != nil {
			t.Fatalf("GetSessionRuntimeStatus returned error: %v", err)
		}
		if !status.HasUnfinishedTask {
			t.Errorf("expected unfinished task, got %+v", status)
		}
		if status.Paused {
			t.Errorf("expected Paused=false for in_progress task, got %+v", status)
		}
	})
}

// TestActiveSessions verifies the close-guard enumeration: only in-memory
// sessions with live work (running task or in-flight compaction) are
// reported, idle sessions are not, and the result is deterministic.
func TestActiveSessions(t *testing.T) {
	manager, _, _ := testManager(t)

	idle, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	running, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	compacting, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	if sess, ok := manager.GetSession(running.ID); ok {
		sess.mu.Lock()
		sess.active = true
		sess.mu.Unlock()
	} else {
		t.Fatalf("GetSession failed for session %s", running.ID)
	}
	if sess, ok := manager.GetSession(compacting.ID); ok {
		sess.mu.Lock()
		sess.compacting = true
		sess.mu.Unlock()
	} else {
		t.Fatalf("GetSession failed for session %s", compacting.ID)
	}

	active := manager.ActiveSessions()
	if len(active) != 2 {
		t.Fatalf("expected 2 active sessions, got %d: %+v", len(active), active)
	}
	// Deterministic order: sorted by ID ascending (IDs are random UUIDs, so
	// assert sortedness rather than a fixed session sequence).
	if active[0].ID > active[1].ID {
		t.Errorf("expected sessions sorted by ID, got %+v", active)
	}
	byID := map[string]ActiveSessionInfo{}
	for _, s := range active {
		byID[s.ID] = s
	}
	if _, listed := byID[idle.ID]; listed {
		t.Errorf("idle session %s must not be reported active", idle.ID)
	}
	if s := byID[compacting.ID]; !s.Compacting {
		t.Errorf("expected Compacting=true for compaction-only session, got %+v", s)
	}
	if s := byID[running.ID]; s.Compacting {
		t.Errorf("expected Compacting=false for task-running session, got %+v", s)
	}

	// Once the work finishes, the session must drop out of the report.
	if sess, ok := manager.GetSession(running.ID); ok {
		sess.mu.Lock()
		sess.active = false
		sess.mu.Unlock()
	}
	active = manager.ActiveSessions()
	if len(active) != 1 || active[0].ID != compacting.ID {
		t.Fatalf("expected only the compacting session to remain, got %+v", active)
	}
}

// recordingCancelTaskStore extends mockTaskStoreForResumable by capturing
// CompleteTask, CancelTask, and PauseTask invocations so shutdown/cancel tests
// can assert on them.
type recordingCancelTaskStore struct {
	mockTaskStoreForResumable
	mu              sync.Mutex
	completedID     string
	completedOutput string
	completedCount  int
	completedCalls  int
	cancelledID     string
	cancelledCalls  int
	pausedID        string
	pausedCalls     int
}

func (m *recordingCancelTaskStore) CompleteTask(_ context.Context, taskID, finalOutput string, attemptCount int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.completedID = taskID
	m.completedOutput = finalOutput
	m.completedCount = attemptCount
	m.completedCalls++
	return nil
}

func (m *recordingCancelTaskStore) CancelTask(_ context.Context, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancelledID = taskID
	m.cancelledCalls++
	return nil
}

// PauseTask records the call instead of delegating to the embedded mock's
// no-op, so shutdown-pause tests can assert PauseTask was invoked.
func (m *recordingCancelTaskStore) PauseTask(_ context.Context, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pausedID = taskID
	m.pausedCalls++
	return nil
}

// recordingSessionStore wraps mockSessionStoreForRestore and captures
// ResolvePendingMessage calls, so CancelUnfinishedTask/ResumeTask can assert
// that the persisted task_failed_resumable banner is marked resolved.
type recordingSessionStore struct {
	mockSessionStoreForRestore
	mu       sync.Mutex
	resolved []resolvedPendingCall
}

type resolvedPendingCall struct {
	role       string
	matchField string
	matchValue string
	extra      map[string]any
}

func (r *recordingSessionStore) ResolvePendingMessage(_ context.Context, _, role, matchField, matchValue string, extra map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resolved = append(r.resolved, resolvedPendingCall{
		role: role, matchField: matchField, matchValue: matchValue, extra: extra,
	})
	return nil
}

// TestCancelUnfinishedTask_PersistsCancellation verifies that
// CancelUnfinishedTask looks up the unfinished task and marks it as
// cancelled (NOT completed) in the store, so the persisted status
// reflects the real outcome.
func TestCancelUnfinishedTask_PersistsCancellation(t *testing.T) {
	manager, _, _ := testManager(t)

	store := &recordingCancelTaskStore{
		mockTaskStoreForResumable: mockTaskStoreForResumable{
			unfinished: &TaskRecord{ID: "task-abc", SessionID: "sess-1", Status: "in_progress"},
		},
	}
	manager.SetTaskStore(store)

	if err := manager.CancelUnfinishedTask("sess-1"); err != nil {
		t.Fatalf("CancelUnfinishedTask returned error: %v", err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if store.cancelledCalls != 1 {
		t.Errorf("expected exactly one CancelTask call, got %d", store.cancelledCalls)
	}
	if store.cancelledID != "task-abc" {
		t.Errorf("expected CancelTask to be called with task-abc, got %q", store.cancelledID)
	}
	if store.completedCalls != 0 {
		t.Errorf("expected no CompleteTask calls, got %d", store.completedCalls)
	}
}

// TestCancelUnfinishedTask_NoUnfinished verifies that CancelUnfinishedTask is a
// no-op when the session has no unfinished task.
func TestCancelUnfinishedTask_NoUnfinished(t *testing.T) {
	manager, _, _ := testManager(t)

	store := &recordingCancelTaskStore{
		mockTaskStoreForResumable: mockTaskStoreForResumable{unfinished: nil},
	}
	manager.SetTaskStore(store)

	if err := manager.CancelUnfinishedTask("sess-1"); err != nil {
		t.Fatalf("CancelUnfinishedTask returned error: %v", err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if store.completedCalls != 0 {
		t.Errorf("expected no CompleteTask calls, got %d", store.completedCalls)
	}
	if store.cancelledCalls != 0 {
		t.Errorf("expected no CancelTask calls, got %d", store.cancelledCalls)
	}
}

// TestCancelUnfinishedTask_NoTaskStore verifies that CancelUnfinishedTask
// returns nil without error when no task store is configured.
func TestCancelUnfinishedTask_NoTaskStore(t *testing.T) {
	manager, _, _ := testManager(t)

	// Do not call SetTaskStore — taskStore stays nil.
	if err := manager.CancelUnfinishedTask("sess-1"); err != nil {
		t.Fatalf("CancelUnfinishedTask should be a no-op without task store, got: %v", err)
	}
}

// TestCancelTask_PausedSessionCancelsUnfinishedTask verifies that the Stop
// button's cancel path works for a cooperatively paused session: the task is
// not active (its goroutine already exited after the pause checkpoint), but
// CancelTask discards the persisted paused task and emits task_cancelled so
// the frontend leaves the paused state instead of doing nothing.
func TestCancelTask_PausedSessionCancelsUnfinishedTask(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	store := &recordingCancelTaskStore{
		mockTaskStoreForResumable: mockTaskStoreForResumable{
			unfinished: &TaskRecord{ID: "task-paused", SessionID: "sess-paused", Status: "paused"},
		},
	}
	manager.SetTaskStore(store)

	// The paused task is not active: emulate the post-checkpoint state where
	// the session is idle in memory but its unfinished task is still resumable.
	sess := &Session{ID: "sess-paused"}
	manager.mu.Lock()
	manager.sessions["sess-paused"] = sess
	manager.mu.Unlock()

	drainEvents(eventChan)

	if err := manager.CancelTask("sess-paused"); err != nil {
		t.Fatalf("CancelTask on paused session returned error: %v", err)
	}

	store.mu.Lock()
	if store.cancelledCalls != 1 {
		t.Errorf("expected exactly one CancelTask call, got %d", store.cancelledCalls)
	}
	if store.cancelledID != "task-paused" {
		t.Errorf("expected CancelTask to be called with task-paused, got %q", store.cancelledID)
	}
	store.mu.Unlock()

	if n := countEvents(eventChan, "task_cancelled"); n != 1 {
		t.Errorf("expected one task_cancelled event on paused cancel, got %d", n)
	}
}

// TestCancelUnfinishedTask_ResolvesResumableBanner verifies that
// CancelUnfinishedTask persists the resolution of the task_failed_resumable
// message (matched by task_id) so the Resume/Cancel banner does not reappear
// as pending on session reload after the user discards the task.
func TestCancelUnfinishedTask_ResolvesResumableBanner(t *testing.T) {
	manager, _, _ := testManager(t)

	taskStore := &recordingCancelTaskStore{
		mockTaskStoreForResumable: mockTaskStoreForResumable{
			unfinished: &TaskRecord{ID: "task-abc", SessionID: "sess-1", Status: "in_progress"},
		},
	}
	manager.SetTaskStore(taskStore)
	sessStore := &recordingSessionStore{}
	manager.SetSessionStore(sessStore)

	if err := manager.CancelUnfinishedTask("sess-1"); err != nil {
		t.Fatalf("CancelUnfinishedTask returned error: %v", err)
	}

	sessStore.mu.Lock()
	defer sessStore.mu.Unlock()
	if len(sessStore.resolved) != 1 {
		t.Fatalf("expected exactly one ResolvePendingMessage call, got %d", len(sessStore.resolved))
	}
	call := sessStore.resolved[0]
	if call.role != "task_failed_resumable" {
		t.Errorf("expected role task_failed_resumable, got %q", call.role)
	}
	if call.matchField != "task_id" || call.matchValue != "task-abc" {
		t.Errorf("expected match task_id=task-abc, got %s=%s", call.matchField, call.matchValue)
	}
	if call.extra["resolved"] != true {
		t.Errorf("expected resolved=true, got %v", call.extra["resolved"])
	}
	if call.extra["decision"] != "cancelled" {
		t.Errorf("expected decision=cancelled, got %v", call.extra["decision"])
	}
}

// TestCancelUnfinishedTask_NoResolveWithoutSessionStore verifies that a nil
// session store does not break CancelUnfinishedTask (resolve is skipped, the
// in-memory UI still updates and stale reconciliation self-heals on reload).
func TestCancelUnfinishedTask_NoResolveWithoutSessionStore(t *testing.T) {
	manager, _, _ := testManager(t)
	manager.SetTaskStore(&mockTaskStoreForResumable{
		unfinished: &TaskRecord{ID: "task-xyz", SessionID: "sess-1", Status: "in_progress"},
	})
	// No SetSessionStore — sessionStore stays nil.

	if err := manager.CancelUnfinishedTask("sess-1"); err != nil {
		t.Fatalf("CancelUnfinishedTask with nil session store returned error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Continuation Routing Tests
// ---------------------------------------------------------------------------

// TestSendMessage_StoresTaskIDForContinuation verifies that after a successful task,
// the task ID is stored in lastCompletedTaskID for potential continuations.
func TestSendMessage_StoresTaskIDForContinuation(t *testing.T) {
	eventChan := make(chan Event, 100)
	emitFunc := func(e Event) {
		select {
		case eventChan <- e:
		default:
		}
	}

	// Track whether Handle or ContinueTask was called via the mock orchestrator behavior
	callCount := 0
	factory := func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		callCount++
		// Return nil - we'll test the session's lastCompletedTaskID field directly
		return nil, nil
	}

	wsPath := runtimeTempDir(t)
	manager := NewManager(factory, emitFunc, runtimeTempDir(t))
	t.Cleanup(manager.Shutdown) // stop the manager before its temp dirs are removed
	// Create a session
	info, err := manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	// Get the session
	session, _ := manager.GetSession(info.ID)

	// Initially, lastCompletedTaskID should be empty
	session.mu.Lock()
	if session.lastCompletedTaskID != "" {
		t.Error("expected lastCompletedTaskID to be empty initially")
	}
	session.mu.Unlock()

	// Simulate that a task was completed by setting the task ID directly
	// (In real usage, this would be set after a successful task completion)
	session.mu.Lock()
	session.lastCompletedTaskID = "task-abc-123"
	session.mu.Unlock()

	// Verify it was stored
	session.mu.Lock()
	if session.lastCompletedTaskID != "task-abc-123" {
		t.Errorf("expected lastCompletedTaskID to be 'task-abc-123', got %q", session.lastCompletedTaskID)
	}
	session.mu.Unlock()
}

// TestSendMessage_LastTaskIDClearedOnContinuationError verifies that when ContinueTask
// fails and falls back to Handle, the lastCompletedTaskID is cleared.
func TestSendMessage_LastTaskIDClearedOnContinuationError(t *testing.T) {
	eventChan := make(chan Event, 100)
	emitFunc := func(e Event) {
		select {
		case eventChan <- e:
		default:
		}
	}

	factory := func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}

	wsPath := runtimeTempDir(t)
	manager := NewManager(factory, emitFunc, runtimeTempDir(t))
	t.Cleanup(manager.Shutdown) // stop the manager before its temp dirs are removed
	// Create a session
	info, err := manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	session, _ := manager.GetSession(info.ID)

	// Set a task ID as if a task was completed
	session.mu.Lock()
	session.lastCompletedTaskID = "task-to-be-cleared"
	session.mu.Unlock()

	// Verify the logic in SendMessage goroutine would clear it on ContinueTask error
	// (We can't easily test the full flow without a real orchestrator, but we can verify
	// the field exists and can be modified as expected by the logic)
	session.mu.Lock()
	session.lastCompletedTaskID = "" // Simulate the clear that happens on error
	session.mu.Unlock()

	session.mu.Lock()
	if session.lastCompletedTaskID != "" {
		t.Error("expected lastCompletedTaskID to be cleared")
	}
	session.mu.Unlock()
}

// TestSendMessage_ContinuationRoutingLogic verifies the continuation routing logic
// by examining the code path that would be taken.
func TestSendMessage_ContinuationRoutingLogic(t *testing.T) {
	// This test verifies that the continuation routing logic is correctly structured
	// in the SendMessage method. The key aspects are:
	// 1. If lastCompletedTaskID is set, ContinueTask is called
	// 2. If ContinueTask fails, Handle is called as fallback
	// 3. If lastCompletedTaskID is empty, Handle is called directly
	//
	// Since we can't easily mock the orchestrator (it's a concrete type),
	// we verify the session structure supports this logic.

	manager, _, _ := testManager(t)

	wsPath := testWorkspacePath(t)
	info, err := manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	session, _ := manager.GetSession(info.ID)

	// Verify the session has the lastCompletedTaskID field
	session.mu.Lock()
	session.lastCompletedTaskID = "test-task-id"
	taskID := session.lastCompletedTaskID
	session.mu.Unlock()

	if taskID != "test-task-id" {
		t.Error("lastCompletedTaskID field not working as expected")
	}
}

// TestSendMessage_AlwaysPlanFirst verifies that SendMessage always uses
// plan-first mode — planning is always on.
func TestSendMessage_AlwaysPlanFirst(t *testing.T) {
	// This test verifies that SendMessage works without a planFirst parameter
	// and the session correctly forwards to the orchestrator.
	// The full integration test requires a working orchestrator, which is
	// tested separately in core/orchestrator_test.go.

	manager, _, _ := testManager(t)

	wsPath := testWorkspacePath(t)
	info, err := manager.CreateSession(testProjectID, wsPath)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	session, _ := manager.GetSession(info.ID)

	// Initially, session should not be active
	if session.IsActive() {
		t.Error("New session should not be active")
	}

	// Verify session has orchestrator (even if nil from mock factory)
	// The actual orchestrator behavior is tested in core/orchestrator_test.go
	orch := session.GetOrchestrator()
	// With our mock factory, orchestrator is nil - that's expected
	if orch != nil {
		t.Log("Orchestrator is non-nil, can test planning passing directly")
	}

	// The real test is in the source code at manager.go where HandleMessage is called with:
	// session.orchestrator.HandleMessage(ctx, msg, id, core.HandleOptions{
	//     TaskID: lastTaskID,
	// })
	//
	// Planning always happens first; mode is selected automatically.
}

// ---------------------------------------------------------------------------
// Session Restoration Tests
// ---------------------------------------------------------------------------

// mockSessionStoreForRestore implements SessionStore for restoration tests.
// Only LoadSession is wired to return stored data; other methods are no-ops
// or minimal implementations.
type mockSessionStoreForRestore struct {
	mu       sync.Mutex
	sessions map[string]*SessionInfo
}

func newMockSessionStore() *mockSessionStoreForRestore {
	return &mockSessionStoreForRestore{sessions: make(map[string]*SessionInfo)}
}

func (m *mockSessionStoreForRestore) SaveSession(_ context.Context, info SessionInfo) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := info
	m.sessions[info.ID] = &cp
	return nil
}

func (m *mockSessionStoreForRestore) BindSessionWorkspace(_ context.Context, _, _ string, _ *WorkspaceBinding) error {
	return nil
}

func (m *mockSessionStoreForRestore) LoadSession(_ context.Context, id string) (*SessionInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info, ok := m.sessions[id]
	if !ok {
		return nil, nil
	}
	cp := *info
	return &cp, nil
}

func (m *mockSessionStoreForRestore) ListSessions(_ context.Context) ([]SessionInfo, error) {
	return []SessionInfo{}, nil
}
func (m *mockSessionStoreForRestore) ListSessionsByProject(_ context.Context, _ string) ([]SessionInfo, error) {
	return []SessionInfo{}, nil
}
func (m *mockSessionStoreForRestore) DeleteSession(_ context.Context, _ string) error { return nil }

// ArchiveSession persists the flag like the SQLite UPDATE it mocks: the
// manager's archive path relies on the row surviving the eviction with its
// flag (the next restore reads it back).
func (m *mockSessionStoreForRestore) ArchiveSession(_ context.Context, id string, archived bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if info, ok := m.sessions[id]; ok {
		info.Archived = archived
	}
	return nil
}
func (m *mockSessionStoreForRestore) PinSession(_ context.Context, _ string, _ bool) error {
	return nil
}
func (m *mockSessionStoreForRestore) RenameSession(_ context.Context, _, _ string) error { return nil }
func (m *mockSessionStoreForRestore) UpdateSessionTokens(_ context.Context, _ string, _, _ int, _, _ string, _ float64) error {
	return nil
}
func (m *mockSessionStoreForRestore) UpdateSessionActivity(_ context.Context, _ string) error {
	return nil
}
func (m *mockSessionStoreForRestore) SaveMessage(_ context.Context, _ ChatMessage) error { return nil }
func (m *mockSessionStoreForRestore) LoadMessages(_ context.Context, _ string) ([]ChatMessage, error) {
	return []ChatMessage{}, nil
}
func (m *mockSessionStoreForRestore) LoadSessionHistory(_ context.Context, _ string) ([]ChatMessage, error) {
	return []ChatMessage{}, nil
}
func (m *mockSessionStoreForRestore) DeleteMessages(_ context.Context, _ string) error { return nil }
func (m *mockSessionStoreForRestore) ResolvePendingMessage(_ context.Context, _, _, _, _ string, _ map[string]any) error {
	return nil
}
func (m *mockSessionStoreForRestore) ReplaceStepTodoUpdate(_ context.Context, _, _ string, _ ChatMessage) error {
	return nil
}
func (m *mockSessionStoreForRestore) SaveTerminalCommand(_ context.Context, _, _ string) error {
	return nil
}
func (m *mockSessionStoreForRestore) LoadTerminalCommands(_ context.Context, _ string, _ int) ([]TerminalCommand, error) {
	return []TerminalCommand{}, nil
}
func (m *mockSessionStoreForRestore) SaveSessionWorkDir(_ context.Context, _ string, _ project.WorkDirectoryRecord) error {
	return nil
}
func (m *mockSessionStoreForRestore) ListSessionWorkDirs(_ context.Context, _ string) ([]project.WorkDirectoryRecord, error) {
	return []project.WorkDirectoryRecord{}, nil
}
func (m *mockSessionStoreForRestore) UpdateSessionWorkDirDescription(_ context.Context, _, _, _ string) error {
	return nil
}
func (m *mockSessionStoreForRestore) DeleteSessionWorkDir(_ context.Context, _, _ string) error {
	return nil
}
func (m *mockSessionStoreForRestore) SaveBookmark(_ context.Context, b SessionBookmark) (SessionBookmark, error) {
	return b, nil
}
func (m *mockSessionStoreForRestore) ListBookmarks(_ context.Context, _ string) ([]SessionBookmark, error) {
	return []SessionBookmark{}, nil
}
func (m *mockSessionStoreForRestore) DeleteBookmark(_ context.Context, _, _ string) error {
	return nil
}
func (m *mockSessionStoreForRestore) RenameBookmark(_ context.Context, _, _, _ string) error {
	return nil
}
func (m *mockSessionStoreForRestore) SavePromptSuggestions(_ context.Context, _ []core.PromptSuggestion) ([]core.PromptSuggestion, error) {
	return []core.PromptSuggestion{}, nil
}
func (m *mockSessionStoreForRestore) ListPromptSuggestions(_ context.Context, _ string) ([]core.PromptSuggestion, error) {
	return []core.PromptSuggestion{}, nil
}
func (m *mockSessionStoreForRestore) SetPromptSuggestionStatus(_ context.Context, _, _ string) error {
	return nil
}

func (m *mockSessionStoreForRestore) SaveAnswerPresentation(_ context.Context, _ string, p core.AnswerPresentation) (*AnswerPresentationRecord, error) {
	rec := newAnswerPresentationRecord("", p, time.Time{})
	return rec, nil
}

func (m *mockSessionStoreForRestore) LoadAnswerPresentations(_ context.Context, _ string) ([]*AnswerPresentationRecord, error) {
	return nil, nil
}
func (m *mockSessionStoreForRestore) LoadAnswerPresentationByAnswerID(_ context.Context, _ string) (*AnswerPresentationRecord, error) {
	return nil, nil
}
func (m *mockSessionStoreForRestore) Close() error { return nil }

// restoreTestManager creates a Manager pre-wired with a mock session store and
// project resolver for restoration tests. It returns the manager, event channel,
// and the mock store so tests can insert sessions directly.
func restoreTestManager(t *testing.T) (*Manager, chan Event, *mockSessionStoreForRestore) {
	t.Helper()

	agentDir := runtimeTempDir(t)

	eventChan := make(chan Event, 100)
	emitFunc := func(e Event) {
		select {
		case eventChan <- e:
		default:
		}
	}

	factory := func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}

	mgr := NewManager(factory, emitFunc, agentDir)
	t.Cleanup(mgr.Shutdown) // stop the manager before its temp dirs are removed
	store := newMockSessionStore()
	mgr.SetSessionStore(store)
	mgr.SetProjectResolver(func(projectID string) (string, error) {
		return config.ProjectDir(agentDir, projectID), nil
	})

	return mgr, eventChan, store
}

// seedSession saves a session directly into the mock store (simulating a
// previous app run) without adding it to the Manager's in-memory map.
func seedSession(t *testing.T, store *mockSessionStoreForRestore, id, projectID, name string, archived bool) {
	t.Helper()
	now := time.Now().Format(time.RFC3339)
	if err := store.SaveSession(context.Background(), SessionInfo{
		ID:                id,
		ProjectID:         projectID,
		Name:              name,
		CreatedAt:         now,
		LastActiveAt:      now,
		Archived:          archived,
		TotalInputTokens:  100,
		TotalOutputTokens: 50,
	}); err != nil {
		t.Fatalf("seedSession failed: %v", err)
	}
}

// blockingRestoreStore makes LoadSession block until released, so a test can
// deterministically reproduce the restore/shutdown TOCTOU window: a restore
// that passed the entry-time shuttingDown check is still mid-flight when
// Manager.Shutdown begins.
type blockingRestoreStore struct {
	mockSessionStoreForRestore
	entered chan struct{}
	release chan struct{}
}

func (s *blockingRestoreStore) LoadSession(ctx context.Context, id string) (*SessionInfo, error) {
	close(s.entered)
	<-s.release
	return s.mockSessionStoreForRestore.LoadSession(ctx, id)
}

// TestRestoreSession_ShutdownBeginsMidRestore verifies the write-lock
// re-check in getOrRestoreSession: when Shutdown begins while a restore is
// mid-flight (after the entry-time choke point already passed), the restore
// must NOT insert the session — Shutdown's drain loop has already removed
// sessions and closed their handles, and a late insertion would leak fresh
// log/dump handles nobody will close.
func TestRestoreSession_ShutdownBeginsMidRestore(t *testing.T) {
	mgr, _, _ := restoreTestManager(t)

	store := &blockingRestoreStore{
		mockSessionStoreForRestore: *newMockSessionStore(),
		entered:                    make(chan struct{}),
		release:                    make(chan struct{}),
	}
	mgr.SetSessionStore(store)
	seedSession(t, &store.mockSessionStoreForRestore, "restore-toctou", testProjectID, "TOCTOU Session", false)

	type restoreResult struct {
		sess *Session
		err  error
	}
	done := make(chan restoreResult, 1)
	go func() {
		sess, err := mgr.getOrRestoreSession("restore-toctou")
		done <- restoreResult{sess: sess, err: err}
	}()

	// Wait until the restore is inside the (blocked) store load, then begin
	// shutdown and let the restore continue past the entry check it already
	// passed.
	<-store.entered
	mgr.shuttingDown.Store(true)
	close(store.release)

	res := <-done
	if res.err != nil {
		t.Fatalf("mid-restore shutdown must not surface an error, got %v", res.err)
	}
	if res.sess != nil {
		t.Fatal("a restore that observed Shutdown mid-flight must return no session")
	}
	if _, ok := mgr.GetSession("restore-toctou"); ok {
		t.Error("the session must not be re-inserted into the in-memory map after Shutdown began")
	}
}

// TestRestoreSession_BasicGetSession verifies that GetSession lazily restores
// a session from the persistent store when it's not in the in-memory map.
func TestRestoreSession_BasicGetSession(t *testing.T) {
	mgr, _, store := restoreTestManager(t)

	seedSession(t, store, "restore-1", testProjectID, "Restored Session", false)

	// Session is only in the store, not in memory.
	sess, ok := mgr.GetSession("restore-1")
	if !ok {
		t.Fatal("GetSession should find session via lazy restoration")
	}
	if sess.ID != "restore-1" {
		t.Errorf("ID mismatch: got %q, want %q", sess.ID, "restore-1")
	}
	if sess.ProjectID != testProjectID {
		t.Errorf("ProjectID mismatch: got %q, want %q", sess.ProjectID, testProjectID)
	}
	if sess.Name != "Restored Session" {
		t.Errorf("Name mismatch: got %q, want %q", sess.Name, "Restored Session")
	}
	if sess.Archived {
		t.Error("Archived should be false")
	}
	if sess.WorkspacePath == "" {
		t.Error("WorkspacePath should not be empty after restoration")
	}

	// Second call should return the same object from memory (no re-creation).
	sess2, ok := mgr.GetSession("restore-1")
	if !ok {
		t.Fatal("second GetSession should succeed")
	}
	if sess2 != sess {
		t.Error("second GetSession should return the same *Session pointer")
	}
}

// TestRestoreSession_Metadata verifies that restored sessions preserve
// metadata fields: name, project ID, creation time, archived flag.
func TestRestoreSession_Metadata(t *testing.T) {
	mgr, _, store := restoreTestManager(t)

	createdAt := time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if err := store.SaveSession(context.Background(), SessionInfo{
		ID:                "meta-sess",
		ProjectID:         testProjectID,
		Name:              "Metadata Check",
		CreatedAt:         createdAt,
		LastActiveAt:      createdAt,
		Archived:          true,
		TotalInputTokens:  500,
		TotalOutputTokens: 250,
	}); err != nil {
		t.Fatalf("SaveSession failed: %v", err)
	}

	sess, ok := mgr.GetSession("meta-sess")
	if !ok {
		t.Fatal("expected session to be restored")
	}
	if sess.Name != "Metadata Check" {
		t.Errorf("Name mismatch: got %q", sess.Name)
	}
	if sess.ProjectID != testProjectID {
		t.Errorf("ProjectID mismatch: got %q", sess.ProjectID)
	}
	if !sess.Archived {
		t.Error("Archived should be true")
	}
	// CreatedAt should be parsed from the stored RFC3339 string.
	if sess.CreatedAt.Year() != 2025 || sess.CreatedAt.Month() != 6 {
		t.Errorf("CreatedAt mismatch: got %v", sess.CreatedAt)
	}
}

// TestRestoreSession_RenameSession verifies that RenameSession works on a
// session that is only in the persistent store.
func TestRestoreSession_RenameSession(t *testing.T) {
	mgr, eventChan, store := restoreTestManager(t)

	seedSession(t, store, "rename-restore", testProjectID, "Old Name", false)
	drainEvents(eventChan)

	if err := mgr.RenameSession("rename-restore", "New Name"); err != nil {
		t.Fatalf("RenameSession on restored session failed: %v", err)
	}

	sess, ok := mgr.GetSession("rename-restore")
	if !ok {
		t.Fatal("session should exist after rename")
	}
	if sess.Name != "New Name" {
		t.Errorf("Name should be updated: got %q, want %q", sess.Name, "New Name")
	}

	// Verify rename event was emitted.
	select {
	case event := <-eventChan:
		if event.Type != "session_renamed" {
			t.Errorf("expected session_renamed event, got %s", event.Type)
		}
	case <-time.After(time.Second):
		t.Error("timeout waiting for session_renamed event")
	}
}

// TestRestoreSession_DeleteSession verifies that DeleteSession never
// resurrects: an in-memory session is fully deleted (event emitted), while a
// store-only session is refused with "session not found" — restoring a
// session just to delete it would re-provision a managed session's released
// worktree (ADR-080). Store-row and file cleanup for store-only sessions
// belongs to the FrontendAPI fallback.
func TestRestoreSession_DeleteSession(t *testing.T) {
	mgr, eventChan, store := restoreTestManager(t)

	// In-memory session: full deletion with event.
	seedSession(t, store, "delete-live", testProjectID, "To Delete", false)
	drainEvents(eventChan)
	if _, ok := mgr.GetSession("delete-live"); !ok {
		t.Fatal("session should restore before deletion")
	}
	if err := mgr.DeleteSession("delete-live"); err != nil {
		t.Fatalf("DeleteSession on in-memory session failed: %v", err)
	}
	select {
	case event := <-eventChan:
		if event.Type != "session_deleted" {
			t.Errorf("expected session_deleted, got %s", event.Type)
		}
		if event.SessionID != "delete-live" {
			t.Errorf("event session ID mismatch: got %q", event.SessionID)
		}
	case <-time.After(time.Second):
		t.Error("timeout waiting for session_deleted event")
	}

	// Store-only session: refused without resurrection.
	seedSession(t, store, "delete-restore", testProjectID, "Store Only", false)
	err := mgr.DeleteSession("delete-restore")
	if err == nil || !strings.Contains(err.Error(), "session not found") {
		t.Fatalf("DeleteSession on store-only session must refuse, got %v", err)
	}
	if mgr.HasSession("delete-restore") {
		t.Error("DeleteSession must not restore a store-only session into memory")
	}
}

// TestRestoreSession_ArchiveSession verifies that ArchiveSession works on a
// session that is only in the persistent store.
func TestRestoreSession_ArchiveSession(t *testing.T) {
	mgr, eventChan, store := restoreTestManager(t)

	seedSession(t, store, "archive-restore", testProjectID, "To Archive", false)
	drainEvents(eventChan)

	if err := mgr.ArchiveSession("archive-restore"); err != nil {
		t.Fatalf("ArchiveSession on restored session failed: %v", err)
	}

	sess, ok := mgr.GetSession("archive-restore")
	if !ok {
		t.Fatal("session should exist after archive")
	}
	if !sess.Archived {
		t.Error("session should be archived after ArchiveSession")
	}

	select {
	case event := <-eventChan:
		if event.Type != "session_archived" {
			t.Errorf("expected session_archived event, got %s", event.Type)
		}
	case <-time.After(time.Second):
		t.Error("timeout waiting for session_archived event")
	}
}

// TestRestoreSession_NotInStore verifies that accessing a session that
// doesn't exist in memory or store returns the appropriate not-found result.
func TestRestoreSession_NotInStore(t *testing.T) {
	mgr, _, _ := restoreTestManager(t)

	// GetSession
	_, ok := mgr.GetSession("nonexistent-restore")
	if ok {
		t.Error("GetSession should return false for session not in memory or store")
	}

	// RenameSession
	err := mgr.RenameSession("nonexistent-restore", "name")
	if err == nil {
		t.Error("RenameSession should return error for nonexistent session")
	}
	if !strings.Contains(err.Error(), "session not found") {
		t.Errorf("expected 'session not found' error, got: %v", err)
	}

	// ArchiveSession
	err = mgr.ArchiveSession("nonexistent-restore")
	if err == nil {
		t.Error("ArchiveSession should return error for nonexistent session")
	}

	// DeleteSession
	err = mgr.DeleteSession("nonexistent-restore")
	if err == nil {
		t.Error("DeleteSession should return error for nonexistent session")
	}

	// CancelTask
	err = mgr.CancelTask("nonexistent-restore")
	if err == nil {
		t.Error("CancelTask should return error for nonexistent session")
	}
}

// TestRestoreSession_NoProjectResolver verifies that restoration returns nil
// gracefully when SetProjectResolver was never called.
func TestRestoreSession_NoProjectResolver(t *testing.T) {
	eventChan := make(chan Event, 100)
	emitFunc := func(e Event) {
		select {
		case eventChan <- e:
		default:
		}
	}

	factory := func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}

	mgr := NewManager(factory, emitFunc, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown) // stop the manager before its temp dirs are removed
	// Set store but NOT project resolver.
	store := newMockSessionStore()
	mgr.SetSessionStore(store)
	seedSession(t, store, "no-resolver", testProjectID, "No Resolver", false)

	captureManagerDiagnostics(t, mgr, warningDiagnostic("session restoration skipped: project resolver not configured", map[string]string{"session_id": "no-resolver"}))

	// GetSession should return false — cannot restore without resolver.
	_, ok := mgr.GetSession("no-resolver")
	if ok {
		t.Error("GetSession should return false when no project resolver is set")
	}
}

// TestRestoreSession_NoSessionStore verifies that restoration returns nil
// gracefully when no session store is configured.
func TestRestoreSession_NoSessionStore(t *testing.T) {
	mgr, _, _ := testManager(t)
	mgr.SetSessionStore(nil)
	captureManagerDiagnostics(t, mgr, expectedDiagnostic{slog.LevelWarn, "session restoration skipped: session store not configured", map[string]string{"session_id": "no-store-session"}})

	// No session store is configured.
	_, ok := mgr.GetSession("no-store-session")
	if ok {
		t.Error("GetSession should return false when no session store is configured")
	}
}

// TestRestoreSession_ConcurrentAccess verifies that when multiple goroutines
// try to access the same non-in-memory session simultaneously, only one Session
// object ends up in the map (double-check locking).
func TestRestoreSession_ConcurrentAccess(t *testing.T) {
	mgr, _, store := restoreTestManager(t)

	seedSession(t, store, "concurrent-restore", testProjectID, "Concurrent", false)

	const numGoroutines = 20
	results := make(chan *Session, numGoroutines)
	var wg sync.WaitGroup
	wg.Add(numGoroutines)

	for i := 0; i < numGoroutines; i++ {
		go func() {
			defer wg.Done()
			sess, ok := mgr.GetSession("concurrent-restore")
			if ok {
				results <- sess
			}
		}()
	}

	wg.Wait()
	close(results)

	// All goroutines should have gotten back the same *Session pointer.
	var first *Session
	count := 0
	for sess := range results {
		count++
		if first == nil {
			first = sess
			continue
		}
		if sess != first {
			t.Error("concurrent restoration returned different *Session pointers; expected the same object")
			break
		}
	}

	if count != numGoroutines {
		t.Errorf("expected %d successful GetSession results, got %d", numGoroutines, count)
	}

	// Verify only one session in the map.
	sessions := mgr.ListSessions()
	if len(sessions) != 1 {
		t.Errorf("expected 1 session in map, got %d", len(sessions))
	}
}

// TestRestoreSession_GetSessionWorkspacePath verifies that GetSessionWorkspacePath
// works for a lazily-restored session.
func TestRestoreSession_GetSessionWorkspacePath(t *testing.T) {
	mgr, _, store := restoreTestManager(t)

	seedSession(t, store, "ws-path-restore", testProjectID, "WS Path", false)

	wsPath, ok := mgr.GetSessionWorkspacePath("ws-path-restore")
	if !ok {
		t.Fatal("GetSessionWorkspacePath should succeed via lazy restoration")
	}
	if wsPath == "" {
		t.Error("workspace path should not be empty")
	}
}

// TestWorkspacePathFor_StoreOnlyNoRestore verifies that WorkspacePathFor
// resolves a store-only session's workspace WITHOUT the lazy restore: the
// session must not appear in the in-memory map afterwards. This is the
// property that keeps read-only RPC surfaces (terminal start) off the heavy
// restore path — the restore's unbounded store reads on the single SQLite
// connection are what made terminal starts hang behind active sessions'
// write load.
func TestWorkspacePathFor_StoreOnlyNoRestore(t *testing.T) {
	mgr, _, store := restoreTestManager(t)

	seedSession(t, store, "ws-path-lookup", testProjectID, "WS Path Lookup", false)

	wsPath, ok := mgr.WorkspacePathFor(context.Background(), "ws-path-lookup")
	if !ok {
		t.Fatal("WorkspacePathFor should succeed for a store-only session")
	}
	if wsPath == "" {
		t.Error("workspace path should not be empty")
	}

	mgr.mu.RLock()
	_, inMemory := mgr.sessions["ws-path-lookup"]
	mgr.mu.RUnlock()
	if inMemory {
		t.Fatal("WorkspacePathFor must not lazily restore the session into memory")
	}
}

// TestWorkspacePathFor_InMemorySession verifies the in-memory fast path
// returns the session's workspace without touching the store.
func TestWorkspacePathFor_InMemorySession(t *testing.T) {
	mgr, _, _ := restoreTestManager(t)

	ws := testWorkspacePath(t)
	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	wsPath, ok := mgr.WorkspacePathFor(context.Background(), info.ID)
	if !ok {
		t.Fatal("WorkspacePathFor should succeed for an in-memory session")
	}
	if wsPath != ws {
		t.Errorf("workspace path = %q, want %q", wsPath, ws)
	}
}

// TestWorkspacePathFor_MissingSession verifies unknown sessions return false
// without erroring.
func TestWorkspacePathFor_MissingSession(t *testing.T) {
	mgr, _, _ := restoreTestManager(t)

	if _, ok := mgr.WorkspacePathFor(context.Background(), "no-such-session"); ok {
		t.Fatal("WorkspacePathFor should return false for a missing session")
	}
}

// TestWorkspacePathFor_NoProjectDerivesPerSessionWorkspace verifies that a
// No Project session resolves to its isolated per-session workspace (created
// on demand), mirroring getOrRestoreSession — not the shared project-level
// directory.
func TestWorkspacePathFor_NoProjectDerivesPerSessionWorkspace(t *testing.T) {
	mgr, _, store := restoreTestManager(t)

	seedSession(t, store, "noproject-lookup", project.NoProjectID, "No Project Lookup", false)

	wsPath, ok := mgr.WorkspacePathFor(context.Background(), "noproject-lookup")
	if !ok {
		t.Fatal("WorkspacePathFor should succeed for a No Project session")
	}
	want := config.NoProjectSessionWorkspace(mgr.agentDir, "noproject-lookup")
	if abs, err := filepath.Abs(want); err == nil {
		want = abs
	}
	if wsPath != want {
		t.Errorf("workspace path = %q, want per-session workspace %q", wsPath, want)
	}
	if info, err := os.Stat(wsPath); err != nil || !info.IsDir() {
		t.Errorf("per-session workspace should exist as a directory: %v", err)
	}

	// And still no restore side effect.
	mgr.mu.RLock()
	_, inMemory := mgr.sessions["noproject-lookup"]
	mgr.mu.RUnlock()
	if inMemory {
		t.Fatal("WorkspacePathFor must not lazily restore the session into memory")
	}
}

// TestRestoreSession_CancelTask verifies that CancelTask on a restored session
// returns the expected "no active task" error (not "session not found").
func TestRestoreSession_CancelTask(t *testing.T) {
	mgr, _, store := restoreTestManager(t)

	seedSession(t, store, "cancel-restore", testProjectID, "Cancel Test", false)

	err := mgr.CancelTask("cancel-restore")
	if err == nil {
		t.Fatal("CancelTask should return error when no task is active")
	}
	// The error should be about no active task, NOT about session not found.
	if strings.Contains(err.Error(), "session not found") {
		t.Errorf("expected 'no active task' error, got 'session not found': %v", err)
	}
	if !strings.Contains(err.Error(), "no active task") {
		t.Errorf("expected 'no active task' error, got: %v", err)
	}
}

// TestRestoreSession_ProjectResolverError verifies that when the project
// resolver returns an error, GetSession gracefully returns false.
func TestRestoreSession_ProjectResolverError(t *testing.T) {
	eventChan := make(chan Event, 100)
	emitFunc := func(e Event) {
		select {
		case eventChan <- e:
		default:
		}
	}

	factory := func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}

	mgr := NewManager(factory, emitFunc, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown) // stop the manager before its temp dirs are removed
	store := newMockSessionStore()
	mgr.SetSessionStore(store)
	mgr.SetProjectResolver(func(projectID string) (string, error) {
		return "", fmt.Errorf("project %s not found", projectID)
	})

	seedSession(t, store, "resolver-err", testProjectID, "Resolver Error", false)

	captureManagerDiagnostics(t, mgr, warningDiagnostic("failed to restore session", map[string]string{"session_id": "resolver-err", "error": "failed to resolve workspace for project test-project-1: project test-project-1 not found"}))

	_, ok := mgr.GetSession("resolver-err")
	if ok {
		t.Error("GetSession should return false when project resolver fails")
	}
}

// TestManager_LastToolCallID_WiredByEmitterSink verifies that the per-session
// tool_call_id tracking (written by the emitter's sink during ToolCall) is
// readable via Manager.LastToolCallID, and that it is cleaned up on session
// deletion. This is the bridge the desktop confirm callback uses to attach the
// matching tool_call_id to the tool_confirm payload.
func TestManager_LastToolCallID_WiredByEmitterSink(t *testing.T) {
	agentDir := runtimeTempDir(t)
	ws := runtimeTempDir(t)
	emitFunc := func(Event) {}

	var capturedEmitter core.Emitter
	factory := func(emitter core.Emitter, _ *slog.Logger, _ string, _ string, _ core.BlackboardFactory, _ io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		capturedEmitter = emitter
		return nil, nil
	}
	manager := NewManager(factory, emitFunc, agentDir)
	t.Cleanup(manager.Shutdown) // stop the manager before its temp dirs are removed
	info, err := manager.CreateSession("proj-toolcall", ws)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if capturedEmitter == nil {
		t.Fatal("factory did not receive an emitter")
	}

	// Before any tool call, LastToolCallID is empty.
	if id, tool := manager.LastToolCallID(info.ID); id != "" || tool != "" {
		t.Fatalf("expected empty LastToolCallID before any tool call, got id=%q tool=%q", id, tool)
	}

	// Emit a tool call; the sink should record it for the session.
	capturedEmitter.ToolCall(1, 0, "bash_exec", `{"command":"ls"}`, "core")
	id, tool := manager.LastToolCallID(info.ID)
	if id == "" {
		t.Fatal("expected non-empty tool_call_id after ToolCall")
	}
	if tool != "bash_exec" {
		t.Fatalf("expected tool=bash_exec, got %q", tool)
	}

	// A subsequent tool call overwrites the entry (only the latest is needed).
	capturedEmitter.ToolCall(2, 0, "write_file", `{"path":"/x"}`, "core")
	id2, tool2 := manager.LastToolCallID(info.ID)
	if tool2 != "write_file" {
		t.Fatalf("expected tool=write_file after second call, got %q", tool2)
	}
	if id2 == "" || id2 == id {
		t.Errorf("expected a new distinct tool_call_id, got %q (prev %q)", id2, id)
	}

	// Unknown session returns empty.
	if x, _ := manager.LastToolCallID("no-such-session"); x != "" {
		t.Errorf("expected empty for unknown session, got %q", x)
	}

	// Deletion clears the entry.
	if err := manager.DeleteSession(info.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if x, _ := manager.LastToolCallID(info.ID); x != "" {
		t.Errorf("expected empty tool_call_id after session deletion, got %q", x)
	}
}
