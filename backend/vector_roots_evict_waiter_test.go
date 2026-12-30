package backend

// The eviction drain when the victim WAITS on another root's corpus build
// (ADR-164): the victim's pass is not the builder of the shared snapshot's
// corpus, so its attach parks on the single-flight build lease another root
// holds. Manager.Shutdown cancels the pass context, and the lease wait must
// end with it — a waiter that ignored the context sat out the whole
// corpusBuildWait window (10 minutes), outliving the bounded Shutdown and
// failing the eviction test's watchdog (CI run 52677519389, linux amd64,
// attempt 1: "watchdog: the eviction drain of ... never returned").

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/vectorindex"
)

// TestVectorRoots_EvictionOfLeaseWaiterDrains pins that drain bound: the
// evicted root is whichever busy root did NOT become the corpus builder, so
// its Shutdown drains a manager parked on the lease — and it returns at once.
func TestVectorRoots_EvictionOfLeaseWaiterDrains(t *testing.T) {
	h := newVectorWorktreeHarness(t)

	ready := make(chan struct{})
	close(ready)
	buildStarted := make(chan struct{})
	release := make(chan struct{})
	var buildOnce sync.Once
	var enteredMu sync.Mutex
	entered := make([]int, 0, 1)
	sequence := 0
	vr := h.roots
	// The gated embedder parks the corpus builder; every later attach of the
	// same snapshot waits on the build lease instead. Managers are numbered
	// so the test can tell which of them the scheduler made the builder.
	vr.SetFactory(func() (*vectorindex.Manager, error) {
		sequence++
		id := sequence
		return vectorindex.NewManager(vectorindex.ManagerConfig{
			EmbeddingFunc: func(ctx context.Context, _ string) ([]float32, error) {
				enteredMu.Lock()
				entered = append(entered, id)
				enteredMu.Unlock()
				buildOnce.Do(func() { close(buildStarted) })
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
	}, ready, nil)
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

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

	// Manager #1 is the first root created; the eviction victim is one of
	// the OTHER busy roots — a lease waiter, never the builder.
	enteredMu.Lock()
	builderID := entered[0]
	enteredMu.Unlock()
	victimIdx := 0
	if builderID == 1 {
		victimIdx = 1
	}

	// The focus is a fifth, pinned idle manager; the victim is stamped
	// strictly the oldest so the all-indexing fallback takes exactly it.
	base := time.Now().Add(-time.Hour)
	focus := canonicalRoot(filepath.Join(t.TempDir(), "focus"))
	vr.mu.Lock()
	for i, root := range busy {
		vr.roots[root].lastUsed = base.Add(time.Duration(i) * time.Minute)
	}
	vr.roots[busy[victimIdx]].lastUsed = base.Add(-time.Minute)
	vr.roots[focus] = &vectorRootEntry{mgr: newIdleVectorManager(t), projectID: h.proj.ID, lastUsed: time.Now()}
	vr.focus = focus
	victim := busy[victimIdx]
	vr.evictLocked()
	vr.mu.Unlock()

	vr.mu.Lock()
	closed := vr.closing[victim]
	vr.mu.Unlock()
	if closed == nil {
		t.Fatalf("the eviction did not park %s in the closing set", victim)
	}
	select {
	case <-closed:
	case <-time.After(15 * time.Second):
		t.Fatalf("watchdog: the eviction drain of the lease waiter %s never returned", victim)
	}
}
