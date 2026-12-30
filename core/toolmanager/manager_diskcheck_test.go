package toolmanager

import "testing"

// TestDiskSpaceShortageError pins the canonical cross-OS shortage verdict
// (T1.1/R1 of the OS-parity roadmap — the preflight disk-space check
// paritised to Windows): a byte count
// meeting the threshold is not a shortage, both counts truncate to whole MB
// in the message, and the text is byte-exact — one message on every OS.
func TestDiskSpaceShortageError(t *testing.T) {
	const mib = int64(1024 * 1024)
	tests := map[string]struct {
		free    int64
		minFree int64
		want    string // "" → no shortage (nil)
	}{
		"one byte below the threshold is a shortage": {
			free: 200*mib - 1, minFree: 200 * mib,
			want: "only 199 MB free (need at least 200 MB)",
		},
		"half a megabyte below truncates, not rounds": {
			free: 200*mib - 512*1024, minFree: 200 * mib,
			want: "only 199 MB free (need at least 200 MB)",
		},
		"at the threshold is not a shortage": {
			free: 200 * mib, minFree: 200 * mib,
		},
		"one byte above the threshold is not a shortage": {
			free: 200*mib + 1, minFree: 200 * mib,
		},
		"a fractional minFree truncates too": {
			free: 199 * mib, minFree: 200*mib + 1,
			want: "only 199 MB free (need at least 200 MB)",
		},
		"zero free": {
			free: 0, minFree: 200 * mib,
			want: "only 0 MB free (need at least 200 MB)",
		},
		"sub-megabyte counts print as zero MB": {
			free: 512 * 1024, minFree: mib,
			want: "only 0 MB free (need at least 1 MB)",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := diskSpaceShortageError(tt.free, tt.minFree)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("diskSpaceShortageError(%d, %d) = %q, want nil", tt.free, tt.minFree, err.Error())
				}
				return
			}
			if err == nil {
				t.Fatalf("diskSpaceShortageError(%d, %d) = nil, want %q", tt.free, tt.minFree, tt.want)
			}
			if got := err.Error(); got != tt.want {
				t.Errorf("diskSpaceShortageError(%d, %d) = %q, want %q", tt.free, tt.minFree, got, tt.want)
			}
		})
	}
}
