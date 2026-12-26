//go:build darwin

package backend

import "testing"

// TestReadSystemFonts_DarwinCoreText exercises the real CoreText read on the
// host. CoreText is a system framework, so the assertions are hard — no
// skips. Pins the detection invariants of specs/domains/frontend/fonts.md:
// the UI family is the kCTFontUIFontSystem resolution (a non-empty hidden
// dot-prefixed family, e.g. .AppleSystemUIFont — the spelling varies across
// macOS builds, so only non-emptiness is pinned), the mono family is the
// kCTFontUIFontUserFixedPitch resolution (the stock macOS fixed-pitch
// default Menlo).
func TestReadSystemFonts_DarwinCoreText(t *testing.T) {
	pair, err := readSystemFonts()
	if err != nil {
		t.Fatalf("readSystemFonts() error: %v", err)
	}
	if pair.UI == "" {
		t.Fatal("readSystemFonts() returned an empty UI family, want the kCTFontUIFontSystem resolution")
	}
	if pair.Mono == "" {
		t.Fatal("readSystemFonts() returned an empty mono family, want the kCTFontUIFontUserFixedPitch resolution")
	}
	if pair.Mono != "Menlo" {
		t.Errorf("readSystemFonts() mono = %q, want %q (the stock macOS fixed-pitch default)", pair.Mono, "Menlo")
	}
	t.Logf("CoreText system fonts: UI = %q, mono = %q", pair.UI, pair.Mono)
}
