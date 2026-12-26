//go:build windows

package sessionexport

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRestoreWindowsHostileNamesIntegration pins the real-Windows restore
// end to end, with no seam patches: the production windowsNameRules and
// platformForbiddenNameChars values drive the two-pass dispatch, so an
// archive exported on POSIX (colon and backslash names, reserved device
// names — including one in a non-final component, which the open-time
// platform check does not even flag — trailing dot/space names) restores
// EVERY salvageable entry under its sanitized name, reports every rename,
// and skips only the no-writable-form component, with a warning. No entry
// is lost silently; no restore targets a DOS device.
func TestRestoreWindowsHostileNamesIntegration(t *testing.T) {
	data := writeRawArchive(t, [][2]string{
		{ManifestFileName, `{"schema_version":1,"counts":{}}`},
		{"workspace/report_10:30.md", "colon"},
		{`workspace/weird\name.txt`, "backslash"},
		{"workspace/NUL.txt", "device"},
		{"workspace/com1.cfg", "device"},
		{"workspace/con/inner.txt", "mid-component device"},
		{"workspace/trailing. ", "trailing"},
		{"workspace/plain.txt", "plain"},
		{"workspace/...", "unsalvageable"},
	})
	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("hostile names must not refuse the archive: %v", err)
	}
	for _, name := range []string{
		`"workspace/report_10:30.md"`, `"workspace/weird\\name.txt"`,
		`"workspace/NUL.txt"`, `"workspace/com1.cfg"`,
	} {
		found := false
		for _, w := range a.Warnings() {
			if strings.Contains(w, name) && strings.Contains(w, "renamed on import") {
				found = true
			}
		}
		if !found {
			t.Errorf("open-time warning for %s missing: %v", name, a.Warnings())
		}
	}

	root := t.TempDir()
	restored, renamed, warnings, err := a.RestoreFiles(root, map[string]string{
		WorkspaceDirName: filepath.Join(root, WorkspaceDirName),
	})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if restored != 7 {
		t.Fatalf("restored %d entries, want 7 (every salvageable entry, only the dots-only component skipped)", restored)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "workspace/...") || !strings.Contains(warnings[0], "no writable form") {
		t.Fatalf("restore warnings = %v, want exactly the unsalvageable component warned", warnings)
	}

	// The full rename report, in zip order: original → sanitized name plus
	// the reason naming every rule that fired.
	wantRenames := []RenamedFile{
		{Original: "workspace/report_10:30.md", Restored: "workspace/report_10_30.md", Reason: "forbidden filename characters"},
		{Original: `workspace/weird\name.txt`, Restored: "workspace/weird_name.txt", Reason: "forbidden filename characters"},
		{Original: "workspace/NUL.txt", Restored: "workspace/_NUL.txt", Reason: "Windows reserved device name"},
		{Original: "workspace/com1.cfg", Restored: "workspace/_com1.cfg", Reason: "Windows reserved device name"},
		{Original: "workspace/con/inner.txt", Restored: "workspace/_con/inner.txt", Reason: "Windows reserved device name"},
		{Original: "workspace/trailing. ", Restored: "workspace/trailing", Reason: "trailing dots or spaces"},
	}
	if len(renamed) != len(wantRenames) {
		t.Fatalf("rename report = %+v, want %d entries", renamed, len(wantRenames))
	}
	for i, want := range wantRenames {
		if renamed[i] != want {
			t.Fatalf("rename report[%d] = %+v, want %+v", i, renamed[i], want)
		}
	}

	// Every sanitized target is a real file carrying its bytes; the plain
	// name lands verbatim; the unsalvageable entry leaves nothing behind.
	for file, wantBody := range map[string]string{
		"report_10_30.md": "colon",
		"weird_name.txt":  "backslash",
		"_NUL.txt":        "device",
		"_com1.cfg":       "device",
		"_con/inner.txt":  "mid-component device",
		"trailing":        "trailing",
		"plain.txt":       "plain",
	} {
		body, err := os.ReadFile(filepath.Join(root, WorkspaceDirName, filepath.FromSlash(file)))
		if err != nil || string(body) != wantBody {
			t.Fatalf("restored file %s = %q / %v, want %q", file, body, err, wantBody)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, WorkspaceDirName, "...")); !os.IsNotExist(err) {
		t.Fatalf("the unsalvageable entry must leave nothing on disk: %v", err)
	}
}
