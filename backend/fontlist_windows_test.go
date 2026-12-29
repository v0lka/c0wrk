//go:build windows

package backend

import (
	"strings"
	"testing"
)

// TestListFontFamilies_WindowsGDI exercises the real GDI read on the host
// (the windows CI leg; hard assertions, no skips — the T0.2 probe already
// proved the mechanism enumerates a populated listing). Pins the live-listing
// invariants of specs/domains/fonts.md: non-empty, no case-insensitive
// duplicates, no leading-'@' vertical-writing artifacts, the mono narrowing
// (FIXED_PITCH) is a subset of the full listing, and the stock Windows
// families (Consolas, Segoe UI) survive the pipeline.
func TestListFontFamilies_WindowsGDI(t *testing.T) {
	full, err := listFontFamilies(false)
	if err != nil {
		t.Fatalf("listFontFamilies(false) error: %v", err)
	}
	if len(full) == 0 {
		t.Fatal("listFontFamilies(false) listed zero families, want a populated system listing")
	}

	fullSet := make(map[string]struct{}, len(full))
	for _, name := range full {
		// GDI enumerates vertical-writing variants with a leading '@' in
		// lfFaceName; the callback must keep them out of the listing.
		if strings.HasPrefix(name, "@") {
			t.Errorf("full listing carries the GDI vertical-writing artifact %q, want no '@'-prefixed family names", name)
		}
		key := strings.ToLower(name)
		if _, dup := fullSet[key]; dup {
			t.Errorf("full listing carries a case-insensitive duplicate: %q", name)
		}
		fullSet[key] = struct{}{}
	}

	for _, want := range []string{"Consolas", "Segoe UI"} {
		if _, ok := fullSet[strings.ToLower(want)]; !ok {
			t.Errorf("full listing lacks the stock Windows family %q", want)
		}
	}

	mono, err := listFontFamilies(true)
	if err != nil {
		t.Fatalf("listFontFamilies(true) error: %v", err)
	}
	if len(mono) == 0 {
		t.Fatal("listFontFamilies(true) listed zero families, want at least the stock fixed-pitch ones")
	}
	for _, name := range mono {
		// The '@' filter is upstream of the pitch narrowing, so the mono
		// listing must be artifact-free exactly like the full one.
		if strings.HasPrefix(name, "@") {
			t.Errorf("monospace listing carries the GDI vertical-writing artifact %q, want no '@'-prefixed family names", name)
		}
		if _, ok := fullSet[strings.ToLower(name)]; !ok {
			t.Errorf("monospace listing contains %q, which the full listing lacks", name)
		}
	}
	if _, ok := fullSet["consolas"]; ok {
		foundConsolas := false
		for _, name := range mono {
			if strings.EqualFold(name, "Consolas") {
				foundConsolas = true
				break
			}
		}
		if !foundConsolas {
			t.Error("monospace listing lacks Consolas, a stock Windows fixed-pitch family")
		}
	}
}
