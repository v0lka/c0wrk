package conductor

import (
	"context"
	"sync"
	"testing"
	"time"
)

// --- Fakes ---

// ctxAwareCheckpointer records whether the context handed to SaveCheckpoint
// carries a deadline, and can block on it. Only the first save blocks (until
// its context is cancelled or release is closed); later saves return nil at
// once.
type ctxAwareCheckpointer struct {
	release chan struct{}
	entered chan struct{} // signaled (non-blocking) on every save entry
	saved   chan struct{} // signaled (non-blocking) on every save completion (done-barrier)

	mu            sync.Mutex
	saves         int
	sawDeadline   bool
	firstCanceled bool
}

func newCtxAwareCheckpointer() *ctxAwareCheckpointer {
	return &ctxAwareCheckpointer{
		release: make(chan struct{}),
		entered: make(chan struct{}, 1),
		saved:   make(chan struct{}, 16),
	}
}

func (c *ctxAwareCheckpointer) notifySaved() {
	select {
	case c.saved <- struct{}{}:
	default:
	}
}

func (c *ctxAwareCheckpointer) SaveCheckpoint(ctx context.Context, _ string, _ Blackboard) error {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	c.mu.Lock()
	n := c.saves
	c.saves++
	if _, ok := ctx.Deadline(); ok {
		c.sawDeadline = true
	}
	c.mu.Unlock()

	if n == 0 {
		select {
		case <-c.release:
		case <-ctx.Done():
			c.mu.Lock()
			c.firstCanceled = true
			c.mu.Unlock()
			c.notifySaved()
			return ctx.Err()
		}
	}
	c.notifySaved()
	return nil
}

func (c *ctxAwareCheckpointer) LoadCheckpoint(context.Context, string) (Blackboard, error) {
	return nil, nil
}

func (c *ctxAwareCheckpointer) DeleteCheckpoint(context.Context, string) error { return nil }

func (c *ctxAwareCheckpointer) stats() (saves int, sawDeadline, firstCanceled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saves, c.sawDeadline, c.firstCanceled
}

// stuckCheckpointer ignores cancellation until the test releases it.
type stuckCheckpointer struct {
	entered chan struct{}
	release chan struct{}
	saved   chan struct{} // signaled (non-blocking) on every completed save
	unblock func()
}

func newStuckCheckpointer() *stuckCheckpointer {
	s := &stuckCheckpointer{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		saved:   make(chan struct{}, maxPersistenceQueue+1),
	}
	s.unblock = sync.OnceFunc(func() { close(s.release) })
	return s
}

func (s *stuckCheckpointer) SaveCheckpoint(context.Context, string, Blackboard) error {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
	select {
	case s.saved <- struct{}{}:
	default:
	}
	return nil
}

func (s *stuckCheckpointer) LoadCheckpoint(context.Context, string) (Blackboard, error) {
	return nil, nil
}

func (s *stuckCheckpointer) DeleteCheckpoint(context.Context, string) error { return nil }

func registerStuckWorkerCleanup(t *testing.T, pb *CheckpointedBlackboard, cp *stuckCheckpointer) (startShutdown func() <-chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	start := sync.OnceFunc(func() {
		go func() {
			defer close(done)
			pb.Shutdown()
		}()
	})
	t.Cleanup(func() {
		cp.unblock()
		start()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-pb.workerDone:
		case <-timer.C:
			t.Error("persistence worker did not exit after release")
			return
		}
		select {
		case <-done:
		case <-timer.C:
			t.Error("Shutdown did not return after the persistence worker exited")
		}
	})
	return func() <-chan struct{} {
		start()
		return done
	}
}

// --- Tests ---

// TestCheckpointedBlackboard_OperationBoundedByContext is the regression test
// for the persistence-timeout fix: the per-operation timeout must bound the
// operation itself (the worker passes a context with the deadline to
// SaveCheckpoint), not only the caller's wait. Without it a blocked save
// stalls the single worker forever, the queue grows without bound and
// Shutdown never returns. Here the first save is released only through
// context cancellation — it can only unblock (and let the worker advance to
// the second, fast save) if the operation context actually carries the
// deadline.
func TestCheckpointedBlackboard_OperationBoundedByContext(t *testing.T) {
	cp := newCtxAwareCheckpointer()
	pb := NewCheckpointedBlackboard("op-bounded", cp, nil, 50*time.Millisecond)
	defer pb.Shutdown()

	// The first save blocks; its caller wait times out. The second write is
	// enqueued behind it (its own caller wait times out too) and can only
	// execute once the worker is freed by the first operation's context
	// deadline — so saves>=2 proves the worker advanced.
	pb.SetPlan(&Plan{Steps: []PlanStep{{ID: "s1"}}})
	pb.SetFinalResult("done")

	// Wait for the worker to move past the cancelled op and complete the
	// queued follow-up save via the done-barrier (the checkpointer signals
	// every completed save; the watchdog only detects a hang).
	for i := 0; i < 2; i++ {
		select {
		case <-cp.saved:
		case <-time.After(5 * time.Second):
			saves, sawDeadline, firstCanceled := cp.stats()
			t.Fatalf("worker did not advance past the blocked save: saves=%d sawDeadline=%v firstCanceled=%v",
				saves, sawDeadline, firstCanceled)
		}
	}
	_, sawDeadline, firstCanceled := cp.stats()
	if !sawDeadline {
		t.Fatal("SaveCheckpoint received a context without a deadline — operation timeout does not bound the operation")
	}
	if !firstCanceled {
		t.Fatal("first save returned without context cancellation — it was not bounded by the operation timeout")
	}
}

// TestCheckpointedBlackboard_ShutdownReturnsDespiteStuckWorker is the
// regression test for the Shutdown hang: a SaveCheckpoint that blocks forever
// while ignoring its context used to wedge the single worker and make
// Shutdown's wg.Wait() never return, hanging process shutdown. Shutdown must
// now return within the (test-shortened) grace period even though the worker
// stays stuck.
func TestCheckpointedBlackboard_ShutdownReturnsDespiteStuckWorker(t *testing.T) {
	cp := newStuckCheckpointer()
	pb := NewCheckpointedBlackboard("stuck-worker", cp, nil, 20*time.Millisecond)
	pb.shutdownGrace = 100 * time.Millisecond // test-shortened grace
	startShutdown := registerStuckWorkerCleanup(t, pb, cp)

	pb.SetOriginalRequest("task") // caller wait expires; the worker stays stuck
	select {
	case <-cp.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never entered SaveCheckpoint")
	}

	select {
	case <-startShutdown():
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return within 5s despite a 100ms grace — it is still waiting for the stuck worker")
	}
	select {
	case <-pb.workerDone:
		t.Fatal("persistence worker exited before the save was released")
	default:
	}
}

// TestCheckpointedBlackboard_QueueCapDropsWhenWorkerStuck verifies the queue
// cap: with the worker blocked in a save and the caller-side waits expired,
// flooding writes must stop accumulating at maxPersistenceQueue — excess
// operations are dropped (logged) instead of growing the queue without bound.
func TestCheckpointedBlackboard_QueueCapDropsWhenWorkerStuck(t *testing.T) {
	cp := newStuckCheckpointer()
	pb := NewCheckpointedBlackboard("queue-cap", cp, nil, time.Millisecond)
	pb.shutdownGrace = time.Second
	registerStuckWorkerCleanup(t, pb, cp)

	pb.SetOriginalRequest("task") // dequeued by the worker, which then blocks in save
	select {
	case <-cp.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never entered SaveCheckpoint")
	}

	for i := 0; i < maxPersistenceQueue+10; i++ {
		pb.StoreFact(Fact{Keywords: []string{"k"}, Content: "v"}) // caller wait (1ms) expires; op enqueued or dropped
	}

	pb.queueMu.Lock()
	queued := len(pb.queue)
	pb.queueMu.Unlock()
	if queued != maxPersistenceQueue {
		t.Errorf("queued ops = %d, want exactly %d (queue cap enforced)", queued, maxPersistenceQueue)
	}

	// Release the worker; it must drain without issue. The stuck save plus
	// the maxPersistenceQueue queued ops each signal completion on the
	// done-barrier (the watchdog only detects a hang); once all have landed
	// the queue is deterministically empty.
	cp.unblock()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for i := 0; i < maxPersistenceQueue+1; i++ {
		select {
		case <-cp.saved:
		case <-timer.C:
			t.Fatalf("queue did not drain after release: %d of %d saves completed", i, maxPersistenceQueue+1)
		}
	}
	pb.queueMu.Lock()
	queued = len(pb.queue)
	pb.queueMu.Unlock()
	if queued != 0 {
		t.Errorf("queued ops = %d after full drain, want 0", queued)
	}
}
