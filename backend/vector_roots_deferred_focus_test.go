package backend

// On-demand indexing + the deferred focus build (ADR-164 follow-up): a
// project switch or a Git-panel focus move changes only the status source
// and arms ONE process-wide timer; the index itself is built by the first
// routed request (semantic_search, RAG hints, the UI search — all through
// ManagerForRoot, under the process corpus-build slot) or by the deferred
// build once the focus has stayed put for the idle pause. A disabled
// registry arms nothing and builds nothing.

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/vectorindex"
	"github.com/v0lka/c0wrk/internal/gittest"
)

// lockedWriter is a mutex-guarded log sink: the vector managers log from
// their own goroutines, and the test reads the buffer while they run.
type lockedWriter struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func (w *lockedWriter) count(sub string) int {
	return strings.Count(w.String(), sub)
}

// countingVectorFactory is the harness factory with a build counter, a
// per-build token channel and an Info-level manager log sink, so a test can
// count manager builds AND the manager's own "project set for vector index"
// lines (the log line the old switch-builds-immediately behavior produced).
type countingVectorFactory struct {
	mu     sync.Mutex
	builds int
	logs   lockedWriter
	built  chan struct{}
}

func (c *countingVectorFactory) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.builds
}

func (c *countingVectorFactory) logCount(sub string) int { return c.logs.count(sub) }

// wireCountingFactory replaces the harness factory. Managers participate in
// the process corpus registry (their cold builds take the corpus-build slot)
// and log at Info into the counter's sink. embed may gate the embedding call
// to hold a corpus build in flight.
func wireCountingFactory(h *vectorWorktreeHarness, embed func(context.Context, string) ([]float32, error)) *countingVectorFactory {
	if embed == nil {
		embed = func(context.Context, string) ([]float32, error) { return make([]float32, 4), nil }
	}
	c := &countingVectorFactory{built: make(chan struct{}, 32)}
	ready := make(chan struct{})
	close(ready)
	h.roots.SetFactory(func() (*vectorindex.Manager, error) {
		c.mu.Lock()
		c.builds++
		c.mu.Unlock()
		select {
		case c.built <- struct{}{}:
		default:
		}
		return vectorindex.NewManager(vectorindex.ManagerConfig{
			EmbeddingFunc: embed,
			Logger:        slog.New(slog.NewTextHandler(&c.logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
			ShutdownGrace: 2 * time.Minute,
			Corpus:        h.roots.CorpusRegistry(),
		})
	}, ready, nil)
	return c
}

// debugRegistryLogs routes the registry's own diagnostics (Debug included)
// into a sink the test can scan for the deferred build's decision lines.
func debugRegistryLogs(h *vectorWorktreeHarness) *lockedWriter {
	w := &lockedWriter{}
	h.api.logger = slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return w
}

// observeFocusBuilds installs the registry's deferred-build observer and
// returns the channel every fire's decision lands on (reason "" = the build
// proceeded; otherwise the decision that declined it, the same reason the
// Debug line carries). The channel is buffered, so a fire never blocks.
func observeFocusBuilds(h *vectorWorktreeHarness) <-chan string {
	decisions := make(chan string, 32)
	h.roots.SetFocusBuildObserver(func(_ string, reason string) {
		select {
		case decisions <- reason:
		default:
		}
	})
	return decisions
}

// awaitFocusDecision parks until a deferred build reports want. The timeout is
// a hang watchdog, never an elapsed-time expectation — decisions that are not
// the awaited one (a re-arm while a slot is still busy) are skipped.
func awaitFocusDecision(t *testing.T, decisions <-chan string, want string, timeout time.Duration) {
	t.Helper()
	watchdog := time.NewTimer(timeout)
	defer watchdog.Stop()
	for {
		select {
		case got := <-decisions:
			if got == want {
				return
			}
		case <-watchdog.C:
			t.Fatalf("timed out waiting for the deferred focus build decision %q", want)
		}
	}
}

// takeFocusDecision reads the decision a synchronous fire already published
// (the call returns only after the observer ran), failing when none is queued.
func takeFocusDecision(t *testing.T, decisions <-chan string, want string) {
	t.Helper()
	select {
	case got := <-decisions:
		if got != want {
			t.Fatalf("deferred focus build decision = %q, want %q", got, want)
		}
	default:
		t.Fatalf("no deferred focus build decision was published; want %q", want)
	}
}

// TestSwitchProject_BurstBuildsNoManager is the burst AC: fifteen
// sequential project switches (alternating two real projects — the
// already-active path skips the vector step by design) create ZERO managers
// and log ZERO "project set for vector index" lines; the status surface
// reports the on-demand `idle` for the last focus; the first routed read
// then builds exactly one manager.
func TestSwitchProject_BurstBuildsNoManager(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	// No deferred build may land during the burst: the test is about the
	// switch path alone.
	h.roots.focusBuildDelay = time.Hour

	otherRoot := filepath.Join(worktreeTempDirBestEffort(t), "other")
	gittest.InitRepo(t, otherRoot, "other\n")
	other, err := h.api.projectManager.CreateProject("vector-switch-burst", otherRoot)
	if err != nil {
		t.Fatalf("CreateProject(other) = %v", err)
	}
	// SwitchProject can create a watcher; close it before harness teardown.
	t.Cleanup(func() { closeSwitchTestWatcher(t, h.api) })

	counts := wireCountingFactory(h, nil)
	for i := 0; i < 15; i++ {
		id := other.ID
		if i%2 == 0 {
			id = h.proj.ID
		}
		if err := h.api.SwitchProject(id); err != nil {
			t.Fatalf("SwitchProject #%d (%s): %v", i+1, id, err)
		}
	}

	if got := counts.count(); got != 0 {
		t.Fatalf("the 15-switch burst built %d managers, want 0", got)
	}
	if got := counts.logCount("project set for vector index"); got != 0 {
		t.Fatalf("the burst logged %d \"project set for vector index\" lines, want 0", got)
	}
	if got := h.roots.liveRootsForTest(); got != 0 {
		t.Fatalf("live roots after the burst = %d, want 0", got)
	}
	// The last switch (an even index) focused the harness project; the
	// status surface reports a cause-less idle with a live generation.
	if got := h.roots.FocusRoot(); got != canonicalRoot(h.proj.WorkspacePath) {
		t.Fatalf("focus after the burst = %q, want the checkout %q", got, h.proj.WorkspacePath)
	}
	st := h.api.GetVectorIndexStatus()
	if st.State != vectorStateIdle || st.LastError != "" || st.ErrorKind != "" || st.FocusGeneration == 0 {
		t.Fatalf("status after the burst = %+v, want a cause-less idle with a generation", st)
	}

	// The first routed read (what every user-facing RPC resolves through)
	// builds exactly one manager, and the status surface leaves idle for the
	// manager's own state.
	mgr, err := h.roots.FocusManager(context.Background())
	if err != nil {
		t.Fatalf("FocusManager after the burst: %v", err)
	}
	waitForVectorReady(t, mgr)
	if got := counts.count(); got != 1 {
		t.Fatalf("managers built after the first routed read = %d, want 1", got)
	}
	if got := counts.logCount("project set for vector index"); got != 1 {
		t.Fatalf("\"project set for vector index\" lines after the first routed read = %d, want 1", got)
	}
	if st := h.api.GetVectorIndexStatus(); st.State == vectorStateIdle {
		t.Fatalf("status still idle once the manager is live: %+v", st)
	}
}

// TestApplyFocus_DeferredBuildAfterIdle is the deferred-build AC: a focus
// move builds nothing at once (the surface reports idle), and after the idle
// pause the focus root is built with no routed request at all — the status
// stream then carries the fresh manager's state for the focused tree.
func TestApplyFocus_DeferredBuildAfterIdle(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	h.roots.focusBuildDelay = 20 * time.Millisecond
	decisions := observeFocusBuilds(h)
	counts := wireCountingFactory(h, nil)

	stream := make(chan VectorIndexStatus, 64)
	h.api.emitEvent = func(event string, data ...any) {
		if event != EventVectorIndexStatus || len(data) == 0 {
			return
		}
		if st, ok := data[0].(VectorIndexStatus); ok {
			select {
			case stream <- st:
			default:
			}
		}
	}

	tree := h.addManagedWorktree(t, "deferred-idle", "deferred-idle")
	if err := h.roots.ApplyFocus(context.Background(), canonicalRoot(tree)); err != nil {
		t.Fatalf("ApplyFocus(tree): %v", err)
	}
	if st := h.api.GetVectorIndexStatus(); st.State != vectorStateIdle {
		t.Fatalf("status right after the focus move = %+v, want idle", st)
	}
	if got := h.roots.liveRootsForTest(); got != 0 {
		t.Fatalf("live roots right after the focus move = %d, want 0", got)
	}

	// The deferred build lands on its own: the observer fires once the fire
	// has built and registered the manager, so the read below is not a race.
	awaitFocusDecision(t, decisions, "", 10*time.Second)
	if h.roots.LiveManager(tree) == nil {
		t.Fatal("the deferred build never registered the focus root's manager")
	}
	mgr, err := h.roots.FocusManager(context.Background())
	if err != nil {
		t.Fatalf("FocusManager (must find the deferred build's manager): %v", err)
	}
	waitForVectorReady(t, mgr)
	if got := counts.count(); got != 1 {
		t.Fatalf("managers built = %d, want exactly 1 (the focus root)", got)
	}

	// The focused stream carried the fresh manager's progress to ready.
	deadline := time.After(20 * time.Second)
	for {
		select {
		case st := <-stream:
			if st.State == "ready" && st.FocusGeneration != 0 {
				return
			}
		case <-deadline:
			t.Fatal("watchdog: the focused status stream never carried the deferred build's ready state")
		}
	}
}

// TestApplyFocus_DeferredBuildWaitsForFreeSlot is the slot AC: while another
// root's cold corpus build holds the process corpus-build slot, the deferred
// build DECLINES to start (one Debug line) and re-arms; once the slot frees,
// the re-armed timer builds the focus root. A background build must never
// queue behind an unrelated build for a root the user may leave again.
func TestApplyFocus_DeferredBuildWaitsForFreeSlot(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	h.roots.focusBuildDelay = 20 * time.Millisecond
	logs := debugRegistryLogs(h)
	decisions := observeFocusBuilds(h)

	buildStarted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	counts := wireCountingFactory(h, func(ctx context.Context, _ string) ([]float32, error) {
		once.Do(func() { close(buildStarted) })
		select {
		case <-release:
			return make([]float32, 4), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Root B builds first and parks inside its corpus build — the slot is
	// held for the whole gated pass.
	wtB := h.addManagedWorktree(t, "slot-b", "slot-b")
	if _, err := h.roots.ManagerForRoot(ctx, wtB); err != nil {
		t.Fatalf("ManagerForRoot(B): %v", err)
	}
	select {
	case <-buildStarted:
	case <-time.After(30 * time.Second):
		t.Fatal("watchdog: root B never entered its corpus build")
	}
	if !h.roots.CorpusRegistry().BuildSlotBusy() {
		t.Fatal("precondition: B's gated corpus build must hold the corpus-build slot")
	}

	// Focus A (same commit, different branch): its deferred build finds the
	// slot busy and declines — observable as the re-arm decision line — and
	// A stays unbuilt while the slot is held.
	wtA := h.addManagedWorktree(t, "slot-a", "slot-a")
	if err := h.roots.ApplyFocus(ctx, wtA); err != nil {
		t.Fatalf("ApplyFocus(A): %v", err)
	}
	awaitFocusDecision(t, decisions, "slot-busy", 10*time.Second)
	// The decision line is written before the observer fires.
	if logs.count("deferred focus build deferred again") == 0 {
		t.Fatal("the declined deferred build logged no decision line")
	}
	if got := h.roots.LiveManager(wtA); got != nil {
		t.Fatal("the focus root was built while another corpus build held the slot")
	}

	// The slot frees: the re-armed timer builds A on the next quiet pause.
	close(release)
	awaitFocusDecision(t, decisions, "", 30*time.Second)
	if h.roots.LiveManager(wtA) == nil {
		t.Fatal("the deferred build never ran once the corpus-build slot freed")
	}
	mgrA, err := h.roots.ManagerForRoot(ctx, wtA)
	if err != nil {
		t.Fatalf("ManagerForRoot(A): %v", err)
	}
	if err := mgrA.Service().WaitReady(ctx); err != nil {
		t.Fatalf("root A never became ready: %v", err)
	}
	if got := counts.count(); got != 2 {
		t.Fatalf("managers built = %d, want 2 (B's routed build + A's deferred build)", got)
	}
}

// TestApplyFocus_DisabledBuildsNothing is the master-switch AC: a disabled
// registry (vector_index.enabled=false) arms no deferred build and builds
// nothing for a focused root; the surface reports `disabled`. Re-enabling
// (SetFactory) re-arms the deferred build for the parked focus, so the root
// is built without a new focus move.
func TestApplyFocus_DisabledBuildsNothing(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	h.roots.focusBuildDelay = 20 * time.Millisecond
	decisions := observeFocusBuilds(h)
	counts := wireCountingFactory(h, nil)
	tree := h.addManagedWorktree(t, "disabled-focus", "disabled-focus")

	h.roots.Disable()
	if err := h.roots.ApplyFocus(context.Background(), canonicalRoot(tree)); err != nil {
		t.Fatalf("ApplyFocus(tree) on a disabled registry: %v", err)
	}
	// Nothing is armed while disabled — a deterministic check of the one
	// piece of state the fire path would need.
	h.roots.mu.Lock()
	armed := h.roots.focusBuildTimer != nil
	h.roots.mu.Unlock()
	if armed {
		t.Fatal("a disabled registry must not arm the deferred focus build")
	}
	if got := counts.count(); got != 0 {
		t.Fatalf("a disabled registry built %d managers, want 0", got)
	}
	if st := h.api.GetVectorIndexStatus(); st.State != vectorStateDisabled {
		t.Fatalf("status on a disabled registry = %+v, want disabled", st)
	}

	// Re-enable (the restartable init lands a factory): the parked focus
	// gets its deferred build without another focus move.
	reenabled := wireCountingFactory(h, nil)
	awaitFocusDecision(t, decisions, "", 10*time.Second)
	if h.roots.LiveManager(tree) == nil {
		t.Fatal("re-enabling the registry never re-armed the parked focus's deferred build")
	}
	if got := reenabled.count(); got != 1 {
		t.Fatalf("managers built after the re-enable = %d, want exactly 1 (the parked focus)", got)
	}
	if st := h.api.GetVectorIndexStatus(); st.State == vectorStateDisabled || st.State == vectorStateIdle {
		t.Fatalf("status after the re-enable's deferred build = %+v, want a manager state", st)
	}
}

// TestApplyFocus_NewFocusOwnsTheTimer pins the reset: a new focus move
// replaces the one timer, so the previous root is never built by the stale
// arm, and a fire that still races through (a stale generation) builds
// nothing and says why.
func TestApplyFocus_NewFocusOwnsTheTimer(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	h.roots.focusBuildDelay = 20 * time.Millisecond
	logs := debugRegistryLogs(h)
	decisions := observeFocusBuilds(h)
	counts := wireCountingFactory(h, nil)

	wtA := h.addManagedWorktree(t, "timer-a", "timer-a")
	wtB := h.addManagedWorktree(t, "timer-b", "timer-b")
	if err := h.roots.ApplyFocus(context.Background(), wtA); err != nil {
		t.Fatalf("ApplyFocus(A): %v", err)
	}
	_, staleGeneration := h.roots.statusFocus()
	if err := h.roots.ApplyFocus(context.Background(), wtB); err != nil {
		t.Fatalf("ApplyFocus(B): %v", err)
	}

	// A stale fire (the generation A's arm carried) is refused. focusBuildFired
	// is synchronous, so the decision and its line are already published.
	h.roots.focusBuildFired(staleGeneration)
	takeFocusDecision(t, decisions, "stale-focus")
	if logs.count(`deferred focus build skipped`) == 0 || logs.count(`reason=stale-focus`) == 0 {
		t.Fatal("a stale deferred-build fire was not refused with the stale-focus reason")
	}
	if got := counts.count(); got != 0 {
		t.Fatalf("a stale fire built %d managers, want 0", got)
	}

	// Only B — the current focus — is built by the live arm.
	awaitFocusDecision(t, decisions, "", 10*time.Second)
	if h.roots.LiveManager(wtB) == nil {
		t.Fatal("the current focus's deferred build never ran")
	}
	if got := h.roots.LiveManager(wtA); got != nil {
		t.Fatal("the previous focus root was built — the new focus did not own the one timer")
	}
	if got := counts.count(); got != 1 {
		t.Fatalf("managers built = %d, want exactly 1 (the current focus)", got)
	}
}

// TestApplyFocus_SameRootReapplyKeepsTheArmedTimer pins finding 52: a
// same-root re-apply (a status re-sync, a second Git-panel focus event for
// the same tree) neither postpones the armed build nor replaces the timer's
// handle — the timer the first focus armed keeps ownership.
func TestApplyFocus_SameRootReapplyKeepsTheArmedTimer(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	h.roots.focusBuildDelay = time.Hour
	tree := h.addManagedWorktree(t, "same-root", "same-root")

	if err := h.roots.ApplyFocus(context.Background(), tree); err != nil {
		t.Fatalf("ApplyFocus(tree): %v", err)
	}
	h.roots.mu.Lock()
	timer := h.roots.focusBuildTimer
	h.roots.mu.Unlock()
	if timer == nil {
		t.Fatal("the first ApplyFocus armed no deferred build timer")
	}

	if err := h.roots.ApplyFocus(context.Background(), tree); err != nil {
		t.Fatalf("ApplyFocus(tree) re-apply: %v", err)
	}
	h.roots.mu.Lock()
	same := h.roots.focusBuildTimer == timer
	h.roots.stopFocusBuildLocked()
	h.roots.mu.Unlock()
	if !same {
		t.Fatal("a same-root re-apply replaced the armed timer; it must keep the running one")
	}
}

// TestRelease_ClearsFocusWithoutLiveManager pins finding 44: under on-demand
// focus the focused root has no manager entry, so releasing it (the
// dead-tree sweep path) must still clear the focus instead of leaving it
// pointing at the deleted tree — and ReleaseProject must do the same for a
// project-owned focus root with no entry.
func TestRelease_ClearsFocusWithoutLiveManager(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	h.roots.focusBuildDelay = time.Hour
	idleRoot := canonicalRoot(t.TempDir())
	if err := h.roots.ApplyFocus(context.Background(), idleRoot); err != nil {
		t.Fatalf("ApplyFocus(idle root): %v", err)
	}
	if m := h.roots.Release(idleRoot); m != nil {
		t.Fatal("precondition: an on-demand focus root has no live manager to release")
	}
	if got := h.roots.FocusRoot(); got != "" {
		t.Fatalf("Release left the focus dangling at %q", got)
	}

	tree := h.addManagedWorktree(t, "release-proj", "release-proj")
	if err := h.roots.ApplyFocus(context.Background(), tree); err != nil {
		t.Fatalf("ApplyFocus(tree): %v", err)
	}
	if released := h.roots.ReleaseProject(h.proj.ID); len(released) != 0 {
		t.Fatalf("precondition: no live manager expected, got %d", len(released))
	}
	if got := h.roots.FocusRoot(); got != "" {
		t.Fatalf("ReleaseProject left the focus dangling at %q", got)
	}
}

// Service readiness and indexing can both precede watcher.Add. These single-root
// tests need GitMonitor.Start's post-Add signal before the harness shuts down.
func watchVectorMonitorStart(t *testing.T, h *vectorWorktreeHarness) func() {
	t.Helper()
	started := make(chan struct{})
	signal := sync.OnceFunc(func() { close(started) })
	logger := slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.MessageKey && a.Value.String() == "git monitor started" {
				signal()
			}
			return a
		},
	}))
	ready := make(chan struct{})
	close(ready)
	h.roots.SetFactory(func() (*vectorindex.Manager, error) {
		return vectorindex.NewManager(vectorindex.ManagerConfig{
			EmbeddingFunc: func(context.Context, string) ([]float32, error) { return make([]float32, 4), nil },
			Logger:        logger,
			ShutdownGrace: 2 * time.Minute,
		})
	}, ready, nil)
	return func() {
		t.Helper()
		select {
		case <-started:
		case <-time.After(20 * time.Second):
			t.Fatal("git monitor did not start before the watchdog expired")
		}
	}
}

// TestReindexVectorIndex_IdleRootWaitsForItsInit pins finding 7: the first
// "Build index" click on an idle focus root creates the manager and Reindex
// must wait for the init it just launched instead of failing with the false
// "no active workspace indexer; open a project first".
func TestReindexVectorIndex_IdleRootWaitsForItsInit(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	waitForMonitor := watchVectorMonitorStart(t, h)
	h.roots.focusBuildDelay = time.Hour
	tree := h.addManagedWorktree(t, "reindex-idle", "reindex-idle")
	if err := h.roots.ApplyFocus(context.Background(), tree); err != nil {
		t.Fatalf("ApplyFocus(tree): %v", err)
	}
	if got := h.roots.liveRootsForTest(); got != 0 {
		t.Fatalf("precondition: idle focus root must have no live manager, got %d", got)
	}
	if err := h.api.ReindexVectorIndex(); err != nil {
		t.Fatalf("ReindexVectorIndex on an idle focus root: %v", err)
	}
	if h.roots.LiveManager(tree) == nil {
		t.Fatal("the reindex left no live manager for the focus root")
	}
	waitForMonitor()
}
