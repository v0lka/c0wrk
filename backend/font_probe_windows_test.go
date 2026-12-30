//go:build windows

package backend

import (
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// T0.2 feasibility probes for the Windows font phases (R3 ListFontFamilies,
// R4 GetSystemFonts): GDI must enumerate at least one installed font family
// and SystemParametersInfoW(SPI_GETNONCLIENTMETRICS) must return a populated
// message font. Every check is hard — a failed call, an empty enumeration, or
// an empty face name fails the test (the negative result reopens the phase
// design, e.g. DirectWrite instead of GDI, instead of weakening the probe).
// Executed on the windows CI leg only; the build tag keeps these out of
// macOS/Linux runs. OS-parity roadmap probe (T0.2): proves the Win32 APIs the
// font phase leans on are available on windows-latest.

const (
	winProbeDefaultCharset         = 1      // DEFAULT_CHARSET — enumerate every charset
	winProbeSPIGetNonClientMetrics = 0x0029 // SPI_GETNONCLIENTMETRICS
)

var (
	winProbeGDI32  = windows.NewLazySystemDLL("gdi32.dll")
	winProbeUser32 = windows.NewLazySystemDLL("user32.dll")

	procWinProbeEnumFontFamiliesExW   = winProbeGDI32.NewProc("EnumFontFamiliesExW")
	procWinProbeGetDC                 = winProbeUser32.NewProc("GetDC")
	procWinProbeReleaseDC             = winProbeUser32.NewProc("ReleaseDC")
	procWinProbeSystemParametersInfoW = winProbeUser32.NewProc("SystemParametersInfoW")
)

// winProbeResolve resolves a lazy proc, failing the probe when the DLL or the
// symbol is missing — a negative feasibility result, never a skip.
func winProbeResolve(t *testing.T, proc *windows.LazyProc) {
	t.Helper()
	if err := proc.Find(); err != nil {
		t.Fatalf("resolve %s: %v", proc.Name, err)
	}
}

// TestWinProbeEnumerateFontsViaGDI proves the mechanism R3 would use on
// Windows: a screen DC plus EnumFontFamiliesExW with DEFAULT_CHARSET and an
// empty face name enumerates every uniquely-named installed family through a
// Go callback (syscall.NewCallback — cgo-free, matching the production
// syscall discipline).
func TestWinProbeEnumerateFontsViaGDI(t *testing.T) {
	winProbeResolve(t, procWinProbeEnumFontFamiliesExW)
	winProbeResolve(t, procWinProbeGetDC)
	winProbeResolve(t, procWinProbeReleaseDC)

	hdc, _, callErr := procWinProbeGetDC.Call(0) // NULL HWND → screen DC
	if hdc == 0 {
		t.Fatalf("GetDC(NULL) returned a NULL HDC: %v", callErr)
	}
	defer func() { _, _, _ = procWinProbeReleaseDC.Call(0, hdc) }()

	var (
		styles   int
		families []string
	)
	// EnumFontFamExProc: the first argument is a *LOGFONTW (the leading member
	// of ENUMLOGFONTEXW), which carries the face name. Returning nonzero keeps
	// the enumeration running; EnumFontFamiliesExW returns the callback's last
	// value.
	cb := syscall.NewCallback(func(lf *LOGFONTW, _, _, _ uintptr) uintptr {
		styles++
		if name := windows.UTF16ToString(lf.LfFaceName[:]); name != "" {
			families = append(families, name)
		}
		return 1
	})

	var filter LOGFONTW
	filter.LfCharSet = winProbeDefaultCharset // empty LfFaceName + DEFAULT_CHARSET → all fonts
	r, _, callErr := procWinProbeEnumFontFamiliesExW.Call(
		hdc,
		uintptr(unsafe.Pointer(&filter)),
		cb,
		0, // lParam unused
		0, // dwFlags must be zero
	)
	if r == 0 {
		t.Fatalf("EnumFontFamiliesExW failed: %v", callErr)
	}
	if styles == 0 {
		t.Fatal("EnumFontFamiliesExW invoked the callback for zero fonts, want > 0")
	}
	if len(families) == 0 {
		t.Fatal("EnumFontFamiliesExW enumerated zero named font families, want > 0")
	}
	t.Logf("GDI enumerated %d font entries across %d named families (first %q)", styles, len(families), families[0])
}

// TestWinProbeSystemParametersInfoNonClientMetrics proves R4's Windows source:
// SPI_GETNONCLIENTMETRICS fills the 504-byte NONCLIENTMETRICSW (cbSize and
// uiParam must both be sizeof) and carries a populated message font.
func TestWinProbeSystemParametersInfoNonClientMetrics(t *testing.T) {
	winProbeResolve(t, procWinProbeSystemParametersInfoW)

	var metrics NONCLIENTMETRICSW
	metrics.CbSize = uint32(unsafe.Sizeof(metrics))
	r, _, callErr := procWinProbeSystemParametersInfoW.Call(
		winProbeSPIGetNonClientMetrics,
		uintptr(metrics.CbSize), // uiParam MUST equal cbSize
		uintptr(unsafe.Pointer(&metrics)),
		0, // fWinIni: read-only query, no broadcast
	)
	if r == 0 {
		t.Fatalf("SystemParametersInfoW(SPI_GETNONCLIENTMETRICS) failed: %v", callErr)
	}
	face := windows.UTF16ToString(metrics.LfMessageFont.LfFaceName[:])
	if face == "" {
		t.Fatal("SPI_GETNONCLIENTMETRICS returned an empty lfMessageFont.lfFaceName")
	}
	if metrics.LfMessageFont.LfHeight == 0 {
		t.Error("SPI_GETNONCLIENTMETRICS returned lfMessageFont.lfHeight = 0, want a non-zero font height")
	}
	t.Logf("SPI_GETNONCLIENTMETRICS message font = %q (height %d, weight %d)",
		face, metrics.LfMessageFont.LfHeight, metrics.LfMessageFont.LfWeight)
}
