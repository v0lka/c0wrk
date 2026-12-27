//go:build windows

package backend

import "testing"

// TestReadSystemFonts_Windows exercises the real read on the host (the
// windows CI leg; hard assertions, no skips — the T0.2 probe already proved
// both mechanisms). Pins the detection invariants of
// specs/domains/frontend/fonts.md: the UI family is the non-client metrics
// message font face (non-empty — Segoe UI on a default box), the mono
// family is the per-user console face resolved through the same
// familyOrFallback composition readSystemFonts applies (console face, else
// the Consolas fallback) — never empty.
func TestReadSystemFonts_Windows(t *testing.T) {
	pair, err := readSystemFonts()
	if err != nil {
		t.Fatalf("readSystemFonts() error: %v", err)
	}
	if pair.UI == "" {
		t.Fatal("readSystemFonts() returned an empty UI family, want the SPI_GETNONCLIENTMETRICS message font")
	}
	if pair.Mono == "" {
		t.Fatal("readSystemFonts() returned an empty mono family, want the console face or the Consolas fallback")
	}
	wantMono := familyOrFallback(windowsConsoleFaceName(), windowsConsoleMonoFamily)
	if pair.Mono != wantMono {
		t.Errorf("readSystemFonts() mono = %q, want the console-face resolution %q", pair.Mono, wantMono)
	}
	t.Logf("Windows system fonts: UI = %q, mono = %q", pair.UI, pair.Mono)
}
