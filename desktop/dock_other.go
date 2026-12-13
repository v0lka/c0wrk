//go:build !darwin

package desktop

// dockIconHide and dockIconRestore are darwin-only dock-tile toggles
// (specs/domains/tray.md): only macOS ties a task-bar presence to the
// application activation policy — the Linux/Windows task-bar buttons belong
// to the window and already vanish with WindowHide.
func dockIconHide()    {}
func dockIconRestore() {}
