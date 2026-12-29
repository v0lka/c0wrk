package vectorindex

// White-box pins for the quiescence broadcast behind WaitIndexingIdle —
// the two wakers (endIndexingPass, endMigrationSweep) and the waiter's
// park/wake protocol. The CI failure these guard against: a Windows leg
// removed a managed worktree right after WaitIndexingIdle returned, and
// os.RemoveAll hit "The process cannot access the file because it is being
// used by another process" on the tree directory — the store-migration
// sweep's git spawns (cmd.Dir INSIDE the workspace) were still running
// while the pass count alone read zero. The barrier's contract is that
// "idle" means BOTH members are settled; each scenario below drives one
// finishing order deterministically under virtual time (synctest), with
// synctest.Wait() proving the waiter is parked before the waking side
// fires — no wall-clock absence assertions.

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// startIdleWaiter launches WaitIndexingIdle on a bare Manager with a
// watchdog context. The bubble's virtual clock never advances on its own,
// so the one-minute bound fires only if the barrier is wedged — virtual
// time then jumps, the waiter returns ctx.Err() and the join below fails
// with a diagnosable error instead of hanging.
func startIdleWaiter(m *Manager) <-chan error {
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		done <- m.WaitIndexingIdle(ctx)
	}()
	return done
}

// assertStillParked fails the test if the waiter has already returned:
// called right after synctest.Wait(), so the waiter is deterministically
// either parked or done — a done waiter at this point means the barrier
// ignored a still-running member.
func assertStillParked(t *testing.T, done <-chan error, phase string) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("WaitIndexingIdle returned %v while %s, want still parked", err, phase)
	default:
	}
}

// TestWaitIndexingIdleParksWhileMigrationSweepRuns pins the exact CI-failure
// shape: with no indexing pass in flight but a migration sweep running, the
// waiter must PARK (the sweep's git spawns hold the workspace tree) and wake
// when the sweep ends — never return on the pass count alone.
func TestWaitIndexingIdleParksWhileMigrationSweepRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Manager{}
		m.migrationInFlight.Store(true)

		done := startIdleWaiter(m)
		synctest.Wait() // waiter parks on the broadcast channel
		assertStillParked(t, done, "a migration sweep was in flight")

		m.endMigrationSweep()

		if err := <-done; err != nil {
			t.Fatalf("WaitIndexingIdle after the sweep ended = %v, want nil", err)
		}
	})
}

// TestWaitIndexingIdlePassEndDoesNotWakeWhileSweepRuns pins the waker
// coordination from the pass side: endIndexingPass dropping the count to
// zero while a sweep runs must NOT close the broadcast channel (the old
// count-only behavior woke the waiter here and the Windows tree removal
// raced the sweep's git spawns); the wake belongs to the sweep's end.
func TestWaitIndexingIdlePassEndDoesNotWakeWhileSweepRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Manager{}
		m.migrationInFlight.Store(true)
		m.beginIndexingPass()

		done := startIdleWaiter(m)
		synctest.Wait() // waiter parks: the pass count is still live
		assertStillParked(t, done, "a pass was in flight")

		m.endIndexingPass() // count reaches zero, sweep still running
		synctest.Wait()
		assertStillParked(t, done, "the count hit zero but the sweep was still running")

		m.endMigrationSweep()

		if err := <-done; err != nil {
			t.Fatalf("WaitIndexingIdle after the sweep ended = %v, want nil", err)
		}
	})
}

// TestWaitIndexingIdleSweepEndDoesNotWakeWhilePassRuns pins the mirrored
// order: the sweep ending while a pass still runs must not wake the waiter
// either — only whichever member finishes last closes the channel.
func TestWaitIndexingIdleSweepEndDoesNotWakeWhilePassRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Manager{}
		m.migrationInFlight.Store(true)
		m.beginIndexingPass()

		done := startIdleWaiter(m)
		synctest.Wait() // waiter parks: the pass count is still live

		m.endMigrationSweep() // flag clears, count still live: no wake
		synctest.Wait()
		assertStillParked(t, done, "the sweep ended but a pass was still running")

		m.endIndexingPass() // last member finishes: the wake lands

		if err := <-done; err != nil {
			t.Fatalf("WaitIndexingIdle after the pass ended = %v, want nil", err)
		}
	})
}

// TestWaitIndexingIdleReturnsImmediatelyWhenIdle pins the fast path: a
// manager with no pass and no sweep in flight answers without parking.
func TestWaitIndexingIdleReturnsImmediatelyWhenIdle(t *testing.T) {
	m := &Manager{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := m.WaitIndexingIdle(ctx); err != nil {
		t.Fatalf("WaitIndexingIdle on an idle manager = %v, want nil", err)
	}
	m.migrationInFlight.Store(true)
	m.endMigrationSweep()
	if err := m.WaitIndexingIdle(ctx); err != nil {
		t.Fatalf("WaitIndexingIdle after a sweep settled = %v, want nil", err)
	}
}
