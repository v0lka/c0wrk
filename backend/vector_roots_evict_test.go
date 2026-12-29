package backend

// The per-root LRU's idle-first eviction (ADR-164): a manager with an
// indexing pass in flight (Manager.Indexing) is spared while an idle
// non-focus manager can go — the eviction's Shutdown would cancel the pass —
// and when every non-focus manager is indexing the capacity bound still
// holds through the plain LRU fallback, logged at Info.

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/vectorindex"
)

func evictCandidate(root string, age time.Duration, indexing bool) vectorEvictionCandidate {
	return vectorEvictionCandidate{root: root, used: time.Unix(0, 0).Add(age), indexing: indexing}
}

// TestPopLRUVictim_PrefersIdleThenFallsBack pins the victim choice as a pure
// function: the oldest IDLE candidate goes while any exists — even when an
// indexing candidate is older — and only an all-indexing candidate set falls
// back to the plain LRU with the flag that drives the Info line.
func TestPopLRUVictim_PrefersIdleThenFallsBack(t *testing.T) {
	cases := []struct {
		name         string
		candidates   []vectorEvictionCandidate
		wantRoot     string
		wantRest     []string
		wantFallBack bool
	}{
		{
			name: "an older indexing manager is spared for the oldest idle one",
			candidates: []vectorEvictionCandidate{
				evictCandidate("indexing-oldest", time.Hour, true),
				evictCandidate("idle-new", 3*time.Hour, false),
				evictCandidate("idle-old", 2*time.Hour, false),
			},
			wantRoot: "idle-old",
			wantRest: []string{"indexing-oldest", "idle-new"},
		},
		{
			name: "no idle candidate: the plain LRU fallback",
			candidates: []vectorEvictionCandidate{
				evictCandidate("busy-new", 3*time.Hour, true),
				evictCandidate("busy-old", 2*time.Hour, true),
			},
			wantRoot:     "busy-old",
			wantRest:     []string{"busy-new"},
			wantFallBack: true,
		},
		{
			name:       "an empty candidate set yields nothing",
			candidates: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, rest, fellBack, ok := popLRUVictim(tc.candidates)
			if tc.wantRoot == "" {
				if ok {
					t.Fatalf("popLRUVictim returned %q from an empty set", v.root)
				}
				return
			}
			if !ok {
				t.Fatal("popLRUVictim found no victim")
			}
			if v.root != tc.wantRoot {
				t.Errorf("victim = %q; want %q", v.root, tc.wantRoot)
			}
			if fellBack != tc.wantFallBack {
				t.Errorf("fellBack = %v; want %v", fellBack, tc.wantFallBack)
			}
			var got []string
			for _, c := range rest {
				got = append(got, c.root)
			}
			if strings.Join(got, ",") != strings.Join(tc.wantRest, ",") {
				t.Errorf("remaining candidates = %v; want %v", got, tc.wantRest)
			}
		})
	}
}

// gatedCorpusFactory returns a registry factory whose managers share one
// gated embedder: the first corpus build parks inside the gate, every later
// attach of the same snapshot parks on the build lease — so every manager
// the factory builds is indexing (Manager.Indexing) until the gate opens.
func gatedCorpusFactory(vr *VectorRoots, started chan<- struct{}, release <-chan struct{}, once *sync.Once) func() (*vectorindex.Manager, error) {
	return func() (*vectorindex.Manager, error) {
		return vectorindex.NewManager(vectorindex.ManagerConfig{
			EmbeddingFunc: func(ctx context.Context, _ string) ([]float32, error) {
				once.Do(func() { close(started) })
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return make([]float32, 4), nil
			},
			ShutdownGrace: 2 * time.Minute,
			Corpus:        vr.CorpusRegistry(),
		})
	}
}

// newIdleVectorManager builds a manager that never ran a project — idle by
// construction (no init, no pass).
func newIdleVectorManager(t *testing.T) *vectorindex.Manager {
	t.Helper()
	mgr, err := vectorindex.NewManager(vectorindex.ManagerConfig{
		EmbeddingFunc: func(context.Context, string) ([]float32, error) { return make([]float32, 4), nil },
		ShutdownGrace: time.Minute,
	})
	if err != nil {
		t.Fatalf("NewManager(idle): %v", err)
	}
	return mgr
}

// waitRootClosed blocks until the eviction drain of root has returned. The
// closing entry exists only while the drain is in flight, so a missing entry
// means the drain already returned (the drain goroutine can delete it and
// close the channel between the test's unlock and this read) — treat that as
// closed instead of failing the test; the eviction assertion lives on the
// vr.roots absence checks.
func waitRootClosed(t *testing.T, vr *VectorRoots, root string) {
	t.Helper()
	vr.mu.Lock()
	ch := vr.closing[root]
	vr.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-time.After(60 * time.Second):
		t.Fatalf("watchdog: the eviction drain of %s never returned", root)
	}
}

// TestVectorRoots_EvictionSparesIndexingManager pins ADR-164's second
// criterion at the registry level: with the capacity exceeded and the
// indexing manager the LEAST recently used of all, the victim is the oldest
// IDLE manager — the indexing one stays in the registry, same manager object.
func TestVectorRoots_EvictionSparesIndexingManager(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	wt := h.addManagedWorktree(t, "tree-spare", "feat-spare")

	ready := make(chan struct{})
	close(ready)
	buildStarted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	h.roots.SetFactory(gatedCorpusFactory(h.roots, buildStarted, release, &once), ready, nil)
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	mgrB, err := h.roots.ManagerForRoot(ctx, wt)
	if err != nil {
		t.Fatalf("ManagerForRoot(indexing root): %v", err)
	}
	select {
	case <-buildStarted:
	case <-time.After(30 * time.Second):
		t.Fatal("watchdog: the root never entered its corpus build")
	}
	indexingRoot := canonicalRoot(wt)

	// Five entries (capacity 4), stamped so the INDEXING manager is the
	// least recently used of all and the idle ones are progressively newer;
	// the focus is a fifth, pinned idle manager.
	vr := h.roots
	base := time.Now().Add(-time.Hour)
	focus := canonicalRoot(filepath.Join(t.TempDir(), "focus"))
	idle := make([]string, 3)
	vr.mu.Lock()
	if got := vr.roots[indexingRoot]; got == nil || got.mgr != mgrB {
		vr.mu.Unlock()
		t.Fatal("the indexing root is not registered with the manager ManagerForRoot returned")
	}
	if !mgrB.Indexing() {
		vr.mu.Unlock()
		t.Fatal("the manager building the corpus does not report Indexing()")
	}
	vr.roots[indexingRoot].lastUsed = base
	for i := range idle {
		idle[i] = canonicalRoot(filepath.Join(t.TempDir(), fmt.Sprintf("idle-%d", i)))
		vr.roots[idle[i]] = &vectorRootEntry{mgr: newIdleVectorManager(t), projectID: h.proj.ID, lastUsed: base.Add(time.Duration(i+1) * time.Minute)}
	}
	vr.roots[focus] = &vectorRootEntry{mgr: newIdleVectorManager(t), projectID: h.proj.ID, lastUsed: time.Now()}
	vr.focus = focus
	if len(vr.roots) != vectorRootsCapacity+1 {
		vr.mu.Unlock()
		t.Fatalf("fixture holds %d managers; want %d (one over the cap)", len(vr.roots), vectorRootsCapacity+1)
	}
	vr.evictLocked()
	remaining := len(vr.roots)
	kept, indexingKept := vr.roots[indexingRoot]
	vr.mu.Unlock()

	if remaining != vectorRootsCapacity {
		t.Errorf("%d managers remain after eviction; want %d", remaining, vectorRootsCapacity)
	}
	if !indexingKept {
		t.Fatal("the indexing manager was evicted although idle managers existed")
	}
	if kept.mgr != mgrB {
		t.Error("the indexing root's manager changed across the eviction")
	}
	waitRootClosed(t, vr, idle[0])
	vr.mu.Lock()
	defer vr.mu.Unlock()
	for _, root := range append(idle[1:], focus, indexingRoot) {
		if _, ok := vr.roots[root]; !ok {
			t.Errorf("root %s was evicted; only the oldest idle one (%s) should go", root, idle[0])
		}
	}
	if !mgrB.Indexing() {
		t.Error("the spared manager stopped indexing during the eviction — its pass was disturbed")
	}
}

// TestVectorRoots_EvictionFallsBackToLRUWhenEveryManagerIsIndexing pins the
// fallback: when every non-focus manager is indexing, the capacity bound
// still holds — the least-recently-used one is evicted, with one Info line
// naming the fallback and the root.
func TestVectorRoots_EvictionFallsBackToLRUWhenEveryManagerIsIndexing(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	var logs bytes.Buffer
	h.api.logger = slog.New(slog.NewTextHandler(&logs, nil))

	ready := make(chan struct{})
	close(ready)
	buildStarted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	h.roots.SetFactory(gatedCorpusFactory(h.roots, buildStarted, release, &once), ready, nil)
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	vr := h.roots
	busy := make([]string, 0, vectorRootsCapacity)
	for _, name := range []string{"tree-busy-a", "tree-busy-b", "tree-busy-c", "tree-busy-d"} {
		wt := h.addManagedWorktree(t, name, "feat-"+name)
		mgr, err := vr.ManagerForRoot(ctx, wt)
		if err != nil {
			t.Fatalf("ManagerForRoot(%s): %v", name, err)
		}
		if !mgr.Indexing() {
			t.Fatalf("the manager of %s does not report Indexing() right after its creation", name)
		}
		busy = append(busy, canonicalRoot(wt))
	}
	select {
	case <-buildStarted:
	case <-time.After(30 * time.Second):
		t.Fatal("watchdog: no root ever entered its corpus build")
	}

	// The focus is a fifth, pinned idle manager; the four busy ones are
	// stamped oldest-first so the first-created root is the LRU victim.
	base := time.Now().Add(-time.Hour)
	focus := canonicalRoot(filepath.Join(t.TempDir(), "focus"))
	vr.mu.Lock()
	for i, root := range busy {
		vr.roots[root].lastUsed = base.Add(time.Duration(i) * time.Minute)
	}
	vr.roots[focus] = &vectorRootEntry{mgr: newIdleVectorManager(t), projectID: h.proj.ID, lastUsed: time.Now()}
	vr.focus = focus
	logs.Reset()
	vr.evictLocked()
	remaining := len(vr.roots)
	vr.mu.Unlock()

	if remaining != vectorRootsCapacity {
		t.Errorf("%d managers remain after the fallback eviction; want %d", remaining, vectorRootsCapacity)
	}
	if out := logs.String(); !strings.Contains(out, "every non-focus manager is indexing") || !strings.Contains(out, busy[0]) {
		t.Errorf("the fallback eviction was not logged as such; log output:\n%s", out)
	}
	waitRootClosed(t, vr, busy[0])
	vr.mu.Lock()
	defer vr.mu.Unlock()
	for _, root := range append(busy[1:], focus) {
		if _, ok := vr.roots[root]; !ok {
			t.Errorf("root %s was evicted; the fallback takes only the least-recently-used one (%s)", root, busy[0])
		}
	}
}
