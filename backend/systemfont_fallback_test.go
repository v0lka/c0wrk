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

// TestSystemFontFamiliesPassThroughParser pins the macOS/Windows half of the
// detection contract: the platform readers return FINAL family names, which
// carry no Pango size/style suffix, so the RPC's shared parser
// (parseGnomeFontName) returns every one of them unchanged — the reader
// output and the wire families stay identical by construction.
func TestSystemFontFamiliesPassThroughParser(t *testing.T) {
	families := []string{
		".AppleSystemUIFont",   // macOS kCTFontUIFontSystem resolution (hidden system family)
		".AppleSystemUIFontSF", // the SF spelling some macOS builds report
		"Menlo",                // macOS kCTFontUIFontUserFixedPitch resolution
		"Segoe UI",             // Windows message font on a default box
		"Consolas",             // Windows console fallback
		"Cascadia Mono",        // Windows 11 console face
		"Cascadia Code",
		"Courier New",
	}
	for _, family := range families {
		got, ok := parseGnomeFontName(family)
		if !ok || got != family {
			t.Errorf("parseGnomeFontName(%q) = (%q, %v), want (%q, true) — a platform family name must pass through the parser unchanged", family, got, ok, family)
		}
	}
}
