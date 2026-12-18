//go:build !darwin

package desktop

import (
	"github.com/wailsapp/wails/v2/pkg/menu"
)

// ApplicationMenu returns nil on non-macOS platforms: they keep the Wails
// default application menu. A nil options.Menu is the signal for Wails to
// build that default (options.processMenus), so callers can wire this
// unconditionally.
func ApplicationMenu(_ *App) *menu.Menu {
	return nil
}
