package scheduledtasks

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// tickRecorder counts loop ticks — the test seam over Tick (nil in
// production), so loop-mechanics tests observe cadence without touching
// the store.
type tickRecorder struct {
	count atomic.Int64
}

func (r *tickRecorder) record(ctx context.Context, now time.Time) {
	r.count.Add(1)
}

func (r *tickRecorder) value() int64 {
	return r.count.Load()
}

// Timer-only tests replace Tick entirely; any store call is a test failure.
type unusedStore struct{ Store }

func newVirtualLoopManager(t *testing.T, interval time.Duration) (*Manager, *tickRecorder) {
	t.Helper()
	store := unusedStore{}
	sess, api := &fakeSessions{}, &fakeAPI{}
	rec := &tickRecorder{}
	mgr, err := NewManager(Deps{
		Store:    store,
		Sessions: sess,
		API:      api,
		Logger:   discardLogger(),
		Interval: interval,
		TickFn:   rec.record,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return mgr, rec
}

// discardLogger is the engine's test logger — expected-path diagnostics
// are asserted through the run ledger, not the log stream.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestLoop_CatchUpFirstTickImmediate — the loop's FIRST tick runs
// immediately (the startup catch-up), then the cadence follows: at the
// interval boundary the second tick lands, and never between.
func TestLoop_CatchUpFirstTickThenCadence(t *testing.T) {
	const interval = 40 * time.Millisecond
	mgr, rec := newVirtualLoopManager(t, interval)
	synctest.Test(t, func(t *testing.T) {
		mgr.Start()
		defer mgr.Stop(time.Second)

		// The immediate first tick: the catch-up fires without waiting out
		// an interval.
		synctest.Wait()
		if got := rec.value(); got != 1 {
			t.Fatalf("ticks after start = %d, want 1 (immediate catch-up)", got)
		}

		time.Sleep(interval - time.Nanosecond)
		synctest.Wait()
		if got := rec.value(); got != 1 {
			t.Fatalf("ticks before boundary = %d, want 1", got)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if got := rec.value(); got != 2 {
			t.Fatalf("ticks at boundary = %d, want 2", got)
		}

		for want := int64(3); want <= 5; want++ {
			time.Sleep(interval)
			synctest.Wait()
			if got := rec.value(); got != want {
				t.Fatalf("ticks = %d, want %d", got, want)
			}
		}
	})
}

// TestLoop_StopJoins — Stop cancels the loop and the goroutine joins
// within the budget; no further ticks fire.
func TestLoop_StopJoins(t *testing.T) {
	const interval = 40 * time.Millisecond
	mgr, rec := newVirtualLoopManager(t, interval)
	synctest.Test(t, func(t *testing.T) {
		mgr.Start()

		synctest.Wait()
		if got := rec.value(); got != 1 {
			t.Fatalf("first tick = %d, want 1", got)
		}

		mgr.Stop(time.Second)
		time.Sleep(10 * interval)
		synctest.Wait()
		if got := rec.value(); got != 1 {
			t.Errorf("ticks after stop = %d, want 1", got)
		}
	})
}

// TestStart_Idempotent — a second Start never replaces the running loop.
func TestStart_Idempotent(t *testing.T) {
	const interval = 40 * time.Millisecond
	mgr, rec := newVirtualLoopManager(t, interval)
	synctest.Test(t, func(t *testing.T) {
		mgr.Start()
		defer mgr.Stop(time.Second)

		synctest.Wait()
		before := rec.value()
		mgr.Start()
		time.Sleep(2 * interval)
		synctest.Wait()
		// One loop, two interval ticks after the double start — a second
		// loop would have doubled the cadence.
		if got, want := rec.value(), before+2; got != want {
			t.Errorf("ticks after second start = %d, want %d", got, want)
		}
	})
}

func TestLoop_PanicInOneTickDoesNotKillTheLoop(t *testing.T) {
	const interval = 40 * time.Millisecond
	store := unusedStore{}
	sess, api := &fakeSessions{}, &fakeAPI{}
	rec := &tickRecorder{}
	panicked := &atomic.Bool{}
	mgr, err := NewManager(Deps{
		Store:    store,
		Sessions: sess,
		API:      api,
		Logger:   discardLogger(),
		Interval: interval,
		TickFn: func(ctx context.Context, now time.Time) {
			if panicked.CompareAndSwap(false, true) {
				panic("boom")
			}
			rec.record(ctx, now)
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		mgr.Start()
		defer mgr.Stop(time.Second)

		synctest.Wait()
		if !panicked.Load() {
			t.Fatal("the first tick never ran")
		}
		if got := rec.value(); got != 0 {
			t.Fatalf("ticks recorded before the panic = %d, want 0", got)
		}

		time.Sleep(interval)
		synctest.Wait()
		if got := rec.value(); got != 1 {
			t.Errorf("ticks after the panic = %d, want 1 (the loop survived the panic)", got)
		}
	})
}

// TestStop_BudgetExpires — a wedged in-flight tick must not stall teardown
// past the budget: a tick blocked on the context observes the loop cancel
// and returns, but a tick blocked beyond the budget still lets Stop
// return (bounded join).
func TestStop_BudgetExpires(t *testing.T) {
	store := unusedStore{}
	synctest.Test(t, func(t *testing.T) {
		sess, api := &fakeSessions{}, &fakeAPI{}
		release := make(chan struct{})
		started := make(chan struct{}, 1)
		mgr, err := NewManager(Deps{
			Store:    store,
			Sessions: sess,
			API:      api,
			Logger:   discardLogger(),
			Interval: time.Hour,
			TickFn: func(ctx context.Context, now time.Time) {
				select {
				case started <- struct{}{}:
					<-release // wedge the in-flight tick until the test ends
				default:
					// Later ticks (none expected — the loop context is
					// cancelled) run to completion.
				}
			},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		mgr.Start()
		<-started

		done := make(chan struct{})
		go func() {
			mgr.Stop(50 * time.Millisecond)
			close(done)
		}()
		// The join must expire despite the wedged tick.
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Stop did not return within its budget")
		}
		close(release)
		// The expired Stop already cancelled the loop context: the released
		// tick returns, the loop observes the cancellation and exits, the
		// join channel closes — the bubble drains.
		synctest.Wait()
	})
}
