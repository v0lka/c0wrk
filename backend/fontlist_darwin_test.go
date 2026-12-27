//go:build darwin

package backend

import (
	"strings"
	"testing"
)

// TestListFontFamilies_DarwinCoreText exercises the real CoreText read on
// the host. CoreText is a system framework, so the assertions are hard — no
// skips: the mechanism is always usable on darwin. Pins the live-listing
// invariants of specs/domains/fonts.md: non-empty, no case-insensitive
// duplicates, the mono narrowing is a subset of the full listing, and the
// stock macOS families (Menlo, Helvetica) survive the pipeline.
func TestListFontFamilies_DarwinCoreText(t *testing.T) {
	full, err := listFontFamilies(false)
	if err != nil {
		t.Fatalf("listFontFamilies(false) error: %v", err)
	}
	if len(full) == 0 {
		t.Fatal("listFontFamilies(false) listed zero families, want a populated system listing")
	}

	fullSet := make(map[string]struct{}, len(full))
	for _, name := range full {
		key := strings.ToLower(name)
		if _, dup := fullSet[key]; dup {
			t.Errorf("full listing carries a case-insensitive duplicate: %q", name)
		}
		fullSet[key] = struct{}{}
	}

	for _, want := range []string{"Menlo", "Helvetica"} {
		if _, ok := fullSet[strings.ToLower(want)]; !ok {
			t.Errorf("full listing lacks the stock macOS family %q", want)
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
		if _, ok := fullSet[strings.ToLower(name)]; !ok {
			t.Errorf("monospace listing contains %q, which the full listing lacks", name)
		}
	}
	if _, ok := fullSet["menlo"]; ok {
		foundMenlo := false
		for _, name := range mono {
			if strings.EqualFold(name, "Menlo") {
				foundMenlo = true
				break
			}
		}
		if !foundMenlo {
			t.Error("monospace listing lacks Menlo, a stock macOS fixed-pitch family")
		}
	}
}
