package config

import "testing"

// TestDesktopMenuBarEnabled pins the desktop.menu_bar tri-state: an explicit
// value overrides everywhere the knob applies; nil falls back to the per-OS
// default — on for Windows (a menu bar is the platform idiom), off for Linux
// (the default UX stays unchanged). darwin never consults the resolver; its
// nil verdict is asserted only to pin the pure default shape.
// See specs/domains/appmenu.md.
func TestDesktopMenuBarEnabled(t *testing.T) {
	tests := []struct {
		name string
		menu *bool
		goos string
		want bool
	}{
		{"nil default linux", nil, "linux", false},
		{"nil default windows", nil, "windows", true},
		{"nil default darwin", nil, "darwin", false},
		{"explicit true linux", boolPtr(true), "linux", true},
		{"explicit false windows", boolPtr(false), "windows", false},
		{"explicit true windows", boolPtr(true), "windows", true},
		{"explicit false linux", boolPtr(false), "linux", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := (DesktopConfig{MenuBar: tc.menu}).MenuBarEnabled(tc.goos); got != tc.want {
				t.Errorf("MenuBarEnabled(%q) = %v, want %v", tc.goos, got, tc.want)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }
