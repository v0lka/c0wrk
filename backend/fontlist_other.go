//go:build !linux && !darwin && !windows

package backend

import "errors"

// errFontListUnavailable is the platform answer from listFontFamilies where
// no dedicated reader exists (any platform beyond linux/darwin/windows): the
// RPC surfaces Available=false and the frontend treats enumeration as
// absent.
var errFontListUnavailable = errors.New("font family enumeration is unsupported on this platform")

// listFontFamilies is the fallback stub; see fontlist_linux.go,
// fontlist_darwin.go and fontlist_windows.go for the real readers.
func listFontFamilies(monospace bool) ([]string, error) {
	return nil, errFontListUnavailable
}
