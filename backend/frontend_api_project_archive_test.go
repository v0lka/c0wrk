package backend

// Project-archive integration tests (ADR-169 D1/D3/D4/D5 — step 4 of the
// archive/delete roadmap). Everything runs against the same
// projectSwitchTestHarness the DeleteProject tests use; the worktree gate
// test runs against wtHarness (real git) in frontend_api_worktrees_test.go.

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
)

// newArchiveHarness wraps newProjectSwitchHarness with the archive tests'
// standard wiring: a no-op event emitter and a discard logger — the tests
// deliberately exercise refusal paths whose production Warns are the
// designed diagnostics, asserted here through the typed errors and event
// counts instead of stderr.
func newArchiveHarness(t *testing.T) *projectSwitchTestHarness {
	t.Helper()
	h := newProjectSwitchHarness(t)
	h.api.emitEvent = func(string, ...any) {}
	h.api.logger = slog.New(slog.DiscardHandler)
	return h
}

// archiveTestSetup seeds the harness project's archivable footprint:
// an internal Workspace/ file, a vector_index tree, the worktrees container
// with only the repository marker (the released state the gate admits), an
// in-memory session (live logs) and a store-only session (stale logs plus
// the per-session workspace entry the sweep must keep).
type archiveFootprint struct {
	workspaceFile  string
	vectorIndexDir string
	worktreesDir   string

	liveSessionID    string
	liveLogs         string
	storeSessionID   string
	storeLogs        string
	storeWorkspace   string
	storeWorkspaceOK string
}

func seedArchiveFootprint(t *testing.T, h *projectSwitchTestHarness) archiveFootprint {
	t.Helper()
	h.api.emitEvent = func(string, ...any) {}

	fp := archiveFootprint{
		workspaceFile:    filepath.Join(h.workspace, "code.txt"),
		vectorIndexDir:   config.ProjectVectorIndexPath(h.api.agentDir, h.projectID),
		storeSessionID:   "store-only-archive",
		storeWorkspaceOK: "keep me",
	}

	// The internal Workspace/ content (D3 — survives).
	if err := os.MkdirAll(h.workspace, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	if err := os.WriteFile(fp.workspaceFile, []byte("project code"), 0o644); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}

	// Vector-index storage (purged with the project footprint).
	if err := os.MkdirAll(filepath.Join(fp.vectorIndexDir, "embedding_cache"), 0o755); err != nil {
		t.Fatalf("mkdir vector index: %v", err)
	}

	// Worktrees container in its released state: only the repository marker
	// (CheckProjectWorktreesReleased admits exactly this).
	container, err := config.NewManagedWorktreesDir(h.api.agentDir, h.projectID, "")
	if err != nil {
		t.Fatalf("resolve worktrees container: %v", err)
	}
	fp.worktreesDir = container
	if err := os.MkdirAll(container, 0o755); err != nil {
		t.Fatalf("mkdir worktrees container: %v", err)
	}

	// An in-memory (live) session with a log dir on disk. The row is
	// persisted explicitly: in production the CreateSession RPC owns the
	// store write, and the manager call alone leaves the session live-but-
	// unpersisted — the archive flows must see the production shape.
	info, err := h.api.app.Manager().CreateSession(h.projectID, h.workspace)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if err := h.sessionStore.SaveSession(h.ctx, *info); err != nil {
		t.Fatalf("persist live session row: %v", err)
	}
	fp.liveSessionID = info.ID
	fp.liveLogs = config.SessionLogsDir(h.api.agentDir, h.projectID, info.ID)
	if err := os.MkdirAll(fp.liveLogs, 0o755); err != nil {
		t.Fatalf("mkdir live logs: %v", err)
	}

	// A store-only session: row in the store, stale artifact dirs from a
	// previous run, and the per-session workspace entry (D6 — survives the
	// sweep through the same primitive the session-level archive uses).
	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSession(t, fp.storeSessionID, now, now)
	fp.storeLogs = config.SessionLogsDir(h.api.agentDir, h.projectID, fp.storeSessionID)
	if err := os.MkdirAll(fp.storeLogs, 0o755); err != nil {
		t.Fatalf("mkdir store-only logs: %v", err)
	}
	fp.storeWorkspace = filepath.Join(
		config.SessionDir(h.api.agentDir, h.projectID, fp.storeSessionID),
		config.NoProjectWorkspaceSegment)
	if err := os.MkdirAll(fp.storeWorkspace, 0o755); err != nil {
		t.Fatalf("mkdir store-only workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fp.storeWorkspace, "scratch.txt"), []byte(fp.storeWorkspaceOK), 0o644); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}

	return fp
}

// TestArchiveProject_Internal_PurgesFootprintKeepsWorkspaceAndSessionFlags
// pins the ADR-169 D1 archive contract for an internal project: every
// session's artifacts, the worktrees container, and the vector index are
// purged; the internal Workspace/ survives (D3); the per-session workspace
// survives (D6, uniform session-archive rule); session rows keep their
// archived flags; the live session is evicted from memory.
func TestArchiveProject_Internal_PurgesFootprintKeepsWorkspaceAndSessionFlags(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	fp := seedArchiveFootprint(t, h)

	// One session of the project is session-level-archived already — its
	// flag must stay exactly as it was (D1: no cascade).
	if err := h.sessionStore.ArchiveSession(h.ctx, fp.storeSessionID, true); err != nil {
		t.Fatalf("seed session archive flag: %v", err)
	}

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}

	// The project row is archived and still loadable.
	proj, err := h.projectStore.LoadProject(h.ctx, h.projectID)
	if err != nil || proj == nil {
		t.Fatalf("load archived project: %v %v", proj, err)
	}
	if !proj.Archived {
		t.Error("project must read archived=true")
	}

	// Artifacts purged.
	if _, err := os.Stat(fp.vectorIndexDir); !os.IsNotExist(err) {
		t.Errorf("vector_index must be purged: %v", err)
	}
	if _, err := os.Stat(fp.worktreesDir); !os.IsNotExist(err) {
		t.Errorf("worktrees container must be purged: %v", err)
	}
	if _, err := os.Stat(fp.liveLogs); !os.IsNotExist(err) {
		t.Errorf("live session artifacts must be purged: %v", err)
	}
	if _, err := os.Stat(fp.storeLogs); !os.IsNotExist(err) {
		t.Errorf("store-only session artifacts must be purged: %v", err)
	}

	// The internal Workspace/ survives with its content (D3).
	if data, err := os.ReadFile(fp.workspaceFile); err != nil || string(data) != "project code" {
		t.Errorf("internal Workspace/ content must survive archiving: %v %q", err, string(data))
	}
	// The per-session workspace survives (D6).
	if data, err := os.ReadFile(filepath.Join(fp.storeWorkspace, "scratch.txt")); err != nil || string(data) != fp.storeWorkspaceOK {
		t.Errorf("per-session workspace must survive archiving: %v %q", err, string(data))
	}

	// The live session is evicted from memory.
	if h.api.app.Manager().HasSession(fp.liveSessionID) {
		t.Error("the project's live session must be evicted from manager memory")
	}

	// Session rows survive with their own flags untouched (D1).
	liveRow, err := h.sessionStore.LoadSession(h.ctx, fp.liveSessionID)
	if err != nil || liveRow == nil {
		t.Fatalf("live session row must survive: %v %v", liveRow, err)
	}
	if liveRow.Archived {
		t.Error("the live session's archived flag must stay untouched by the project archive")
	}
	storeRow, err := h.sessionStore.LoadSession(h.ctx, fp.storeSessionID)
	if err != nil || storeRow == nil {
		t.Fatalf("store-only session row must survive: %v %v", storeRow, err)
	}
	if !storeRow.Archived {
		t.Error("the session-level archived flag must stay set after the project archive")
	}
}

// TestArchiveProject_External_KeepsExternalWorkspace pins D4 for the archive
// gesture: an external project's workspace (the user's checkout) is never
// touched — verified by its file set — while the c0wrk-owned ProjectDir
// artifacts sweep exactly like an internal project's (session artifacts
// purged, per-session workspace kept).
func TestArchiveProject_External_KeepsExternalWorkspace(t *testing.T) {
	h := newArchiveHarness(t)
	defer h.close(t)

	externalDir := t.TempDir()
	keepFiles := []string{"README.md", filepath.Join("src", "main.go"), filepath.Join("research", "index.md")}
	for _, rel := range keepFiles {
		abs := filepath.Join(externalDir, rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir external %s: %v", rel, err)
		}
		if err := os.WriteFile(abs, []byte("external "+rel), 0o644); err != nil {
			t.Fatalf("write external %s: %v", rel, err)
		}
	}

	proj, err := h.api.projectManager.CreateProject("External Archive", externalDir)
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	// A store-only session with artifacts and a workspace entry under the
	// c0wrk-owned ProjectDir.
	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSessionForProject(t, proj.ID, "ext-store-only", now, now)
	logs := config.SessionLogsDir(h.api.agentDir, proj.ID, "ext-store-only")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatalf("mkdir external session logs: %v", err)
	}
	ws := filepath.Join(config.SessionDir(h.api.agentDir, proj.ID, "ext-store-only"), config.NoProjectWorkspaceSegment)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir external session workspace: %v", err)
	}

	if err := h.api.ArchiveProject(proj.ID); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}

	for _, rel := range keepFiles {
		if data, err := os.ReadFile(filepath.Join(externalDir, rel)); err != nil || string(data) != "external "+rel {
			t.Errorf("external workspace file %s must be untouched: %v", rel, err)
		}
	}
	if _, err := os.Stat(logs); !os.IsNotExist(err) {
		t.Errorf("external project's session artifacts must be purged: %v", err)
	}
	if _, err := os.Stat(ws); err != nil {
		t.Errorf("external project's per-session workspace must survive: %v", err)
	}
}

// TestArchiveProject_NoProject_RejectedBeforeAnyTeardown pins the validation
// order: the No Project pseudo-project and an empty id refuse BEFORE any
// destructive work runs — the sessions, their files, and the flag stay
// untouched.
func TestArchiveProject_NoProject_RejectedBeforeAnyTeardown(t *testing.T) {
	h := newArchiveHarness(t)
	defer h.close(t)

	info, err := h.api.app.Manager().CreateSession(h.projectID, h.workspace)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	logs := config.SessionLogsDir(h.api.agentDir, h.projectID, info.ID)
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}

	for _, bad := range []string{"", project.NoProjectID} {
		if err := h.api.ArchiveProject(bad); err == nil {
			t.Errorf("ArchiveProject(%q) must refuse", bad)
		}
	}

	if !h.api.app.Manager().HasSession(info.ID) {
		t.Error("the No Project refusal must not evict any session")
	}
	if _, err := os.Stat(logs); err != nil {
		t.Errorf("the No Project refusal must not touch session artifacts: %v", err)
	}
	if proj, err := h.projectStore.LoadProject(h.ctx, project.NoProjectID); err == nil && proj != nil && proj.Archived {
		t.Error("the No Project pseudo-project must never be archivable")
	}
}

// TestArchiveProject_NotFound verifies the unknown-id refusal.
func TestArchiveProject_NotFound(t *testing.T) {
	h := newArchiveHarness(t)
	defer h.close(t)

	if err := h.api.ArchiveProject("missing-project"); err == nil {
		t.Error("an unknown project id must refuse archiving")
	}
}

// TestArchiveProject_ActiveProject_ClearsActiveStateAndEmits pins the
// empty-state teardown for the active project (ADR-169 D5): archiving the
// project the user is in clears the active marker, the session-following
// tracked roots, and the watcher, and emits project:archived followed by
// sessions:changed.
func TestArchiveProject_ActiveProject_ClearsActiveStateAndEmits(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	h.api.logger = slog.New(slog.DiscardHandler)

	h.api.activeProjectMu.Lock()
	h.api.activeProjectID = h.projectID
	h.api.activeProjectPath = h.workspace
	h.api.activeResearchRoot = filepath.Join(h.workspace, "research")
	h.api.activePapersRoot = filepath.Join(h.workspace, "research", "papers")
	h.api.activeComparisonsRoot = filepath.Join(h.workspace, "research", "comparisons")
	h.api.activeProjectMu.Unlock()

	var events []string
	h.api.emitEvent = func(name string, _ ...any) { events = append(events, name) }

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}

	h.api.activeProjectMu.RLock()
	activeID := h.api.activeProjectID
	activePath := h.api.activeProjectPath
	researchRoot := h.api.activeResearchRoot
	papersRoot := h.api.activePapersRoot
	comparisonsRoot := h.api.activeComparisonsRoot
	h.api.activeProjectMu.RUnlock()

	if activeID != "" || activePath != "" {
		t.Errorf("archiving the active project must clear the active state, got id=%q path=%q", activeID, activePath)
	}
	if researchRoot != "" || papersRoot != "" || comparisonsRoot != "" {
		t.Errorf("the tracked roots must clear with the active state, got research=%q papers=%q comparisons=%q",
			researchRoot, papersRoot, comparisonsRoot)
	}

	want := []string{EventProjectArchived, EventSessionsChanged}
	if len(events) != len(want) {
		t.Fatalf("event sequence = %v, want %v", events, want)
	}
	for i, name := range want {
		if events[i] != name {
			t.Fatalf("event sequence = %v, want %v", events, want)
		}
	}
}

// TestUnarchiveProject_RestoresFlagsListsAndRadar pins the unarchive
// contract (ADR-169 D1/D6): the flag flips back, the project list carries
// its sessions with their own flags as before, and ListAllSessions includes
// them again (while archived it excludes them).
func TestUnarchiveProject_RestoresFlagsListsAndRadar(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	h.api.logger = slog.New(slog.DiscardHandler)
	seedArchiveFootprint(t, h)

	// A second, never-archived project with one session: the radar baseline.
	other, err := h.api.projectManager.CreateProject("Other", "")
	if err != nil {
		t.Fatalf("CreateProject other: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSessionForProject(t, other.ID, "other-session", now, now)

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}

	// While archived: the radar excludes the project's sessions; the
	// project-list still returns the project (unarchive needs it visible).
	sessions, err := h.api.ListAllSessions()
	if err != nil {
		t.Fatalf("ListAllSessions (archived): %v", err)
	}
	for _, s := range sessions {
		if s.ProjectID == h.projectID {
			t.Fatalf("ListAllSessions must exclude archived-project sessions, got %+v", s)
		}
	}

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("UnarchiveProject failed: %v", err)
	}

	proj, err := h.projectStore.LoadProject(h.ctx, h.projectID)
	if err != nil || proj == nil {
		t.Fatalf("load project: %v %v", proj, err)
	}
	if proj.Archived {
		t.Error("project must read archived=false after unarchive")
	}

	// The project's session rows return with their flags as before (the
	// store-only session was session-level-archived in seedArchiveFootprint
	// — no, it is NOT here; only flags set in THIS test count. Both rows
	// must be back with archived=false).
	sessions, err = h.api.ListAllSessions()
	if err != nil {
		t.Fatalf("ListAllSessions (unarchived): %v", err)
	}
	var projectSessions int
	for _, s := range sessions {
		if s.ProjectID == h.projectID {
			projectSessions++
			if s.Archived {
				t.Errorf("session %s flag must stay as before the archive", s.ID)
			}
		}
	}
	if projectSessions != 2 {
		t.Errorf("both project sessions must return to ListAllSessions, got %d", projectSessions)
	}
}

// TestSendMessage_ArchivedProject_RefusedTypedError pins the read-only gate
// (ADR-169 D5): sending into a session of an archived project refuses with
// the typed ErrProjectArchived BEFORE any side effect — no workspace
// binding, no activity bump, no persisted message. ResumeTask refuses the
// same way.
func TestSendMessage_ArchivedProject_RefusedTypedError(t *testing.T) {
	h := newArchiveHarness(t)
	defer h.close(t)

	info, err := h.api.app.Manager().CreateSession(h.projectID, h.workspace)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	// The production CreateSession RPC persists the row; mirror it so the
	// send gate resolves the session's project from the store after the
	// archive evicted it from memory.
	if err := h.sessionStore.SaveSession(h.ctx, *info); err != nil {
		t.Fatalf("persist session row: %v", err)
	}

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}

	err = h.api.SendMessage(info.ID, "hello", nil, nil, nil, "", "", false, "", false, false, "", nil)
	if err == nil {
		t.Fatal("SendMessage into an archived project's session must refuse")
	}
	if !errors.Is(err, project.ErrProjectArchived) {
		t.Fatalf("refusal must be the typed archived-project error, got %v", err)
	}

	err = h.api.ResumeTask(info.ID, "", "")
	if err == nil {
		t.Fatal("ResumeTask into an archived project's session must refuse")
	}
	if !errors.Is(err, project.ErrProjectArchived) {
		t.Fatalf("resume refusal must be the typed archived-project error, got %v", err)
	}

	// No side effects: no message row was persisted for the session.
	messages, err := h.sessionStore.LoadMessages(h.ctx, info.ID)
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	if len(messages) != 0 {
		t.Errorf("a refused send must not persist a message, got %d rows", len(messages))
	}

	// A session of a NON-archived project keeps sending (fail-open guard:
	// the gate must not over-block).
	other, err := h.api.projectManager.CreateProject("Send Target", "")
	if err != nil {
		t.Fatalf("CreateProject other: %v", err)
	}
	h.api.activeProjectMu.Lock()
	h.api.activeProjectID = other.ID
	h.api.activeProjectPath = other.WorkspacePath
	h.api.activeProjectMu.Unlock()
	otherInfo, err := h.api.app.Manager().CreateSession(other.ID, other.WorkspacePath)
	if err != nil {
		t.Fatalf("CreateSession other: %v", err)
	}
	// The manager's own gates own validation from here; any error must NOT
	// be ErrProjectArchived.
	if err := h.api.rejectSendToArchivedProject(otherInfo.ID); err != nil {
		t.Fatalf("a live project's session must pass the archived-project gate: %v", err)
	}
}

// TestGetLastActiveProjectID_SkipsArchived pins the ADR-030 extension
// (ADR-169 D5): the startup restore never lands in a read-only project —
// the persisted last-active id returns "" while the project is archived and
// the id itself again after unarchive.
func TestGetLastActiveProjectID_SkipsArchived(t *testing.T) {
	h := newArchiveHarness(t)
	defer h.close(t)

	ctx := h.ctx
	if err := h.projectStore.SaveAppState(ctx, project.AppStateKeyLastActiveProjectID, h.projectID); err != nil {
		t.Fatalf("persist last active project: %v", err)
	}

	if got := h.api.GetLastActiveProjectID(); got != h.projectID {
		t.Fatalf("last active id = %q, want %q for a live project", got, h.projectID)
	}

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}
	if got := h.api.GetLastActiveProjectID(); got != "" {
		t.Fatalf("last active id must skip the archived project, got %q", got)
	}

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("unarchive failed: %v", err)
	}
	if got := h.api.GetLastActiveProjectID(); got != h.projectID {
		t.Fatalf("last active id = %q, want %q after unarchive", got, h.projectID)
	}
}

// TestSwitchProject_ArchivedProject_Refused pins the switch half of the
// ADR-030 extension: a switch into an archived project refuses with the
// typed error and leaves the active project untouched.
func TestSwitchProject_ArchivedProject_Refused(t *testing.T) {
	h := newProjectSwitchHarness(t)
	defer h.close(t)
	h.api.logger = slog.New(slog.DiscardHandler)

	// The project to stay active: a plain second project.
	other, err := h.api.projectManager.CreateProject("Stay Active", "")
	if err != nil {
		t.Fatalf("CreateProject other: %v", err)
	}
	h.api.activeProjectMu.Lock()
	h.api.activeProjectID = other.ID
	h.api.activeProjectPath = other.WorkspacePath
	h.api.activeProjectMu.Unlock()

	runtimeErrors := 0
	h.api.emitEvent = func(name string, _ ...any) {
		if name == EventRuntimeError {
			runtimeErrors++
		}
	}

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}

	err = h.api.SwitchProject(h.projectID)
	if err == nil {
		t.Fatal("SwitchProject into an archived project must refuse")
	}
	if !errors.Is(err, project.ErrProjectArchived) {
		t.Fatalf("refusal must be the typed archived-project error, got %v", err)
	}
	if runtimeErrors != 1 {
		t.Errorf("the refusal must emit exactly one runtime_error toast, got %d", runtimeErrors)
	}

	h.api.activeProjectMu.RLock()
	activeID := h.api.activeProjectID
	h.api.activeProjectMu.RUnlock()
	if activeID != other.ID {
		t.Errorf("the refused switch must leave the active project untouched, got %q", activeID)
	}
}

// TestListAllSessions_ExcludesArchivedProjectSessions pins the radar filter
// in isolation: sessions of archived projects drop out of the cross-project
// list while every other project's sessions stay.
func TestListAllSessions_ExcludesArchivedProjectSessions(t *testing.T) {
	h := newArchiveHarness(t)
	defer h.close(t)

	now := time.Now().UTC().Format(time.RFC3339)
	h.seedSession(t, "in-project", now, now)
	other, err := h.api.projectManager.CreateProject("Radar Other", "")
	if err != nil {
		t.Fatalf("CreateProject other: %v", err)
	}
	h.seedSessionForProject(t, other.ID, "other-session", now, now)

	if err := h.api.ArchiveProject(h.projectID); err != nil {
		t.Fatalf("ArchiveProject failed: %v", err)
	}

	sessions, err := h.api.ListAllSessions()
	if err != nil {
		t.Fatalf("ListAllSessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].ID != "other-session" {
		t.Fatalf("ListAllSessions must keep only the live project's sessions, got %+v", sessions)
	}
}

// TestArchiveProject_WorktreeGate_BlocksThenSweepsAfterResolution pins the
// managed-worktree release gate (ADR-169 D1): a tree inside the project's
// container blocks the archive — the project stays live and the session
// untouched — until the user resolves it (here: archiving the tree-owning
// session releases the tree through the D2 protocol); the retried archive
// then sweeps the (marker-only) container away.
func TestArchiveProject_WorktreeGate_BlocksThenSweepsAfterResolution(t *testing.T) {
	h := newWTHarness(t, wtFactory())

	holder := h.api.mustManagedSession(t, "feature/archive-gate", true, "")
	if countManagedTrees(t, h.repoRoot) != 1 {
		t.Fatalf("managed trees = %d, want 1 before the gate", countManagedTrees(t, h.repoRoot))
	}

	err := h.api.ArchiveProject(h.project.ID)
	if err == nil {
		t.Fatal("a project with a managed worktree in its container must refuse archiving")
	}
	if !strings.Contains(err.Error(), "managed worktrees") {
		t.Fatalf("refusal must name the worktrees gate, got %v", err)
	}

	// The gate refusal changed nothing: project live, the tree kept, and the
	// session row still bound to it (the bind path leaves the session
	// store-only in memory — restored lazily by the next send — so the row
	// is the durable witness).
	proj, perr := h.api.projectManager.GetProject(h.project.ID)
	if perr != nil || proj == nil {
		t.Fatalf("load project after gate refusal: %v %v", proj, perr)
	}
	if proj.Archived {
		t.Error("the gate refusal must not archive the project")
	}
	row, lerr := h.store.LoadSession(context.Background(), holder.ID)
	if lerr != nil || row == nil {
		t.Fatalf("load session after gate refusal: %v %v", row, lerr)
	}
	if row.WorkspaceBinding == nil || row.WorkspaceBinding.Kind != session.WorkspaceManagedWorktree {
		t.Fatalf("the gate refusal must leave the session's managed binding, got %+v", row.WorkspaceBinding)
	}
	if countManagedTrees(t, h.repoRoot) != 1 {
		t.Fatalf("managed trees = %d, want 1 after the gate refusal", countManagedTrees(t, h.repoRoot))
	}

	// Manual resolution: archiving the tree-owning session releases the tree
	// (ADR-169 D2) — exactly the "archive the sessions first" path the gate
	// error prescribes.
	if err := h.api.ArchiveSession(holder.ID); err != nil {
		t.Fatalf("ArchiveSession (resolution): %v", err)
	}
	if countManagedTrees(t, h.repoRoot) != 0 {
		t.Fatalf("managed trees = %d, want 0 after the session archive", countManagedTrees(t, h.repoRoot))
	}

	if err := h.api.ArchiveProject(h.project.ID); err != nil {
		t.Fatalf("ArchiveProject after resolution: %v", err)
	}

	container, cerr := config.NewManagedWorktreesDir(h.agentDir, h.project.ID, "")
	if cerr != nil {
		t.Fatalf("resolve container after archive: %v", cerr)
	}
	if _, serr := os.Stat(container); !os.IsNotExist(serr) {
		t.Errorf("the worktrees container must be swept by the archive: %v", serr)
	}

	proj, perr = h.api.projectManager.GetProject(h.project.ID)
	if perr != nil || proj == nil {
		t.Fatalf("load project after archive: %v %v", proj, perr)
	}
	if !proj.Archived {
		t.Error("the project must read archived=true after the resolved archive")
	}
}
