package backend

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

func TestParseGnomeFontName(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{name: "typical GNOME value", raw: "'Noto Sans 11'\n", want: "Noto Sans", ok: true},
		{name: "double-quoted serialization", raw: `"Cantarell 10"`, want: "Cantarell", ok: true},
		{name: "single-word family with size", raw: "'Ubuntu 11'", want: "Ubuntu", ok: true},
		{name: "decimal point size", raw: "'Noto Sans 10.5'", want: "Noto Sans", ok: true},
		{name: "style keyword before size", raw: "'DejaVu Sans Bold 10'", want: "DejaVu Sans", ok: true},
		{name: "several style keywords", raw: "'Source Code Pro Medium Italic 11'", want: "Source Code Pro", ok: true},
		{name: "no size at all", raw: "'Noto Sans'", want: "Noto Sans", ok: true},
		{name: "surrounding whitespace", raw: "   'Noto Sans 11'   ", want: "Noto Sans", ok: true},
		{name: "unquoted value", raw: "Inter 12", want: "Inter", ok: true},
		{name: "three-word family", raw: "'IBM Plex Sans 11'", want: "IBM Plex Sans", ok: true},
		{name: "monospace family with style", raw: "'DejaVu Sans Mono Bold 10'", want: "DejaVu Sans Mono", ok: true},
		{name: "empty quoted value", raw: "''", want: "", ok: false},
		{name: "empty input", raw: "", want: "", ok: false},
		{name: "whitespace only", raw: "   ", want: "", ok: false},
		{name: "lone size token", raw: "'11'", want: "", ok: false},
		{name: "lone style keyword survives as family", raw: "'Bold'", want: "Bold", ok: true},
		{name: "size token that is not numeric", raw: "'Noto Sans 11x'", want: "Noto Sans 11x", ok: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseGnomeFontName(tt.raw)
			if ok != tt.ok {
				t.Fatalf("parseGnomeFontName(%q) ok = %v, want %v", tt.raw, ok, tt.ok)
			}
			if got != tt.want {
				t.Errorf("parseGnomeFontName(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

// TestParseGnomeFontPair pins the Linux reader's parsing composition: each
// raw description is parsed by parseGnomeFontName independently — an
// unparsable value empties only its own family. Pure string work, untagged
// by design.
func TestParseGnomeFontPair(t *testing.T) {
	tests := []struct {
		name     string
		ui       string
		mono     string
		wantUI   string
		wantMono string
	}{
		{
			name:     "both descriptions parsed",
			ui:       "'Noto Sans 11'\n",
			mono:     "'DejaVu Sans Mono Bold 10'",
			wantUI:   "Noto Sans",
			wantMono: "DejaVu Sans Mono",
		},
		{
			name:     "unparsable UI value empties only the UI family",
			ui:       "''",
			mono:     "'DejaVu Sans Mono 10'",
			wantUI:   "",
			wantMono: "DejaVu Sans Mono",
		},
		{
			name:     "unparsable mono value empties only the mono family",
			ui:       "'Noto Sans 11'\n",
			mono:     "'11'",
			wantUI:   "Noto Sans",
			wantMono: "",
		},
		{
			name:     "both unparsable yields the zero pair",
			ui:       "''",
			mono:     "   ",
			wantUI:   "",
			wantMono: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pair := parseGnomeFontPair(tt.ui, tt.mono)
			if pair.UI != tt.wantUI || pair.Mono != tt.wantMono {
				t.Errorf("parseGnomeFontPair(%q, %q) = {%q, %q}, want {%q, %q}",
					tt.ui, tt.mono, pair.UI, pair.Mono, tt.wantUI, tt.wantMono)
			}
		})
	}
}

func TestGetSystemFonts_StubbedSeam(t *testing.T) {
	t.Run("reader families cross the wire verbatim", func(t *testing.T) {
		// The seam carries FINAL family names — the Linux reader parses its
		// Pango descriptions itself — and the RPC owns no parsing: it
		// copies the pair onto the wire.
		f := &FrontendAPI{readSystemFontsFn: func() (systemFontPair, error) {
			return systemFontPair{UI: "Noto Sans", Mono: "DejaVu Sans Mono"}, nil
		}}
		f.seedPublished.Store(true)
		resp := f.GetSystemFonts()
		if resp.UIFamily != "Noto Sans" {
			t.Errorf("GetSystemFonts() UIFamily = %q, want %q", resp.UIFamily, "Noto Sans")
		}
		if resp.MonoFamily != "DejaVu Sans Mono" {
			t.Errorf("GetSystemFonts() MonoFamily = %q, want %q", resp.MonoFamily, "DejaVu Sans Mono")
		}
	})

	t.Run("reader error means zero response, not RPC failure", func(t *testing.T) {
		f := &FrontendAPI{readSystemFontsFn: func() (systemFontPair, error) {
			return systemFontPair{}, errors.New("gsettings not found in PATH: exec: not found")
		}}
		f.seedPublished.Store(true)
		resp := f.GetSystemFonts()
		if resp.UIFamily != "" || resp.MonoFamily != "" {
			t.Errorf("GetSystemFonts() = %+v, want the zero response on a reader error", resp)
		}
	})

	t.Run("an empty family stays empty, the other crosses", func(t *testing.T) {
		// A reader may resolve only one family (on Linux an unparsable
		// value empties its own): the emptiness crosses the wire verbatim.
		f := &FrontendAPI{readSystemFontsFn: func() (systemFontPair, error) {
			return systemFontPair{UI: "", Mono: "Menlo"}, nil
		}}
		f.seedPublished.Store(true)
		resp := f.GetSystemFonts()
		if resp.UIFamily != "" {
			t.Errorf("GetSystemFonts() UIFamily = %q, want empty for an unresolved UI family", resp.UIFamily)
		}
		if resp.MonoFamily != "Menlo" {
			t.Errorf("GetSystemFonts() MonoFamily = %q, want %q", resp.MonoFamily, "Menlo")
		}
	})
}

// TestGetSystemFonts_NilSeamUsesRealRead exercises the production read path
// (readSystemFonts): with the host platform's reader working (a GNOME
// session on Linux, CoreText on macOS, the user32 metrics + console registry
// read on Windows) it must report real final family names; anywhere else
// (no gsettings or a non-GNOME desktop on Linux, a failing mechanism) the
// read errors and the RPC reports the zero response. Both outcomes are
// correct, so the test only skips when the environment read itself fails.
// On the Linux build it also asserts the reader output is parser-final —
// the every-reader invariant, observed here through the real read.
func TestGetSystemFonts_NilSeamUsesRealRead(t *testing.T) {
	pair, err := readSystemFonts()
	if err != nil {
		t.Skipf("readSystemFonts() unavailable in this environment: %v", err)
	}
	if strings.TrimSpace(pair.UI) == "" && strings.TrimSpace(pair.Mono) == "" {
		t.Skipf("readSystemFonts() returned empty values: %+v", pair)
	}

	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	resp := f.GetSystemFonts()
	// The RPC copies the reader pair onto the wire verbatim — the wire
	// families equal the reader output by construction.
	if resp.UIFamily != pair.UI {
		t.Errorf("GetSystemFonts() UIFamily = %q, want the reader output %q", resp.UIFamily, pair.UI)
	}
	if resp.MonoFamily != pair.Mono {
		t.Errorf("GetSystemFonts() MonoFamily = %q, want the reader output %q", resp.MonoFamily, pair.Mono)
	}
	// On the Linux build the reader output must also be parser-final: the
	// Linux reader parses its Pango descriptions itself, so re-parsing
	// either family must reproduce it — a raw 'Noto Sans 11'-shaped
	// description never survives readSystemFonts. macOS/Windows family
	// names are platform-resolved, not Pango descriptions (a face like
	// "MS Shell Dlg 2" legitimately fails a Pango re-parse), so the check
	// is Linux-only. A hand-corrupted setting whose stored content is
	// itself double-quote-wrapped ('"Noto Sans 11"') legitimately fails
	// this assertion: parseGnomeFontName unquotes one level, the inner
	// quotes survive the reader's parse and re-parse differently — GNOME's
	// own tooling never writes that shape, so such a failure signals the
	// corrupted setting, not the reader.
	if runtime.GOOS == "linux" {
		for _, family := range []string{pair.UI, pair.Mono} {
			if family == "" {
				continue
			}
			if reparsed, ok := parseGnomeFontName(family); !ok || reparsed != family {
				t.Errorf("reader family %q is not parser-final: parseGnomeFontName(%q) = (%q, %v)",
					family, family, reparsed, ok)
			}
		}
	}
}
