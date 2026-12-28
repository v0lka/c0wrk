package backend

import "testing"

// TestFamilyOrFallback pins the untagged fallback resolution the Windows
// mono read applies to the raw HKCU\Console FaceName value: a readable face
// survives (trimmed), nothing readable degrades to the fallback. Pure
// string work — the table runs on every build target.
func TestFamilyOrFallback(t *testing.T) {
	tests := []struct {
		name     string
		face     string
		fallback string
		want     string
	}{
		{name: "well-formed face survives", face: "Cascadia Mono", fallback: "Consolas", want: "Cascadia Mono"},
		{name: "face is trimmed", face: "  Cascadia Mono \t", fallback: "Consolas", want: "Cascadia Mono"},
		{name: "empty face falls back", face: "", fallback: "Consolas", want: "Consolas"},
		{name: "single space falls back", face: " ", fallback: "Consolas", want: "Consolas"},
		{name: "whitespace-only face falls back", face: " \t\r\n", fallback: "Consolas", want: "Consolas"},
		{name: "newline-only face falls back", face: "\n", fallback: "Consolas", want: "Consolas"},
		{name: "fallback returned verbatim when unused", face: "", fallback: "Menlo", want: "Menlo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := familyOrFallback(tt.face, tt.fallback); got != tt.want {
				t.Errorf("familyOrFallback(%q, %q) = %q, want %q", tt.face, tt.fallback, got, tt.want)
			}
		})
	}
}

// TestWindowsConsoleMonoFamily pins the documented console default face the
// Windows mono read falls back to.
func TestWindowsConsoleMonoFamily(t *testing.T) {
	if windowsConsoleMonoFamily != "Consolas" {
		t.Errorf("windowsConsoleMonoFamily = %q, want %q (the documented Windows console default face)", windowsConsoleMonoFamily, "Consolas")
	}
}

// TestGetSystemFontsCopiesReaderFamiliesVerbatim pins the construction rule
// of the detection contract: every platform reader returns FINAL family
// names and the RPC copies them onto the wire verbatim — no parser sits
// between the reader and the wire, so the wire families equal the reader
// output by construction. The table includes the forms a Pango-style parser
// would silently rename (a trailing plain or dotted decimal, a trailing
// style keyword — the legacy Windows message face "MS Shell Dlg 2",
// weight-suffixed faces): they must cross unchanged. Untagged so the
// construction is pinned on every build target.
func TestGetSystemFontsCopiesReaderFamiliesVerbatim(t *testing.T) {
	families := []string{
		".AppleSystemUIFont",   // macOS kCTFontUIFontSystem resolution (hidden system family)
		".AppleSystemUIFontSF", // the SF spelling some macOS builds report
		"Menlo",                // macOS kCTFontUIFontUserFixedPitch resolution
		"Segoe UI",             // Windows message font on a default box
		"Consolas",             // Windows console fallback
		"Cascadia Mono",        // Windows 11 console face
		"Cascadia Code",
		"Courier New",
		// The forms a Pango-style parser would strip the trailing token
		// from: the legacy Windows message font face, real weight-suffixed
		// families, a dotted-decimal-suffixed name — none of them may be
		// renamed on the wire.
		"MS Shell Dlg 2",         // legacy Windows message font (trailing plain decimal)
		"Noto Sans 10.5",         // trailing dotted decimal
		"Segoe UI Light",         // trailing Pango style keyword
		"Franklin Gothic Medium", // trailing Pango style keyword
	}
	for _, family := range families {
		f := &FrontendAPI{readSystemFontsFn: func() (systemFontPair, error) {
			return systemFontPair{UI: family, Mono: family}, nil
		}}
		f.seedPublished.Store(true)
		resp := f.GetSystemFonts()
		if resp.UIFamily != family || resp.MonoFamily != family {
			t.Errorf("GetSystemFonts() with reader pair %q returned (%q, %q), want the family verbatim on both sides",
				family, resp.UIFamily, resp.MonoFamily)
		}
	}
}
