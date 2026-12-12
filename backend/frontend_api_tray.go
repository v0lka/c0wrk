package backend

import (
	"fmt"
)

// TraySettings is the GetTraySettings / SetMinimizeToTray wire shape: the
// persisted tray-related user preferences. See specs/contracts/desktop-frontend.md.
type TraySettings struct {
	// MinimizeToTray is the persisted minimize_to_tray flag (window_state.json):
	// true keeps the app running in the system tray when the window closes
	// instead of quitting. Default false — the zero value of the on-disk
	// field, so a fresh or pre-flag state file reads as a plain off.
	MinimizeToTray bool `json:"minimize_to_tray"`
}

// GetTraySettings reports the persisted tray settings. The load is
// fail-soft: a missing, malformed, or below-minimum window_state.json
// resolves to the defaults (flag off), never an error — a corrupt state file
// must not take the Settings surface down.
func (f *FrontendAPI) GetTraySettings() TraySettings {
	f.seedAcquire()
	return traySettingsFrom(LoadWindowBounds(f.agentDir))
}

// SetMinimizeToTray persists the minimize-to-tray choice and applies it
// live: the desktop hook (OnMinimizeToTrayChanged, wired by the desktop
// layer in buildFrontendAPI) runs after a SUCCESSFUL persist, so the tray
// mounts/dismounts without an app restart. A bool carries no value to
// validate — the wire contract is the JSON boolean. The write is the
// UpdateWindowState read-modify-write, so a concurrent geometry persist
// (the debounced resize / shutdown save) can neither be clobbered by this
// flip nor reset the flag. The persist AND the hook run in ONE RMW
// critical section (UpdateWindowStateNotifying): Wails runs each binding
// call on its own goroutine, and two concurrent opposite flips must not
// let the apply order diverge from the persist order — a deschedule
// between the persist and the hook would otherwise leave the file saying
// off while the tray/mirror say on (or the reverse) until the next flip
// or restart.
// See specs/contracts/desktop-frontend.md.
func (f *FrontendAPI) SetMinimizeToTray(enabled bool) (TraySettings, error) {
	f.seedAcquire()
	err := UpdateWindowStateNotifying(f.agentDir, func(state *WindowBounds) {
		state.MinimizeToTray = enabled
	}, func(state WindowBounds) {
		f.log().Info("minimize to tray setting changed", "enabled", state.MinimizeToTray)
		// Only on the successful path, like the experimental-gate hook: a
		// failed persist must not leave the live tray diverged from the
		// file. The persisted value, not the argument, drives the apply.
		f.runMinimizeToTrayChangedHook(state.MinimizeToTray)
	})
	if err != nil {
		f.log().Warn("failed to persist minimize_to_tray setting", "error", err)
		return TraySettings{}, fmt.Errorf("persisting minimize_to_tray setting: %w", err)
	}
	// A lock-free re-read of the just-persisted state (the atomic replace
	// means the reader observes one complete file).
	return traySettingsFrom(LoadWindowBounds(f.agentDir)), nil
}

// runMinimizeToTrayChangedHook invokes the installed desktop hook, which
// was assigned inside Init's seed critical section — callers that passed
// seedAcquire read it unlocked. It runs SYNCHRONOUSLY on the caller's
// goroutine, INSIDE the window-state RMW critical section (the persist and
// the live apply are one serialized step — see SetMinimizeToTray): the
// hook must stay short and must never call back into a window-state
// writer.
func (f *FrontendAPI) runMinimizeToTrayChangedHook(enabled bool) {
	if hook := f.onMinimizeToTrayChanged; hook != nil {
		hook(enabled)
	}
}

// traySettingsFrom projects the loaded window state onto the tray wire
// shape.
func traySettingsFrom(state WindowBounds) TraySettings {
	return TraySettings{MinimizeToTray: state.MinimizeToTray}
}
