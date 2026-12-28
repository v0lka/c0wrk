package backend

// Dead managed-worktree vector-index GC (see vector_dead_worktrees.go,
// ADR-165): the tests exercise the synchronous per-project sweep and the
// startup sweep directly — the SwitchProject hook is a detached `go` call
// whose failures are Debug-silent by contract — against the shared
// vectorWorktreeHarness (real git worktrees, real per-root registry).

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
)

// fixtureDeadWorktreeArtifacts writes a removed tree's pre-shared-store
// leftovers: the legacy per-tree storage root (with its embedded cache) and
// the legacy cache-sibling entry, each carrying payloadSize bytes.
func fixtureDeadWorktreeArtifacts(t *testing.T, agentDir, projectID, name string, payloadSize int) (storage, cache, legacy string) {
	t.Helper()
	storage, err := config.WorktreeVectorIndexPath(agentDir, projectID, name)
	if err != nil {
		t.Fatalf("storage path: %v", err)
	}
	cache, err = config.WorktreeEmbeddingCachePath(agentDir, projectID, name)
	if err != nil {
		t.Fatalf("cache path: %v", err)
	}
	legacy, err = config.LegacyWorktreeEmbeddingCachePath(agentDir, projectID, name)
	if err != nil {
		t.Fatalf("legacy cache path: %v", err)
	}
	for _, dir := range []string{storage, cache, legacy} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "payload.bin"), make([]byte, payloadSize), 0o640); err != nil {
			t.Fatalf("write payload under %s: %v", dir, err)
		}
	}
	return storage, cache, legacy
}

// rootRefsMentioning counts the ownership markers under <viRoot>/refs whose
// recorded workspace root is needle. The marker is a JSON envelope
// (rootrefs.go writeRootRef), so the record must be PARSED and its Root
// compared semantically: on Windows json.Marshal escapes every backslash of
// the native tree path, and a substring match against the raw bytes can
// never find it (production reads markers the same way — readRootRefs
// unmarshals and stats r.Root).
func rootRefsMentioning(t *testing.T, viRoot, needle string) int {
	t.Helper()
	want := filepath.Clean(needle)
	entries, err := os.ReadDir(filepath.Join(viRoot, "refs"))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".ref") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(viRoot, "refs", e.Name()))
		if err != nil {
			continue
		}
		var ref struct {
			Root string `json:"root"`
		}
		if json.Unmarshal(data, &ref) == nil && filepath.Clean(ref.Root) == want {
			n++
		}
	}
	return n
}

// waitTreeGone pins the fixture's post-removal invariant: an externally
// removed tree is really off the disk before the sweep runs. On Windows the
// removal is lazy — git can report success while the directory is still
// delete-pending, and os.Stat answers with something other than ErrNotExist
// until the last handle closes; a sweep racing that window fail-closed keeps
// the tree. The bounded retry synchronizes with those holders (the same
// discipline removeWorktreeDir applies to its own removal); non-Windows legs
// fail on the first mismatch, so a fixture bug never hides behind the retry.
func waitTreeGone(t *testing.T, dir string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := os.Stat(dir)
		if os.IsNotExist(err) {
			return
		}
		if runtime.GOOS != "windows" || !time.Now().Before(deadline) {
			t.Fatalf("fixture: %s still on disk after the external removal (err=%v)", dir, err)
		}
		<-time.After(200 * time.Millisecond)
	}
}

// sweepUntilCollected runs the idempotent dead-worktree sweep until it
// reports want removed trees, returning the last result — the caller keeps
// the exact-count assertion. On Windows a first pass can legitimately
// collect nothing on a loaded runner: the released manager's shutdown drain
// can outlive its grace, deferring the lexical .zap Close to the zombie
// closer, and Windows then cannot unlink the still-open overlay artifacts —
// every DeleteRootOverlay victim removal sharing-violates, freed stays 0
// and the sweep, counting only actual removals, reports none (the same
// drain-vs-unlink exposure the harness's ShutdownGrace widening and
// removeWorktreeDir already document). The sweep is idempotent and its
// contract names the recovery — the artifact is disk garbage a later sweep
// retries — so this retry IS that later sweep, bounded. POSIX unlinking
// never sharing-violates, so the first pass collects there and any miss
// fails immediately: a real sweep regression is never retried into a pass.
func sweepUntilCollected(t *testing.T, h *vectorWorktreeHarness, want int) deadWorktreeGCResult {
	t.Helper()
	res := h.api.gcDeadWorktreeVectorIndexes(h.proj)
	if res.trees >= want || runtime.GOOS != "windows" {
		return res
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		<-time.After(200 * time.Millisecond)
		res = h.api.gcDeadWorktreeVectorIndexes(h.proj)
		if res.trees >= want {
			return res
		}
	}
	return res
}

// TestGCDeadWorktreeVectorIndexes_RemovesDeadTreeArtifacts pins the GC's
// core contract on a tree the app never saw being removed: a routed tree
// (live manager, overlay marker in the shared store) whose directory is
// deleted by the git CLI loses its manager, overlay marker, legacy storage
// root and both cache locations; a second, never-routed dead tree loses its
// legacy artifacts too; the legacy cache container goes once empty.
func TestGCDeadWorktreeVectorIndexes_RemovesDeadTreeArtifacts(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	viRoot := config.ProjectVectorIndexPath(h.agentDir, h.proj.ID)
	legacyCacheDir := config.LegacyWorktreeEmbeddingCacheDir(h.agentDir, h.proj.ID)

	// A routed tree: its manager attached a view, so the shared store carries
	// its overlay + ownership marker. Then the user removes it with git.
	tree := h.addManagedWorktree(t, "s-gone", "topic-gone")
	mgr, err := h.roots.ManagerForRoot(context.Background(), tree)
	if err != nil {
		t.Fatalf("manager for the tree: %v", err)
	}
	waitForVectorBranch(t, mgr, "topic-gone")
	// The ownership marker is written by the view attach; pin it explicitly
	// so the assertion does not ride on index-pass timing. The marker and
	// the overlay store share one identity, so its removal proves the
	// primitive's overlay cleanup ran for this root.
	if err := mgr.Service().PinCorpusView(tree, "snap_test"); err != nil {
		t.Fatalf("pin the tree's corpus view: %v", err)
	}
	_, cache, legacy := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-gone", 128)
	h.repo.Git(t, "worktree", "remove", "--force", tree)
	waitTreeGone(t, tree)
	if refsBefore := rootRefsMentioning(t, viRoot, tree); refsBefore != 1 {
		t.Fatalf("fixture: ownership markers naming the tree = %d, want 1", refsBefore)
	}
	if h.roots.LiveManager(tree) == nil {
		t.Fatal("fixture: the tree's manager must be live before the sweep")
	}

	// A dead tree the app never routed this run: legacy artifacts only.
	storage2, _, legacy2 := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-dead", 64)

	res := sweepUntilCollected(t, h, 2)
	if res.trees != 2 {
		t.Fatalf("trees removed = %d, want 2", res.trees)
	}
	// The payload bytes are a floor: the routed tree's overlay artifacts in
	// the shared store count too.
	if floor := int64(3*128 + 3*64); res.bytes < floor {
		t.Fatalf("bytes freed = %d, want at least %d (the payload bytes of both trees' artifacts)", res.bytes, floor)
	}
	if h.roots.LiveManager(tree) != nil {
		t.Fatal("the externally removed tree's manager is still live after the sweep")
	}
	if got := rootRefsMentioning(t, viRoot, tree); got != 0 {
		t.Fatalf("ownership markers naming the dead tree = %d, want 0", got)
	}
	for path, what := range map[string]string{
		cache: "the routed tree's per-tree cache", legacy: "the routed tree's legacy cache",
		storage2: "the unrouted tree's legacy storage", legacy2: "the unrouted tree's legacy cache",
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s still present (err=%v)", what, err)
		}
	}
	if _, err := os.Stat(legacyCacheDir); !os.IsNotExist(err) {
		t.Fatalf("the legacy cache container must go once no entry remains (err=%v)", err)
	}
}

// TestGCDeadWorktreeVectorIndexes_KeepsLiveTrees pins the fail-closed half:
// a tree is alive while ANY spelling exists. A live legacy-container tree
// and a live project-scoped-container tree (the layout every new build
// provisions into — its legacy path never exists) keep their artifacts; only
// the tree with no spelling on disk is collected.
func TestGCDeadWorktreeVectorIndexes_KeepsLiveTrees(t *testing.T) {
	h := newVectorWorktreeHarness(t)

	liveLegacy := h.addManagedWorktree(t, "s-live", "topic-live")
	storageLive, cacheLive, legacyLive := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-live", 32)

	// A project-scoped tree: a plain directory is enough — liveness is
	// filesystem truth, and the legacy path for this name does not exist.
	container, err := config.NewManagedWorktreesDir(h.agentDir, h.proj.ID, "")
	if err != nil {
		t.Fatalf("project-scoped container: %v", err)
	}
	scoped := filepath.Join(container, "s-scoped")
	if err := os.MkdirAll(scoped, 0o750); err != nil {
		t.Fatalf("mkdir scoped tree: %v", err)
	}
	storageScoped, cacheScoped, legacyScoped := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-scoped", 32)

	storageDead, _, _ := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-dead", 32)

	res := sweepUntilCollected(t, h, 1)
	if res.trees != 1 {
		t.Fatalf("trees removed = %d, want 1 (only the tree with no spelling on disk)", res.trees)
	}
	for path, what := range map[string]string{
		liveLegacy: "the live legacy tree", scoped: "the live project-scoped tree",
		storageLive: "the live legacy tree's storage", cacheLive: "the live legacy tree's cache", legacyLive: "the live legacy tree's legacy cache",
		storageScoped: "the scoped tree's storage", cacheScoped: "the scoped tree's cache", legacyScoped: "the scoped tree's legacy cache",
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s must survive the sweep: %v", what, err)
		}
	}
	if _, err := os.Stat(storageDead); !os.IsNotExist(err) {
		t.Errorf("the dead tree's storage still present (err=%v)", err)
	}
}

// TestGCDeadWorktreeVectorIndexes_Idempotent pins the no-op second run: the
// sweep removes once, and a repeated sweep (the startup one after a switch
// one, or the next launch) reports nothing and changes nothing.
func TestGCDeadWorktreeVectorIndexes_Idempotent(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	storage, _, _ := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-dead", 16)

	first := sweepUntilCollected(t, h, 1)
	if first.trees != 1 {
		t.Fatalf("first sweep: trees = %d, want 1", first.trees)
	}
	second := h.api.gcDeadWorktreeVectorIndexes(h.proj)
	if second.trees != 0 || second.bytes != 0 {
		t.Fatalf("second sweep = %+v, want a no-op", second)
	}
	if _, err := os.Stat(storage); !os.IsNotExist(err) {
		t.Fatalf("dead storage present after two sweeps (err=%v)", err)
	}
}

// TestRunStartupDeadWorktreeGC_CoversInactiveProjects pins the startup
// sweep's reach: every registered project is swept, including one no switch
// ever activated, under the shared single-flight flag.
func TestRunStartupDeadWorktreeGC_CoversInactiveProjects(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	activeStorage, _, _ := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-dead", 16)

	inactive, err := h.api.projectManager.CreateProject("inactive-fixture", t.TempDir())
	if err != nil {
		t.Fatalf("register inactive project: %v", err)
	}
	if inactive.ID == h.proj.ID {
		t.Fatal("fixture: the inactive project must differ from the active one")
	}
	inactiveStorage, _, _ := fixtureDeadWorktreeArtifacts(t, h.agentDir, inactive.ID, "s-dead", 16)

	h.api.runStartupDeadWorktreeGC()

	for path, what := range map[string]string{activeStorage: "active project's dead tree", inactiveStorage: "inactive project's dead tree"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s: storage still present after the startup sweep (err=%v)", what, err)
		}
	}
}

// TestSweepDeadWorktreeVectorIndexes_SingleFlight pins the shared flag: a
// sweep already in flight absorbs a second trigger (the startup run covers
// every project; a switch firing meanwhile only duplicates idempotent work).
func TestSweepDeadWorktreeVectorIndexes_SingleFlight(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	storage, _, _ := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-dead", 16)

	// An in-flight sweep owns the flag: the second trigger is absorbed and
	// removes nothing itself.
	if _, ok := h.api.tryAcquireDeadWorktreeGC(); !ok {
		t.Fatal("fixture: the test must own the single-flight flag")
	}
	h.api.sweepDeadWorktreeVectorIndexes(h.proj)
	if _, err := os.Stat(storage); err != nil {
		t.Fatalf("the absorbed trigger must not have removed anything: %v", err)
	}

	// With the flag released the same trigger runs the sweep to completion.
	h.api.releaseDeadWorktreeGC()
	h.api.sweepDeadWorktreeVectorIndexes(h.proj)
	if _, err := os.Stat(storage); !os.IsNotExist(err) {
		t.Fatalf("dead storage still present after the un-flighted sweep (err=%v)", err)
	}
	h.api.deadWorktreeGCStateMu.Lock()
	inFlight := h.api.deadWorktreeGCInFlight
	h.api.deadWorktreeGCStateMu.Unlock()
	if inFlight {
		t.Fatal("the single-flight flag must be released when the sweep returns")
	}
}

// TestWorktreeTreeSpellings_CoversEveryContainer pins the spelling set the
// liveness probe consults: the legacy checkout-local container and the
// project-scoped container (the live layout of every new build — without it
// the sweep would mistake a live tree for a dead one).
func TestWorktreeTreeSpellings_CoversEveryContainer(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	p := &project.ProjectInfo{ID: h.proj.ID, WorkspacePath: h.proj.WorkspacePath}
	paths := h.api.worktreeTreeSpellings(p, "s-x")
	container, err := config.NewManagedWorktreesDir(h.agentDir, h.proj.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(config.ManagedWorktreesDir(h.proj.WorkspacePath), "s-x"),
		filepath.Join(container, "s-x"),
	}
	for _, w := range want {
		found := false
		for _, got := range paths {
			if got == w {
				found = true
			}
		}
		if !found {
			t.Errorf("spelling %q missing from %v", w, paths)
		}
	}
	if got := h.api.worktreeTreeSpellings(p, ".hidden"); got != nil {
		t.Errorf("an invalid tree name must yield no spellings, got %v", got)
	}
}

// TestDeleteWorktreeVectorIndex_ResurrectedSpellingKeepsData pins the
// primitive's own guard (the race backstop behind the sweep's probe): a
// spelling that exists again at cleanup time keeps ALL of the tree's data
// and reports nothing freed.
func TestDeleteWorktreeVectorIndex_ResurrectedSpellingKeepsData(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	storage, cache, legacy := fixtureDeadWorktreeArtifacts(t, h.agentDir, h.proj.ID, "s-back", 16)
	treePath := filepath.Join(config.ManagedWorktreesDir(h.proj.WorkspacePath), "s-back")
	if err := os.MkdirAll(treePath, 0o750); err != nil {
		t.Fatal(err)
	}

	freed := h.api.deleteWorktreeVectorIndex(h.proj.WorkspacePath, h.proj.ID, "s-back", treePath)
	if freed != 0 {
		t.Fatalf("bytes freed = %d, want 0 for a resurrected tree", freed)
	}
	for path, what := range map[string]string{storage: "storage", cache: "cache", legacy: "legacy cache"} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the resurrected tree's %s must survive: %v", what, err)
		}
	}
}

// TestGCDeadWorktreeVectorIndexes_CollectsSharedStoreLayoutTree pins the
// current-layout tree: a tree provisioned by the current build carries only
// the shared store's per-root overlay and ownership marker (no legacy
// per-tree artifacts at all), and the sweep discovers its name from the
// ownership records — removing the overlay, the marker and the manager.
func TestGCDeadWorktreeVectorIndexes_CollectsSharedStoreLayoutTree(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	wireCorpusFactory(h)
	tree := h.addManagedWorktree(t, "s-refs", "topic-refs")
	h.waitAttached(t, tree, 1)
	if got := len(h.storeEntryNames(t, "refs", "root_")); got != 1 {
		t.Fatalf("fixture: ownership markers = %d, want 1", got)
	}
	if got := len(h.storeEntryNames(t, "branches", "branch_root_")); got != 1 {
		t.Fatalf("fixture: overlays = %v, want 1", h.storeEntryNames(t, "branches", "branch_root_"))
	}
	// No legacy per-tree artifacts exist for a current-build tree; removing
	// it externally leaves only the shared-store overlay + marker behind.
	h.repo.Git(t, "worktree", "remove", "--force", tree)
	waitTreeGone(t, tree)

	res := sweepUntilCollected(t, h, 1)
	if res.trees != 1 {
		t.Fatalf("trees removed = %d, want 1 (the shared-store layout tree)", res.trees)
	}
	if got := len(h.storeEntryNames(t, "refs", "root_")); got != 0 {
		t.Errorf("dead tree's ownership marker still present: %d", got)
	}
	if got := len(h.storeEntryNames(t, "branches", "branch_root_")); got != 0 {
		t.Errorf("dead tree's overlay still present: %v", h.storeEntryNames(t, "branches", "branch_root_"))
	}
	if h.roots.LiveManager(tree) != nil {
		t.Error("the dead tree's manager is still live after the sweep")
	}
}

// TestRunStartupDeadWorktreeGC_RunsEvenWhenSwitchSweepHoldsTheFlag pins the
// direction the single-flight CAS used to drop: the startup sweep is the only
// trigger that covers every registered project, so it waits for an in-flight
// switch sweep to release the flag and then runs.
func TestRunStartupDeadWorktreeGC_RunsEvenWhenSwitchSweepHoldsTheFlag(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	inactive, err := h.api.projectManager.CreateProject("inactive-fixture", t.TempDir())
	if err != nil {
		t.Fatalf("register inactive project: %v", err)
	}
	inactiveStorage, _, _ := fixtureDeadWorktreeArtifacts(t, h.agentDir, inactive.ID, "s-dead", 16)

	if _, ok := h.api.tryAcquireDeadWorktreeGC(); !ok {
		t.Fatal("fixture: the test must own the single-flight flag")
	}
	var once sync.Once
	waiting := make(chan struct{})
	h.api.deadWorktreeGCWaitHook = func() { once.Do(func() { close(waiting) }) }
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.api.runStartupDeadWorktreeGC()
	}()
	<-waiting // the startup sweep is parked on the flag
	h.api.releaseDeadWorktreeGC()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watchdog: the startup sweep never completed after the flag was released")
	}
	if _, err := os.Stat(inactiveStorage); !os.IsNotExist(err) {
		t.Fatalf("inactive project's dead tree survived the startup sweep (err=%v)", err)
	}
}
