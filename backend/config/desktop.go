package config

// DesktopConfig carries native-window affordances that resolve before
// wails.Run (Wails options, pre-backend) and have no live Settings surface:
// an operator flips them in config.yaml, and the desktop layer reads the
// file fail-soft at launch. See specs/domains/appmenu.md.

// DesktopConfig is the `desktop:` section.
type DesktopConfig struct {
	// MenuBar shows the native application menu (the app submenu: About /
	// Hide / Quit) on Linux and Windows. Pointer-bool tri-state per the
	// pointer doctrine: nil = per-OS default — on for Windows (a menu bar is
	// the platform's own idiom), off for Linux (a menu bar is not
	// characteristic of c0wrk-class apps; the default UX stays unchanged).
	// An explicit value overrides the default everywhere it applies; darwin
	// never consults the knob (its AppKit menu is always built).
	MenuBar *bool `yaml:"menu_bar,omitempty"`
}

// MenuBarEnabled resolves the knob for the named platform: an explicit
// value wins everywhere, nil falls back to the per-OS default. Pure —
// table-tested on every host.
func (d DesktopConfig) MenuBarEnabled(goos string) bool {
	if d.MenuBar != nil {
		return *d.MenuBar
	}
	return goos == "windows"
}
