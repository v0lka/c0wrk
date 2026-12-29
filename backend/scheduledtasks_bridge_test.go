package backend

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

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
	err = adapter.SendMessage(scheduledtasks.SendRequest{
		SessionID: "bridge-ghost",
		Text:      "nightly checklist",
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("workspace-less send error = %v, want the unknown-session refusal", err)
	}
	if strings.Contains(err.Error(), "mutually exclusive") || strings.Contains(err.Error(), "experimental") {
		t.Fatalf("mode gates must stay off for scheduled sends, got: %v", err)
	}
	if strings.Contains(err.Error(), "workspace binding") {
		t.Fatalf("nil workspace must skip the bind path, got: %v", err)
	}
}

// TestScheduledTasksAdapter_ProjectRoot resolves the repository path of a
// registered project and fails closed for unknown projects and an unwired
// project manager.
func TestScheduledTasksAdapter_ProjectRoot(t *testing.T) {
	api, _ := newScheduledBridgeAPI(t)
	adapter := &scheduledTasksAdapter{f: api}

	if _, err := adapter.ProjectRoot("no-such-project"); err == nil {
		t.Fatal("unknown project must fail")
	}

	bare := &FrontendAPI{}
	if _, err := (&scheduledTasksAdapter{f: bare}).ProjectRoot("any"); err == nil {
		t.Fatal("unwired project manager must fail")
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
