//go:build linux

package desktop

import (
	"testing"
	"time"
)

// watchdogAfter is the time seam behind the hang bounds of the Linux desktop
// tests (the notification transport gates and the live activation waits). It
// exists so the bound is a decision of the test and not of the scheduler: the
// default is a real timer over the wall clock, a test substitutes a virtual
// timer — a channel it controls — and the bound then costs no wall-clock time.
//
// A bound only diagnoses a wait that stopped making progress. The pass path
// of every bounded wait is the plain channel receive next to it, so the bound
// proves neither absence nor elapsed time (specs/domains/testing.md).
var watchdogAfter = wallWatchdogAfter

// wallWatchdogAfter is the production watchdogAfter: a real timer, plus the
// stop function the caller runs once the wait's own branch wins so no live
// timer outlives a fast wait.
func wallWatchdogAfter(d time.Duration) (fires <-chan time.Time, stop func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// awaitWithin parks on ch until it delivers a value, and reports whether the
// value arrived before the hang bound fired. The bound comes from the
// watchdogAfter seam, so a virtual-timer test decides when it fires.
func awaitWithin[T any](ch <-chan T, bound time.Duration) (T, bool) {
	boundCh, stop := watchdogAfter(bound)
	defer stop()
	select {
	case v := <-ch:
		return v, true
	case <-boundCh:
		var zero T
		return zero, false
	}
}

// TestAwaitWithin_BoundFiresAsATestDecision pins the seam: the bound is
// honored without spending wall-clock time, and a delivered value outranks a
// bound that never fires.
func TestAwaitWithin_BoundFiresAsATestDecision(t *testing.T) {
	orig := watchdogAfter
	t.Cleanup(func() { watchdogAfter = orig })

	stops := 0
	neverFires := make(chan time.Time)
	watchdogAfter = func(time.Duration) (<-chan time.Time, func()) {
		return neverFires, func() { stops++ }
	}
	ready := make(chan struct{}, 1)
	ready <- struct{}{}
	if _, ok := awaitWithin(ready, time.Hour); !ok {
		t.Error("awaitWithin(ready, …) = bound fired, want the delivered value")
	}
	if stops != 1 {
		t.Errorf("watchdog timer stops = %d, want 1 after the value branch won", stops)
	}

	fired := make(chan time.Time, 1)
	fired <- time.Time{}
	watchdogAfter = func(time.Duration) (<-chan time.Time, func()) {
		return fired, func() { stops++ }
	}
	never := make(chan struct{})
	if _, ok := awaitWithin(never, time.Hour); ok {
		t.Error("awaitWithin(never, …) = value delivered, want the bound to fire")
	}
	if stops != 2 {
		t.Errorf("watchdog timer stops = %d, want 2 after the bound fired", stops)
	}
}
