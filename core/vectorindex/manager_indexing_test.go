package vectorindex

// Manager.Indexing (ADR-164): the per-root LRU registry's eviction spare
// reads this flag under its own lock, so it must be true for exactly the
// window in which an eviction's Shutdown would cancel a pass in flight — from
// SwitchProject's synchronous launch of the init through the init's early
// exits and its background pass — and false again once that work settled.

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
)

// newGatedIndexingManager builds a legacy-mode manager over a one-file
// workspace whose embedder parks on the gate: SwitchProject's init runs a
// full pass that blocks inside the embedding call, so the manager is
// genuinely indexing until the test releases the gate.
func newGatedIndexingManager(t *testing.T, gate *gatingEmbedder) (mgr *Manager, workspace, storage string) {
	t.Helper()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package main\n\n// indexing marker\n"), 0o644); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}
	mgr, err := NewManager(ManagerConfig{
		EmbeddingFunc: gate.embed,
		Logger:        slog.New(slog.DiscardHandler),
		// The gate is released before Shutdown runs; the generous grace only
		// keeps the cleanup drain from skipping Close on a loaded runner.
		ShutdownGrace: time.Minute,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(mgr.Shutdown)
	return mgr, ws, filepath.Join(t.TempDir(), "vector-index")
}

// waitGateStarted blocks until the gated embedder is inside the pass.
func waitGateStarted(t *testing.T, gate *gatingEmbedder) {
	t.Helper()
	select {
	case <-gate.started:
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the init never entered its embedding pass")
	}
}

// joinInitAndPass waits for the init goroutine and every pass goroutine to
// return — the in-package join the counter's drop is ordered before.
func joinInitAndPass(mgr *Manager) {
	mgr.initWG.Wait()
	mgr.indexingWG.Wait()
}

// TestManagerIndexing_TracksInitAndBackgroundPass pins the happy path: a
// fresh manager is idle; SwitchProject's launch flips Indexing on
// synchronously (no idle window a concurrent eviction could observe); the
// flag stays on while the init's full pass is parked in the embedder; it is
// off again once the init and its pass returned.
func TestManagerIndexing_TracksInitAndBackgroundPass(t *testing.T) {
	gate := &gatingEmbedder{release: make(chan struct{}), started: make(chan struct{})}
	mgr, ws, storage := newGatedIndexingManager(t, gate)
	if mgr.Indexing() {
		t.Fatal("a fresh manager reports indexing before any SwitchProject")
	}

	if err := mgr.SwitchProject("p-indexing", ws, storage, ProjectCallbacks{}); err != nil {
		t.Fatalf("SwitchProject: %v", err)
	}
	if !mgr.Indexing() {
		t.Fatal("Indexing() = false right after SwitchProject launched the init — the registry could evict an about-to-index manager as idle")
	}
	waitGateStarted(t, gate)
	if !mgr.Indexing() {
		t.Fatal("Indexing() = false while the init's full pass is in flight")
	}

	close(gate.release)
	joinInitAndPass(mgr)
	if mgr.Indexing() {
		t.Fatal("Indexing() = true after the init and its background pass settled")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := mgr.Service().WaitReady(ctx); err != nil {
		t.Fatalf("the index never became ready after the pass: %v", err)
	}
}

// TestManagerIndexing_CancelledInitCountReleasedByPassGoroutine pins the
// HAND-OFF path under cancellation: a SwitchProject to No Project cancels the
// init, but the manager stays indexing for as long as the pass goroutine is
// still parked in the embedder — the count was handed to that goroutine, and
// its own deferred drop releases it when it returns. (The init's early-exit
// drop — an init that launches no pass at all — is pinned separately by
// TestManagerIndexing_DroppedWhenInitFailsBeforeLaunch.)
func TestManagerIndexing_CancelledInitCountReleasedByPassGoroutine(t *testing.T) {
	gate := &gatingEmbedder{release: make(chan struct{}), started: make(chan struct{})}
	mgr, ws, storage := newGatedIndexingManager(t, gate)
	if err := mgr.SwitchProject("p-indexing-cancel", ws, storage, ProjectCallbacks{}); err != nil {
		t.Fatalf("SwitchProject: %v", err)
	}
	waitGateStarted(t, gate)

	if err := mgr.SwitchProject(core.NoProjectID, "", "", ProjectCallbacks{}); err != nil {
		t.Fatalf("SwitchProject(No Project): %v", err)
	}
	if !mgr.Indexing() {
		t.Fatal("Indexing() = false while the cancelled init's pass is still parked in the embedder — the pass goroutine has not returned yet")
	}
	close(gate.release)
	joinInitAndPass(mgr)
	if mgr.Indexing() {
		t.Fatal("Indexing() = true after a cancelled init returned — the count leaked on an early exit")
	}
}

// TestManagerIndexing_DroppedWhenInitFailsBeforeLaunch pins ADR-164 D2's
// init-exit drop: an init that dies BEFORE launching its pass (here: an
// uncreatable vector-index directory makes SetProject fail) never hands the
// count to a pass goroutine, so the deferred `!passHandedOff` decrement is
// the only thing that releases it. Without that drop the manager reads
// "indexing" for the rest of its life — and under ADR-164 D3 an indexing
// manager is spared by idle-first eviction, silently pinning a dead
// manager's decode in the per-root LRU.
//
// The join is initWG.Wait (via joinInitAndPass), not the failure
// notification: notifyInitFailure fires BEFORE the return that runs the
// deferred drop, so asserting from OnFailure would race it.
func TestManagerIndexing_DroppedWhenInitFailsBeforeLaunch(t *testing.T) {
	// An uncreatable vector index path: a subpath beneath a regular file, so
	// os.MkdirAll inside SetProject fails and the init takes its init-fatal
	// exit.
	blocker := filepath.Join(t.TempDir(), "not_a_dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}
	mgr, err := NewManager(ManagerConfig{
		EmbeddingFunc: fakeEmbeddingFunc(),
		Logger:        slog.New(slog.DiscardHandler),
		ShutdownGrace: time.Minute,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(mgr.Shutdown)

	if err := mgr.SwitchProject("p-init-fatal", ws, filepath.Join(blocker, "vector_index"), ProjectCallbacks{}); err != nil {
		t.Fatalf("SwitchProject: %v", err)
	}
	if !mgr.Indexing() {
		t.Fatal("Indexing() = false right after SwitchProject launched the init")
	}
	joinInitAndPass(mgr)
	if mgr.Indexing() {
		t.Fatal("Indexing() = true after an init-fatal exit that launched no pass — the count leaked")
	}
}
