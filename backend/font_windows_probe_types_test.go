package backend

import (
	"testing"
	"unsafe"
)

// The Win32 GDI / user32 structures the Windows font probes read. They live
// in an UNTAGGED test file so the layout canary below runs on every host
// (macOS and Linux included, and the cross-OS lint legs), not only on the
// windows CI leg; font_probe_windows_test.go consumes them there. Pinning
// the byte layout is what makes a syscall passing these structs by pointer
// safe. See docs/development/feats-paritization-roadmap.md T0.2.

// lfFaceSize is LF_FACESIZE: the WCHAR count of LOGFONTW.lfFaceName.
const lfFaceSize = 32

// LOGFONTW mirrors the Win32 LOGFONTW structure (wingdi.h): five int32
// fields, eight byte flags, then the NUL-terminated UTF-16 face name.
// Size 92 bytes; the windows GDI callback writes and the
// SystemParametersInfoW message font fills this exact layout.
type LOGFONTW struct {
	LfHeight         int32
	LfWidth          int32
	LfEscapement     int32
	LfOrientation    int32
	LfWeight         int32
	LfItalic         byte
	LfUnderline      byte
	LfStrikeOut      byte
	LfCharSet        byte
	LfOutPrecision   byte
	LfClipPrecision  byte
	LfQuality        byte
	LfPitchAndFamily byte
	LfFaceName       [lfFaceSize]uint16
}

// NONCLIENTMETRICSW mirrors the Win32 NONCLIENTMETRICSW structure (winuser.h),
// including the post-Vista iPaddedBorderWidth tail: size 504 bytes, matching
// the cbSize/uiParam SystemParametersInfoW(SPI_GETNONCLIENTMETRICS) expects.
type NONCLIENTMETRICSW struct {
	CbSize             uint32
	IBorderWidth       int32
	IScrollWidth       int32
	IScrollHeight      int32
	ICaptionWidth      int32
	ICaptionHeight     int32
	LfCaptionFont      LOGFONTW
	ISmCaptionWidth    int32
	ISmCaptionHeight   int32
	LfSmCaptionFont    LOGFONTW
	IMenuWidth         int32
	IMenuHeight        int32
	LfMenuFont         LOGFONTW
	LfStatusFont       LOGFONTW
	LfMessageFont      LOGFONTW
	IPaddedBorderWidth int32
}

// TestWindowsFontProbeStructLayout is the untagged layout canary for the
// structures above: sizeof(LOGFONTW) == 92, sizeof(NONCLIENTMETRICSW) == 504,
// and every field offset matching the Win32 header. It runs on every host so
// a layout regression fails the local macOS run as well as the windows CI leg.
func TestWindowsFontProbeStructLayout(t *testing.T) {
	type fieldOffset struct {
		field string
		got   uintptr
		want  uintptr
	}

	t.Run("LOGFONTW", func(t *testing.T) {
		if got := unsafe.Sizeof(LOGFONTW{}); got != 92 {
			t.Errorf("unsafe.Sizeof(LOGFONTW{}) = %d, want 92", got)
		}
		var lf LOGFONTW
		offsets := []fieldOffset{
			{"LfHeight", unsafe.Offsetof(lf.LfHeight), 0},
			{"LfWidth", unsafe.Offsetof(lf.LfWidth), 4},
			{"LfEscapement", unsafe.Offsetof(lf.LfEscapement), 8},
			{"LfOrientation", unsafe.Offsetof(lf.LfOrientation), 12},
			{"LfWeight", unsafe.Offsetof(lf.LfWeight), 16},
			{"LfItalic", unsafe.Offsetof(lf.LfItalic), 20},
			{"LfUnderline", unsafe.Offsetof(lf.LfUnderline), 21},
			{"LfStrikeOut", unsafe.Offsetof(lf.LfStrikeOut), 22},
			{"LfCharSet", unsafe.Offsetof(lf.LfCharSet), 23},
			{"LfOutPrecision", unsafe.Offsetof(lf.LfOutPrecision), 24},
			{"LfClipPrecision", unsafe.Offsetof(lf.LfClipPrecision), 25},
			{"LfQuality", unsafe.Offsetof(lf.LfQuality), 26},
			{"LfPitchAndFamily", unsafe.Offsetof(lf.LfPitchAndFamily), 27},
			{"LfFaceName", unsafe.Offsetof(lf.LfFaceName), 28},
		}
		for _, tc := range offsets {
			if tc.got != tc.want {
				t.Errorf("unsafe.Offsetof(LOGFONTW.%s) = %d, want %d", tc.field, tc.got, tc.want)
			}
		}
	})

	t.Run("NONCLIENTMETRICSW", func(t *testing.T) {
		if got := unsafe.Sizeof(NONCLIENTMETRICSW{}); got != 504 {
			t.Errorf("unsafe.Sizeof(NONCLIENTMETRICSW{}) = %d, want 504", got)
		}
		var ncm NONCLIENTMETRICSW
		offsets := []fieldOffset{
			{"CbSize", unsafe.Offsetof(ncm.CbSize), 0},
			{"IBorderWidth", unsafe.Offsetof(ncm.IBorderWidth), 4},
			{"IScrollWidth", unsafe.Offsetof(ncm.IScrollWidth), 8},
			{"IScrollHeight", unsafe.Offsetof(ncm.IScrollHeight), 12},
			{"ICaptionWidth", unsafe.Offsetof(ncm.ICaptionWidth), 16},
			{"ICaptionHeight", unsafe.Offsetof(ncm.ICaptionHeight), 20},
			{"LfCaptionFont", unsafe.Offsetof(ncm.LfCaptionFont), 24},
			{"ISmCaptionWidth", unsafe.Offsetof(ncm.ISmCaptionWidth), 116},
			{"ISmCaptionHeight", unsafe.Offsetof(ncm.ISmCaptionHeight), 120},
			{"LfSmCaptionFont", unsafe.Offsetof(ncm.LfSmCaptionFont), 124},
			{"IMenuWidth", unsafe.Offsetof(ncm.IMenuWidth), 216},
			{"IMenuHeight", unsafe.Offsetof(ncm.IMenuHeight), 220},
			{"LfMenuFont", unsafe.Offsetof(ncm.LfMenuFont), 224},
			{"LfStatusFont", unsafe.Offsetof(ncm.LfStatusFont), 316},
			{"LfMessageFont", unsafe.Offsetof(ncm.LfMessageFont), 408},
			{"IPaddedBorderWidth", unsafe.Offsetof(ncm.IPaddedBorderWidth), 500},
		}
		for _, tc := range offsets {
			if tc.got != tc.want {
				t.Errorf("unsafe.Offsetof(NONCLIENTMETRICSW.%s) = %d, want %d", tc.field, tc.got, tc.want)
			}
		}
	})
}
