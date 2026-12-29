package backend

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core/workspace"
)

// markNoProjectActive sets the active project to No Project on a FrontendAPI,
// mirroring the state switchProjectActivate leaves behind: both the project ID
// and the project path (the No Project project dir — the containment root the
// WatchDirectory gate validates renderer-supplied paths against).
func markNoProjectActive(f *FrontendAPI) {
	f.activeProjectMu.Lock()
	f.activeProjectID = project.NoProjectID
	f.activeProjectPath = config.ProjectDir(f.agentDir, project.NoProjectID)
	f.activeProjectMu.Unlock()
}

// emissionSignal counts emissions and wakes every waiter on each increment, so
// a wait is event-driven — the emit callback signals, the waiter blocks — and
// the only timer left is the hang watchdog.
type emissionSignal struct {
	n       atomic.Int32
	mu      sync.Mutex
	changed chan struct{}
}

func (e *emissionSignal) Add(delta int32) {
	e.n.Add(delta)
	e.mu.Lock()
	if e.changed != nil {
		close(e.changed)
		e.changed = nil
	}
	e.mu.Unlock()
}

func (e *emissionSignal) Load() int32   { return e.n.Load() }
func (e *emissionSignal) Store(v int32) { e.n.Store(v) }

// Wait blocks until the counter reaches target. It returns false only when the
// watchdog expires — a hang detector, never an elapsed-time expectation.
func (e *emissionSignal) Wait(target int32, timeout time.Duration) bool {
	watchdog := time.NewTimer(timeout)
	defer watchdog.Stop()
	for {
		if e.n.Load() >= target {
			return true
		}
		e.mu.Lock()
		if e.changed == nil {
			e.changed = make(chan struct{})
		}
		changed := e.changed
		e.mu.Unlock()
		select {
		case <-changed:
		case <-watchdog.C:
			return e.n.Load() >= target
		}
	}
}

// writeUntilEmitted writes path and waits for the watcher's emission. The
// watch is registered synchronously by WatchTree, so the single write produces
// the emission; the only timer is the hang watchdog.
func writeUntilEmitted(t *testing.T, path string, data []byte, events *emissionSignal, target int32) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if !events.Wait(target, 10*time.Second) {
		t.Fatalf("hang: watcher event for %s not emitted", path)
	}
}

// TestWatchDirectory_NoProject_ReScopesAcrossSessions verifies the core fix:
// switching chat sessions re-scopes the watcher to the new session's workspace,
// even though that workspace is outside the previous session's watcher root.
// Previously WatchDirectory rejected the new path with "path is outside
// workspace root" and file watching silently broke for every session after the
// first.
func TestWatchDirectory_NoProject_ReScopesAcrossSessions(t *testing.T) {
	base := t.TempDir()
	// Two isolated session workspaces, siblings (neither contains the other),
	// under the production No Project project dir.
	noProjectDir := config.ProjectDir(base, project.NoProjectID)
	wsA := filepath.Join(noProjectDir, "sess-a", "workspace")
	wsB := filepath.Join(noProjectDir, "sess-b", "workspace")

	var emitted emissionSignal
	f := &FrontendAPI{
		agentDir:  base,
		emitEvent: func(string, ...any) { emitted.Add(1) },
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	markNoProjectActive(f)
	t.Cleanup(func() {
		if f.watcher != nil {
			_ = f.watcher.Close()
		}
	})

	// Activate session A — watcher is created scoped to A's workspace.
	if err := f.WatchDirectory(wsA); err != nil {
		t.Fatalf("WatchDirectory A: %v", err)
	}
	if f.watcher == nil {
		t.Fatal("expected watcher to be created for session A")
	}

	// A file change in A's workspace must emit workspace:tree_changed.
	if err := os.WriteFile(filepath.Join(wsA, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatalf("WriteFile A: %v", err)
	}
	if !emitted.Wait(1, 2*time.Second) {
		t.Fatal("expected workspace:tree_changed emission after file change in session A")
	}

	// Switch to session B — watcher must re-scope to B's workspace, even
	// though B is outside A's root (the previous bug).
	emitted.Store(0)
	if err := f.WatchDirectory(wsB); err != nil {
		t.Fatalf("WatchDirectory B: %v", err)
	}
	if f.watcher == nil {
		t.Fatal("expected watcher to be re-scoped to session B")
	}

	// A file change in B's workspace must emit workspace:tree_changed.
	if err := os.WriteFile(filepath.Join(wsB, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatalf("WriteFile B: %v", err)
	}
	if !emitted.Wait(1, 2*time.Second) {
		t.Fatal("expected workspace:tree_changed emission after file change in session B")
	}
}

// TestWatchDirectory_NoProject_CreatesMissingWorkspace ensures the watcher can
// be set up before the session workspace exists on disk (fresh start), which
// previously caused NewWatcher to fail and left f.watcher permanently nil.
func TestWatchDirectory_NoProject_CreatesMissingWorkspace(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(config.ProjectDir(base, project.NoProjectID), "sess-new", "workspace") // does not exist yet

	f := &FrontendAPI{
		agentDir:  base,
		emitEvent: func(string, ...any) {},
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	markNoProjectActive(f)
	t.Cleanup(func() {
		if f.watcher != nil {
			_ = f.watcher.Close()
		}
	})

	if err := f.WatchDirectory(ws); err != nil {
		t.Fatalf("WatchDirectory on missing dir: %v", err)
	}
	if f.watcher == nil {
		t.Fatal("expected watcher to be created even when workspace dir was missing")
	}
	if info, err := os.Stat(ws); err != nil || !info.IsDir() {
		t.Errorf("expected session workspace to be created, got err=%v", err)
	}
}

// TestUnwatchDirectory_NoProject_IsNoOp verifies that UnwatchDirectory does not
// tear down the watcher in No Project mode. The watcher is re-scoped by
// WatchDirectory on session switch; unwatching mid-session would otherwise
// remove the active session's workspace root and break change detection.
func TestUnwatchDirectory_NoProject_IsNoOp(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(config.ProjectDir(base, project.NoProjectID), "sess-a", "workspace")

	f := &FrontendAPI{
		agentDir:  base,
		emitEvent: func(string, ...any) {},
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	markNoProjectActive(f)
	t.Cleanup(func() {
		if f.watcher != nil {
			_ = f.watcher.Close()
		}
	})

	if err := f.WatchDirectory(ws); err != nil {
		t.Fatalf("WatchDirectory: %v", err)
	}
	if f.watcher == nil {
		t.Fatal("expected watcher to be created")
	}

	if err := f.UnwatchDirectory(ws); err != nil {
		t.Fatalf("UnwatchDirectory: %v", err)
	}
	if f.watcher == nil {
		t.Error("UnwatchDirectory should not tear down the watcher in No Project mode")
	}
}

// TestUnwatchDirectory_CodeMode_IsNoOp verifies that UnwatchDirectory does not
// remove the workspace root from the watcher in CODE mode. The frontend's
// FileTreePanel calls UnwatchDirectory from its effect cleanup, which runs on
// unmount — and FileTreePanel unmounts when the user switches the sidebar tab
// (Explorer → Git/Search), collapses the sidebar, or during React StrictMode's
// mount/unmount/remount cycle. Removing the root there would tear down the
// backend-managed watcher and break file-change detection, which is exactly the
// regression that stopped the file tree from auto-updating in CODE mode.
func TestUnwatchDirectory_CodeMode_IsNoOp(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "project", "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	var emitted emissionSignal
	f := &FrontendAPI{
		agentDir:  base,
		emitEvent: func(string, ...any) { emitted.Add(1) },
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	// CODE mode: the active project is a real (non-No-Project) project.
	f.activeProjectMu.Lock()
	f.activeProjectID = "real-project"
	f.activeProjectPath = ws
	f.activeProjectMu.Unlock()
	t.Cleanup(func() {
		if f.watcher != nil {
			_ = f.watcher.Close()
		}
	})

	// Create the watcher scoped to the project workspace, mirroring what
	// switchProjectSetupWatcher does in CODE mode (without the vector-manager
	// callback to keep the test isolated).
	watcher, err := workspace.NewWatcher(ws, func(_ []string) { f.emitEvent(EventWorkspaceTreeChanged, nil) })
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	f.watcherMu.Lock()
	f.watcher = watcher
	f.watcherMu.Unlock()

	// Sanity check: a file change emits workspace:tree_changed before unwatch.
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatalf("WriteFile a: %v", err)
	}
	if !emitted.Wait(1, 2*time.Second) {
		t.Fatal("expected workspace:tree_changed emission before unwatch")
	}

	// UnwatchDirectory must NOT remove the root in CODE mode.
	emitted.Store(0)
	if err := f.UnwatchDirectory(ws); err != nil {
		t.Fatalf("UnwatchDirectory: %v", err)
	}

	// A file change must still emit after unwatch — this is the regression
	// test: previously UnwatchDirectory removed the root and the tree stopped
	// updating.
	if err := os.WriteFile(filepath.Join(ws, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatalf("WriteFile b: %v", err)
	}
	if !emitted.Wait(1, 2*time.Second) {
		t.Fatal("expected workspace:tree_changed emission after unwatch; UnwatchDirectory must not remove the root in CODE mode")
	}
}

// TestSwitchProjectSetupWatcher_NoProject_NoSession_DeferCreation verifies that
// on a fresh start (no sessions), the watcher is not created at project-switch
// time and no error is raised. Previously it tried to watch the non-existent
// project directory, failed, and left f.watcher nil with a warning — and
// because nothing retried, file watching never worked in chat mode.
func TestSwitchProjectSetupWatcher_NoProject_NoSession_DeferCreation(t *testing.T) {
	f := &FrontendAPI{
		agentDir:  t.TempDir(),
		emitEvent: func(string, ...any) {},
		// app is nil => resolveNoProjectSessionWorkspace returns "" (no sessions).
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	p := &project.ProjectInfo{
		ID:            project.NoProjectID,
		IsNoProject:   true,
		WorkspacePath: filepath.Join(t.TempDir(), "does-not-exist"),
	}

	f.switchProjectSetupWatcher(context.Background(), p)
	if f.watcher != nil {
		t.Fatal("expected watcher to be nil when no session workspace can be determined")
	}
}

// codeWatcherRoot returns the root of the currently live watcher under
// watcherMu, failing the test when there is none.
func codeWatcherRoot(t *testing.T, f *FrontendAPI) string {
	t.Helper()
	f.watcherMu.Lock()
	defer f.watcherMu.Unlock()
	if f.watcher == nil {
		t.Fatal("expected a live workspace watcher")
	}
	return f.watcher.Root()
}

// closeAPIWatcher returns the cleanup closing whatever watcher is current —
// re-scopes replace the instance, so the cleanup must not hold a stale one.
func closeAPIWatcher(f *FrontendAPI) func() {
	return func() {
		f.watcherMu.Lock()
		defer f.watcherMu.Unlock()
		if f.watcher != nil {
			_ = f.watcher.Close()
		}
	}
}

// TestSwitchProjectSetupWatcher_CodeWatcherRootFollowsActiveSession pins the
// CODE-mode root contract: the watcher root follows the ACTIVE SESSION — a
// managed-worktree session roots the watcher at ITS tree; without a session
// (or with a newer local session) the checkout fallback holds. The switch
// must also materialize nothing (Issue 52): a missing research tree is only
// marked recursive, never created on disk.
func TestSwitchProjectSetupWatcher_CodeWatcherRootFollowsActiveSession(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	f := h.api
	checkout := h.project.WorkspacePath
	t.Cleanup(closeAPIWatcher(f))

	// No sessions yet: the checkout fallback.
	f.switchProjectSetupWatcher(context.Background(), h.project)
	if root := codeWatcherRoot(t, f); root != checkout {
		t.Fatalf("no-session watcher root = %q, want the checkout %q", root, checkout)
	}

	// A managed session of the project flips the root to its tree.
	managed := f.mustManagedSession(t, "", true, "")
	tree := managed.WorkspaceBinding.WorkspacePath
	if tree == checkout {
		t.Fatal("precondition broken: managed tree equals the checkout")
	}
	f.switchProjectSetupWatcher(context.Background(), h.project)
	if root := codeWatcherRoot(t, f); root != tree {
		t.Fatalf("managed-session watcher root = %q, want the session tree %q", root, tree)
	}

	// Issue 52: watching the tree must not materialize research subtrees in
	// it or in the checkout.
	if _, err := os.Stat(config.ProjectResearchPath(tree)); !os.IsNotExist(err) {
		t.Fatalf("switchProjectSetupWatcher materialized the session tree's research tree: err=%v", err)
	}
	if _, err := os.Stat(config.ProjectResearchPath(checkout)); !os.IsNotExist(err) {
		t.Fatalf("switchProjectSetupWatcher materialized the checkout's research tree: err=%v", err)
	}

	// A newer LOCAL session (checkout workspace) flips the root back. The
	// activity timestamp is stamped an hour ahead explicitly: wall-clock
	// creation times share second-level granularity, and a tie would make
	// the "which session is latest" outcome depend on the store's tie-break.
	local, err := h.manager.CreateSession(h.project.ID, checkout)
	if err != nil {
		t.Fatalf("CreateSession (local): %v", err)
	}
	local.LastActiveAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	local.CreatedAt = local.LastActiveAt
	if err := h.store.SaveSession(context.Background(), *local); err != nil {
		t.Fatalf("SaveSession (local): %v", err)
	}
	f.switchProjectSetupWatcher(context.Background(), h.project)
	if root := codeWatcherRoot(t, f); root != checkout {
		t.Fatalf("local-session watcher root = %q, want the checkout %q", root, checkout)
	}
}

// TestSwitchProjectSetupWatcher_CodeSessionTreeEventsEmit: with a managed
// session active, a file change inside the session tree emits
// workspace:tree_changed through the production switchProjectSetupWatcher
// wiring — the watcher root IS the tree, so the tree's own changes surface
// without any panel-driven WatchDirectory call.
func TestSwitchProjectSetupWatcher_CodeSessionTreeEventsEmit(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	f := h.api
	managed := f.mustManagedSession(t, "", true, "")
	tree := managed.WorkspaceBinding.WorkspacePath
	t.Cleanup(closeAPIWatcher(f))

	var treeEvents emissionSignal
	f.emitEvent = func(name string, _ ...any) {
		if name == EventWorkspaceTreeChanged {
			treeEvents.Add(1)
		}
	}

	f.switchProjectSetupWatcher(context.Background(), h.project)
	if root := codeWatcherRoot(t, f); root != tree {
		t.Fatalf("watcher root = %q, want the session tree %q", root, tree)
	}

	// The write retries until the watcher reports it (writeUntilEmitted),
	// so watch-registration latency cannot race the first event.
	writeUntilEmitted(t, filepath.Join(tree, "notes.txt"), []byte("session work\n"), &treeEvents, 1)
}

// TestSwitchProjectSetupWatcher_TreeChangedPayloadCarriesPaths pins the
// payload contract the scoped-refresh consumers rely on: the CODE-mode
// watcher callback emits workspace:tree_changed with the batch's changed
// absolute paths under "paths" (the agent-write PostExecuteHook emitter
// deliberately emits none — tool results carry no path metadata — and
// consumers treat a missing list as "cannot scope").
func TestSwitchProjectSetupWatcher_TreeChangedPayloadCarriesPaths(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	f := h.api
	managed := f.mustManagedSession(t, "", true, "")
	tree := managed.WorkspaceBinding.WorkspacePath
	t.Cleanup(closeAPIWatcher(f))

	// The callback runs on the fsnotify goroutine — hand batches over a
	// buffered channel (non-blocking send; a burst that overflows it keeps
	// the emission counters honest and merely drops inspection copies).
	payloadCh := make(chan []string, 64)
	var treeEvents emissionSignal
	f.emitEvent = func(name string, data ...any) {
		if name != EventWorkspaceTreeChanged {
			return
		}
		// Publish the batch BEFORE signalling: a waiter woken by this emission
		// must find its payload already in the channel.
		if len(data) > 0 {
			payload, _ := data[0].(map[string]any)
			raw, _ := payload["paths"].([]string)
			select {
			case payloadCh <- raw:
			default:
			}
		}
		treeEvents.Add(1)
	}

	f.switchProjectSetupWatcher(context.Background(), h.project)

	probe := filepath.Join(tree, "scoped.txt")
	// Arm the signal before the write: switchProjectSetupWatcher registered
	// the watch synchronously, so the single write below produces the emission
	// this test waits for. Every iteration parks on the signal (the only timer
	// is the hang watchdog) and drains the batches the callback handed over.
	target := treeEvents.Load() + 1
	if err := os.WriteFile(probe, []byte("scoped\n"), 0o644); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	for ; ; target++ {
		if !treeEvents.Wait(target, 10*time.Second) {
			t.Fatalf("hang: no workspace:tree_changed payload carried the changed path %s", probe)
		}
	drain:
		for {
			select {
			case batch := <-payloadCh:
				for _, changed := range batch {
					if changed == probe {
						return
					}
				}
			default:
				break drain
			}
		}
	}
}

// TestWatchDirectory_CodeRescopesToSessionTree pins the session-switch path:
// the panel re-roots the file tree via WatchDirectory and the watcher follows
// — from the checkout to an outside-checkout managed tree, tracked emit roots
// moving along — while a repeated call with the same root keeps the live
// watcher instead of tearing it down.
func TestWatchDirectory_CodeRescopesToSessionTree(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	f := h.api
	checkout := h.project.WorkspacePath
	t.Cleanup(closeAPIWatcher(f))
	f.emitEvent = func(string, ...any) {}

	// Fresh project: the watcher starts checkout-rooted (no sessions).
	f.switchProjectSetupWatcher(context.Background(), h.project)
	if root := codeWatcherRoot(t, f); root != checkout {
		t.Fatalf("initial watcher root = %q, want the checkout %q", root, checkout)
	}

	managed := f.mustManagedSession(t, "", true, "")
	tree := managed.WorkspaceBinding.WorkspacePath

	// Session switch: the panel re-roots at the session workspace.
	if err := f.WatchDirectory(tree); err != nil {
		t.Fatalf("WatchDirectory(session tree): %v", err)
	}
	if root := codeWatcherRoot(t, f); root != tree {
		t.Fatalf("watcher root after re-scope = %q, want the session tree %q", root, tree)
	}
	f.activeProjectMu.RLock()
	tracked := f.activeResearchRoot
	f.activeProjectMu.RUnlock()
	if want := config.ProjectResearchPath(tree); tracked != want {
		t.Fatalf("tracked research root = %q, want the session tree's %q", tracked, want)
	}

	// A repeat call with the same root keeps the live watcher (no teardown).
	f.watcherMu.Lock()
	live := f.watcher
	f.watcherMu.Unlock()
	if err := f.WatchDirectory(tree); err != nil {
		t.Fatalf("WatchDirectory(same tree): %v", err)
	}
	f.watcherMu.Lock()
	kept := f.watcher == live
	f.watcherMu.Unlock()
	if !kept {
		t.Fatal("repeated WatchDirectory with an unchanged root replaced the watcher")
	}
}

// TestWatchDirectory_CodeStaleRescopeSkipped pins the re-scope freshness
// guard: Wails binding calls race, so a LATE WatchDirectory for a tree the
// active-session authority no longer resolves to must be skipped — neither
// the watcher root nor the tracked research/papers emit roots may move back,
// and the live watcher must survive the rejected request untouched.
func TestWatchDirectory_CodeStaleRescopeSkipped(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	f := h.api
	checkout := h.project.WorkspacePath
	t.Cleanup(closeAPIWatcher(f))
	f.emitEvent = func(string, ...any) {}

	// Fresh project, no sessions: the checkout IS the authority fallback, so
	// a checkout-rooted request goes through (and creates the watcher).
	if err := f.WatchDirectory(checkout); err != nil {
		t.Fatalf("WatchDirectory(checkout, no sessions): %v", err)
	}
	if root := codeWatcherRoot(t, f); root != checkout {
		t.Fatalf("watcher root = %q, want the checkout %q", root, checkout)
	}

	// A managed session, SELECTED by the user (persisted): the authority —
	// and with it the switch-time watcher root — moves to the session tree.
	managed := f.mustManagedSession(t, "", true, "")
	tree := managed.WorkspaceBinding.WorkspacePath
	if err := f.SaveProjectActiveSession(h.project.ID, managed.ID); err != nil {
		t.Fatalf("SaveProjectActiveSession(managed): %v", err)
	}
	sessionWS, hasSessionWS := f.switchProjectSetupWatcher(context.Background(), h.project)
	// The tracked roots: switchProjectActivate derives them through
	// trackedSessionRoots from the SAME snapshot the setup returns — mirror
	// that here (calling activate itself would need the full orchestrator
	// builder the harness does not wire).
	researchRoot, papersRoot, comparisonsRoot := trackedSessionRoots(h.project, sessionWS, hasSessionWS)
	f.activeProjectMu.Lock()
	f.activeResearchRoot = researchRoot
	f.activePapersRoot = papersRoot
	f.activeComparisonsRoot = comparisonsRoot
	f.activeProjectMu.Unlock()
	if root := codeWatcherRoot(t, f); root != tree {
		t.Fatalf("switch root = %q, want the selected session tree %q", root, tree)
	}
	f.activeProjectMu.RLock()
	switchTracked := f.activeResearchRoot
	f.activeProjectMu.RUnlock()
	if want := config.ProjectResearchPath(tree); switchTracked != want {
		t.Fatalf("tracked research root after switch = %q, want the session tree's %q", switchTracked, want)
	}

	// The late stale request (the checkout) is skipped: root and tracked
	// research root stay on the selected tree, and the watcher instance is
	// kept — a rejected re-scope must not tear the live watcher down.
	f.watcherMu.Lock()
	live := f.watcher
	f.watcherMu.Unlock()
	if err := f.WatchDirectory(checkout); err != nil {
		t.Fatalf("WatchDirectory(stale checkout): %v", err)
	}
	if root := codeWatcherRoot(t, f); root != tree {
		t.Fatalf("watcher root after stale request = %q, want the session tree %q (a stale re-scope must be skipped)", root, tree)
	}
	f.activeProjectMu.RLock()
	tracked := f.activeResearchRoot
	f.activeProjectMu.RUnlock()
	if want := config.ProjectResearchPath(tree); tracked != want {
		t.Fatalf("tracked research root = %q, want the session tree's %q", tracked, want)
	}
	f.watcherMu.Lock()
	kept := f.watcher == live
	f.watcherMu.Unlock()
	if !kept {
		t.Fatal("a skipped stale re-scope must not replace the watcher")
	}

	// The authority moves to the checkout (a selected LOCAL session): the
	// same checkout request now goes through — the guard tracks the
	// authority, not the first accepted root.
	local, err := h.manager.CreateSession(h.project.ID, checkout)
	if err != nil {
		t.Fatalf("CreateSession (local): %v", err)
	}
	local.LastActiveAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	local.CreatedAt = local.LastActiveAt
	if err := h.store.SaveSession(context.Background(), *local); err != nil {
		t.Fatalf("SaveSession (local): %v", err)
	}
	if err := f.SaveProjectActiveSession(h.project.ID, local.ID); err != nil {
		t.Fatalf("SaveProjectActiveSession(local): %v", err)
	}
	if err := f.WatchDirectory(checkout); err != nil {
		t.Fatalf("WatchDirectory(checkout, local selected): %v", err)
	}
	if root := codeWatcherRoot(t, f); root != checkout {
		t.Fatalf("watcher root after authority move = %q, want the checkout %q", root, checkout)
	}
}

// TestWatcherEmitters_TolerateNilEmitter pins the nil-emitter contract of the
// helpers the fsnotify callbacks emit through: a FrontendAPI without Wails
// event wiring (test harnesses, early startup) must not crash the watcher
// goroutine when a debounced batch lands. Regression: the CODE-mode callback
// called the emitEvent field without a nil guard and a stray .git event
// SIGSEGV'd the whole test binary.
func TestWatcherEmitters_TolerateNilEmitter(t *testing.T) {
	f := &FrontendAPI{agentDir: t.TempDir(), logger: slog.New(slog.DiscardHandler)}
	f.seedPublished.Store(true)
	root := t.TempDir()
	researchRoot := config.ProjectResearchPath(root)
	papersRoot := filepath.Join(root, "papers")
	f.activeProjectMu.Lock()
	f.activeResearchRoot = researchRoot
	f.activePapersRoot = papersRoot
	f.activeProjectMu.Unlock()

	if got := f.emitResearchFileChanged(researchRoot, "proj-1", []string{filepath.Join(researchRoot, "R-001", "brief.md")}); !got {
		t.Errorf("emitResearchFileChanged(research-scoped path) = %t, want true (nil emitter must not change scoping)", got)
	}
	if got := f.emitPapersChanged(papersRoot, "", "proj-1", []string{filepath.Join(papersRoot, "a.pdf")}); !got {
		t.Errorf("emitPapersChanged(paper-library path) = %t, want true (nil emitter must not change scoping)", got)
	}
	if got := f.emitResearchFileChanged(researchRoot, "proj-1", []string{filepath.Join(root, "outside.txt")}); got {
		t.Errorf("emitResearchFileChanged(non-scoped path) = %t, want false", got)
	}

	// The skills/agents/commands watcher callbacks share the same nil-emitter
	// contract: their fsnotify callbacks emit through the guarded helpers, so
	// a FrontendAPI without Wails event wiring must not crash here either.
	f.emitSkillsChanged()
	f.emitAgentsChanged()
	f.emitCommandsChanged()
}
