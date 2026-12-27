//go:build linux

package backend

import (
	"errors"
	"testing"
)

// TestReadSystemFontsParsesGSettingsDescriptions pins the Linux reader's
// parse wiring end to end: readSystemFonts feeds each raw Pango
// description read from the org.gnome.desktop.interface keys through
// parseGnomeFontPair and returns FINAL family names — the pair the RPC
// copies onto the wire is never a raw 'Noto Sans 11'-shaped description.
// The RPC-level tests cannot pin this (their stubs sit above the parse and
// their nil-seam run compares the wire to the reader's own output), so the
// gsettings binary/key seams stand in for the real reads and the wiring
// runs on every Linux build — no gsettings install, no GNOME session
// required. Restores the end-to-end parse coverage the RPC-layer parser
// carried before ADR-173 moved the parse into the reader.
func TestReadSystemFontsParsesGSettingsDescriptions(t *testing.T) {
	origLookPath, origReadKey := gsettingsLookPathFn, readGSettingsKeyFn
	t.Cleanup(func() {
		gsettingsLookPathFn, readGSettingsKeyFn = origLookPath, origReadKey
	})
	gsettingsLookPathFn = func(string) (string, error) { return "/usr/bin/gsettings", nil }

	t.Run("raw descriptions leave the reader as final families", func(t *testing.T) {
		raw := map[string]string{
			gnomeUIFontKey:   "'Noto Sans 11'\n",
			gnomeMonoFontKey: "'DejaVu Sans Mono Bold 10'",
		}
		readGSettingsKeyFn = func(key string) (string, error) { return raw[key], nil }

		pair, err := readSystemFonts()
		if err != nil {
			t.Fatalf("readSystemFonts() error = %v, want nil", err)
		}
		if pair.UI != "Noto Sans" || pair.Mono != "DejaVu Sans Mono" {
			t.Errorf("readSystemFonts() = {%q, %q}, want {%q, %q}",
				pair.UI, pair.Mono, "Noto Sans", "DejaVu Sans Mono")
		}
	})

	t.Run("unparsable UI value empties only the UI family", func(t *testing.T) {
		raw := map[string]string{
			gnomeUIFontKey:   "''",
			gnomeMonoFontKey: "'DejaVu Sans Mono 10'",
		}
		readGSettingsKeyFn = func(key string) (string, error) { return raw[key], nil }

		pair, err := readSystemFonts()
		if err != nil {
			t.Fatalf("readSystemFonts() error = %v, want nil", err)
		}
		if pair.UI != "" || pair.Mono != "DejaVu Sans Mono" {
			t.Errorf("readSystemFonts() = {%q, %q}, want {%q, %q}",
				pair.UI, pair.Mono, "", "DejaVu Sans Mono")
		}
	})

	t.Run("unparsable mono value empties only the mono family", func(t *testing.T) {
		raw := map[string]string{
			gnomeUIFontKey:   "'Noto Sans 11'\n",
			gnomeMonoFontKey: "'11'",
		}
		readGSettingsKeyFn = func(key string) (string, error) { return raw[key], nil }

		pair, err := readSystemFonts()
		if err != nil {
			t.Fatalf("readSystemFonts() error = %v, want nil", err)
		}
		if pair.UI != "Noto Sans" || pair.Mono != "" {
			t.Errorf("readSystemFonts() = {%q, %q}, want {%q, %q}",
				pair.UI, pair.Mono, "Noto Sans", "")
		}
	})

	t.Run("a key read error fails the whole read", func(t *testing.T) {
		readGSettingsKeyFn = func(string) (string, error) {
			return "", errors.New("gsettings get org.gnome.desktop.interface font-name: exit status 1")
		}

		pair, err := readSystemFonts()
		if err == nil {
			t.Fatalf("readSystemFonts() = %+v, want an error when a key read fails", pair)
		}
	})

	t.Run("no gsettings in PATH fails the read", func(t *testing.T) {
		gsettingsLookPathFn = func(string) (string, error) {
			return "", errors.New(`exec: "gsettings": executable file not found in $PATH`)
		}
		t.Cleanup(func() {
			gsettingsLookPathFn = func(string) (string, error) { return "/usr/bin/gsettings", nil }
		})

		pair, err := readSystemFonts()
		if err == nil {
			t.Fatalf("readSystemFonts() = %+v, want an error when gsettings is missing from PATH", pair)
		}
	})
}
