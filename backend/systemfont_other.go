//go:build !linux && !darwin && !windows

package backend

import "errors"

// errSystemFontUnavailable is the platform answer from readSystemFonts where
// no dedicated reader exists (any platform beyond linux/darwin/windows): the
// RPC surfaces the zero response and the frontend offers no system detection
// there.
var errSystemFontUnavailable = errors.New("system font detection is unsupported on this platform")

// readSystemFonts is the fallback stub; see systemfont_linux.go,
// systemfont_darwin.go and systemfont_windows.go for the real readers.
func readSystemFonts() (systemFontPair, error) {
	return systemFontPair{}, errSystemFontUnavailable
}
