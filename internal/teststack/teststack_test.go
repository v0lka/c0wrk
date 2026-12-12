// SPDX-License-Identifier: Apache-2.0

package teststack

import (
	"runtime"
	"strings"
	"testing"
)

// probeGrowStack runs growStack on the test goroutine with a small budget
// and reports the recursion depth the traceback saw. runtime.Stack prints
// every frame of the current goroutine's chain (no truncation at this
// depth), and each growStack invocation appears exactly once, so the count
// is deterministic.
func probeGrowStack(t *testing.T, budget int) int {
	t.Helper()
	frames := -1
	growStack(budget, func() {
		buf := make([]byte, 64<<10)
		n := runtime.Stack(buf, false)
		frames = strings.Count(string(buf[:n]), "growStack(")
	})
	if frames < 0 {
		t.Fatal("probe never ran")
	}
	return frames
}

func TestGrowStackRecursionDepthIsExact(t *testing.T) {
	// budget/512 recursive calls plus the base invocation that runs the
	// probe: the recursion must actually execute, at the exact depth the
	// byte budget prescribes.
	const budget = 16 << 10
	frames := probeGrowStack(t, budget)
	if want := budget/512 + 1; frames != want {
		t.Errorf("growStack(%d) recursion frames = %d, want %d", budget, frames, want)
	}
}

func TestGrowForRecoveredFaultGrowsTheStack(t *testing.T) {
	// The pads must consume REAL stack, not be elided: the full-budget
	// growth (~500 recursion frames) has to move StackInuse by hundreds of
	// KiB. A lower-bound check keeps it robust against a stray GC shrinking
	// unrelated stacks between the two snapshots.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	GrowForRecoveredFault()
	runtime.ReadMemStats(&after)
	delta := int64(after.StackInuse) - int64(before.StackInuse)
	if delta < 128<<10 {
		t.Errorf("GrowForRecoveredFault() StackInuse delta = %d bytes, want ≥ %d", delta, 128<<10)
	}
}
