package shutdown

import (
	"testing"
	"time"
)

// TestEffectiveShutdownDeadline pins the single configured-deadline mapping
// both the shutdown watchdog and the GPU-relaunch handover budget consume: a
// positive config value passes through, an unset (0) or nonsense value
// resolves to the built-in cumulative default. The GPU-relaunch handover waits
// exactly this long (plus margin) for the predecessor — sized against
// anything shorter, a legitimate slow teardown would outlast the wait and
// lose the replacement window (review finding #155.1).
func TestEffectiveShutdownDeadline(t *testing.T) {
	cases := []struct {
		name              string
		configuredSeconds int
		want              time.Duration
	}{
		{"unset falls back to the default", 0, defaultShutdownHardDeadline},
		{"negative falls back to the default", -5, defaultShutdownHardDeadline},
		{"configured passes through", 120, 120 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffectiveShutdownDeadline(tc.configuredSeconds); got != tc.want {
				t.Fatalf("EffectiveShutdownDeadline(%d) = %v, want %v", tc.configuredSeconds, got, tc.want)
			}
		})
	}
}

// TestDefaultHardDeadline_PinsCumulativeCeilingAndFloor pins both figures the
// deadline policy rests on: the cumulative teardown ceiling — the SUM of the
// sequential bounded steps (the 10 s session-manager stop budget plus the
// 10 s slack for the remaining fast steps) — and the 60 s historical floor the
// default rests on. The default must never size below the ceiling, so a
// legitimate slow teardown is never force-exited mid-stop.
func TestDefaultHardDeadline_PinsCumulativeCeilingAndFloor(t *testing.T) {
	if got, want := cumulativeTeardownCeiling, 20*time.Second; got != want {
		t.Fatalf("cumulative teardown ceiling = %v, want %v", got, want)
	}
	if got, want := DefaultHardDeadline(), 60*time.Second; got != want {
		t.Fatalf("default hard deadline = %v, want the 60 s historical floor %v", got, want)
	}
	if cumulativeTeardownCeiling > DefaultHardDeadline() {
		t.Fatalf("cumulative teardown ceiling %v sizes above the default hard deadline %v", cumulativeTeardownCeiling, DefaultHardDeadline())
	}
}
