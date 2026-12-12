package backend

import (
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/v0lka/c0wrk/backend/config"

	"github.com/v0lka/fl1nt/safeio"
)

// WindowBounds is the persisted OS-level window state, written on debounced
// frontend resizes, at shutdown, and by the tray settings RPC; read at
// startup to seed wails.Run's Width/Height and re-apply a maximized window.
// MinimizeToTray rides the same file: the minimize-to-tray user preference
// (default false), reported and flipped through the GetTraySettings /
// SetMinimizeToTray RPCs.
// See specs/domains/frontend/README.md (window_state.json).
type WindowBounds struct {
	Width          int  `json:"width"`
	Height         int  `json:"height"`
	Maximized      bool `json:"maximized"`
	MinimizeToTray bool `json:"minimize_to_tray"`
}

// Default and minimum window dimensions, mirroring the initial size and
// minimum constraints of main.go's wails.Run options; kept here so
// LoadWindowBounds can validate persisted values without depending on the
// options struct.
const (
	defaultWindowWidth  = 1400
	defaultWindowHeight = 900
	minWindowWidth      = 1024
	minWindowHeight     = 600
)

// LoadWindowBounds reads the persisted window state, falling back to the
// built-in defaults for a missing, malformed, or below-minimum file — a
// corrupt state file must never prevent startup. main.go calls this before
// wails.Run to seed the initial window size.
func LoadWindowBounds(agentDir string) WindowBounds {
	b := defaultWindowBounds()

	data, err := safeio.ReadFile(config.WindowStatePath(agentDir))
	if err != nil {
		return b
	}

	var stored WindowBounds
	if err := json.Unmarshal(data, &stored); err != nil {
		return b
	}

	if stored.Width >= minWindowWidth && stored.Height >= minWindowHeight {
		b.Width = stored.Width
		b.Height = stored.Height
	}
	// Maximized and MinimizeToTray are adopted regardless of dimension
	// validity: neither flag can strand the window or the tray.
	b.Maximized = stored.Maximized
	b.MinimizeToTray = stored.MinimizeToTray
	return b
}

func defaultWindowBounds() WindowBounds {
	return WindowBounds{
		Width:          defaultWindowWidth,
		Height:         defaultWindowHeight,
		Maximized:      false,
		MinimizeToTray: false,
	}
}

// windowStateMu serializes read-modify-write cycles on window_state.json:
// the tray RPC's minimize_to_tray flip (UpdateWindowState from
// SetMinimizeToTray — the Notifying variant, which also runs the
// live-apply hook INSIDE the lock so the apply order equals the persist
// order) and the desktop geometry adapters' resize/shutdown persists
// (writeResolvedWindowBounds) all rewrite the WHOLE file, so an
// unlocked last-writer-wins could drop either side's change — a resize
// persist resetting a just-chosen tray flag, or a flag flip clobbering fresh
// geometry. Any future writer of window_state.json must take the same lock
// through UpdateWindowState or UpdateWindowStateNotifying. Plain Load
// readers stay lock-free — the atomic replace means readers always observe
// one complete state. The UpdateWebviewGpuState discipline
// (webview_state.json), applied to the window file.
var windowStateMu sync.Mutex

// UpdateWindowState applies mutate to the freshly loaded state and saves
// the result atomically, under the RMW lock.
func UpdateWindowState(agentDir string, mutate func(*WindowBounds)) error {
	return UpdateWindowStateNotifying(agentDir, mutate, nil)
}

// UpdateWindowStateNotifying is UpdateWindowState plus a post-persist
// callback run INSIDE the RMW lock, after a successful write. The tray
// RPC's live-apply hook rides it so the APPLY order is the PERSIST order:
// Wails dispatches each binding call on its own goroutine, and two
// concurrent opposite SetMinimizeToTray calls could otherwise invert the
// file against the live tray for the rest of the session (the first RPC's
// goroutine descheduled between its persist and its hook while the second
// flips both again). The callback receives the PERSISTED state — the live
// side applies the file, not the caller's argument — and never runs after
// a failed persist. Keep callbacks short and never re-entrant into a
// window-state writer (they hold the lock every other writer blocks on).
func UpdateWindowStateNotifying(agentDir string, mutate func(*WindowBounds), afterPersist func(WindowBounds)) error {
	windowStateMu.Lock()
	defer windowStateMu.Unlock()
	state := LoadWindowBounds(agentDir)
	mutate(&state)
	if err := writeWindowBounds(agentDir, state); err != nil {
		return err
	}
	if afterPersist != nil {
		afterPersist(state)
	}
	return nil
}

// writeResolvedWindowBounds applies the maximized-preservation rule and
// writes the state file: when maximized, the last non-maximized Width/Height
// is preserved (only the Maximized flag updates), so un-maximizing restores
// the user's chosen rectangle rather than the fullscreen dimensions. The
// persist runs as a read-modify-write through UpdateWindowState so the
// minimize_to_tray flag survives every geometry write.
func writeResolvedWindowBounds(agentDir string, live WindowBounds, log *slog.Logger) {
	err := UpdateWindowState(agentDir, func(state *WindowBounds) {
		next := live
		if live.Maximized {
			// state carries the freshly loaded previous bounds: while
			// maximized, keep the last non-maximized rectangle.
			next.Width = state.Width
			next.Height = state.Height
		}
		state.Width = next.Width
		state.Height = next.Height
		state.Maximized = next.Maximized
		// MinimizeToTray deliberately untouched — the geometry persist
		// must not reset the tray flag to the zero value.
	})
	if err != nil {
		log.Warn("failed to persist window state", "error", err)
	}
}

// WriteResolvedWindowBounds forwards to writeResolvedWindowBounds for the
// desktop window-geometry adapters (the debounced resize persist and the
// shutdown persist, which read the live geometry through Wails).
func WriteResolvedWindowBounds(agentDir string, live WindowBounds, log *slog.Logger) {
	writeResolvedWindowBounds(agentDir, live, log)
}

// writeWindowBounds serializes bounds to window_state.json atomically via
// safeio.WriteFileAtomic: the staging file is a random-suffix sibling (no
// fixed path+".tmp" name to pre-plant a blocking FIFO on), and the rename
// REPLACES the directory entry — a planted symlink at window_state.json is
// replaced, never written through.
func writeWindowBounds(agentDir string, b WindowBounds) error {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return safeio.WriteFileAtomic(config.WindowStatePath(agentDir), data, 0o600)
}
