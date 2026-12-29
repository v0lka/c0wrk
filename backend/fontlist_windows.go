//go:build windows

package backend

import (
	"fmt"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winFontDefaultCharset = 1 // DEFAULT_CHARSET — enumerate every charset
	winFontFixedPitch     = 1 // FIXED_PITCH — the lfPitchAndFamily mono bit
)

var (
	winFontGDI32  = windows.NewLazySystemDLL("gdi32.dll")
	winFontUser32 = windows.NewLazySystemDLL("user32.dll")

	procWinFontEnumFontFamiliesExW = winFontGDI32.NewProc("EnumFontFamiliesExW")
	procWinFontGetDC               = winFontUser32.NewProc("GetDC")
	procWinFontReleaseDC           = winFontUser32.NewProc("ReleaseDC")
)

// The single EnumFontFamExProc callback plus its accumulator: syscall.NewCallback
// consumes a limited (~2000) process-wide slot, so the enumeration reuses one
// callback instead of allocating one per RPC. winFontEnumMu serializes the
// whole GDI enumeration — the callback appends to winFontEnumSink, which the
// caller resets before the call and copies out after; the mutex also keeps a
// concurrent second RPC from interleaving its entries.
var (
	winFontEnumMu   sync.Mutex
	winFontEnumSink []fontEntry
	winFontEnumOnce sync.Once
	winFontEnumProc uintptr
)

// winFontEnumCallback lazily builds the shared callback; it is stateless
// apart from the guarded sink. Returning nonzero keeps the enumeration
// running; EnumFontFamiliesExW returns the callback's last value.
func winFontEnumCallback() uintptr {
	winFontEnumOnce.Do(func() {
		winFontEnumProc = syscall.NewCallback(func(lf *LOGFONTW, _, _, _ uintptr) uintptr {
			name := windows.UTF16ToString(lf.LfFaceName[:])
			if name == "" {
				return 1
			}
			// DEFAULT_CHARSET also enumerates the vertical-writing variants
			// of CJK families — records whose lfFaceName starts with '@'
			// ('@MS Gothic', '@SimSun', ...). The '@' form is a GDI
			// enumeration artifact, not an installed family a picker can
			// offer (the webview never resolves the '@' spelling), so the
			// entry is skipped here — the same filter wxWidgets and Java
			// apply to GDI enumeration — and never reaches fontEntry.
			if strings.HasPrefix(name, "@") {
				return 1
			}
			winFontEnumSink = append(winFontEnumSink, fontEntry{
				name:       name,
				fixedPitch: lf.LfPitchAndFamily&winFontFixedPitch != 0,
			})
			return 1
		})
	})
	return winFontEnumProc
}

// listFontFamilies returns the deduplicated, case-insensitively sorted
// installed family names; monospace=true narrows to the families GDI reports
// with the FIXED_PITCH bit. An error (missing symbol, DC or enumeration
// failure) is the rare "mechanism unusable" outcome the RPC reports as
// Available=false, never "zero fonts installed". See specs/domains/fonts.md.
func listFontFamilies(monospace bool) ([]string, error) {
	entries, err := gdiFontEntries()
	if err != nil {
		return nil, err
	}
	return fontFamiliesFromEntries(entries, monospace), nil
}

// gdiFontEntries enumerates every uniquely-named installed family through
// GDI: a screen DC plus EnumFontFamiliesExW with DEFAULT_CHARSET and an
// empty face name; the callback receives one LOGFONTW per face (families
// repeat across charsets/styles — the shared post-processing deduplicates).
func gdiFontEntries() ([]fontEntry, error) {
	if err := procWinFontGetDC.Find(); err != nil {
		return nil, fmt.Errorf("resolve user32 GetDC: %w", err)
	}
	if err := procWinFontReleaseDC.Find(); err != nil {
		return nil, fmt.Errorf("resolve user32 ReleaseDC: %w", err)
	}
	if err := procWinFontEnumFontFamiliesExW.Find(); err != nil {
		return nil, fmt.Errorf("resolve gdi32 EnumFontFamiliesExW: %w", err)
	}

	winFontEnumMu.Lock()
	defer winFontEnumMu.Unlock()

	hdc, _, callErr := procWinFontGetDC.Call(0) // NULL HWND → the whole screen
	if hdc == 0 {
		return nil, fmt.Errorf("GetDC(NULL) failed: %w", callErr)
	}
	defer func() { _, _, _ = procWinFontReleaseDC.Call(0, hdc) }()

	winFontEnumSink = winFontEnumSink[:0]
	var filter LOGFONTW // zero LfFaceName + DEFAULT_CHARSET → every family
	filter.LfCharSet = winFontDefaultCharset
	r, _, callErr := procWinFontEnumFontFamiliesExW.Call(
		hdc,
		uintptr(unsafe.Pointer(&filter)),
		winFontEnumCallback(),
		0, // lParam unused
		0, // dwFlags must be zero
	)
	if r == 0 {
		return nil, fmt.Errorf("EnumFontFamiliesExW failed: %w", callErr)
	}

	entries := make([]fontEntry, len(winFontEnumSink))
	copy(entries, winFontEnumSink)
	return entries, nil
}
