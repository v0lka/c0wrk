package backend

import (
	"testing"
	"unsafe"
)

// Layout canary for the Win32 structures the Windows font code passes to
// syscalls by pointer. The structures are declared in the untagged
// production file fontwin.go so this untagged test and the windows-tagged
// readers/probes share one declaration; pinning sizeof and every field
// offset is what keeps those syscalls safe, and running the canary on every
// host makes a layout regression fail the local macOS/Linux runs too, not
// only the windows CI leg. OS-parity roadmap probe (T0.2): this untagged
// layout canary guards the structs the windows-tagged readers/probes share.

// TestWindowsFontProbeStructLayout is the untagged layout canary for the
// fontwin.go structures: sizeof(LOGFONTW) == 92, sizeof(NONCLIENTMETRICSW)
// == 504, and every field offset matching the Win32 header. It runs on every
// host so a layout regression fails the local macOS run as well as the
// windows CI leg.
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
