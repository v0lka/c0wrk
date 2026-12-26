package backend

import (
	"sort"
	"strings"
)

// parseFontFamilies converts a raw newline-separated family listing (fc-list
// output on Linux; the joined platform records on darwin/Windows) into the
// deduplicated installed-family list: comma-joined aliases per line are split,
// trimmed, deduplicated case-insensitively keeping the FIRST spelling, sorted
// case-insensitively; never nil. Pure string work, testable on every target.
// See specs/domains/fonts.md.
func parseFontFamilies(raw string) []string {
	lines := strings.Split(raw, "\n")
	families := make([]string, 0, len(lines))
	seen := make(map[string]struct{}, len(lines))
	for _, line := range lines {
		for _, alias := range strings.Split(line, ",") {
			name := strings.TrimSpace(alias)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			families = append(families, name)
		}
	}
	sort.Slice(families, func(i, j int) bool {
		return strings.ToLower(families[i]) < strings.ToLower(families[j])
	})
	return families
}

// fontEntry is one raw installed-family record as the platform readers emit
// it (CoreText descriptors on darwin, GDI enumeration on Windows): the family
// name plus the platform's fixed-pitch (monospace) verdict for that face. The
// same family repeats across its faces/styles; post-processing deduplicates.
// See specs/domains/fonts.md.
type fontEntry struct {
	name       string
	fixedPitch bool
}

// fontFamiliesFromEntries post-processes raw platform records through the
// shared parser: monospace=true keeps only the fixed-pitch entries (a family
// with any fixed-pitch face stays); the surviving names are newline-joined
// into parseFontFamilies's raw-listing shape, so alias splitting, dedupe,
// sorting and the never-nil contract are identical to the Linux path.
// See specs/domains/fonts.md.
func fontFamiliesFromEntries(entries []fontEntry, monospace bool) []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if monospace && !e.fixedPitch {
			continue
		}
		names = append(names, e.name)
	}
	return parseFontFamilies(strings.Join(names, "\n"))
}
