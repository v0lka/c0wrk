package core

import (
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
)

// Compile-time assertion that compositeTrajectoryStore satisfies the SDK
// TrajectoryStore contract (Sync + Steps).
var _ agent.TrajectoryStore = (*compositeTrajectoryStore)(nil)

// trajectoryTaskStore is a TaskPersistence mock focused on SaveTrajectory. It
// records every persisted snapshot, and can simulate a slow DB (gate) or a
// failing DB (saveErr). All non-trajectory methods are inherited from
// mockTaskStoreWithReactivate as no-ops. Safe for concurrent use.
type trajectoryTaskStore struct {
	mockTaskStoreWithReactivate
	mu      sync.Mutex
	saved   [][]agent.Step
	saveErr error

	// gate, when set, parks every SaveTrajectory until the test closes it: a
	// deterministic slow DB (a wall-clock sleep would tie the test to the
	// scheduler instead of to the write it is modelling).
	gate chan struct{}
	// savedCh is closed and replaced under mu by every persisted snapshot, so
	// a waiter is woken by the write itself rather than polling for the count.
	savedCh chan struct{}
}

func (m *trajectoryTaskStore) SaveTrajectory(_ string, steps []agent.Step) error {
	m.mu.Lock()
	gate := m.gate
	m.mu.Unlock()
	if gate != nil {
		<-gate
	}
	m.mu.Lock()
	snap := make([]agent.Step, len(steps))
	copy(snap, steps)
	m.saved = append(m.saved, snap)
	prev := m.savedCh
	m.savedCh = make(chan struct{})
	m.mu.Unlock()
	if prev != nil {
		close(prev)
	}
	return m.saveErr
}

// nextSave returns a channel closed by the next persisted snapshot. Callers
// take it BEFORE inspecting the count, so a save in between closes the channel
// they hold.
func (m *trajectoryTaskStore) nextSave() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.savedCh == nil {
		m.savedCh = make(chan struct{})
	}
	return m.savedCh
}

func (m *trajectoryTaskStore) LoadTrajectory(_ string) ([]agent.Step, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.saved) == 0 {
		return nil, nil
	}
	last := m.saved[len(m.saved)-1]
	out := make([]agent.Step, len(last))
	copy(out, last)
	return out, nil
}

func (m *trajectoryTaskStore) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.saved)
}

func (m *trajectoryTaskStore) lastSaved() []agent.Step {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.saved) == 0 {
		return nil
	}
	return m.saved[len(m.saved)-1]
}

// trajSteps builds a trajectory of named steps for assertions.
func trajSteps(names ...string) []agent.Step {
	steps := make([]agent.Step, len(names))
	for i, n := range names {
		steps[i] = agent.Step{
			Thought:     "thinking " + n,
			Action:      llm.ToolCall{ID: n, Name: n},
			Observation: "obs " + n,
		}
	}
	return steps
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// waitForTrajectoryCount polls the mock until at least `want` snapshots have
// been persisted AND the composite store's writer slot is free, failing the
// test on timeout. Because the DB write is async, callers MUST wait before
// asserting on persisted state. The writer-idle half is load-bearing for
// determinism: Sync skips the persist when a write is still outstanding (the
// one-slot best-effort contract), and the slot is released only after the
// writer goroutine's deferred teardown — strictly after SaveTrajectory made
// the snapshot visible in the mock. Returning on the count alone would let
// the next Sync land inside that teardown window and be silently skipped,
// stranding the snapshot forever (observed as a CI flake: "timed out waiting
// for 2 persisted snapshots; got 1"). With the slot observed empty, the next
// Sync is guaranteed to start its own write.
func waitForTrajectoryCount(tb testing.TB, cs *compositeTrajectoryStore, m *trajectoryTaskStore, want int) {
	tb.Helper()
	watchdog := time.NewTimer(10 * time.Second)
	defer watchdog.Stop()
	for {
		// Both notifications are taken BEFORE the state is inspected, so a
		// save or a slot release in between wakes this waiter instead of
		// being lost.
		saved := m.nextSave()
		settled := cs.awaitWriteSettled()
		if m.count() >= want && len(cs.sem) == 0 {
			return
		}
		select {
		case <-saved:
		case <-settled:
		case <-watchdog.C:
			tb.Fatalf("timed out waiting for %d persisted snapshots; got %d", want, m.count())
		}
	}
}

func assertStepsEqual(tb testing.TB, got, want []agent.Step) {
	tb.Helper()
	if len(got) != len(want) {
		tb.Fatalf("expected %d steps, got %d (%v)", len(want), len(got), got)
	}
	for i := range want {
		if got[i].Action.Name != want[i].Action.Name {
			tb.Errorf("step %d: action name = %q, want %q", i, got[i].Action.Name, want[i].Action.Name)
		}
		if got[i].Thought != want[i].Thought {
			tb.Errorf("step %d: thought = %q, want %q", i, got[i].Thought, want[i].Thought)
		}
	}
}

// TestCompositeTrajectoryStore_PersistsFullTrajectoryOnSync verifies that each
// Sync persists the FULL current trajectory (a complete snapshot upsert), not
// just a delta — satisfying the "each ReAct iteration persists the full
// trajectory" criterion. Between iterations we let the prior async write settle,
// exactly as the LLM-bound ReAct loop would (seconds between Syncs vs. a
// millisecond DB write).
func TestCompositeTrajectoryStore_PersistsFullTrajectoryOnSync(t *testing.T) {
	store := &trajectoryTaskStore{}
	mem := &trajectoryHolder{}
	cs := newCompositeTrajectoryStore(mem, "task-1", store, discardLogger())

	// Simulate the ReAct loop syncing a growing trajectory.
	cs.Sync(trajSteps("a"))
	waitForTrajectoryCount(t, cs, store, 1)
	assertStepsEqual(t, store.lastSaved(), trajSteps("a"))

	cs.Sync(trajSteps("a", "b"))
	waitForTrajectoryCount(t, cs, store, 2)
	assertStepsEqual(t, store.lastSaved(), trajSteps("a", "b"))

	cs.Sync(trajSteps("a", "b", "c"))
	waitForTrajectoryCount(t, cs, store, 3)
	assertStepsEqual(t, store.lastSaved(), trajSteps("a", "b", "c"))

	// The in-memory copy (consumed by reflect) must match.
	assertStepsEqual(t, cs.Steps(), trajSteps("a", "b", "c"))
}

// TestCompositeTrajectoryStore_StepsReadsMemoryImmediately verifies the reflect
// tool can read the trajectory from memory synchronously, without waiting for
// the (async) DB write. Sync updates memory before kicking off the DB write.
func TestCompositeTrajectoryStore_StepsReadsMemoryImmediately(t *testing.T) {
	// A DB write parked on the gate: if Steps() depended on the write, it
	// would block behind it.
	gate := make(chan struct{})
	store := &trajectoryTaskStore{gate: gate}
	mem := &trajectoryHolder{}
	cs := newCompositeTrajectoryStore(mem, "task-1", store, discardLogger())

	want := trajSteps("a", "b")
	cs.Sync(want)

	// Steps() must return from memory while the DB write is still parked.
	read := make(chan []agent.Step, 1)
	go func() { read <- cs.Steps() }()
	select {
	case got := <-read:
		assertStepsEqual(t, got, want)
	case <-time.After(10 * time.Second):
		t.Fatal("Steps() blocked on the parked DB write")
	}

	close(gate)
	// Drain the background write before the test ends.
	waitForTrajectoryCount(t, cs, store, 1)
}

// TestCompositeTrajectoryStore_NonBlockingBestEffort verifies that a slow DB
// never stalls the ReAct loop: Sync returns near-instantly even when the DB
// write takes a long time, because at most one write is outstanding and the
// producer never blocks on the semaphore.
func TestCompositeTrajectoryStore_NonBlockingBestEffort(t *testing.T) {
	gate := make(chan struct{})
	store := &trajectoryTaskStore{gate: gate}
	mem := &trajectoryHolder{}
	cs := newCompositeTrajectoryStore(mem, "task-1", store, discardLogger())

	steps := trajSteps("a")

	// 10 rapid Syncs, each returning while the DB write is parked on the gate:
	// a Sync that waited on the write could never finish before the gate opens.
	synced := make(chan struct{})
	go func() {
		for i := 0; i < 10; i++ {
			cs.Sync(steps)
		}
		close(synced)
	}()
	select {
	case <-synced:
	case <-time.After(10 * time.Second):
		t.Fatal("Sync blocked on the parked DB write")
	}

	close(gate)
	// Best-effort: at least the first write should eventually land.
	waitForTrajectoryCount(t, cs, store, 1)
}

// TestCompositeTrajectoryStore_NilStoreDegradesToMemory verifies that without a
// DB store (or a task ID) the composite behaves exactly like the plain
// in-memory trajectoryHolder — no panic, no persistence.
func TestCompositeTrajectoryStore_NilStoreDegradesToMemory(t *testing.T) {
	t.Run("nil store", func(t *testing.T) {
		mem := &trajectoryHolder{}
		cs := newCompositeTrajectoryStore(mem, "task-1", nil, discardLogger())

		want := trajSteps("a", "b")
		cs.Sync(want) // must not panic

		assertStepsEqual(t, cs.Steps(), want)
	})

	t.Run("empty task id", func(t *testing.T) {
		store := &trajectoryTaskStore{}
		mem := &trajectoryHolder{}
		cs := newCompositeTrajectoryStore(mem, "", store, discardLogger())

		want := trajSteps("a", "b")
		cs.Sync(want) // must not persist (no task ID)

		assertStepsEqual(t, cs.Steps(), want)
		// Sync returned without a task ID, so no writer was ever launched: the
		// absence is structural, not a sample taken after a quiet window.
		if store.count() != 0 {
			t.Errorf("expected no DB writes for empty task ID, got %d", store.count())
		}
	})
}

// TestCompositeTrajectoryStore_SaveErrorIsSwallowed verifies that a failing DB
// write is best-effort: the error is logged but never propagated to the caller,
// and the in-memory trajectory remains usable.
func TestCompositeTrajectoryStore_SaveErrorIsSwallowed(t *testing.T) {
	store := &trajectoryTaskStore{saveErr: errors.New("db down")}
	mem := &trajectoryHolder{}
	cs := newCompositeTrajectoryStore(mem, "task-1", store, discardLogger())

	want := trajSteps("a", "b")
	cs.Sync(want) // must not return an error or panic

	// Reflect still works off the in-memory copy.
	assertStepsEqual(t, cs.Steps(), want)

	// Wait for the failed write to complete so the goroutine exits cleanly.
	waitForTrajectoryCount(t, cs, store, 1)
}

// TestCompositeTrajectoryStore_FlushPersistsFreshestSnapshot verifies that
// Flush recovers the data from a Sync that was dropped because an async write
// was already in flight — the exact gap the final flush closes. With a slow DB,
// the first Sync starts an in-flight write; the second Sync is dropped by the
// non-blocking semaphore. Flush then waits for the in-flight write and performs
// a synchronous write of the freshest (in-memory) snapshot, so the persisted
// trajectory ends with the second Sync's data, not the stale first one.
func TestCompositeTrajectoryStore_FlushPersistsFreshestSnapshot(t *testing.T) {
	gate := make(chan struct{})
	store := &trajectoryTaskStore{gate: gate}
	mem := &trajectoryHolder{}
	cs := newCompositeTrajectoryStore(mem, "task-1", store, discardLogger())

	cs.Sync(trajSteps("a")) // acquires the slot synchronously; the write parks on the gate

	// While the first write is still parked, Sync a fresher snapshot. The
	// semaphore is full, so this Sync is dropped — no async write is queued.
	cs.Sync(trajSteps("a", "b"))

	// Release the parked write, then Flush: it drains the in-flight write and
	// synchronously persists the freshest snapshot ("a", "b") from memory.
	close(gate)
	cs.Flush()

	// The persisted trajectory ends with the freshest snapshot, proving the
	// dropped Sync's data was recovered by the final flush.
	assertStepsEqual(t, store.lastSaved(), trajSteps("a", "b"))
	// Two writes landed: the async one ("a") and the flush ("a", "b").
	if got := store.count(); got < 2 {
		t.Fatalf("expected at least 2 persisted snapshots after flush; got %d", got)
	}
}

// TestCompositeTrajectoryStore_FlushNilStoreNoOp verifies that Flush is a safe
// no-op when there is no DB store or task ID (non-persistent sessions), and
// does not block waiting on a write that can never run.
func TestCompositeTrajectoryStore_FlushNilStoreNoOp(t *testing.T) {
	mem := &trajectoryHolder{}
	cs := newCompositeTrajectoryStore(mem, "task-1", nil, discardLogger())

	cs.Sync(trajSteps("a", "b"))
	cs.Flush() // must not panic or block
	assertStepsEqual(t, cs.Steps(), trajSteps("a", "b"))
}

// TestCompositeTrajectoryStore_SeededHolderFlushPersistsCheckpoint is the
// store-level half of the amnesic-resume regression: a resumed run whose ReAct
// loop never produces a step (it fails before its first Sync) must still
// persist the SEEDED checkpoint. The holder is seeded the way RunConductor
// seeds it (defensive copy of the resumed steps); with no Sync at all, the
// final Flush alone must leave every seeded step in the store — the old
// behavior wrote the empty holder over the checkpoint and destroyed the only
// copy of the prior work.
func TestCompositeTrajectoryStore_SeededHolderFlushPersistsCheckpoint(t *testing.T) {
	store := &trajectoryTaskStore{}
	seed := trajSteps("a", "b", "c")
	mem := &trajectoryHolder{steps: append([]agent.Step(nil), seed...)} // RunConductor-style seeding
	cs := newCompositeTrajectoryStore(mem, "task-1", store, discardLogger())

	// No Sync: the loop never ran. Flush alone must persist the checkpoint.
	cs.Flush()

	assertStepsEqual(t, store.lastSaved(), seed)
	if got := store.count(); got != 1 {
		t.Fatalf("persisted snapshots = %d, want 1 (the flush write)", got)
	}
}

// TestCompositeTrajectoryStore_NeverShrinkGuard_RefusesShorterSnapshots pins
// the persistence-boundary defense-in-depth: a snapshot shorter than the
// seeded checkpoint is refused (logged, swallowed) rather than written. The
// public API cannot produce such a snapshot anymore (the seeded holder is
// length-monotonic), so this constructs the regression state directly — if a
// future refactor breaks the holder's monotonicity, this guard is what still
// stands between the run and the data loss.
func TestCompositeTrajectoryStore_NeverShrinkGuard_RefusesShorterSnapshots(t *testing.T) {
	store := &trajectoryTaskStore{}
	mem := &trajectoryHolder{}
	mem.Sync(trajSteps("a", "b")) // 2 steps — shorter than the seeded floor below
	cs := &compositeTrajectoryStore{
		memory: mem,
		taskID: "task-1",
		store:  store,
		logger: discardLogger(),
		seeded: 3,
		sem:    make(chan struct{}, 1),
	}

	cs.Sync(trajSteps("a", "b")) // snapshot 2 < seeded 3 → refused
	cs.Flush()                   // same → refused

	if got := store.count(); got != 0 {
		t.Errorf("persisted snapshots = %d, want 0 (writes below the seeded checkpoint must be refused, got %v)", got, store.saved)
	}
	// An at-floor snapshot is NOT refused: exactly the checkpoint still writes.
	if err := cs.persistSnapshot(trajSteps("a", "b", "c")); err != nil {
		t.Fatalf("persistSnapshot(at-floor) error = %v, want nil", err)
	}
	assertStepsEqual(t, store.lastSaved(), trajSteps("a", "b", "c"))
}

// TestCompositeTrajectoryStore_FreshRunStillReplacesTrajectory documents the
// guard's scope: a FRESH run (holder never seeded) legitimately REPLACES the
// persisted trajectory with its own — the continuation semantics for a task
// whose new run owns the checkpoint from now on. The never-shrink floor binds
// only runs that were seeded with a resumed checkpoint.
func TestCompositeTrajectoryStore_FreshRunStillReplacesTrajectory(t *testing.T) {
	store := &trajectoryTaskStore{}
	// Simulate a previously persisted 3-step checkpoint.
	store.mu.Lock()
	store.saved = append(store.saved, trajSteps("a", "b", "c"))
	store.mu.Unlock()
	mem := &trajectoryHolder{} // fresh run: not seeded
	cs := newCompositeTrajectoryStore(mem, "task-1", store, discardLogger())

	cs.Sync(trajSteps("new")) // the new run's first step replaces the checkpoint
	waitForTrajectoryCount(t, cs, store, 2)
	assertStepsEqual(t, store.lastSaved(), trajSteps("new"))
}
