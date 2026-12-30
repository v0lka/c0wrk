package vectorindex

// The attach drain's context bound: a root manager that waits on ANOTHER
// root's in-flight corpus build must leave the wait when its own context is
// cancelled. Manager.Shutdown cancels the pass context, so a waiter that
// ignored it parked the eviction drain for the whole corpusBuildWait window
// (10 minutes) — a shut-down manager whose Shutdown only ended when that
// unrelated build did.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// cancelReadCtx reports the moment something evaluated Done() — for the
// lease wait that is the select that parks on the build channel — so the
// test can cancel only after the waiter is actually waiting, never before it
// got there (which would exercise some earlier ctx check instead).
type cancelReadCtx struct {
	context.Context
	once    sync.Once
	entered chan struct{}
}

func (c *cancelReadCtx) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

// TestEnsureCorpus_LeaseWaiterLeavesOnContextCancel pins that bound end to
// end: with another caller holding the snapshot's build lease and a drain
// window far beyond the test's reach, only cancellation can end the wait.
func TestEnsureCorpus_LeaseWaiterLeavesOnContextCancel(t *testing.T) {
	// Wide window: if the waiter honoured only the bound, this test would
	// hang on the watchdog below instead of passing.
	withCorpusBuildWait(t, 10*time.Minute)

	reg := NewCorpusRegistry(nil)
	t.Cleanup(reg.Close)
	storage := t.TempDir()
	const key = "snap_cancelwaiter00001"
	const fp = "fp-cancel"
	cs := reg.storeFor(storage)

	// The fixture holds the build lease: it is the builder the waiter will
	// park on.
	started, _ := cs.beginBuild(key)
	if !started {
		t.Fatal("the fixture could not acquire the build lease")
	}
	t.Cleanup(func() { cs.endBuild(key, nil) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiter := &cancelReadCtx{Context: ctx, entered: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- reg.EnsureCorpus(waiter, storage, key, "", fp, 8, func() error {
			return errors.New("the waiter must never run a build: the lease is held")
		}, nil)
	}()

	select {
	case <-waiter.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the lease waiter never entered its wait")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("EnsureCorpus(cancelled waiter) = %v; want context.Canceled", err)
		}
		if !Transient(err) {
			t.Error("a cancelled lease wait is not transient — the repair ladder would treat it as a store verdict")
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("watchdog: the cancelled lease waiter sat out the %s build window instead of leaving with its context", corpusBuildWait)
	}
}
