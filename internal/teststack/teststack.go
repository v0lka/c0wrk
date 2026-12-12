// SPDX-License-Identifier: Apache-2.0
//
// Package teststack grows the current goroutine's stack for tests that
// deliberately trigger a recoverable hardware fault (a nil-pointer
// dereference the code under test recovers) on the goroutine running the
// test. See specs/domains/testing.md, "Recovered-fault tests pre-grow the
// goroutine stack".

package teststack

// faultStackBudgetBytes is the stack depth the grower forces before the
// fault. Windows recovers a hardware fault by running the OS exception
// machinery (VEH dispatch + CONTEXT record) on the faulting goroutine's
// stack below the faulting SP; on AMX-capable Intel hosts that dispatch
// needs up to ~12 KiB (the CONTEXT alone is ~11.5 KiB once XTILEDATA is
// enabled), against Go's 4 KiB reserve below goroutine stacks
// (golang/go#81238). 256 KiB keeps the dispatch, plus the frames of the
// code under test, inside the goroutine's own unused stack with a wide
// margin on every host.
const faultStackBudgetBytes = 256 << 10

// GrowForRecoveredFault grows the current goroutine's stack and returns,
// leaving the grown stack in place (goroutine stacks shrink only at GC
// scan points, so consecutive halvings — each GC at most one — still leave
// far more headroom than the exception dispatch ever needs). Call it at
// the top of a test that deliberately triggers a recoverable hardware
// fault on the test goroutine, before the call that faults.
func GrowForRecoveredFault() {
	growStack(faultStackBudgetBytes, nil)
}

// growStack recurses budget bytes deep — Go stacks grow on demand by
// doubling while keeping their top fixed, so the recursion forces growth
// and the unwound stack stays grown — then runs probe, when non-nil, at
// the deepest frame (the self-test measures real consumption there).
//
//go:noinline
func growStack(remaining int, probe func()) {
	var pad [512]byte
	padTouch(&pad, remaining)
	if remaining > 0 {
		growStack(remaining-512, probe)
		return
	}
	if probe != nil {
		probe()
	}
}

// padTouch reads one byte at a dynamic offset so the caller's [512]byte
// stack slot cannot be elided: as a non-inlined callee it is opaque to the
// caller's frame shaping.
//
//go:noinline
func padTouch(pad *[512]byte, i int) {
	_ = pad[i&511]
}
