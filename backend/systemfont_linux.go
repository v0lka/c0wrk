//go:build linux

package backend

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

// gnomeFontTimeout bounds one gsettings child per key (a wedged settings daemon must
// never hang an RPC); the read happens once per app launch. See specs/domains/frontend/fonts.md.
const gnomeFontTimeout = 3 * time.Second

// Compile-time command constants: nothing user- or model-controlled reaches the argv.
const (
	gsettingsBinary  = "gsettings"
	gsettingsGetCmd  = "get"
	gnomeFontSchema  = "org.gnome.desktop.interface"
	gnomeUIFontKey   = "font-name"
	gnomeMonoFontKey = "monospace-font-name"
)

// gsettingsLookPathFn resolves the gsettings binary for readSystemFonts'
// eager PATH guard; a test seam (the production binding is exec.LookPath),
// replaced only by the linux-tagged reader test, which pins the parse
// wiring without a real gsettings install.
var gsettingsLookPathFn = exec.LookPath

// readGSettingsKeyFn reads a single font key; a test seam over
// readGSettingsKey so the linux-tagged reader test can feed raw Pango
// descriptions through the real readSystemFonts wiring.
var readGSettingsKeyFn = readGSettingsKey

// readSystemFonts returns the desktop's configured UI and monospace families
// as FINAL names: each key's raw Pango description from
// org.gnome.desktop.interface is parsed through parseGnomeFontPair —
// independently, so an unparsable value empties only its own family — and
// the pair crosses the RPC seam verbatim. An error means "no detectable
// system fonts" (no gsettings, schema absent on KDE/bare WM) — normal,
// reported as unavailable, never a failure. The PATH guard and the key
// reads run through the seams above. See specs/domains/frontend/fonts.md.
func readSystemFonts() (systemFontPair, error) {
	if _, err := gsettingsLookPathFn(gsettingsBinary); err != nil {
		return systemFontPair{}, fmt.Errorf("%s not found in PATH: %w", gsettingsBinary, err)
	}
	ui, err := readGSettingsKeyFn(gnomeUIFontKey)
	if err != nil {
		return systemFontPair{}, err
	}
	mono, err := readGSettingsKeyFn(gnomeMonoFontKey)
	if err != nil {
		return systemFontPair{}, err
	}
	return parseGnomeFontPair(ui, mono), nil
}

// readGSettingsKey reads a single font key under its own gnomeFontTimeout bound;
// an error takes the whole detection down (both keys share the schema).
func readGSettingsKey(key string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gnomeFontTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, gsettingsBinary, gsettingsGetCmd, gnomeFontSchema, key).Output()
	if err != nil {
		return "", fmt.Errorf("%s %s %s %s: %w", gsettingsBinary, gsettingsGetCmd, gnomeFontSchema, key, err)
	}
	return string(out), nil
}
