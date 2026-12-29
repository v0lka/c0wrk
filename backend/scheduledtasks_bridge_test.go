package backend

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/scheduledtasks"
	"github.com/v0lka/c0wrk/backend/session"
)

// newScheduledBridgeAPI builds a FrontendAPI wired for the engine bridge:
// real stores, a real project manager (No Project ensured), and a session
// manager whose orchestrator factory is nil — never invoked because no
// dispatch reaches task start in these tests.
func newScheduledBridgeAPI(t *testing.T) (api *FrontendAPI, sessionStore *session.SQLiteSessionStore) {
	t.Helper()
	ctx := context.Background()

	dbConn := openProjectSwitchTestDB(t)
	t.Cleanup(func() { _ = dbConn.Close() })

	projectStore, err := project.NewSQLiteProjectStore(dbConn)
	if err != nil {
		t.Fatalf("project store: %v", err)
	}
	sessionStore, err = session.NewSQLiteSessionStore(dbConn)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}

	agentDir := t.TempDir()
	projectManager := project.NewManager(projectStore, agentDir, nil)
	if _, err := projectManager.EnsureNoProject(); err != nil {
		t.Fatalf("ensure No Project: %v", err)
	}
	created, err := projectManager.CreateProject("Bridge Project", "")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	manager := session.NewManager(nil, func(session.Event) {}, agentDir)
	manager.SetSessionStore(sessionStore)
	manager.SetProjectResolver(func(projectID string) (string, error) {
		return created.WorkspacePath, nil
	})

	api = &FrontendAPI{
		app:            &Application{manager: manager},
		store:          sessionStore,
		projectManager: projectManager,
	}
	api.seedPublished.Store(true)

	// One CHAT session — the workspace-choice refusal probe (the bind path
	// refuses a managed worktree for a No Project session before anything
	// else, an unmistakable marker that the mapped choice reached it).
	if err := sessionStore.SaveSession(ctx, session.SessionInfo{
		ID:        "bridge-chat",
		ProjectID: project.NoProjectID,
		Name:      "Bridge chat",
		CreatedAt: time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("save chat session: %v", err)
	}
	return api, sessionStore
}

// TestStartScheduledTasksBackground_Lifecycle pins the desktop wiring
// contract: start once, idempotent, bounded join; a join on a never-started
// API is a no-op. With no due tasks the loop's immediate catch-up tick is a
// harmless empty due-read.
func TestStartScheduledTasksBackground_Lifecycle(t *testing.T) {
	api, _ := newScheduledBridgeAPI(t)

	StartScheduledTasksBackground(api)
	first := api.scheduledTasks
	if first == nil {
		t.Fatal("engine not started")
	}
	// Idempotent: a second start keeps the running engine.
	StartScheduledTasksBackground(api)
	if api.scheduledTasks != first {
		t.Fatal("second start replaced the running engine")
	}

	// The join is prompt and bounded (the catch-up tick is at most one
	// empty due-read).
	joined := make(chan struct{})
	go func() {
		JoinScheduledTasksBackground(api, 5*time.Second)
		close(joined)
	}()
	select {
	case <-joined:
	case <-time.After(10 * time.Second):
		t.Fatal("join did not return within the budget")
	}

	// A never-started API joins as a no-op.
	JoinScheduledTasksBackground(&FrontendAPI{}, time.Millisecond)
}

// TestScheduledTasksAdapter_SendMessageThreadsFrozenSend pins the adapter
// mapping: the frozen workspace becomes a real send-time choice (the bind
// path's CHAT refusal proves a non-nil mapped choice — nil would skip the
// bind entirely), and without a workspace the send passes the mode gates
// (goal/E2S zeroed — their exclusivity/experimental rejections must never
// fire for a scheduled send) and stops at the manager's session gates.
func TestScheduledTasksAdapter_SendMessageThreadsFrozenSend(t *testing.T) {
	api, _ := newScheduledBridgeAPI(t)
	adapter := &scheduledTasksAdapter{f: api}

	err := adapter.SendMessage(scheduledtasks.SendRequest{
		SessionID: "bridge-chat",
		Text:      "nightly checklist",
		Workspace: &scheduledtasks.FrozenWorkspace{Branch: "topic"},
	})
	if err == nil || !strings.Contains(err.Error(), "CHAT (No Project) sessions cannot own a managed worktree") {
		t.Fatalf("workspace-threaded send error = %v, want the CHAT bind refusal", err)
	}

	// No workspace: the send proceeds past every mode gate and the manager
	// entry, stopping at the unknown-session refusal.
	var diagnostics bytes.Buffer
	api.logger = slog.New(slog.NewTextHandler(&diagnostics, nil))
	err = adapter.SendMessage(scheduledtasks.SendRequest{
		SessionID: "bridge-ghost",
		Text:      "nightly checklist",
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("workspace-less send error = %v, want the unknown-session refusal", err)
	}
	if log := diagnostics.String(); strings.Count(log, "level=WARN") != 1 || !strings.Contains(log, "failed to read pending message metadata") || !strings.Contains(log, "session_id=bridge-ghost") {
		t.Errorf("unexpected missing-session diagnostic: %s", log)
	}
	if strings.Contains(err.Error(), "mutually exclusive") || strings.Contains(err.Error(), "experimental") {
		t.Fatalf("mode gates must stay off for scheduled sends, got: %v", err)
	}
	if strings.Contains(err.Error(), "workspace binding") {
		t.Fatalf("nil workspace must skip the bind path, got: %v", err)
	}
}

func TestScheduledTasksAdapter_BusyBranchLeavesNoDedicatedSession(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	a := &scheduledTasksAdapter{f: h.api}
	other := filepath.Join(t.TempDir(), "external")
	wtGit(t, h.repoRoot, "worktree", "add", "-b", "topic", other)
	choice := scheduledtasks.FrozenWorkspace{Branch: "topic"}
	root, err := a.ProjectRoot(h.project.ID, &choice)
	if err != nil {
		t.Fatalf("branch should pass preflight: %v", err)
	}
	info := session.SessionInfo{
		ID: session.NewSessionDraft(h.project.ID, nil).ID, ProjectID: h.project.ID,
		Name: "nightly", ScheduledTaskID: "nightly", ScheduledTaskRecurring: true,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := a.CreateWorkspaceSession(t.Context(), info, root, choice); err == nil || !strings.Contains(err.Error(), "external worktree") {
		t.Fatalf("want external branch refusal, got %v", err)
	}
	if rows, err := h.store.ListSessionsByScheduledTask(t.Context(), info.ScheduledTaskID); err != nil || len(rows) != 0 {
		t.Fatalf("failed bind left rows: %+v, %v", rows, err)
	}
	if got := wtGit(t, other, "branch", "--show-current"); strings.TrimSpace(got) != "topic" {
		t.Fatalf("external checkout was changed: %q", got)
	}
	wtGit(t, h.repoRoot, "worktree", "remove", other)
	if err := a.CreateWorkspaceSession(t.Context(), info, root, choice); err != nil {
		t.Fatal(err)
	}
	if got := managedBindingOf(t, h.store, info.ID); got.Branch != "topic" || got.WorkspacePath == root {
		t.Fatalf("wrong workspace on retry: %+v", got)
	}
}

// TestScheduledTasksAdapter_ProjectRoot resolves the repository path of a
// registered project and fails closed for unknown projects, an unwired
// project manager, and ARCHIVED projects (the fail-early rule: the firing
// must not mint a session for a project whose sends would be refused
// anyway).
func TestScheduledTasksAdapter_ProjectRoot(t *testing.T) {
	api, _ := newScheduledBridgeAPI(t)
	adapter := &scheduledTasksAdapter{f: api}

	if _, err := adapter.ProjectRoot("no-such-project", nil); err == nil {
		t.Fatal("unknown project must fail")
	}

	// An archived project refuses BEFORE any session is minted — the typed
	// refusal of the send gate, surfaced by the project root seam.
	projects, err := api.projectManager.ListProjects()
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	var realProject string
	for _, p := range projects {
		if !p.IsNoProject {
			realProject = p.ID
		}
	}
	if realProject == "" {
		t.Fatal("no real project in the harness")
	}
	if _, err := adapter.ProjectRoot(realProject, &scheduledtasks.FrozenWorkspace{Branch: "missing"}); err == nil {
		t.Fatal("missing branch must fail before session creation")
	}
	if _, err := adapter.ProjectRoot(realProject, &scheduledtasks.FrozenWorkspace{Branch: "missing", CreateBranch: true}); err != nil {
		t.Fatalf("new branch should not require an existing ref: %v", err)
	}
	if err := api.projectManager.ArchiveProject(realProject, true); err != nil {
		t.Fatalf("archive project: %v", err)
	}
	if _, err := adapter.ProjectRoot(realProject, nil); err == nil {
		t.Fatal("archived project must fail the project root seam")
	} else if !strings.Contains(err.Error(), project.ErrProjectArchived.Error()) {
		t.Fatalf("archived project error = %v, want the typed archived refusal", err)
	}

	bare := &FrontendAPI{}
	if _, err := (&scheduledTasksAdapter{f: bare}).ProjectRoot("any", nil); err == nil {
		t.Fatal("unwired project manager must fail")
	}
}

// TestScheduledTasksAdapter_RemoveTaskDir — the engine-side sweep maps onto
// the FrontendAPI helper: the task-owned dir disappears best-effort.
func TestScheduledTasksAdapter_RemoveTaskDir(t *testing.T) {
	api, _ := newScheduledBridgeAPI(t)
	api.agentDir = t.TempDir()

	projects, err := api.projectManager.ListProjects()
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	projectID := projects[0].ID
	dir := config.ProjectScheduledDir(api.agentDir, projectID, "bridge-task")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("seed task dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "img-1.png"), []byte("frozen"), 0o644); err != nil {
		t.Fatalf("seed task dir file: %v", err)
	}

	(&scheduledTasksAdapter{f: api}).RemoveTaskDir(projectID, "bridge-task")

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("task dir after the sweep = %v, want gone", err)
	}
}

// TestScheduledTasksAdapter_EmitsScheduledChanged — the emission rides the
// shared emit funnel under the scheduled:changed name.
func TestScheduledTasksAdapter_EmitsScheduledChanged(t *testing.T) {
	api, _ := newScheduledBridgeAPI(t)

	var mu sync.Mutex
	var emitted []string
	api.emitEvent = func(name string, data ...any) {
		mu.Lock()
		emitted = append(emitted, name)
		mu.Unlock()
	}

	(&scheduledTasksAdapter{f: api}).EmitScheduledChanged()

	mu.Lock()
	defer mu.Unlock()
	if len(emitted) != 1 || emitted[0] != EventScheduledChanged {
		t.Fatalf("emitted = %v, want [%s]", emitted, EventScheduledChanged)
	}
}
