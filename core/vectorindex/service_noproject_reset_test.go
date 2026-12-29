package vectorindex

import (
	"context"
	"testing"
	"time"

	chromem "github.com/philippgille/chromem-go"
)

const noProjectIDForTest = "__no_project__"

// awaitNoProjectLanding blocks until the No Project state has landed — the
// reset installed by the background applier or by the in-flight open's
// deferred apply — and fails the test if it never does. The wait is
// event-driven (the Service closes the broadcast channel it returns on every
// landing); the timer is a hang watchdog, never an absence sample.
func awaitNoProjectLanding(t *testing.T, svc *Service) {
	t.Helper()
	watchdog := time.NewTimer(10 * time.Second)
	defer watchdog.Stop()
	for {
		landed := svc.noProjectAppliedCh()
		svc.mu.RLock()
		currentID := svc.current.projectID
		svc.mu.RUnlock()
		if currentID == noProjectIDForTest {
			return
		}
		select {
		case <-landed:
		case <-watchdog.C:
			t.Fatalf("queued No Project reset never landed; current project = %q", currentID)
		}
	}
}

// TestResetForNoProject_DoesNotBlockOnInFlightOpen pins the fix for the
// "CHAT/CODE toggle does nothing for minutes" failure.
//
// A No Project switch resets the service, which needs the write lock —
// and SetProject holds that lock for the entire persistent DB open (chromem
// gob-decodes every document of every branch collection: minutes on a large
// index, ~6 GB / ~1M documents in the field). Blocking on it held the
// backend's project-switch lock for that whole window, so every toggle failed
// on its bounded acquire. The reset must therefore return AT ONCE and let the
// in-flight open apply it as its last act.
func TestResetForNoProject_DoesNotBlockOnInFlightOpen(t *testing.T) {
	origNewPersistentDB := newPersistentDB
	defer func() { newPersistentDB = origNewPersistentDB }()

	openStarted := make(chan struct{})
	releaseOpen := make(chan struct{})
	newPersistentDB = func(path string, compress bool) (*chromem.DB, error) {
		close(openStarted)
		<-releaseOpen
		return origNewPersistentDB(path, compress)
	}

	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	openErr := make(chan error, 1)
	// ADR-064: the (heavy) persistent DB open now happens in SwitchBranch,
	// which holds the write lock for its whole duration; SetProject only
	// prepares the layout.
	go func() {
		if err := svc.SetProject("proj-a", t.TempDir()); err != nil {
			openErr <- err
			return
		}
		openErr <- svc.SwitchBranch(context.Background(), "main")
	}()

	select {
	case <-openStarted:
	case <-time.After(10 * time.Second):
		close(releaseOpen)
		t.Fatal("the open never reached chromem.NewPersistentDB")
	}

	// Contended path: the reset must not wait for the open to finish.
	start := time.Now()
	svc.ResetForNoProject(noProjectIDForTest)
	elapsed := time.Since(start)
	if elapsed > time.Second {
		close(releaseOpen)
		t.Fatalf("ResetForNoProject blocked for %v while an open held the lock; want an immediate return", elapsed)
	}
	if svc.pendingNoProjectReset.Load() == nil {
		close(releaseOpen)
		t.Fatal("expected the No Project reset to be queued while the open holds the lock")
	}

	close(releaseOpen)
	if err := <-openErr; err != nil {
		t.Fatalf("open: %v", err)
	}

	// The reset is delivered by the background applier (kickNoProjectResetApplier)
	// once the lock holder releases — no longer "by the open as its last act",
	// because ADR-064 moved the open out of SetProject. Await the landing.
	awaitNoProjectLanding(t, svc)
	if svc.pendingNoProjectReset.Load() != nil {
		t.Fatal("the queued reset must be consumed")
	}
	if svc.GetCollection() != nil {
		t.Fatal("the No Project state must carry no collection")
	}
	if svc.IsReady() {
		t.Fatal("the No Project state must not be ready")
	}
}

// TestResetForNoProject_ImmediateWhenIdle pins the uncontended path: with no
// open in flight the reset applies synchronously and installs the empty
// in-memory No Project state (readiness dropped, no collection).
func TestResetForNoProject_ImmediateWhenIdle(t *testing.T) {
	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	if err := svc.SetProject("proj-a", t.TempDir()); err != nil {
		t.Fatalf("SetProject: %v", err)
	}
	svc.SetReady(true)

	svc.ResetForNoProject(noProjectIDForTest)

	if svc.pendingNoProjectReset.Load() != nil {
		t.Fatal("nothing should be queued when no open is in flight")
	}
	if got := svc.current.projectID; got != noProjectIDForTest {
		t.Fatalf("current project = %q, want %q", got, noProjectIDForTest)
	}
	if svc.GetCollection() != nil {
		t.Fatal("the No Project state must carry no collection")
	}
	if svc.IsReady() {
		t.Fatal("the No Project state must not be ready")
	}
}

// TestResetForNoProject_QueuedBehindNonOpenHolderEventuallyLands pins the
// second failure mode of the queued reset: a request recorded while the lock
// is held by something OTHER than a SetProject open (an indexing pass's
// AddDocuments window, ValidateCollection, a Browse) must still LAND once
// that holder releases — previously nothing ever drained the queue, so the
// outgoing project's collection stayed live forever (and the next unrelated
// SetProject applied the stale reset, wiping itself).
func TestResetForNoProject_QueuedBehindNonOpenHolderEventuallyLands(t *testing.T) {
	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	if err := svc.SetProject("proj-a", t.TempDir()); err != nil {
		t.Fatalf("SetProject: %v", err)
	}

	// Simulate a non-SetProject write-lock holder (an indexing pass).
	svc.AcquireWriteLock()
	svc.ResetForNoProject(noProjectIDForTest)
	if got := svc.current.projectID; got != "proj-a" {
		svc.ReleaseWriteLock()
		t.Fatalf("current project = %q while the holder still owns the lock, want proj-a (the reset must be deferred)", got)
	}
	svc.ReleaseWriteLock()

	// The background applier must land the reset once the holder releases.
	awaitNoProjectLanding(t, svc)
	if svc.pendingNoProjectReset.Load() != nil {
		t.Fatal("the queued reset must be consumed once it lands")
	}
}

// TestResetForNoProject_QueuedBehindReadHolderEventuallyLands is the read-lock
// variant of the same scenario: TryLock also fails while a Browse or
// ValidateCollection holds s.mu with an RLock, so the reset queues there too
// and must land when the reader releases.
func TestResetForNoProject_QueuedBehindReadHolderEventuallyLands(t *testing.T) {
	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	if err := svc.SetProject("proj-a", t.TempDir()); err != nil {
		t.Fatalf("SetProject: %v", err)
	}

	svc.mu.RLock()
	svc.ResetForNoProject(noProjectIDForTest)
	svc.mu.RUnlock()

	awaitNoProjectLanding(t, svc)
}

// TestResetForNoProject_QueuedResetDoesNotWipeSubsequentlyOpenedProject pins
// the primary failure mode: a reset queued behind a non-open holder must
// NEVER wipe a project opened after the reset was requested. The newer
// SetProject supersedes the queued request (queue voided at the start of its
// critical section; generation guard discards any late lock-free store), so
// project B survives both appliers — the background goroutine and
// SetProject's own deferred apply.
func TestResetForNoProject_QueuedResetDoesNotWipeSubsequentlyOpenedProject(t *testing.T) {
	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	if err := svc.SetProject("proj-a", t.TempDir()); err != nil {
		t.Fatalf("SetProject: %v", err)
	}

	// Queue a reset behind a NON-SetProject write holder, then release.
	svc.AcquireWriteLock()
	svc.ResetForNoProject(noProjectIDForTest)
	if svc.pendingNoProjectReset.Load() == nil {
		svc.ReleaseWriteLock()
		t.Fatal("expected the reset to be queued while a non-open holder owns the lock")
	}
	svc.ReleaseWriteLock()

	// The user then opens project B: the newer open supersedes the reset.
	staleGen := svc.openGen.Load()
	if err := svc.SetProject("proj-b", t.TempDir()); err != nil {
		t.Fatalf("SetProject(proj-b): %v", err)
	}

	// The open voids the queue in its critical section, so the superseded
	// request is gone the moment SetProject returns — a direct assertion, not
	// an absent-after-a-wait sample.
	if svc.pendingNoProjectReset.Load() != nil {
		t.Fatal("SetProject must void the queued reset it supersedes")
	}

	svc.mu.RLock()
	currentID := svc.current.projectID
	currentPath := svc.current.projectPath
	svc.mu.RUnlock()
	if currentID != "proj-b" || currentPath == "" {
		t.Fatalf("current project = %q (path %q) after opening proj-b; a queued reset predating the open must never wipe it", currentID, currentPath)
	}

	// Deterministic check of the generation guard itself: forge a request
	// stamped with the pre-open generation — exactly what a lock-free store
	// racing past SetProject's queue-clear would leave behind — and drain it.
	// It must be discarded, not applied.
	svc.pendingNoProjectReset.Store(&pendingNoProjectResetRequest{
		projectID: noProjectIDForTest,
		openGen:   staleGen,
	})
	svc.mu.Lock()
	svc.applyPendingNoProjectResetLocked()
	svc.mu.Unlock()

	svc.mu.RLock()
	currentID = svc.current.projectID
	svc.mu.RUnlock()
	if currentID != "proj-b" {
		t.Fatalf("current project = %q after draining a stale-generation request, want proj-b", currentID)
	}
	if svc.pendingNoProjectReset.Load() != nil {
		t.Fatal("the stale request must be consumed (discarded) by the applier")
	}
}

// TestResetForNoProject_QueuedDuringOpenWindowLands pins the residual race
// found in review: a No Project reset requested in the window AFTER a
// SetProject stamped its generation but BEFORE that open acquired the lock
// carries the open's OWN generation, so the open must neither drop it at the
// start of its critical section nor let the background applier apply it
// before the open installs — in both lock-acquisition orderings the reset
// wins and the service ends in the No Project state (the user's CHAT toggle
// was the last action).
func TestResetForNoProject_QueuedDuringOpenWindowLands(t *testing.T) {
	svc, err := NewService(ServiceConfig{EmbeddingFunc: fakeEmbeddingFunc()})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	if err := svc.SetProject("proj-a", t.TempDir()); err != nil {
		t.Fatalf("SetProject(proj-a): %v", err)
	}

	// A non-open write holder (e.g. an indexing pass) owns the lock;
	// project B's open stamps its generation and then blocks on the lock.
	svc.AcquireWriteLock()
	stamped := make(chan int64, 1)
	svc.openStamped = func(gen int64) {
		select {
		case stamped <- gen:
		default:
		}
	}
	openErr := make(chan error, 1)
	go func() { openErr <- svc.SetProject("proj-b", t.TempDir()) }()
	// The open announces the generation it stamped and then parks on the lock
	// we hold: the queued reset below is therefore stamped with B's own
	// generation, deterministically ordered.
	select {
	case <-stamped:
	case <-time.After(10 * time.Second):
		svc.ReleaseWriteLock()
		t.Fatal("SetProject(proj-b) never stamped its generation")
	}
	svc.openStamped = nil

	// The user toggles CHAT while B's open is still waiting for the lock:
	// the queued request is stamped with B's own generation.
	svc.ResetForNoProject(noProjectIDForTest)
	if svc.pendingNoProjectReset.Load() == nil {
		svc.ReleaseWriteLock()
		t.Fatal("expected the reset to be queued while the holder owns the lock")
	}

	// Whichever of the background applier and B's open wins the lock, the
	// reset must land: the applier defers to the in-flight open
	// (openPending > 0), and the open applies the same-generation request as
	// its last act — AFTER installing B.
	svc.ReleaseWriteLock()
	if err := <-openErr; err != nil {
		t.Fatalf("SetProject(proj-b): %v", err)
	}

	awaitNoProjectLanding(t, svc)
	if svc.pendingNoProjectReset.Load() != nil {
		t.Fatal("the queued reset must be consumed once it lands")
	}
}
