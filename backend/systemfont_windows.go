//go:build windows

package backend

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const winSystemSPIGetNonClientMetrics = 0x0029 // SPI_GETNONCLIENTMETRICS

var procWinSystemParametersInfoW = windows.NewLazySystemDLL("user32.dll").NewProc("SystemParametersInfoW")

// readSystemFonts returns the desktop's configured families as final names:
// the UI family is the non-client metrics message font (the face Windows
// itself uses for UI text — Segoe UI on a default box); the mono family is
// the per-user console face (HKCU\Console FaceName) resolved through
// familyOrFallback, so the documented console default
// windowsConsoleMonoFamily stands in when the value is absent, empty or
// unreadable — the mono side is always resolved on a working box. An error
// (user32 resolution, SystemParametersInfoW failure, empty message face) is
// the rare "mechanism unusable" outcome the RPC reports as the zero
// response — both families resolve together or not at all. In-process, no
// child process exists to bound. See specs/domains/frontend/fonts.md.
func readSystemFonts() (systemFontPair, error) {
	ui, err := windowsMessageFontFamily()
	if err != nil {
		return systemFontPair{}, err
	}
	mono := familyOrFallback(windowsConsoleFaceName(), windowsConsoleMonoFamily)
	return systemFontPair{UI: ui, Mono: mono}, nil
}

// windowsMessageFontFamily reads lfMessageFont.LfFaceName out of the
// non-client metrics: the message font is the user's configured UI face.
// uiParam must equal cbSize, and fWinIni is zero — a read-only query, no
// broadcast.
func windowsMessageFontFamily() (string, error) {
	if err := procWinSystemParametersInfoW.Find(); err != nil {
		return "", fmt.Errorf("resolve user32 SystemParametersInfoW: %w", err)
	}
	var metrics NONCLIENTMETRICSW
	metrics.CbSize = uint32(unsafe.Sizeof(metrics))
	r, _, callErr := procWinSystemParametersInfoW.Call(
		winSystemSPIGetNonClientMetrics,
		uintptr(metrics.CbSize), // uiParam MUST equal cbSize
		uintptr(unsafe.Pointer(&metrics)),
		0, // fWinIni: read-only query, no broadcast
	)
	if r == 0 {
		return "", fmt.Errorf("SystemParametersInfoW(SPI_GETNONCLIENTMETRICS) failed: %w", callErr)
	}
	face := windows.UTF16ToString(metrics.LfMessageFont.LfFaceName[:])
	if face == "" {
		return "", errors.New("SPI_GETNONCLIENTMETRICS returned an empty lfMessageFont.lfFaceName")
	}
	return face, nil
}

// windowsConsoleFaceName reads the per-user console face (HKCU\Console
// FaceName — the face the classic console host, conhost, uses by default;
// Windows Terminal never reads this value, it carries its own font
// settings); every failure and an empty value return "" — the caller
// resolves the fallback. Errors are deliberately swallowed: a missing value
// is the normal never-customized case, not a detection failure.
func windowsConsoleFaceName() string {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Console`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer func() { _ = key.Close() }()
	face, _, err := key.GetStringValue("FaceName")
	if err != nil {
		return ""
	}
	return face
}
