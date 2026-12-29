package config

import (
	"fmt"
	"os"
	"strings"
)

// This file owns the mcp.path_extensions list's two gates: the load path
// normalizes in place (fail-soft — a bad entry is warned and dropped, never
// blocking startup) and the save path refuses outright (fail-closed —
// reaching it means an in-memory mutation produced a list the load path
// would have to heal). Same convention as mcp.tasks / mcp.mrtr.

// mcpPathEntryRejected reports whether one path_extensions entry cannot be
// a single directory: the OS path-list separator would silently split the
// list once it is joined onto PATH, and NUL/newline cannot appear in an
// environment value. `~` and `${VAR}` are deliberately accepted — they are
// resolved at launch.
func mcpPathEntryRejected(entry string) bool {
	return strings.ContainsAny(entry, string(os.PathListSeparator)+"\x00\n\r")
}

// normalizeMCPPathExtensions validates the mcp.path_extensions list in
// place — fail-soft: an empty entry is dropped silently, a
// separator/NUL/newline-bearing entry is warned (naming its index and
// value) and dropped, survivors are trimmed and deduped preserving order,
// and a list left empty becomes nil. Must run after ApplyDefaults and
// before validate, mirroring normalizeTasks.
func normalizeMCPPathExtensions(cfg *Config) []string {
	entries := cfg.MCP.PathExtensions
	if len(entries) == 0 {
		cfg.MCP.PathExtensions = nil
		return nil
	}
	var warnings []string
	kept := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for i, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if mcpPathEntryRejected(entry) {
			warnings = append(warnings, fmt.Sprintf(
				"mcp.path_extensions[%d] ignored (one directory per list item; a path-list separator, NUL or newline cannot appear in an entry): %q",
				i, raw))
			continue
		}
		if _, dup := seen[entry]; dup {
			continue
		}
		seen[entry] = struct{}{}
		kept = append(kept, entry)
	}
	if len(kept) == 0 {
		cfg.MCP.PathExtensions = nil
		return warnings
	}
	cfg.MCP.PathExtensions = kept
	return warnings
}

// ValidateMCPPathExtensions is the fail-closed save gate for
// mcp.path_extensions: it refuses anything the load path would have to
// heal — an entry that is empty after trimming, carries the OS path-list
// separator or a NUL/newline, carries surrounding whitespace, or duplicates
// an earlier entry. Every message names the offending index.
func ValidateMCPPathExtensions(entries []string) error {
	seen := make(map[string]int, len(entries))
	for i, raw := range entries {
		entry := strings.TrimSpace(raw)
		switch {
		case entry == "":
			return fmt.Errorf("mcp.path_extensions[%d] is empty", i)
		case mcpPathEntryRejected(entry):
			return fmt.Errorf(
				"mcp.path_extensions[%d] is not a single directory (path-list separator, NUL or newline in the entry): %q",
				i, entry)
		case entry != raw:
			return fmt.Errorf("mcp.path_extensions[%d] has surrounding whitespace: %q", i, raw)
		}
		if prev, dup := seen[entry]; dup {
			return fmt.Errorf("mcp.path_extensions[%d] duplicates mcp.path_extensions[%d]: %q", i, prev, entry)
		}
		seen[entry] = i
	}
	return nil
}
