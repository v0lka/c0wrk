package backend

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
	_ "modernc.org/sqlite"
)

type projectSwitchTestHarness struct {
	api          *FrontendAPI
	ctx          context.Context
	db           *sql.DB
	projectStore *project.SQLiteProjectStore
	sessionStore *session.SQLiteSessionStore
	projectID    string
	workspace    string
}

func openProjectSwitchTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		t.Fatalf("failed to enable WAL: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA foreign_keys=ON"); err != nil {
		_ = db.Close()
		t.Fatalf("failed to enable foreign keys: %v", err)
	}
	return db
}

func newProjectSwitchHarness(t *testing.T) *projectSwitchTestHarness {
	t.Helper()

	ctx := context.Background()
	db := openProjectSwitchTestDB(t)

	projectStore, err := project.NewSQLiteProjectStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create project store: %v", err)
	}

	sessionStore, err := session.NewSQLiteSessionStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create session store: %v", err)
	}

	agentDir := t.TempDir()
	projectManager := project.NewManager(projectStore, agentDir, nil)
	createdProject, err := projectManager.CreateProject("Switch Target", "")
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create test project: %v", err)
	}

	factory := func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}
	manager := session.NewManager(factory, func(session.Event) {}, agentDir)
	manager.SetSessionStore(sessionStore)
	manager.SetProjectResolver(func(projectID string) (string, error) {
		p, err := projectManager.GetProject(projectID)
		if err != nil || p == nil {
			return "", err
		}
		return p.WorkspacePath, nil
	})

	api := &FrontendAPI{
		app:            &Application{manager: manager},
		store:          sessionStore,
		projStore:      projectStore,
		projectManager: projectManager,
		agentDir:       agentDir,
		appCtx:         func() context.Context { return ctx },
	}
	api.seedPublished.Store(true)
	api.seedPublished.Store(true)

	return &projectSwitchTestHarness{
		api:          api,
		ctx:          ctx,
		db:           db,
		projectStore: projectStore,
		sessionStore: sessionStore,
		projectID:    createdProject.ID,
		workspace:    createdProject.WorkspacePath,
	}
}

func (h *projectSwitchTestHarness) close(t *testing.T) {
	t.Helper()
	// Shut down the session manager first so it closes every session's
	// log/dump file handle. On Windows TempDir cleanup fails (unlinkat
	// EBUSY) if any handle to the dumps/*.jsonl file is still open.
	if h.api != nil && h.api.app != nil && h.api.app.manager != nil {
		h.api.app.manager.Shutdown()
	}
	if err := h.db.Close(); err != nil {
		t.Fatalf("failed to close db: %v", err)
	}
}

func (h *projectSwitchTestHarness) saveUIState(t *testing.T, savedSessionID string) {
	t.Helper()
	err := h.projectStore.SaveUIState(h.ctx, project.ProjectUIState{
		ProjectID:      h.projectID,
		SavedSessionID: savedSessionID,
		OpenTabs:       []string{"README.md"},
		ActiveFile:     "README.md",
	})
	if err != nil {
		t.Fatalf("failed to save UI state: %v", err)
	}
}

func (h *projectSwitchTestHarness) loadUIState(t *testing.T) *project.ProjectUIState {
	t.Helper()
	state, err := h.projectStore.LoadUIState(h.ctx, h.projectID)
	if err != nil {
		t.Fatalf("failed to load UI state: %v", err)
	}
	if state == nil {
		t.Fatal("expected UI state to be present")
	}
	return state
}

func (h *projectSwitchTestHarness) seedSessionForProject(t *testing.T, projectID, id, createdAt, lastActiveAt string) {
	t.Helper()
	err := h.sessionStore.SaveSession(h.ctx, session.SessionInfo{
		ID:           id,
		ProjectID:    projectID,
		Name:         "Session " + id,
		CreatedAt:    createdAt,
		LastActiveAt: lastActiveAt,
	})
	if err != nil {
		t.Fatalf("failed to seed session %q: %v", id, err)
	}
}

func (h *projectSwitchTestHarness) seedSession(t *testing.T, id, createdAt, lastActiveAt string) {
	t.Helper()
	h.seedSessionForProject(t, h.projectID, id, createdAt, lastActiveAt)
}

func TestSaveAndGetProjectUIState_RoundTripOpenFilesAndSavedSession(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC()
	h.seedSession(t, "session-a", now.Add(-time.Hour).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339))

	err := h.api.SaveProjectUIState(ProjectUIStateRequest{
		ProjectID:      h.projectID,
		SavedSessionID: "session-a",
		OpenTabs:       []string{"README.md", "src/main.go"},
		ActiveFile:     "src/main.go",
	})
	if err != nil {
		t.Fatalf("SaveProjectUIState failed: %v", err)
	}

	restored, err := h.api.GetProjectUIState(h.projectID)
	if err != nil {
		t.Fatalf("GetProjectUIState failed: %v", err)
	}
	if restored == nil {
		t.Fatal("expected persisted project UI state")
	}
	if restored.ProjectID != h.projectID {
		t.Fatalf("project mismatch: got %q want %q", restored.ProjectID, h.projectID)
	}
	if restored.SavedSessionID != "session-a" {
		t.Fatalf("saved session mismatch: got %q", restored.SavedSessionID)
	}
	if len(restored.OpenTabs) != 2 || restored.OpenTabs[0] != "README.md" || restored.OpenTabs[1] != "src/main.go" {
		t.Fatalf("open tabs mismatch: %#v", restored.OpenTabs)
	}
	if restored.ActiveFile != "src/main.go" {
		t.Fatalf("active file mismatch: got %q", restored.ActiveFile)
	}
	if restored.UpdatedAt == "" {
		t.Fatal("expected updated_at to be populated")
	}
}

func TestSaveAndGetProjectUIState_NormalizesOpenTabsAndActiveFile(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	err := h.api.SaveProjectUIState(ProjectUIStateRequest{
		ProjectID:      h.projectID,
		SavedSessionID: "",
		OpenTabs:       []string{"", " README.md ", "README.md", "src/main.go", "src/main.go", "   "},
		ActiveFile:     "missing.go",
	})
	if err != nil {
		t.Fatalf("SaveProjectUIState failed: %v", err)
	}

	restored, err := h.api.GetProjectUIState(h.projectID)
	if err != nil {
		t.Fatalf("GetProjectUIState failed: %v", err)
	}
	if restored == nil {
		t.Fatal("expected persisted project UI state")
	}
	if len(restored.OpenTabs) != 2 || restored.OpenTabs[0] != "README.md" || restored.OpenTabs[1] != "src/main.go" {
		t.Fatalf("expected normalized unique open tabs, got %#v", restored.OpenTabs)
	}
	if restored.ActiveFile != "" {
		t.Fatalf("expected invalid active file to be cleared, got %q", restored.ActiveFile)
	}
}

func TestSaveAndGetProjectUIState_ProjectScopedIsolation(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	otherProject, err := h.api.projectManager.CreateProject("Other", "")
	if err != nil {
		t.Fatalf("failed to create second project: %v", err)
	}

	now := time.Now().UTC()
	h.seedSessionForProject(t, h.projectID, "p1-session", now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-90*time.Minute).Format(time.RFC3339))
	h.seedSessionForProject(t, otherProject.ID, "p2-session", now.Add(-time.Hour).Format(time.RFC3339), now.Add(-30*time.Minute).Format(time.RFC3339))

	if err := h.api.SaveProjectUIState(ProjectUIStateRequest{
		ProjectID:      h.projectID,
		SavedSessionID: "p1-session",
		OpenTabs:       []string{"project1.md"},
		ActiveFile:     "project1.md",
	}); err != nil {
		t.Fatalf("failed to save project one UI state: %v", err)
	}

	if err := h.api.SaveProjectUIState(ProjectUIStateRequest{
		ProjectID:      otherProject.ID,
		SavedSessionID: "p2-session",
		OpenTabs:       []string{"project2.md"},
		ActiveFile:     "project2.md",
	}); err != nil {
		t.Fatalf("failed to save project two UI state: %v", err)
	}

	stateOne, err := h.api.GetProjectUIState(h.projectID)
	if err != nil {
		t.Fatalf("failed to get project one UI state: %v", err)
	}
	stateTwo, err := h.api.GetProjectUIState(otherProject.ID)
	if err != nil {
		t.Fatalf("failed to get project two UI state: %v", err)
	}

	if stateOne == nil || stateTwo == nil {
		t.Fatalf("expected both project UI states to be present, got stateOne=%v stateTwo=%v", stateOne, stateTwo)
	}
	if stateOne.ProjectID == stateTwo.ProjectID {
		t.Fatalf("expected distinct projects, got %q", stateOne.ProjectID)
	}
	if stateOne.ActiveFile != "project1.md" || len(stateOne.OpenTabs) != 1 || stateOne.OpenTabs[0] != "project1.md" {
		t.Fatalf("unexpected project one restore payload: %+v", *stateOne)
	}
	if stateTwo.ActiveFile != "project2.md" || len(stateTwo.OpenTabs) != 1 || stateTwo.OpenTabs[0] != "project2.md" {
		t.Fatalf("unexpected project two restore payload: %+v", *stateTwo)
	}
}

func TestApplySavedProjectSwitchState_UsesSavedSessionWhenValid(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC()
	h.seedSession(t, "saved-valid", now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-2*time.Hour).Format(time.RFC3339))
	h.seedSession(t, "latest-other", now.Add(-time.Hour).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339))
	h.saveUIState(t, "saved-valid")

	h.api.applySavedProjectSwitchState(context.Background(), h.projectID)

	state := h.loadUIState(t)
	if state.SavedSessionID != "saved-valid" {
		t.Fatalf("expected valid saved session to win fallback order, got %q", state.SavedSessionID)
	}
}

func TestApplySavedProjectSwitchState_FallsBackToLatestWhenSavedMissing(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC()
	h.seedSession(t, "older", now.Add(-3*time.Hour).Format(time.RFC3339), now.Add(-3*time.Hour).Format(time.RFC3339))
	h.seedSession(t, "latest", now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-5*time.Minute).Format(time.RFC3339))
	h.saveUIState(t, "missing-session")

	h.api.applySavedProjectSwitchState(context.Background(), h.projectID)

	state := h.loadUIState(t)
	if state.SavedSessionID != "latest" {
		t.Fatalf("expected latest session fallback, got %q", state.SavedSessionID)
	}

	sessions, err := h.sessionStore.ListSessionsByProject(h.ctx, h.projectID)
	if err != nil {
		t.Fatalf("failed to list sessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected no new session creation when latest exists, got %d sessions", len(sessions))
	}
}

func TestApplySavedProjectSwitchState_CreatesSessionWhenProjectHasNone(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	h.saveUIState(t, "")

	h.api.applySavedProjectSwitchState(context.Background(), h.projectID)

	state := h.loadUIState(t)
	if state.SavedSessionID == "" {
		t.Fatal("expected fallback to create a new session and persist saved_session_id")
	}

	persisted, err := h.sessionStore.LoadSession(h.ctx, state.SavedSessionID)
	if err != nil {
		t.Fatalf("failed to load created fallback session: %v", err)
	}
	if persisted == nil {
		t.Fatal("expected created fallback session to be persisted")
	}
	if persisted.ProjectID != h.projectID {
		t.Fatalf("expected created session project_id %q, got %q", h.projectID, persisted.ProjectID)
	}
}

// TestDeleteProject_RemovesInMemorySessionsAndFiles verifies that deleting a
// project cleans up its in-memory sessions (closing file handles, cancelling
// active tasks) and removes each session's internal files, then removes the
// whole project directory tree from ~/.c0wrk.
func TestDeleteProject_RemovesInMemorySessionsAndFiles(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	// DeleteProject emits a frontend event; wire a no-op emitter.
	h.api.emitEvent = func(string, ...any) {}

	// Create a live (in-memory) session in the project.
	info, err := h.api.app.Manager().CreateSession(h.projectID, h.workspace)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	// The session dir (logs, etc.) must exist before deletion.
	sessionDir := config.SessionDir(h.api.agentDir, h.projectID, info.ID)
	logFile := config.SessionLogPathFor(h.api.agentDir, h.projectID, info.ID,
		config.DefaultSessionCompressionAlgorithm)
	if _, err := os.Stat(logFile); err != nil {
		t.Fatalf("session log file should exist before project deletion: %v", err)
	}

	projectDir := config.ProjectDir(h.api.agentDir, h.projectID)

	if err := h.api.DeleteProject(h.projectID); err != nil {
		t.Fatalf("DeleteProject failed: %v", err)
	}

	// The in-memory session must be gone.
	if _, exists := h.api.app.Manager().GetSession(info.ID); exists {
		t.Error("in-memory session should be removed on project deletion")
	}

	// The per-session directory (logs/dumps/plans/temp) must be removed.
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Errorf("session directory should be removed: %s (stat err=%v)", sessionDir, err)
	}

	// The entire project directory tree must be removed.
	if _, err := os.Stat(projectDir); !os.IsNotExist(err) {
		t.Errorf("project directory should be removed: %s (stat err=%v)", projectDir, err)
	}
}

// TestDeleteProject_RemovesStoreOnlySessionFiles verifies that deleting a
// project removes internal files for sessions that exist only in the store
// (never restored into memory). These files are removed as part of the project
// directory tree removal.
func TestDeleteProject_RemovesStoreOnlySessionFiles(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	h.api.emitEvent = func(string, ...any) {}

	storeSessionID := "store-only-session"
	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSession(t, storeSessionID, now, now)

	// Create the session's internal files on disk (as if a previous run had
	// created them) but do NOT restore the session into memory.
	sessionDir := config.SessionDir(h.api.agentDir, h.projectID, storeSessionID)
	logFile := config.SessionLogPathFor(h.api.agentDir, h.projectID, storeSessionID,
		config.DefaultSessionCompressionAlgorithm)
	if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err != nil {
		t.Fatalf("mkdir log dir: %v", err)
	}
	if err := os.WriteFile(logFile, []byte("old log"), 0o644); err != nil {
		t.Fatalf("write log file: %v", err)
	}

	if err := h.api.DeleteProject(h.projectID); err != nil {
		t.Fatalf("DeleteProject failed: %v", err)
	}

	// The store-only session's files are removed with the project dir tree.
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Errorf("store-only session directory should be removed: %s (stat err=%v)", sessionDir, err)
	}
}

// TestSwitchProject_AlreadyActive_EmitsSwitchedEvent pins the reconciliation
// contract for the idempotent path: SwitchProject(same id) must STILL emit
// project:switched. A frontend whose local activeProjectId went stale (e.g.
// after a failed or interleaved toggle) reconciles exclusively via its
// project:switched subscription — without the event, every later toggle that
// reaches the backend takes the early return, the backend never re-syncs the
// frontend, ListDirectory keeps rejecting the frontend's rootPath ("path
// outside project workspace") and @-file completions in the chat input stay
// empty until an app restart.
func TestSwitchProject_AlreadyActive_EmitsSwitchedEvent(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	// Seed a session so applySavedProjectSwitchState resolves a fallback
	// without creating one through the nil-orchestrator factory.
	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSession(t, "session-a", now, now)

	switched := 0
	h.api.emitEvent = func(name string, _ ...any) {
		if name == EventProjectSwitched {
			switched++
		}
	}
	// The harness Application has no real builder; switchProjectActivate
	// calls SetMCPWorkDir on it. Without an override, builder() returns an
	// interface holding a typed-nil *core.OrchestratorBuilder which passes
	// the nil check and panics on the nil receiver.
	h.api.builderOverride = &mockBuilder{}
	t.Cleanup(func() {
		h.api.watcherMu.Lock()
		defer h.api.watcherMu.Unlock()
		if h.api.watcher != nil {
			_ = h.api.watcher.Close()
			h.api.watcher = nil
		}
	})

	// First switch: full activation path, emits once.
	if err := h.api.SwitchProject(h.projectID); err != nil {
		t.Fatalf("SwitchProject: %v", err)
	}
	if switched != 1 {
		t.Fatalf("expected 1 project:switched after full switch, got %d", switched)
	}

	// Idempotent re-switch: must still emit so a desynced frontend reconciles.
	if err := h.api.SwitchProject(h.projectID); err != nil {
		t.Fatalf("SwitchProject (already active): %v", err)
	}
	if switched != 2 {
		t.Fatalf("expected project:switched on the already-active path, got %d events", switched)
	}
}

// TestSwitchProject_ConcurrentSwitchesSerialize pins the backend-side switch
// serialization contract. Wails runs each binding call in its own goroutine,
// so two rapid CHAT↔CODE toggles arrive on two goroutines. Without serializing
// the SwitchProject body, the switches interleave inside the backend and a
// slower EARLIER switch can overwrite activeProjectID after a later switch has
// already completed — the backend ends on the older project while the
// frontend's serialized switch chain believes the newer one. Every subsequent
// ListDirectory against the frontend's rootPath then fails containment
// ("path outside project workspace") and @-file completions stay empty until
// an app restart.
func TestSwitchProject_ConcurrentSwitchesSerialize(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	second, err := h.api.projectManager.CreateProject("Switch Target 2", "")
	if err != nil {
		t.Fatalf("failed to create second test project: %v", err)
	}

	h.api.emitEvent = func(string, ...any) {}
	h.api.builderOverride = &mockBuilder{}
	t.Cleanup(func() {
		h.api.watcherMu.Lock()
		defer h.api.watcherMu.Unlock()
		if h.api.watcher != nil {
			_ = h.api.watcher.Close()
			h.api.watcher = nil
		}
	})

	// Block the FIRST switch mid-body (inside switchMu) and only let it finish
	// after the second switch has been dispatched. The hook runs once; later
	// switches pass through unblocked.
	inFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	var hookOnce sync.Once
	h.api.switchInProgressHook = func(string) {
		hookOnce.Do(func() {
			close(inFirst)
			<-releaseFirst
		})
	}

	errFirst := make(chan error, 1)
	go func() { errFirst <- h.api.SwitchProject(h.projectID) }()
	<-inFirst // first switch is mid-body, holding switchMu

	// The entry hook tells us the second switch actually reached
	// SwitchProject (before the switch lock), so the exclusion check below is a
	// handshake: once it is inside, the only way it could have completed is by
	// acquiring switchMu, which the first switch holds until releaseFirst.
	secondEntered := make(chan struct{}, 1)
	h.api.switchEnterHook = func(id string) {
		if id != second.ID {
			return
		}
		select {
		case secondEntered <- struct{}{}:
		default:
		}
	}
	errSecond := make(chan error, 1)
	go func() { errSecond <- h.api.SwitchProject(second.ID) }()
	enterWatchdog := time.NewTimer(10 * time.Second)
	defer enterWatchdog.Stop()
	select {
	case <-secondEntered:
	case <-enterWatchdog.C:
		close(releaseFirst)
		t.Fatal("hang: the second switch never reached SwitchProject")
	}

	// While the first switch is in progress the second must NOT be able to
	// complete: switchMu must exclude it.
	select {
	case err := <-errSecond:
		t.Fatalf("second switch completed while first was still in progress (switch serialization broken): %v", err)
	default:
		// Expected: second switch is blocked on switchMu.
	}

	close(releaseFirst)
	if err := <-errFirst; err != nil {
		t.Fatalf("first SwitchProject: %v", err)
	}
	if err := <-errSecond; err != nil {
		t.Fatalf("second SwitchProject: %v", err)
	}

	// The LAST-arrived switch must always win. Without serialization, the
	// interleaved first switch's activate step could land after the second
	// switch completed, leaving the backend on h.projectID.
	if got := activeProjectIDForTest(h.api); got != second.ID {
		t.Fatalf("backend ended on project %q, want the last-arrived switch target %q", got, second.ID)
	}
}

func activeProjectIDForTest(f *FrontendAPI) string {
	f.activeProjectMu.RLock()
	defer f.activeProjectMu.RUnlock()
	return f.activeProjectID
}

// TestGetSessionWorkspace_NoProject_ForeignSessionDoesNotLeak pins the CHAT
// mode isolation guard: while No Project is active, GetSessionWorkspace must
// never return the registered workspace of a session that belongs to a REAL
// project. The old unconditional short-circuit (activeProjectID == NoProjectID
// ⇒ return wsPath) let a stale cross-project activeSessionId set the file-tree
// root outside the No Project tree — ListDirectory then rejected that root on
// every call and @-file completions died until an app restart.
func TestGetSessionWorkspace_NoProject_ForeignSessionDoesNotLeak(t *testing.T) {
	base := t.TempDir()
	realWS := filepath.Join(base, "real", "workspace")
	if err := os.MkdirAll(realWS, 0o755); err != nil {
		t.Fatalf("mkdir real workspace: %v", err)
	}

	factory := func(core.Emitter, *slog.Logger, string, string, core.BlackboardFactory, io.Writer, *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}
	manager := session.NewManager(factory, func(session.Event) {}, base)
	t.Cleanup(manager.Shutdown)

	// A session registered under a real project with a real workspace.
	created, err := manager.CreateSession("real-project", realWS)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	f := &FrontendAPI{
		app:       &Application{manager: manager},
		agentDir:  base,
		emitEvent: func(string, ...any) {},
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	f.activeProjectMu.Lock()
	f.activeProjectID = project.NoProjectID
	f.activeProjectPath = filepath.Join(base, "__no_project__")
	f.activeProjectMu.Unlock()

	got, err := f.GetSessionWorkspace(created.ID)
	if err != nil {
		t.Fatalf("GetSessionWorkspace: %v", err)
	}
	want, absErr := filepath.Abs(config.NoProjectSessionWorkspace(base, created.ID))
	if absErr != nil {
		t.Fatalf("abs: %v", absErr)
	}
	if got != want {
		t.Fatalf("foreign session leaked real workspace into CHAT mode: got %q, want derived No Project path %q", got, want)
	}
}

// seedArchivedSession stores a store-only session row with archived=true.
func (h *projectSwitchTestHarness) seedArchivedSession(t *testing.T, id, createdAt, lastActiveAt string) {
	t.Helper()
	err := h.sessionStore.SaveSession(h.ctx, session.SessionInfo{
		ID:           id,
		ProjectID:    h.projectID,
		Name:         "Session " + id,
		CreatedAt:    createdAt,
		LastActiveAt: lastActiveAt,
		Archived:     true,
	})
	if err != nil {
		t.Fatalf("failed to seed archived session %q: %v", id, err)
	}
}

// TestResolveSavedSessionForProject_SkipsArchived pins the restore contract:
// an archived session is read-only and hidden, so a saved selection pointing
// at it must be rejected — both via the session list and via the lazy
// store-restore fallback (archived sessions remain restorable by design).
func TestResolveSavedSessionForProject_SkipsArchived(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC()
	h.seedArchivedSession(t, "archived-saved", now.Add(-time.Hour).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339))
	h.seedSession(t, "live-session", now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-2*time.Minute).Format(time.RFC3339))

	got, err := h.api.resolveSavedSessionForProject(context.Background(), h.projectID, "archived-saved")
	if err != nil {
		t.Fatalf("resolveSavedSessionForProject(archived-saved): %v", err)
	}
	if got != "" {
		t.Fatalf("archived session must not resolve as saved selection, got %q", got)
	}
	got, err = h.api.resolveSavedSessionForProject(context.Background(), h.projectID, "live-session")
	if err != nil {
		t.Fatalf("resolveSavedSessionForProject(live-session): %v", err)
	}
	if got != "live-session" {
		t.Fatalf("live session must resolve, got %q", got)
	}
}

// TestResolveLatestSessionForProject_SkipsArchived verifies the latest-session
// fallback never picks an archived session, even when it is the most recently
// active one.
func TestResolveLatestSessionForProject_SkipsArchived(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC()
	h.seedArchivedSession(t, "archived-latest", now.Add(-time.Hour).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339))
	h.seedSession(t, "live-older", now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-5*time.Minute).Format(time.RFC3339))

	if got := h.api.resolveLatestSessionForProject(context.Background(), h.projectID); got != "live-older" {
		t.Fatalf("latest fallback must skip archived sessions: got %q, want %q", got, "live-older")
	}
}

// TestResolveLatestSessionForProject_AllArchivedReturnsEmpty verifies the
// fallback yields nothing when every session of the project is archived.
func TestResolveLatestSessionForProject_AllArchivedReturnsEmpty(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC().Format(time.RFC3339)
	h.seedArchivedSession(t, "archived-a", now, now)
	h.seedArchivedSession(t, "archived-b", now, now)

	if got := h.api.resolveLatestSessionForProject(context.Background(), h.projectID); got != "" {
		t.Fatalf("all-archived project must have no latest fallback, got %q", got)
	}
}

// TestApplySavedProjectSwitchState_SkipsArchivedSavedSession verifies the
// end-to-end project-switch restore: a saved selection pointing at an archived
// session falls back to the latest live session.
func TestApplySavedProjectSwitchState_SkipsArchivedSavedSession(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC()
	h.seedArchivedSession(t, "saved-archived", now.Add(-time.Hour).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339))
	h.seedSession(t, "live-latest", now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-5*time.Minute).Format(time.RFC3339))
	h.saveUIState(t, "saved-archived")

	h.api.applySavedProjectSwitchState(context.Background(), h.projectID)

	state := h.loadUIState(t)
	if state.SavedSessionID != "live-latest" {
		t.Fatalf("expected fallback to latest live session, got %q", state.SavedSessionID)
	}
}

// TestSaveProjectActiveSession_PreservesOpenTabsAndActiveFile pins the
// targeted-write contract: switching the saved session must not clobber the
// previously persisted open tabs / active file.
func TestSaveProjectActiveSession_PreservesOpenTabsAndActiveFile(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC()
	h.seedSession(t, "session-a", now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-2*time.Hour).Format(time.RFC3339))
	h.seedSession(t, "session-b", now.Add(-time.Hour).Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339))

	if err := h.api.SaveProjectUIState(ProjectUIStateRequest{
		ProjectID:      h.projectID,
		SavedSessionID: "session-a",
		OpenTabs:       []string{"README.md", "src/main.go"},
		ActiveFile:     "src/main.go",
	}); err != nil {
		t.Fatalf("failed to save initial UI state: %v", err)
	}

	if err := h.api.SaveProjectActiveSession(h.projectID, "session-b"); err != nil {
		t.Fatalf("SaveProjectActiveSession: %v", err)
	}

	state := h.loadUIState(t)
	if state.SavedSessionID != "session-b" {
		t.Fatalf("SavedSessionID mismatch: got %q, want %q", state.SavedSessionID, "session-b")
	}
	if len(state.OpenTabs) != 2 || state.OpenTabs[0] != "README.md" || state.OpenTabs[1] != "src/main.go" {
		t.Fatalf("OpenTabs must be preserved, got %#v", state.OpenTabs)
	}
	if state.ActiveFile != "src/main.go" {
		t.Fatalf("ActiveFile must be preserved, got %q", state.ActiveFile)
	}
}

// TestSaveProjectActiveSession_InsertsRowWhenMissing verifies the RPC creates
// a UI-state row (with empty tabs) when the project has none yet.
func TestSaveProjectActiveSession_InsertsRowWhenMissing(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSession(t, "session-a", now, now)

	if err := h.api.SaveProjectActiveSession(h.projectID, "session-a"); err != nil {
		t.Fatalf("SaveProjectActiveSession: %v", err)
	}

	state := h.loadUIState(t)
	if state.SavedSessionID != "session-a" {
		t.Fatalf("SavedSessionID mismatch: got %q", state.SavedSessionID)
	}
	if len(state.OpenTabs) != 0 || state.ActiveFile != "" {
		t.Fatalf("fresh row must have empty tabs/active file, got tabs=%#v active=%q", state.OpenTabs, state.ActiveFile)
	}
}

// TestSaveProjectActiveSession_RejectsUnknownProject verifies the project is
// validated before writing (project_ui_state has an FK to projects).
func TestSaveProjectActiveSession_RejectsUnknownProject(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	if err := h.api.SaveProjectActiveSession("missing-project", "session-a"); err == nil {
		t.Fatal("expected an error for an unknown project")
	}
	if err := h.api.SaveProjectActiveSession("", "session-a"); err == nil {
		t.Fatal("expected an error for an empty project id")
	}
}

// TestSaveProjectActiveSession_ArchivedSelectionNormalizesToEmpty verifies an
// archived (or otherwise unresolvable) selection is never persisted: it
// normalizes to empty so the next project switch falls back to a live session.
func TestSaveProjectActiveSession_ArchivedSelectionNormalizesToEmpty(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	now := time.Now().UTC()
	h.seedSession(t, "session-a", now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-2*time.Hour).Format(time.RFC3339))
	h.seedArchivedSession(t, "archived-b", now.Add(-time.Hour).Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339))
	h.saveUIState(t, "session-a")

	if err := h.api.SaveProjectActiveSession(h.projectID, "archived-b"); err != nil {
		t.Fatalf("SaveProjectActiveSession: %v", err)
	}

	state := h.loadUIState(t)
	if state.SavedSessionID != "" {
		t.Fatalf("archived selection must normalize to empty, got %q", state.SavedSessionID)
	}
	if len(state.OpenTabs) != 1 || state.OpenTabs[0] != "README.md" || state.ActiveFile != "README.md" {
		t.Fatalf("OpenTabs/ActiveFile must be preserved, got tabs=%#v active=%q", state.OpenTabs, state.ActiveFile)
	}
}

// TestSwitchProject_PersistsLastActiveProjectIDAcrossReopen pins the restart
// contract: SwitchProject persists the destination project (including the No
// Project pseudo-project) into app_state, and GetLastActiveProjectID returns
// it after the database is closed and reopened (simulated app restart).
func TestSwitchProject_PersistsLastActiveProjectIDAcrossReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "last_active.db")

	openStores := func(t *testing.T) (*sql.DB, *project.SQLiteProjectStore, *session.SQLiteSessionStore) {
		t.Helper()
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("failed to open db: %v", err)
		}
		db.SetMaxOpenConns(1)
		for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON"} {
			if _, err := db.ExecContext(ctx, pragma); err != nil {
				_ = db.Close()
				t.Fatalf("failed to apply %q: %v", pragma, err)
			}
		}
		projectStore, err := project.NewSQLiteProjectStore(db)
		if err != nil {
			_ = db.Close()
			t.Fatalf("failed to create project store: %v", err)
		}
		sessionStore, err := session.NewSQLiteSessionStore(db)
		if err != nil {
			_ = db.Close()
			t.Fatalf("failed to create session store: %v", err)
		}
		return db, projectStore, sessionStore
	}

	db, projectStore, sessionStore := openStores(t)

	agentDir := t.TempDir()
	projectManager := project.NewManager(projectStore, agentDir, nil)
	createdProject, err := projectManager.CreateProject("Restart Target", "")
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create test project: %v", err)
	}
	if _, err := projectManager.EnsureNoProject(); err != nil {
		_ = db.Close()
		t.Fatalf("failed to ensure No Project: %v", err)
	}

	factory := func(core.Emitter, *slog.Logger, string, string, core.BlackboardFactory, io.Writer, *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		// A bare orchestrator: the No Project restore path calls
		// SetNoProjectMode on it, which is nil-safe for the zero value.
		return &core.Orchestrator{}, nil
	}
	manager := session.NewManager(factory, func(session.Event) {}, agentDir)
	defer manager.Shutdown()
	manager.SetSessionStore(sessionStore)
	manager.SetProjectResolver(func(projectID string) (string, error) {
		p, err := projectManager.GetProject(projectID)
		if err != nil || p == nil {
			return "", err
		}
		return p.WorkspacePath, nil
	})

	api := &FrontendAPI{
		app:            &Application{manager: manager},
		store:          sessionStore,
		projStore:      projectStore,
		projectManager: projectManager,
		agentDir:       agentDir,
		appCtx:         func() context.Context { return ctx },
		emitEvent:      func(string, ...any) {},
		// Without an override, builder() returns a typed-nil that panics in
		// switchProjectActivate (see TestSwitchProject_AlreadyActive_EmitsSwitchedEvent).
		builderOverride: &mockBuilder{},
	}
	api.seedPublished.Store(true)
	api.seedPublished.Store(true)
	defer func() {
		api.watcherMu.Lock()
		defer api.watcherMu.Unlock()
		if api.watcher != nil {
			_ = api.watcher.Close()
			api.watcher = nil
		}
	}()

	// Seed sessions so applySavedProjectSwitchState resolves a fallback
	// without creating one through the nil-orchestrator factory (also for
	// No Project, whose fallback would otherwise hit CreateSession).
	now := time.Now().UTC().Format(time.RFC3339)
	if err := sessionStore.SaveSession(ctx, session.SessionInfo{
		ID: "session-a", ProjectID: createdProject.ID, Name: "Session session-a",
		CreatedAt: now, LastActiveAt: now,
	}); err != nil {
		t.Fatalf("failed to seed session: %v", err)
	}
	if err := sessionStore.SaveSession(ctx, session.SessionInfo{
		ID: "session-np", ProjectID: project.NoProjectID, Name: "Session session-np",
		CreatedAt: now, LastActiveAt: now,
	}); err != nil {
		t.Fatalf("failed to seed No Project session: %v", err)
	}

	if err := api.SwitchProject(createdProject.ID); err != nil {
		t.Fatalf("SwitchProject: %v", err)
	}
	if got := api.GetLastActiveProjectID(); got != createdProject.ID {
		t.Fatalf("last active project after switch: got %q, want %q", got, createdProject.ID)
	}

	// Switching to No Project must persist the pseudo-project id as well.
	if err := api.SwitchProject(project.NoProjectID); err != nil {
		t.Fatalf("SwitchProject(No Project): %v", err)
	}
	if got := api.GetLastActiveProjectID(); got != project.NoProjectID {
		t.Fatalf("last active project after No Project switch: got %q, want %q", got, project.NoProjectID)
	}

	if err := db.Close(); err != nil {
		t.Fatalf("failed to close db: %v", err)
	}

	// Simulated restart: brand-new DB handle and store over the same file.
	db2, projectStore2, _ := openStores(t)
	defer func() { _ = db2.Close() }()
	restarted := &FrontendAPI{projStore: projectStore2}
	restarted.seedPublished.Store(true)
	restarted.seedPublished.Store(true)
	if got := restarted.GetLastActiveProjectID(); got != project.NoProjectID {
		t.Fatalf("last active project after reopen: got %q, want %q", got, project.NoProjectID)
	}
}

// TestGetLastActiveProjectID_EmptyWhenNeverPersisted verifies the accessor is
// empty (not an error) before any project switch was persisted.
func TestGetLastActiveProjectID_EmptyWhenNeverPersisted(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)

	if got := h.api.GetLastActiveProjectID(); got != "" {
		t.Fatalf("expected empty last active project id before any switch, got %q", got)
	}
}

// TestActiveProjectDir verifies the dialog default-directory accessor: a real
// active project exposes its workspace path, while the No Project
// pseudo-project and the no-active-project state yield "" so callers fall
// back to their own memory instead of c0wrk-internal data directories.
func TestActiveProjectDir(t *testing.T) {
	tests := []struct {
		name string
		api  *FrontendAPI
		want string
	}{
		{
			name: "no active project",
			api:  &FrontendAPI{},
			want: "",
		},
		{
			name: "No Project pseudo-project yields empty",
			api:  &FrontendAPI{activeProjectID: project.NoProjectID, activeProjectPath: "/data/__no_project__"},
			want: "",
		},
		{
			name: "real project yields its workspace path",
			api:  &FrontendAPI{activeProjectID: "proj-1", activeProjectPath: "/ws/checkout"},
			want: "/ws/checkout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.api.ActiveProjectDir(); got != tt.want {
				t.Errorf("ActiveProjectDir() = %q, want %q", got, tt.want)
			}
		})
	}
}

// closeSwitchTestWatcher tears down the workspace watcher a successful switch
// leaves behind so the test does not leak an fsnotify handle.
func closeSwitchTestWatcher(t *testing.T, api *FrontendAPI) {
	t.Helper()
	api.watcherMu.Lock()
	defer api.watcherMu.Unlock()
	if api.watcher != nil {
		_ = api.watcher.Close()
		api.watcher = nil
	}
}

// prepareAtomicSwitchHarness wires the minimum scaffolding a full SwitchProject
// needs: a non-nil event sink and a builder override (so switchProjectActivate
// does not panic on the harness's typed-nil builder), plus a watcher cleanup.
// It seeds a session for the harness project so the post-switch session
// fallback resolves without hitting the nil-orchestrator factory.
func prepareAtomicSwitchHarness(t *testing.T, h *projectSwitchTestHarness) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSession(t, "session-a", now, now)
	h.api.emitEvent = func(string, ...any) {}
	h.api.builderOverride = &mockBuilder{}
	t.Cleanup(func() { closeSwitchTestWatcher(t, h.api) })
}

// TestSwitchProject_VectorSetupFailureLeavesPreviousProjectActive pins the
// atomic-activation contract: the fallible vector-setup step runs BEFORE the
// activation commit, so when it fails the backend must remain on the
// previously-active project (no half-switched activeProjectID/Path divergence
// from the frontend, which reads a non-nil RPC error as "switch did not
// happen") and return the error to the caller.
func TestSwitchProject_VectorSetupFailureLeavesPreviousProjectActive(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	prepareAtomicSwitchHarness(t, h)

	target, err := h.api.projectManager.CreateProject("Switch Target Fail", "")
	if err != nil {
		t.Fatalf("failed to create target project: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSessionForProject(t, target.ID, "session-target", now, now)

	// Activate the first project so there IS a previous project to fall back on.
	if err := h.api.SwitchProject(h.projectID); err != nil {
		t.Fatalf("initial SwitchProject: %v", err)
	}

	switched := 0
	h.api.emitEvent = func(name string, _ ...any) {
		if name == EventProjectSwitched {
			switched++
		}
	}
	h.api.switchProjectSetupVectorFn = func(ctx context.Context, p *project.ProjectInfo) error {
		return errors.New("vector init boom")
	}

	if err := h.api.SwitchProject(target.ID); err == nil {
		t.Fatal("expected SwitchProject to fail when the vector setup step fails")
	}

	if got := activeProjectIDForTest(h.api); got != h.projectID {
		t.Fatalf("activeProjectID = %q after failed switch, want previous project %q", got, h.projectID)
	}
	h.api.activeProjectMu.RLock()
	gotPath := h.api.activeProjectPath
	h.api.activeProjectMu.RUnlock()
	if gotPath != h.workspace {
		t.Fatalf("activeProjectPath = %q after failed switch, want previous workspace %q", gotPath, h.workspace)
	}

	if switched != 0 {
		t.Fatalf("project:switched emitted %d time(s) on a failed switch, want 0", switched)
	}
}

// TestSwitchProject_RetryAfterLateStepFailureSucceeds pins that a late-step
// failure leaves no half-switched state: once the cause is fixed, switching to
// the same target succeeds and the backend lands on it (and only then announces
// project:switched).
func TestSwitchProject_RetryAfterLateStepFailureSucceeds(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	prepareAtomicSwitchHarness(t, h)

	target, err := h.api.projectManager.CreateProject("Switch Target Retry", "")
	if err != nil {
		t.Fatalf("failed to create target project: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSessionForProject(t, target.ID, "session-target", now, now)

	if err := h.api.SwitchProject(h.projectID); err != nil {
		t.Fatalf("initial SwitchProject: %v", err)
	}

	switched := 0
	h.api.emitEvent = func(name string, _ ...any) {
		if name == EventProjectSwitched {
			switched++
		}
	}
	failing := true
	h.api.switchProjectSetupVectorFn = func(ctx context.Context, p *project.ProjectInfo) error {
		if failing {
			return errors.New("vector init boom")
		}
		return nil
	}

	if err := h.api.SwitchProject(target.ID); err == nil {
		t.Fatal("expected the first switch to fail")
	}
	if got := activeProjectIDForTest(h.api); got != h.projectID {
		t.Fatalf("activeProjectID = %q after failed switch, want %q", got, h.projectID)
	}

	// "Fix" the cause and retry: no half-switched state must block it.
	failing = false
	if err := h.api.SwitchProject(target.ID); err != nil {
		t.Fatalf("retry SwitchProject after fix: %v", err)
	}
	if got := activeProjectIDForTest(h.api); got != target.ID {
		t.Fatalf("activeProjectID = %q after successful retry, want %q", got, target.ID)
	}
	if switched != 1 {
		t.Fatalf("expected exactly 1 project:switched (the successful retry), got %d", switched)
	}
}

// TestSwitchProject_AcquireSwitchLockTimesOut pins the bounded-wait contract:
// when an in-flight switch holds switchMu past the deadline, a second switch
// returns a timeout error instead of blocking forever behind it.
func TestSwitchProject_AcquireSwitchLockTimesOut(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	prepareAtomicSwitchHarness(t, h)
	// This test exercises lock acquisition, not activation or auto-fetch.
	// The already-active path still takes switchMu and the in-progress hook,
	// but leaves no fire-and-forget fetch reading the logger during cleanup.
	h.api.activeProjectMu.Lock()
	h.api.activeProjectID = h.projectID
	h.api.activeProjectPath = h.workspace
	h.api.activeProjectMu.Unlock()
	captureMiscDiagnostics(t, h.api,
		miscExpectedDiagnostic{
			message: "SwitchProject: timed out waiting for an in-flight switch",
			attrs:   map[string]string{"project": h.projectID, "error": errSwitchLockTimeout.Error()},
		},
		// The timeout now carries an offline-diagnosis goroutine dump: the
		// holder has outlived the whole acquisition budget, and the dump is
		// the only artifact that names the stuck line on an unreachable
		// machine. The stack content is inherently variable (addresses,
		// goroutine ids), so the contract is pinned via a matcher on the
		// invariant parts.
		miscExpectedDiagnostic{
			message: "SwitchProject: switchMu still held; goroutine dump for offline diagnosis",
			match: func(got miscExpectedDiagnostic) bool {
				if got.attrs["project"] != h.projectID {
					return false
				}
				if got.attrs["dump_truncated"] != "false" {
					return false
				}
				stacks := got.attrs["stacks"]
				return strings.Contains(stacks, "goroutine ") &&
					strings.Contains(stacks, "dumpBusySwitchHolders") &&
					strings.Contains(stacks, "TestSwitchProject_AcquireSwitchLockTimesOut")
			},
		})

	// The bounded-acquire failure must be user-visible: record the emitted
	// runtime_error (the only channel that reaches the user — the toggle's own
	// promise rejection is swallowed by the frontend).
	var busyErrors atomic.Int32
	h.api.emitEvent = func(name string, _ ...any) {
		if name == EventRuntimeError {
			busyErrors.Add(1)
		}
	}

	h.api.switchLockTimeoutOverride = 200 * time.Millisecond

	inFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	var once sync.Once
	h.api.switchInProgressHook = func(string) {
		once.Do(func() {
			close(inFirst)
			<-releaseFirst
		})
	}

	errFirst := make(chan error, 1)
	go func() { errFirst <- h.api.SwitchProject(h.projectID) }()
	<-inFirst // first switch is mid-body, holding switchMu

	start := time.Now()
	err := h.api.SwitchProject(h.projectID)
	elapsed := time.Since(start)

	// Always release the first switch before failing the test, so the helper
	// goroutine cannot leak.
	close(releaseFirst)
	if firstErr := <-errFirst; firstErr != nil {
		t.Fatalf("first SwitchProject: %v", firstErr)
	}

	if err == nil {
		t.Fatal("expected the second SwitchProject to time out, got nil error")
	}
	if !errors.Is(err, errSwitchLockTimeout) {
		t.Fatalf("second SwitchProject error = %v, want errSwitchLockTimeout", err)
	}
	if !strings.Contains(err.Error(), "timed out waiting for in-flight switch") {
		t.Fatalf("timeout error message = %q, want it to mention the in-flight switch", err.Error())
	}
	if elapsed > time.Second {
		t.Fatalf("second SwitchProject blocked for %v, want it bounded by the 200ms deadline", elapsed)
	}
	if got := busyErrors.Load(); got != 1 {
		t.Fatalf("runtime_error emissions = %d, want exactly 1 — the bounded-acquire failure must reach the user", got)
	}
}

// TestProgressFraction pins the indexing-progress unit contract: the
// vector_index:status event's Progress field MUST be a fraction in [0,1], not
// a 0–100 percentage. The frontend renders the status-bar fill as
// `progress * 100` percent (IndexingStatus.tsx), exactly like
// GetVectorIndexStatus; regressing to a percentage makes the bar read full as
// soon as ~1% of files are indexed and pin it there until indexing finishes.
func TestProgressFraction(t *testing.T) {
	tests := []struct {
		name    string
		indexed int
		total   int
		want    float64
	}{
		{"unknown total yields zero", 0, 0, 0},
		{"nothing indexed", 0, 200, 0},
		{"one percent is not full", 2, 200, 0.01},
		{"halfway", 100, 200, 0.5},
		{"complete", 200, 200, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := progressFraction(tt.indexed, tt.total)
			if diff := got - tt.want; diff < -1e-9 || diff > 1e-9 {
				t.Fatalf("progressFraction(%d, %d) = %v, want %v", tt.indexed, tt.total, got, tt.want)
			}
			if got > 1 {
				t.Fatalf("progressFraction must never exceed 1 (fraction, not percent); got %v", got)
			}
		})
	}
}

// DeleteProject must reject the No Project pseudo-project BEFORE any
// destructive work: pre-#92 the in-memory session teardown loop (which
// removes each CHAT session's on-disk workspace) ran ahead of the manager's
// rejection, so a forged DeleteProject(NoProjectID) wrecked every loaded
// CHAT session and THEN returned an error.
func TestDeleteProject_NoProject_RejectedBeforeSessionTeardown(t *testing.T) {
	base := t.TempDir()
	factory := func(core.Emitter, *slog.Logger, string, string, core.BlackboardFactory, io.Writer, *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		// Non-nil: CreateSession calls SetNoProjectMode on the orchestrator
		// for CHAT sessions. The zero value is fine (nil registry is guarded).
		return &core.Orchestrator{}, nil
	}
	manager := session.NewManager(factory, func(session.Event) {}, base)
	t.Cleanup(manager.Shutdown)

	created, err := manager.CreateSession(project.NoProjectID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// A No-Project session's workspace is deterministic.
	chatWS := config.NoProjectSessionWorkspace(base, created.ID)
	if _, statErr := os.Stat(chatWS); statErr != nil {
		t.Fatalf("session workspace missing after create: %v", statErr)
	}

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := project.NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("project store: %v", err)
	}
	projMgr := project.NewManager(store, base, nil)

	f := &FrontendAPI{
		app:            &Application{manager: manager},
		agentDir:       base,
		projectManager: projMgr,
		emitEvent:      func(string, ...any) {},
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	for _, id := range []string{project.NoProjectID, ""} {
		if err := f.DeleteProject(id); err == nil {
			t.Fatalf("DeleteProject(%q) must be rejected", id)
		}
	}

	// The CHAT session's on-disk workspace survived the rejected deletion.
	if _, statErr := os.Stat(chatWS); statErr != nil {
		t.Fatalf("rejected deletion destroyed the session workspace: %v", statErr)
	}
	if manager.HasSession(created.ID) != true {
		t.Fatal("rejected deletion removed the in-memory session")
	}
}
