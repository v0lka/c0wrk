package backend

// ADR-104 stage-5 backend acceptance: deletion aligns with the shared
// store's OWNERSHIP records instead of "delete the whole worktree store":
// a released-then-RESURRECTED tree keeps its vector data, a released tree's
// own delta and marker go away while other roots' data (and the corpus they
// still reach) survives, and the switch sweep over the project's shared
// store is reachability-driven (root markers + branch references), never
// branch-name-keyed for shared artifacts.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/core/vectorindex"
)

// wireCorpusFactory re-wires the harness manager factory with the shared
// corpus registry (the desktop wiring): managed-tree attaches build
// snapshot corpora + per-root overlays and write refs/ ownership records.
func wireCorpusFactory(h *vectorWorktreeHarness) {
	ready := make(chan struct{})
	close(ready)
	h.roots.SetFactory(func() (*vectorindex.Manager, error) {
		return vectorindex.NewManager(vectorindex.ManagerConfig{
			EmbeddingFunc: func(context.Context, string) ([]float32, error) {
				return make([]float32, 4), nil
			},
			ShutdownGrace: 2 * time.Minute,
			Corpus:        h.roots.CorpusRegistry(),
		})
	}, ready, nil)
}

// sharedStoreDir is the project's shared vector store (branches/, refs/, …).
func (h *vectorWorktreeHarness) sharedStoreDir() string {
	return config.ProjectVectorIndexPath(h.agentDir, h.proj.ID)
}

// storeEntryNames lists dir/file names under the shared store's sub with
// the given prefix.
func (h *vectorWorktreeHarness) storeEntryNames(t *testing.T, sub, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(h.sharedStoreDir(), sub))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if prefix == "" || filepathPrefix(e.Name(), prefix) {
			out = append(out, e.Name())
		}
	}
	return out
}

// waitAttached drives a root's manager to a ready, fully attached state, with
// NO polling and NO wall-clock deadline: service readiness (the collection
// opened), then the manager's own idle barrier for ALL its background work —
// the init's incremental pass AND the store-migration sweep (WaitReady alone
// flips while the pass walk still has workspace files open; WaitIndexingIdle
// counts the sweep too because its git spawns run with their cwd inside the
// tree, and on Windows removing the tree while one is in flight is a sharing
// violation on the directory — the exact CI flake this barrier exists to
// close; it parks on the pass count's drop and the sweep flag's clear,
// whichever lands last) — then the assertions that the pass's terminal state
// is IndexStateReady and that wantOverlays distinct overlays are in the
// shared store (a bare ≥1 wait would be satisfied by ANOTHER root's overlay
// before this root's attach landed anything).
func (h *vectorWorktreeHarness) waitAttached(t *testing.T, root string, wantOverlays int) *vectorindex.Manager {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	mgr, err := h.roots.ManagerForRoot(ctx, root)
	if err != nil {
		t.Fatalf("ManagerForRoot(%s): %v", root, err)
	}
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	if err := mgr.Service().WaitReady(wctx); err != nil {
		t.Fatalf("root %s never became ready: %v", root, err)
	}
	// The context bounds a hang (watchdog); the wait itself parks on the
	// pass count's drop and retries nothing.
	if err := mgr.WaitIndexingIdle(wctx); err != nil {
		t.Fatalf("root %s background pass never settled: %v (status: %+v)", root, err, mgr.GetIndexStatus())
	}
	if got := mgr.GetIndexStatus().State; got != vectorindex.IndexStateReady {
		t.Fatalf("root %s settled in state %v, want %v (status: %+v)", root, got, vectorindex.IndexStateReady, mgr.GetIndexStatus())
	}
	if got := len(h.storeEntryNames(t, "branches", "branch_root_")); got < wantOverlays {
		t.Fatalf("root %s: overlays in the shared store = %d, want at least %d", root, got, wantOverlays)
	}
	// Readiness doesn't join the shared-store sweep. Removing this tree
	// while it enumerates branches kills the migration's Git process.
	marker := filepath.Join(h.sharedStoreDir(), "store_migration.json")
	for {
		data, err := os.ReadFile(marker)
		var state vectorindex.StoreMigrationState
		if err == nil {
			if err := json.Unmarshal(data, &state); err != nil {
				t.Fatalf("decode migration marker %s: %v", marker, err)
			}
			if state.Status == "done" {
				return mgr
			}
		} else if !os.IsNotExist(err) {
			t.Fatalf("read migration marker: %v", err)
		}
		if ctx.Err() != nil {
			t.Fatalf("store migration for %s never completed: status=%q err=%v", root, state.Status, err)
		}
		<-time.After(50 * time.Millisecond)
	}
}

// requireWorktreeDirRemoved deletes a managed worktree directory, with NO
// retry loop and NO wall-clock deadline: every member of the manager's
// background work set over the tree was driven to the idle barrier first
// (waitAttached — the pass AND the migration sweep, whose git spawns hold
// the tree as their cwd) or released synchronously (a registry Release
// drains and closes the manager's handles before it returns), and
// os.RemoveAll is synchronous — a removal failure is a real fixture error,
// not a timing window to absorb.
func requireWorktreeDirRemoved(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removing %s: %v", dir, err)
	}
}

// TestCleanupReleasedTreeVectorData_ResurrectionGuard pins the release-path
// guard: a released tree that a racing adoption RE-CREATED (the tree path
// exists again, its manager is live) keeps every vector artifact — the
// cleanup is deferred to that tree's own next release. Once the tree is
// really gone, the release removes exactly its OWN delta (overlay +
// ownership marker) and leaves the shared corpus (its branch reference
// still reaches it).
func TestCleanupReleasedTreeVectorData_ResurrectionGuard(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	wireCorpusFactory(h)
	wt := h.addManagedWorktree(t, "s-res", "wt-res")

	h.waitAttached(t, wt, 1)
	if got := len(h.storeEntryNames(t, "branches", "branch_snap_")); got != 1 {
		t.Fatalf("expected one snapshot corpus after the attach, got %d", got)
	}
	overlaysBefore := h.storeEntryNames(t, "branches", "branch_root_")
	if len(overlaysBefore) != 1 {
		t.Fatalf("expected one root overlay after the attach, got %v", overlaysBefore)
	}
	if got := len(h.storeEntryNames(t, "refs", "root_")); got != 1 {
		t.Fatalf("expected one root ownership marker, got %d", got)
	}

	// The resurrection: the tree still exists (a racing adoption recreated
	// it) — nothing is released, nothing is removed.
	h.api.cleanupReleasedTreeVectorData(h.proj.WorkspacePath, h.proj.ID, "s-res", wt)
	if got := len(h.storeEntryNames(t, "branches", "branch_root_")); got != 1 {
		t.Errorf("resurrected tree's overlay removed: %v", h.storeEntryNames(t, "branches", "branch_root_"))
	}
	if got := len(h.storeEntryNames(t, "refs", "root_")); got != 1 {
		t.Errorf("resurrected tree's ownership marker removed")
	}
	if h.roots.LiveManager(wt) == nil {
		t.Error("resurrected tree's manager released by the cleanup")
	}

	// The tree is really gone: its OWN delta goes, the corpus stays (the
	// branch's reference reaches it — no root does anymore). The manager is
	// deliberately NOT released first — the tree's manager is still live.
	requireWorktreeDirRemoved(t, wt)
	h.api.cleanupReleasedTreeVectorData(h.proj.WorkspacePath, h.proj.ID, "s-res", wt)
	if got := len(h.storeEntryNames(t, "branches", "branch_root_")); got != 0 {
		t.Errorf("released tree's overlay still present: %v", h.storeEntryNames(t, "branches", "branch_root_"))
	}
	if got := len(h.storeEntryNames(t, "refs", "root_")); got != 0 {
		t.Errorf("released tree's ownership marker still present: %d", got)
	}
	if got := len(h.storeEntryNames(t, "branches", "branch_snap_")); got != 1 {
		t.Errorf("shared corpus removed with the tree (the branch reference still reaches it): %d left", got)
	}
}

// TestSharedStoreSweep_KeepsLiveRootsData pins the switch sweep against the
// shared store: after one tree of two is released, the sweep (with every
// branch surviving) keeps the live root's overlay, marker and the shared
// corpus — deletion of a session/root never removes another root's data.
func TestSharedStoreSweep_KeepsLiveRootsData(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	wireCorpusFactory(h)
	wtA := h.addManagedWorktree(t, "tree-ga", "feat-ga")
	wtB := h.addManagedWorktree(t, "tree-gb", "feat-gb") // same commit as feat-a

	h.waitAttached(t, wtA, 1)
	h.waitAttached(t, wtB, 2)

	// Release tree B the way the session flow does (tree removed, then the
	// cleanup): B's overlay and marker go; the corpus is shared with A.
	// The vector manager is released FIRST: the registry's synchronous
	// Shutdown drain closes every handle the manager held over the tree —
	// the codebase's own Windows discipline (see deleteWorktreeVectorIndex,
	// whose Release precedes every data removal "so the removal works on
	// Windows too") — so the directory removal cannot hit a sharing
	// violation on the Windows CI leg.
	if m := h.roots.Release(wtB); m == nil {
		t.Fatal("tree B had no live manager to release")
	}
	requireWorktreeDirRemoved(t, wtB)
	h.api.cleanupReleasedTreeVectorData(h.proj.WorkspacePath, h.proj.ID, "tree-gb", wtB)

	mgr, disposable := h.roots.ManagerForCleanup()
	if mgr == nil {
		t.Fatal("no cleanup manager for the sweep")
	}
	if disposable {
		defer mgr.Shutdown()
	}
	removed := mgr.Service().PruneMissingBranchData(h.sharedStoreDir(), []string{"main", "feat-ga", "feat-gb"})
	if removed != 0 {
		t.Fatalf("sweep removed %d artifacts while every owner survives", removed)
	}

	if got := len(h.storeEntryNames(t, "branches", "branch_root_")); got != 1 {
		t.Errorf("live root A's overlay not exactly one after the sweep: %d", got)
	}
	if got := len(h.storeEntryNames(t, "refs", "root_")); got != 1 {
		t.Errorf("live root A's ownership marker not exactly one after the sweep: %d", got)
	}
	if got := len(h.storeEntryNames(t, "branches", "branch_snap_")); got != 1 {
		t.Errorf("shared corpus not exactly one after the sweep: %d", got)
	}
}
