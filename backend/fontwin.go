package backend

// The Win32 GDI / user32 structures the Windows font code reads
// (fontlist_windows.go and the windows font probes/tests). They live in an
// untagged file so the untagged layout canary
// (font_windows_probe_types_test.go) pins the byte layout on every host —
// a syscall passing these structs by pointer is safe exactly while that
// layout holds.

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
