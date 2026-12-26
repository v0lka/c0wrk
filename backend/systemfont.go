package backend

import "strings"

// pangoStyleKeywords are the Pango style/weight tokens that may sit between the family
// name and the point size ('DejaVu Sans Bold Italic 10'); c0wrk applies weight/slant
// through CSS, so they are stripped, not glued into the family. See specs/domains/frontend/fonts.md.
var pangoStyleKeywords = map[string]struct{}{
	"Bold":    {},
	"Italic":  {},
	"Oblique": {},
	"Light":   {},
	"Regular": {},
	"Medium":  {},
	"Heavy":   {},
	"Thin":    {},
}

// systemFontPair carries the two desktop font families behind the detection
// RPC: on Linux the raw GVariant font descriptions from
// org.gnome.desktop.interface (both parsed by parseGnomeFontName,
// independently); on macOS and Windows the FINAL family names the platform
// reader resolved (CoreText family names, the message-font face, the console
// face or its fallback) — a family name carries no Pango size/style suffix,
// so parseGnomeFontName passes them through unchanged. See
// specs/domains/frontend/fonts.md.
type systemFontPair struct {
	UI   string // Linux: org.gnome.desktop.interface font-name; macOS/Windows: final UI family
	Mono string // Linux: org.gnome.desktop.interface monospace-font-name; macOS/Windows: final mono family
}

// parseGnomeFontName extracts the font FAMILY from the raw gsettings value — a Pango
// font description ('Noto Sans 11', 'DejaVu Sans Bold 10', shared by both keys): strips
// the GVariant quoting, the trailing point size and style keywords; ok is false when no
// family survives; the point size is dropped — c0wrk owns its type scale. The macOS and
// Windows readers return final family names, which carry no Pango size/style suffix, so
// the same parser passes them through unchanged. See specs/domains/frontend/fonts.md.
func parseGnomeFontName(raw string) (family string, ok bool) {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 {
		first, last := s[0], s[len(s)-1]
		if (first == '\'' && last == '\'') || (first == '"' && last == '"') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	if s == "" {
		return "", false
	}
	fields := strings.Fields(s)
	for len(fields) > 0 {
		last := fields[len(fields)-1]
		if isFontSizeToken(last) {
			fields = fields[:len(fields)-1]
			continue
		}
		if _, isKeyword := pangoStyleKeywords[last]; isKeyword && len(fields) > 1 {
			fields = fields[:len(fields)-1]
			continue
		}
		break
	}
	if len(fields) == 0 {
		return "", false
	}
	return strings.Join(fields, " "), true
}

// isFontSizeToken reports whether tok is a plain decimal ("11", "10.5") — the shape
// of a Pango point size; strconv.ParseFloat is avoided so "1e3"/"+11" never over-strip.
func isFontSizeToken(tok string) bool {
	if tok == "" {
		return false
	}
	dots := 0
	for _, r := range tok {
		switch {
		case r >= '0' && r <= '9':
		case r == '.':
			dots++
			if dots > 1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// windowsConsoleMonoFamily is the Windows mono fallback: the documented
// default console face, applied when the HKCU\Console FaceName read yields
// nothing (value absent, empty or unreadable) — a Windows box without a user
// console-font choice still reports a real mono family, never "not detected".
// Untagged so the fallback resolution is testable on every build target.
// See specs/domains/frontend/fonts.md.
const windowsConsoleMonoFamily = "Consolas"

// familyOrFallback returns face when it holds at least one character after
// trimming, else fallback — the resolution the Windows mono read applies to
// the raw HKCU\Console FaceName value. Pure string work, untagged by design.
// See specs/domains/frontend/fonts.md.
func familyOrFallback(face, fallback string) string {
	if trimmed := strings.TrimSpace(face); trimmed != "" {
		return trimmed
	}
	return fallback
}
