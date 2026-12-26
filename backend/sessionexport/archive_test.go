package sessionexport

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/safeio"
)

// fullOptions turns every optional part on.
func fullOptions() Options {
	return Options{
		IncludeImages:      true,
		IncludeTerminal:    true,
		IncludeBookmarks:   true,
		IncludeSuggestions: true,
		IncludeDumps:       true,
		IncludeTemp:        true,
		IncludePlans:       true,
		IncludeLogs:        true,
		IncludeWorkspace:   true,
	}
}

// fullSnapshot builds a snapshot carrying every table the format supports.
func fullSnapshot(t *testing.T) *Snapshot {
	t.Helper()
	reasoning := "thought hard"
	completed := "2026-01-03T00:00:00Z"
	return &Snapshot{
		Manifest: Manifest{
			Options:       fullOptions(),
			App:           AppInfo{Version: "1.2.3", Commit: "deadbeef"},
			SourceProject: SourceProject{ID: "p1", Name: "Proj"},
			Session:       SessionSummary{Name: "S", CreatedAt: "2026-01-01T00:00:00Z", Model: "m", Family: "f"},
		},
		Session: SessionRow{
			Name: "S", CreatedAt: "2026-01-01T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
			Archived: true, Pinned: true, TotalInputTokens: 10, TotalOutputTokens: 20,
			Model: "m", Family: "f", FillPercent: 0.5,
			WorkspaceBinding: []byte(`{"kind":"local","workspace_path":"/tmp/w"}`),
		},
		Messages: []MessageRow{
			{SourceID: 1, Role: "user", Content: "hello", CreatedAt: "2026-01-01T00:00:01Z"},
			{SourceID: 2, Role: "assistant", Content: "hi", ReasoningContent: &reasoning,
				ToolCalls: []byte(`[{"name":"t"}]`), Metadata: []byte(`{"step_id":"s1"}`),
				CreatedAt: "2026-01-01T00:00:02Z"},
		},
		Tasks: []TaskSnapshot{{
			SourceTaskID: "task-1",
			Task: TaskRow{
				OriginalRequest: "do it", RoutingDecision: []byte(`{"x":1}`),
				Reflections: []byte(`[]`), AttemptCount: 2, Status: "in_progress",
				CreatedAt: "2026-01-01T00:00:03Z", CompletedAt: &completed,
			},
			Steps: []TaskStepRow{
				{StepID: "st1", Summary: "s", FullOutput: "o", Steps: []byte(`[]`), CreatedAt: "2026-01-01T00:00:04Z"},
				{StepID: "st2", Summary: "s2", ErrorText: "e", CreatedAt: "2026-01-01T00:00:05Z"},
			},
			Facts:       &JSONRow{Payload: []byte(`[{"k":"v"}]`), UpdatedAt: "2026-01-01T00:00:06Z"},
			Attachments: &JSONRow{Payload: []byte(`[]`), UpdatedAt: "2026-01-01T00:00:06Z"},
			Trajectory:  &JSONRow{Payload: []byte(`{"steps":[]}`), UpdatedAt: "2026-01-01T00:00:06Z"},
			GoalState:   &JSONRow{Payload: []byte(`{"goal":true}`), UpdatedAt: "2026-01-01T00:00:06Z"},
			E2SState:    &JSONRow{Payload: []byte(`{"sigma":{}}`), UpdatedAt: "2026-01-01T00:00:06Z"},
			Mentions:    []string{"github", "files"},
			Delegations: []DelegationRow{{DelegationID: "d1", ParentID: "st1", Depth: 1, Spec: "{}", CreatedAt: "2026-01-01T00:00:07Z"}},
		}},
		WorkDirs:    []WorkDirRow{{Path: "/tmp/w", Description: "d", CreatedAt: "2026-01-01T00:00:08Z"}},
		Terminal:    []TerminalRow{{Command: "go test", CreatedAt: "2026-01-01T00:00:09Z"}},
		Bookmarks:   []BookmarkRow{{EventKey: "history-1", Title: "pin", CreatedAt: "2026-01-01T00:00:10Z"}},
		Suggestions: []SuggestionRow{{SourceTaskID: "task-1", Kind: "next_task", Text: "next", Status: "active", CreatedAt: "2026-01-01T00:00:11Z"}},
		Review: &ReviewSnapshot{
			HasState: true, Status: "active", UpdatedAt: "2026-01-01T00:00:12Z",
			Comments: []ReviewCommentRow{
				{Kind: "general", Body: "note", CreatedAt: "2026-01-01T00:00:12Z"},
				{Kind: "hunk", FilePath: "a.go", HunkID: "h1", Body: "fix", CreatedAt: "2026-01-01T00:00:13Z"},
			},
		},
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

func writeArchiveToBuffer(t *testing.T, snap *Snapshot, dirs SourceDirs) (buf *bytes.Buffer, warnings []string) {
	t.Helper()
	var out bytes.Buffer
	written, warnings, err := WriteArchive(&out, snap, dirs)
	if err != nil {
		t.Fatalf("WriteArchive: %v", err)
	}
	if written <= 0 {
		t.Fatalf("WriteArchive wrote %d bytes", written)
	}
	buf = &out
	return buf, warnings
}

func openSnapshot(t *testing.T, buf *bytes.Buffer) (*Archive, *Snapshot) {
	t.Helper()
	a, err := OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	snap, err := a.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	return a, snap
}

func TestWriteOpenRoundtrip(t *testing.T) {
	images := writeTree(t, map[string]string{"tool-a.png": "PNGA", "sub/b.jpg": "JPGB"})
	dumps := writeTree(t, map[string]string{"session_s_llm_dump.jsonl.zst": "ZSTD", "steps/st1.jsonl.zst": "Z2"})
	snap := fullSnapshot(t)

	buf, warnings := writeArchiveToBuffer(t, snap, SourceDirs{Images: images, Dumps: dumps})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}

	a, got := openSnapshot(t, buf)

	m := a.Manifest()
	if m.SchemaVersion != SchemaVersion || m.SchemaMinor != SchemaMinor ||
		m.SourceProject.Name != "Proj" || m.Session.Name != "S" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	if m.Counts["messages"] != 2 || m.Counts["tasks"] != 1 || m.Counts["task_steps"] != 2 {
		t.Fatalf("unexpected counts: %+v", m.Counts)
	}

	if len(got.Messages) != 2 || got.Messages[0].Content != "hello" || got.Messages[1].ReasoningContent == nil {
		t.Fatalf("messages roundtrip mismatch: %+v", got.Messages)
	}
	if got.Messages[1].SourceID != 2 || string(got.Messages[1].ToolCalls) != `[{"name":"t"}]` {
		t.Fatalf("message row mismatch: %+v", got.Messages[1])
	}
	if len(got.Tasks) != 1 || got.Tasks[0].SourceTaskID != "task-1" || got.Tasks[0].Task.Status != "in_progress" {
		t.Fatalf("task roundtrip mismatch: %+v", got.Tasks)
	}
	if len(got.Tasks[0].Steps) != 2 || got.Tasks[0].Steps[1].StepID != "st2" {
		t.Fatalf("steps roundtrip mismatch: %+v", got.Tasks[0].Steps)
	}
	if got.Tasks[0].Facts == nil || string(got.Tasks[0].Facts.Payload) != `[{"k":"v"}]` {
		t.Fatalf("facts roundtrip mismatch: %+v", got.Tasks[0].Facts)
	}
	if got.Tasks[0].E2SState == nil || got.Tasks[0].GoalState == nil || got.Tasks[0].Trajectory == nil || got.Tasks[0].Attachments == nil {
		t.Fatalf("task JSON rows lost: %+v", got.Tasks[0])
	}
	if len(got.Tasks[0].Mentions) != 2 || len(got.Tasks[0].Delegations) != 1 || got.Tasks[0].Delegations[0].Spec != "{}" {
		t.Fatalf("mentions/delegations mismatch: %+v", got.Tasks[0])
	}
	if got.Session.Name != "S" || !got.Session.Archived || !got.Session.Pinned || got.Session.FillPercent != 0.5 {
		t.Fatalf("session row mismatch: %+v", got.Session)
	}
	if string(got.Session.WorkspaceBinding) != `{"kind":"local","workspace_path":"/tmp/w"}` {
		t.Fatalf("binding mismatch: %s", got.Session.WorkspaceBinding)
	}
	if len(got.WorkDirs) != 1 || len(got.Terminal) != 1 || len(got.Bookmarks) != 1 || len(got.Suggestions) != 1 {
		t.Fatalf("optional tables mismatch: %d/%d/%d/%d",
			len(got.WorkDirs), len(got.Terminal), len(got.Bookmarks), len(got.Suggestions))
	}
	if got.Review == nil || !got.Review.HasState || len(got.Review.Comments) != 2 {
		t.Fatalf("review mismatch: %+v", got.Review)
	}
	if len(a.Warnings()) != 0 {
		t.Fatalf("unexpected archive warnings: %v", a.Warnings())
	}
}

func TestOptionsGateOptionalTables(t *testing.T) {
	snap := fullSnapshot(t)
	snap.Manifest.Options = Options{IncludeImages: false, IncludeTerminal: false, IncludeBookmarks: false,
		IncludeSuggestions: false, IncludeDumps: false, IncludeTemp: false, IncludePlans: false,
		IncludeLogs: false, IncludeWorkspace: false}
	snap.Review = nil

	buf, warnings := writeArchiveToBuffer(t, snap, SourceDirs{Images: t.TempDir(), Dumps: t.TempDir()})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	// The archive must not carry the opted-out entries.
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip reader: %v", err)
	}
	for _, f := range zr.File {
		if f.Name == TerminalFileName || f.Name == BookmarksFileName || f.Name == SuggestionsFileName || f.Name == ReviewFileName {
			t.Fatalf("opted-out entry present: %s", f.Name)
		}
		if strings.HasPrefix(f.Name, ImagesDirName+"/") || strings.HasPrefix(f.Name, DumpsDirName+"/") ||
			strings.HasPrefix(f.Name, TempDirName+"/") || strings.HasPrefix(f.Name, PlansDirName+"/") ||
			strings.HasPrefix(f.Name, LogsDirName+"/") || strings.HasPrefix(f.Name, WorkspaceDirName+"/") {
			t.Fatalf("opted-out subtree present: %s", f.Name)
		}
	}
	aGated, _ := openSnapshot(t, buf)
	for _, key := range []string{"temp_files", "plans_files", "logs_files", "workspace_files"} {
		if _, ok := aGated.Manifest().Counts[key]; ok {
			t.Fatalf("opted-out subtree count %s present in manifest", key)
		}
	}

	_, got := openSnapshot(t, buf)
	if len(got.Terminal) != 0 || len(got.Bookmarks) != 0 || len(got.Suggestions) != 0 || got.Review != nil {
		t.Fatalf("opted-out tables materialized: %+v", got)
	}
	// Core tables still travel.
	if len(got.Messages) != 2 || len(got.Tasks) != 1 || len(got.WorkDirs) != 1 {
		t.Fatalf("core tables lost: %d/%d/%d", len(got.Messages), len(got.Tasks), len(got.WorkDirs))
	}
}

func TestOpenRefusesUnsupportedSchema(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create(ManifestFileName)
	if err != nil {
		t.Fatalf("create manifest entry: %v", err)
	}
	if _, err := f.Write([]byte(`{"schema_version":99}`)); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	_, err = OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err == nil {
		t.Fatal("expected unsupported-schema refusal")
	}
	if !strings.Contains(err.Error(), "schema") {
		t.Fatalf("error should name the schema mismatch: %v", err)
	}
}

func TestOpenRefusesMalformedArchive(t *testing.T) {
	if _, err := OpenArchive(bytes.NewReader([]byte("not a zip")), 9); err == nil {
		t.Fatal("expected malformed-archive refusal")
	}
}

func TestOpenRefusesSymlinkEntry(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	h := &zip.FileHeader{Name: "images/link.png"}
	h.SetMode(fs.ModeSymlink | 0o777)
	f, err := zw.CreateHeader(h)
	if err != nil {
		t.Fatalf("create symlink entry: %v", err)
	}
	if _, err := f.Write([]byte("/etc/passwd")); err != nil {
		t.Fatalf("write symlink target: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	_, err = OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err == nil {
		t.Fatal("expected symlink-entry refusal")
	}
	if !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("error should name the non-regular entry: %v", err)
	}
}

func TestOpenRefusesZipSlipNames(t *testing.T) {
	for _, name := range []string{
		"images/../evil.txt",
		"../evil.txt",
		"/abs/evil.txt",
	} {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		f, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("create entry %q: %v", name, err)
		}
		if _, err := f.Write([]byte("x")); err != nil {
			t.Fatalf("write entry %q: %v", name, err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip: %v", err)
		}
		if _, err := OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len())); err == nil {
			t.Fatalf("expected zip-slip refusal for %q", name)
		}
	}
}

// patchPlatformForbiddenNameChars overrides the platform filename rule for
// the duration of the test — the same pattern as maxTotalUncompressed — so
// the Windows rule runs deterministically on any OS.
func patchPlatformForbiddenNameChars(t *testing.T, chars string) {
	t.Helper()
	old := platformForbiddenNameChars
	platformForbiddenNameChars = chars
	t.Cleanup(func() { platformForbiddenNameChars = old })
}

// patchWindowsNameRules pins the Windows-rules seam for the duration of the
// test — the same pattern as patchPlatformForbiddenNameChars — so the
// two-pass dispatch (which entries take the sanitizer) is deterministic on
// any host: a test describing the POSIX split pins false even when the host
// really runs Windows, and a test describing the Windows-everything
// dispatch pins true even when it runs on POSIX.
func patchWindowsNameRules(t *testing.T, v bool) {
	t.Helper()
	old := windowsNameRules
	windowsNameRules = v
	t.Cleanup(func() { windowsNameRules = old })
}

// writePlatformHostileArchive builds a minimal archive whose workspace/
// subtree carries the two names a Windows filesystem cannot write.
func writePlatformHostileArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeFile := func(name, body string) {
		t.Helper()
		f, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeFile(ManifestFileName, `{"schema_version":1,"counts":{}}`)
	writeFile("workspace/report_10:30.md", "colon")
	writeFile(`workspace/weird\name.txt`, "backslash")
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

// TestPlatformHostileNamesRenamedOnRestore pins the rename class: names this
// platform cannot write stay contained and must not refuse the archive —
// open warns "will be renamed on import", restore sanitizes and writes the
// entry under its sanitized name and reports every rename — while the
// security classes keep refusing.
func TestPlatformHostileNamesRenamedOnRestore(t *testing.T) {
	patchPlatformForbiddenNameChars(t, `\:`)
	data := writePlatformHostileArchive(t)

	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("platform-hostile names must not refuse the archive: %v", err)
	}
	for _, name := range []string{`"workspace/report_10:30.md"`, `"workspace/weird\\name.txt"`} {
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
	restored, renamed, warnings, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: filepath.Join(root, WorkspaceDirName)})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if restored != 2 {
		t.Fatalf("restored %d hostile-name entries, want 2 (renamed, not skipped)", restored)
	}
	if len(warnings) != 0 {
		t.Fatalf("renamed entries must not warn: %v", warnings)
	}
	want := map[string]string{
		"workspace/report_10:30.md": "workspace/report_10_30.md",
		`workspace/weird\name.txt`:  "workspace/weird_name.txt",
	}
	if len(renamed) != len(want) {
		t.Fatalf("rename report = %v, want one entry per renamed file", renamed)
	}
	for _, r := range renamed {
		restoredName, ok := want[r.Original]
		if !ok {
			t.Fatalf("unexpected rename report entry: %+v", r)
		}
		if r.Restored != restoredName {
			t.Fatalf("rename %q restored as %q, want %q", r.Original, r.Restored, restoredName)
		}
		if !strings.Contains(r.Reason, "forbidden filename characters") {
			t.Fatalf("rename reason %q must name the forbidden characters", r.Reason)
		}
	}
	// The sanitized bodies restore byte-for-byte under the sanitized names.
	for sanitized, wantBody := range map[string]string{
		"report_10_30.md": "colon",
		"weird_name.txt":  "backslash",
	} {
		body, err := os.ReadFile(filepath.Join(root, WorkspaceDirName, filepath.FromSlash(sanitized)))
		if err != nil || string(body) != wantBody {
			t.Fatalf("sanitized file %s missing or wrong body: %q / %v", sanitized, body, err)
		}
	}
}

// TestPlatformHostileNamesImportOnPosix pins the POSIX rule: a filesystem
// that writes colons and backslashes imports such entries as ordinary
// files, byte-for-byte, with no warnings — the export-as-is round trip.
func TestPlatformHostileNamesImportOnPosix(t *testing.T) {
	patchPlatformForbiddenNameChars(t, "")
	// The dispatch must run the POSIX split on any host: with the real
	// Windows rules a Windows host would send every entry through the
	// sanitizer pass and the colon entry would die in the Lstat occupancy
	// probe instead of restoring verbatim.
	patchWindowsNameRules(t, false)
	data := writePlatformHostileArchive(t)

	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	for _, w := range a.Warnings() {
		if strings.Contains(w, "cannot write") {
			t.Fatalf("POSIX platform must not warn about colon/backslash names: %v", a.Warnings())
		}
	}
	if runtime.GOOS == "windows" {
		// The patched rules lie about this platform: a real Windows write
		// of a colon/backslash name cannot land verbatim (a colon is NTFS
		// stream syntax, a backslash a separator), so the restore half of
		// this test is POSIX-only by construction.
		t.Skip("restore assertions are POSIX-only; the patched rules do not change the host")
	}

	root := t.TempDir()
	restored, renamedFiles, restoredWarnings, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: filepath.Join(root, WorkspaceDirName)})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if restored != 2 || len(restoredWarnings) != 0 || len(renamedFiles) != 0 {
		t.Fatalf("restored = %d, warnings = %v, renamed = %v, want both entries restored cleanly", restored, restoredWarnings, renamedFiles)
	}
	// The backslash is a literal filename character on POSIX — it must not
	// go through filepath.Join (gocritic), which is exactly the point under
	// test.
	sep := string(filepath.Separator)
	for name, want := range map[string]string{
		WorkspaceDirName + sep + "report_10:30.md": "colon",
		WorkspaceDirName + sep + `weird\name.txt`:  "backslash",
	} {
		got, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("restored file %s missing: %v", name, err)
		}
		if string(got) != want {
			t.Fatalf("restored file %s = %q, want %q", name, got, want)
		}
	}
}

// TestControlByteNamesImportVerbatimOnPosix pins the POSIX half of the
// control-byte rule: a filesystem that accepts C0 control bytes in
// filenames (only NUL is refused, by validateEntryName) round-trips such
// names byte-for-byte — the open-time control check stays Windows-gated,
// so no warning and no rename — the counterpart of the Windows-rules
// mapping pinned in TestWin32ForbiddenCharactersRenamedOnRestore.
func TestControlByteNamesImportVerbatimOnPosix(t *testing.T) {
	patchPlatformForbiddenNameChars(t, "")
	patchWindowsNameRules(t, false)
	data := writeRawArchive(t, [][2]string{
		{ManifestFileName, `{"schema_version":1,"counts":{}}`},
		{"workspace/report\x01\x02.md", "control"},
	})
	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	if len(a.Warnings()) != 0 {
		t.Fatalf("POSIX platform must not warn about control-byte names: %v", a.Warnings())
	}
	if runtime.GOOS == "windows" {
		// The patched rules lie about this platform: a real Windows write
		// of a control-byte name cannot land verbatim, so the restore half
		// of this test is POSIX-only by construction.
		t.Skip("restore assertions are POSIX-only; the patched rules do not change the host")
	}

	root := t.TempDir()
	restored, renamed, warnings, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: filepath.Join(root, WorkspaceDirName)})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if restored != 1 || len(warnings) != 0 || len(renamed) != 0 {
		t.Fatalf("restored = %d, warnings = %v, renamed = %v, want the entry restored verbatim", restored, warnings, renamed)
	}
	// The control bytes are literal filename bytes on POSIX; the name stays
	// out of filepath.Join's arguments — gocritic misreads the \x escapes as
	// path separators — the same dodge as the backslash name in the test
	// above.
	sep := string(filepath.Separator)
	name := WorkspaceDirName + sep + "report\x01\x02.md"
	got, err := os.ReadFile(filepath.Join(root, name))
	if err != nil || string(got) != "control" {
		t.Fatalf("restored file %s missing or wrong body: %q / %v", name, got, err)
	}
}

// TestWin32ForbiddenCharactersRenamedOnRestore pins the full Win32
// forbidden-character coverage end to end: beyond the historical
// colon/backslash pair, the printable reserved set (<, >, ", |, ?, *) and
// the C0 control bytes 0x00–0x1F are sanitized to '_', restored
// collision-free against a pre-existing sanitized target and reported in
// the rename report — the POSIX→Windows transfer keeps every such entry
// instead of losing it to an unwritable-name skip. Both seams are pinned
// (the forbidden set to the Windows value, the Windows rules on) so the
// dispatch and the rule set are the production Windows ones on any host.
func TestWin32ForbiddenCharactersRenamedOnRestore(t *testing.T) {
	patchPlatformForbiddenNameChars(t, `<>:"|?*\`)
	patchWindowsNameRules(t, true)
	data := writeRawArchive(t, [][2]string{
		{ManifestFileName, `{"schema_version":1,"counts":{}}`},
		{"workspace/what?.md", "question"},         // sanitizes to what_.md — collides with the filesystem
		{"workspace/less<than.txt", "angle"},       // sanitizes to less_than.txt
		{`workspace/say"hi.txt`, "quote"},          // sanitizes to say_hi.txt
		{"workspace/pipe|.md", "pipe"},             // sanitizes to pipe_.md
		{"workspace/star*.txt", "star"},            // sanitizes to star_.txt
		{"workspace/report\x01\x02.md", "control"}, // sanitizes to report__.md
		{"workspace/plain.txt", "plain"},           // Windows-legal: pass 2, sanitizes to itself, no rename
	})
	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("Win32-forbidden characters must not refuse the archive: %v", err)
	}
	// %q escapes the control bytes, so the expected warning text is built
	// the same way the warning itself formats the name.
	for _, name := range []string{
		`"workspace/what?.md"`, `"workspace/less<than.txt"`,
		fmt.Sprintf("%q", "workspace/report\x01\x02.md"),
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
	dst := filepath.Join(root, WorkspaceDirName)
	// A pre-existing sanitized name is the collision source for the class.
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("mkdir dst: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dst, "what_.md"), []byte("pre-existing"), 0o644); err != nil {
		t.Fatalf("seed what_.md: %v", err)
	}

	restored, renamed, warnings, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: dst})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if restored != 7 || len(warnings) != 0 {
		t.Fatalf("restored=%d warnings=%v, want 7 entries restored without warnings", restored, warnings)
	}
	for file, want := range map[string]string{
		"what_.md":      "pre-existing",
		"what_-1.md":    "question",
		"less_than.txt": "angle",
		"say_hi.txt":    "quote",
		"pipe_.md":      "pipe",
		"star_.txt":     "star",
		"report__.md":   "control",
		"plain.txt":     "plain",
	} {
		body, err := os.ReadFile(filepath.Join(dst, file))
		if err != nil || string(body) != want {
			t.Fatalf("file %s = %q / %v, want %q", file, body, err, want)
		}
	}
	wantRenames := map[string]string{
		"workspace/what?.md":          "workspace/what_-1.md; forbidden filename characters; collision with an existing name",
		"workspace/less<than.txt":     "workspace/less_than.txt; forbidden filename characters",
		`workspace/say"hi.txt`:        "workspace/say_hi.txt; forbidden filename characters",
		"workspace/pipe|.md":          "workspace/pipe_.md; forbidden filename characters",
		"workspace/star*.txt":         "workspace/star_.txt; forbidden filename characters",
		"workspace/report\x01\x02.md": "workspace/report__.md; forbidden filename characters",
	}
	if len(renamed) != len(wantRenames) {
		t.Fatalf("rename report = %v, want %d entries", renamed, len(wantRenames))
	}
	for _, r := range renamed {
		want, ok := wantRenames[r.Original]
		if !ok {
			t.Fatalf("unexpected rename report entry: %+v", r)
		}
		if got := r.Restored + "; " + r.Reason; got != want {
			t.Fatalf("rename %q → %q (%q), want %q", r.Original, r.Restored, r.Reason, want)
		}
	}
}

// TestSanitizeWindowsEntryName pins the sanitizer's rule set table-driven:
// every class (the full Win32 forbidden printables, the C0 control range,
// reserved device names, trailing dots/spaces), case variants of the device
// match, multi-rule names, and the unsalvageable component class. The
// forbidden-character set is patched to the Windows value (`<>:"|?*\`) so
// the rules run deterministically on any OS; the control range needs no
// patch — the sanitizer maps it unconditionally.
func TestSanitizeWindowsEntryName(t *testing.T) {
	patchPlatformForbiddenNameChars(t, `<>:"|?*\`)
	for _, tc := range []struct {
		name       string
		in         string
		want       string
		wantReason string
	}{
		{"clean name unchanged", "report.md", "report.md", ""},
		{"clean nested path unchanged", "sub/dir/file.txt", "sub/dir/file.txt", ""},
		{"dotfile is not an extension", ".hidden", ".hidden", ""},
		{"colon becomes underscore", "report_10:30.md", "report_10_30.md", "forbidden filename characters"},
		{"backslash becomes underscore", `weird\name.txt`, "weird_name.txt", "forbidden filename characters"},
		{"angle brackets become underscore", "a<b>c.txt", "a_b_c.txt", "forbidden filename characters"},
		{"double quote becomes underscore", `say"hi.txt`, "say_hi.txt", "forbidden filename characters"},
		{"pipe becomes underscore", "a|b.txt", "a_b.txt", "forbidden filename characters"},
		{"question mark becomes underscore", "what?.md", "what_.md", "forbidden filename characters"},
		{"asterisk becomes underscore", "star*.txt", "star_.txt", "forbidden filename characters"},
		{"control bytes become underscore", "report\x01\x02.md", "report__.md", "forbidden filename characters"},
		{"control byte beside a forbidden char", "wha?t\x01.md", "wha_t_.md", "forbidden filename characters"},
		{"forbidden characters in every component", "a:b/c:d.txt", "a_b/c_d.txt", "forbidden filename characters"},
		{"device name with extension", "NUL.txt", "_NUL.txt", "Windows reserved device name"},
		{"device name lowercase", "nul", "_nul", "Windows reserved device name"},
		{"device name mixed case", "CoM1.cfg", "_CoM1.cfg", "Windows reserved device name"},
		{"device stem is before the first dot", "con.tar.gz", "_con.tar.gz", "Windows reserved device name"},
		{"device name in a non-final component", "NUL/file.txt", "_NUL/file.txt", "Windows reserved device name"},
		{"lpt device", "LPT9.log", "_LPT9.log", "Windows reserved device name"},
		{"device-prefixed name stays", "console.txt", "console.txt", ""},
		{"not-quite device stays", "nulx", "nulx", ""},
		{"trailing dot", "foo.", "foo", "trailing dots or spaces"},
		{"trailing space", "foo ", "foo", "trailing dots or spaces"},
		{"trailing dot and space", "foo. ", "foo", "trailing dots or spaces"},
		{"trailing class in one component of many", "dir./x.txt", "dir/x.txt", "trailing dots or spaces"},
		{"truncation exposes a device name", "CON.", "_CON", "Windows reserved device name; trailing dots or spaces"},
		{"space-truncation exposes a device name", "CON ", "_CON", "Windows reserved device name; trailing dots or spaces"},
		{"all three rules on one component", "NUL.a:b ", "_NUL.a_b", "forbidden filename characters; Windows reserved device name; trailing dots or spaces"},
		{"unsalvageable dots-only component", "foo/...", "", `component "..." of the entry name has no writable form`},
		{"unsalvageable dot-and-space component", "foo/. ", "", `component ". " of the entry name has no writable form`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := sanitizeWindowsEntryName(tc.in)
			if got != tc.want || reason != tc.wantReason {
				t.Fatalf("sanitize(%q) = (%q, %q), want (%q, %q)", tc.in, got, reason, tc.want, tc.wantReason)
			}
		})
	}
}

// TestCollisionSuffix pins the suffix shape: "-N" lands immediately before
// the extension, a leading-dot name does not split, and dotless names
// append.
func TestCollisionSuffix(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"before the extension", "report_10_30.md", 1, "report_10_30-1.md"},
		{"second collision", "report_10_30.md", 2, "report_10_30-2.md"},
		{"double-digit", "report_10_30.md", 12, "report_10_30-12.md"},
		{"dotless name appends", "README", 3, "README-3"},
		{"leading dot does not split", ".hidden", 1, ".hidden-1"},
		{"last dot wins", "a.b.c.txt", 1, "a.b.c-1.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := collisionSuffix(tc.in, tc.n); got != tc.want {
				t.Fatalf("collisionSuffix(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
			}
		})
	}
}

// TestSanitizedRestoreCollisions pins the collision resolution of the
// sanitize path: a sanitized name that lands on a pass-1 target, on a
// pre-existing filesystem name or on an earlier sanitized name takes the
// next "-N" suffix instead of overwriting — no entry and no pre-existing
// byte is silently lost. Pass 1 runs before pass 2, so the legal
// a_1.txt is restored first and the hostile a:1.txt collides against it
// even though it precedes it in zip order.
func TestSanitizedRestoreCollisions(t *testing.T) {
	patchPlatformForbiddenNameChars(t, `\:`)
	// The pass-1/pass-2 split must be the POSIX split on any host: with the
	// real Windows rules every entry would take pass 2 in zip order, the
	// legal a_1.txt would no longer restore first, and the collision
	// expectations below would invert.
	patchWindowsNameRules(t, false)
	data := writeRawArchive(t, [][2]string{
		{ManifestFileName, `{"schema_version":1,"counts":{}}`},
		{"workspace/a:1.txt", "hostile-a"},  // sanitizes to a_1.txt — collides with pass 1
		{"workspace/a_1.txt", "legal-a"},    // pass 1 target
		{"workspace/b:1.txt", "hostile-b1"}, // sanitizes to b_1.txt — free
		{`workspace/b\1.txt`, "hostile-b2"}, // sanitizes to b_1.txt — collides with a renamed target
		{"workspace/c:1.txt", "hostile-c"},  // sanitizes to c_1.txt — collides with the filesystem
	})
	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}

	root := t.TempDir()
	dst := filepath.Join(root, WorkspaceDirName)
	// Pre-existing destination content is the third collision source.
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("mkdir dst: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dst, "c_1.txt"), []byte("pre-existing"), 0o644); err != nil {
		t.Fatalf("seed c_1.txt: %v", err)
	}

	restored, renamed, warnings, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: dst})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if restored != 5 || len(warnings) != 0 {
		t.Fatalf("restored=%d warnings=%v, want 5 entries restored without warnings", restored, warnings)
	}

	// Every body lands under its resolved name; the pre-existing bytes
	// survive untouched (the sanitized path never overwrites).
	for file, want := range map[string]string{
		"a_1.txt":   "legal-a",
		"a_1-1.txt": "hostile-a",
		"b_1.txt":   "hostile-b1",
		"b_1-1.txt": "hostile-b2",
		"c_1.txt":   "pre-existing",
		"c_1-1.txt": "hostile-c",
	} {
		body, err := os.ReadFile(filepath.Join(dst, file))
		if err != nil || string(body) != want {
			t.Fatalf("file %s = %q / %v, want %q", file, body, err, want)
		}
	}

	wantRenames := map[string]string{
		"workspace/a:1.txt": "workspace/a_1-1.txt; forbidden filename characters; collision with an existing name",
		"workspace/b:1.txt": "workspace/b_1.txt; forbidden filename characters",
		`workspace/b\1.txt`: "workspace/b_1-1.txt; forbidden filename characters; collision with an existing name",
		"workspace/c:1.txt": "workspace/c_1-1.txt; forbidden filename characters; collision with an existing name",
	}
	if len(renamed) != len(wantRenames) {
		t.Fatalf("rename report = %v, want %d entries", renamed, len(wantRenames))
	}
	for _, r := range renamed {
		want, ok := wantRenames[r.Original]
		if !ok {
			t.Fatalf("unexpected rename report entry: %+v", r)
		}
		if got := r.Restored + "; " + r.Reason; got != want {
			t.Fatalf("rename %q → %q (%q), want %q", r.Original, r.Restored, r.Reason, want)
		}
	}
}

// TestRenameReportCapped pins the bounded-transport rule of the rename
// report: it rides the warning channel's per-class cap, so an archive whose
// every entry renames cannot grow the RPC payload or the dialog list beyond
// MaxWarningsPerClass — the suppression summary names the true total, and
// every entry still restores.
func TestRenameReportCapped(t *testing.T) {
	patchPlatformForbiddenNameChars(t, `\:`)
	const extra = 10
	entries := make([][2]string, 0, 1+MaxWarningsPerClass+extra)
	entries = append(entries, [2]string{ManifestFileName, `{"schema_version":1,"counts":{}}`})
	for i := range MaxWarningsPerClass + extra {
		entries = append(entries, [2]string{fmt.Sprintf("workspace/f%d:x.txt", i), "body"})
	}
	data := writeRawArchive(t, entries)
	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}

	root := t.TempDir()
	restored, renamed, warnings, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: filepath.Join(root, WorkspaceDirName)})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if restored != MaxWarningsPerClass+extra {
		t.Fatalf("restored = %d, want %d (every entry still restores)", restored, MaxWarningsPerClass+extra)
	}
	if len(renamed) != MaxWarningsPerClass {
		t.Fatalf("rename report = %d entries, want the per-class cap %d", len(renamed), MaxWarningsPerClass)
	}
	wantSummary := fmt.Sprintf("... and %d more renamed entries suppressed", extra)
	found := false
	for _, w := range warnings {
		if w == wantSummary {
			found = true
		}
	}
	if !found {
		t.Fatalf("suppression summary %q missing from warnings %v", wantSummary, warnings)
	}
}

// TestSnapshotRejectsCorruptTables pins the parse-path refusals: a table
// entry that does not parse must fail the snapshot with a message naming
// the table — never a silent partial import or a bare json error — and a
// missing session.json refuses as a malformed manifest.
func TestSnapshotRejectsCorruptTables(t *testing.T) {
	writeCorruptArchive := func(t *testing.T, entry, body string) []byte {
		t.Helper()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		writeFile := func(name, content string) {
			t.Helper()
			f, err := zw.Create(name)
			if err != nil {
				t.Fatalf("create %s: %v", name, err)
			}
			if _, err := f.Write([]byte(content)); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		writeFile(ManifestFileName, `{"schema_version":1,"counts":{}}`)
		writeFile(SessionFileName, `{"name":"S","created_at":"2026-01-01T00:00:00Z"}`)
		writeFile(entry, body)
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip: %v", err)
		}
		return buf.Bytes()
	}

	for _, tc := range []struct {
		name    string
		entry   string
		body    string
		wantErr string
	}{
		{"corrupt messages", MessagesFileName, "{\"role\":\"user\"\n", "messages.jsonl does not parse"},
		{"corrupt tasks", TasksFileName, "{\"tasks\":", "tasks.json does not parse"},
		{"trailing data after tasks", TasksFileName, "{\"tasks\":[]} junk", "trailing data after tasks.json top-level object"},
		{"corrupt task steps", TaskStepsFileName, "{not json}\n", "task_steps.jsonl does not parse"},
		{"corrupt work dirs", WorkDirsFileName, "[1,2\n", "work_dirs.jsonl does not parse"},
		{"corrupt review", ReviewFileName, "{\"has_state\":", "review.json does not parse"},
		{"corrupt optional table", TerminalFileName, "nope\n", "terminal_commands.jsonl does not parse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := writeCorruptArchive(t, tc.entry, tc.body)
			a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatalf("OpenArchive: %v", err)
			}
			if _, err := a.Snapshot(); err == nil {
				t.Fatalf("expected %s corruption to fail the snapshot", tc.entry)
			} else if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error should name the offending table: %v", err)
			}
		})
	}

	t.Run("missing session.json", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		f, err := zw.Create(ManifestFileName)
		if err != nil {
			t.Fatalf("create manifest: %v", err)
		}
		if _, err := f.Write([]byte(`{"schema_version":1,"counts":{}}`)); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip: %v", err)
		}
		a, err := OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatalf("OpenArchive: %v", err)
		}
		if _, err := a.Snapshot(); !errors.Is(err, ErrMalformedManifest) {
			t.Fatalf("missing session.json must refuse as %v, got: %v", ErrMalformedManifest, err)
		}
	})
}

func TestOpenWarnsOnUnknownEntry(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(name, body string) {
		t.Helper()
		f, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeEntry(ManifestFileName, `{"schema_version":1,"counts":{}}`)
	writeEntry(SessionFileName, `{"name":"S","created_at":"2026-01-01T00:00:00Z"}`)
	writeEntry("future_table.jsonl", "{}\n")
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	a, err := OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	found := false
	for _, w := range a.Warnings() {
		if strings.Contains(w, "future_table.jsonl") {
			found = true
		}
	}
	if !found {
		t.Fatalf("unknown-entry warning missing: %v", a.Warnings())
	}
}

// TestOpenWarningsCapPerClass pins the review-#4 fix on the archive side:
// one unknown entry warns, but MaxWarningsPerClass+10 of them must not
// produce more than the cap's verbatim lines plus one summary — the entry
// count is attacker-controlled and the warnings land in an RPC payload.
func TestOpenWarningsCapPerClass(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create(ManifestFileName)
	if err != nil {
		t.Fatalf("create manifest: %v", err)
	}
	if _, err := f.Write([]byte(`{"schema_version":1,"counts":{}}`)); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	for i := 0; i < MaxWarningsPerClass+10; i++ {
		e, err := zw.Create(fmt.Sprintf("junk-%03d.jsonl", i))
		if err != nil {
			t.Fatalf("create junk entry %d: %v", i, err)
		}
		if _, err := e.Write([]byte("{}\n")); err != nil {
			t.Fatalf("write junk entry %d: %v", i, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	a, err := OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	warns := a.Warnings()
	if want := MaxWarningsPerClass + 1; len(warns) != want {
		t.Fatalf("warnings = %d lines, want %d (cap verbatim + 1 summary): %v", len(warns), want, warns)
	}
	summary := warns[len(warns)-1]
	if !strings.Contains(summary, fmt.Sprintf("... and %d more unknown entry warnings suppressed", 10)) {
		t.Fatalf("summary line missing or wrong: %q", summary)
	}
	if !strings.Contains(warns[0], "junk-000.jsonl") || !strings.Contains(warns[MaxWarningsPerClass-1], "junk-049.jsonl") {
		t.Fatalf("the first MaxWarningsPerClass entries must keep verbatim lines: first=%q last=%q", warns[0], warns[MaxWarningsPerClass-1])
	}
}

func TestRestoreFilesWritesSubtrees(t *testing.T) {
	images := writeTree(t, map[string]string{"tool-a.png": "PNGA", "sub/b.jpg": "JPGB"})
	dumps := writeTree(t, map[string]string{"session_s_llm_dump.jsonl.zst": "ZSTD"})
	// temp is mirrored into the archive but given NO destination below:
	// RestoreFiles must skip it (the selectivity mechanism).
	temp := writeTree(t, map[string]string{"scratch.bin": "\x00\x01"})
	buf, _ := writeArchiveToBuffer(t, fullSnapshot(t), SourceDirs{Images: images, Dumps: dumps, Temp: temp})
	a, _ := openSnapshot(t, buf)

	// The containment root mirrors production: the destination directories
	// live inside it (agentDir → projects/<pid>/<sid>/images).
	base := t.TempDir()
	root := filepath.Join(base, "agent")
	dstImg := filepath.Join(root, "projects", "p", "s", "images")
	dstDumps := filepath.Join(root, "projects", "p", "s", "dumps")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}

	restored, renamedFiles, warnings, err := a.RestoreFiles(root, map[string]string{
		ImagesDirName: dstImg,
		DumpsDirName:  dstDumps,
	})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(renamedFiles) != 0 {
		t.Fatalf("unexpected renames: %v", renamedFiles)
	}
	if restored != 3 {
		t.Fatalf("restored %d entries, want 3", restored)
	}
	for path, want := range map[string]string{
		filepath.Join(dstImg, "tool-a.png"):                     "PNGA",
		filepath.Join(dstImg, "sub", "b.jpg"):                   "JPGB",
		filepath.Join(dstDumps, "session_s_llm_dump.jsonl.zst"): "ZSTD",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read restored %s: %v", path, err)
		}
		if string(data) != want {
			t.Fatalf("restored %s body mismatch: %q want %q", path, data, want)
		}
	}
	// The dst-less temp subtree was skipped, not materialized under root.
	if _, err := os.Lstat(filepath.Join(root, "projects", "p", "s", "temp")); !os.IsNotExist(err) {
		t.Fatalf("temp subtree restored despite an empty destination: %v", err)
	}
}

// TestMirrorStreamsLargeFileRoundtrip pins the streaming rule the whole
// mirror path exists for: an 11 MiB workspace file — past safeio's
// accidental whole-file read cap — archives and restores byte-for-byte,
// with no whole-file buffering on either side.
func TestMirrorStreamsLargeFileRoundtrip(t *testing.T) {
	big := make([]byte, 11<<20)
	for i := range big {
		big[i] = byte('a' + i%26)
	}
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "big.bin"), big, 0o644); err != nil {
		t.Fatalf("write big.bin: %v", err)
	}

	snap := fullSnapshot(t)
	buf, warnings := writeArchiveToBuffer(t, snap, SourceDirs{Workspace: workspace})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}

	a, _ := openSnapshot(t, buf)
	base := t.TempDir()
	root := filepath.Join(base, "agent")
	dstWorkspace := filepath.Join(root, "projects", "p", "s", WorkspaceDirName)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	restored, _, warnings, err := a.RestoreFiles(root, map[string]string{
		WorkspaceDirName: dstWorkspace,
	})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if len(warnings) != 0 || restored != 1 {
		t.Fatalf("restored=%d warnings=%v, want 1 entry, no warnings", restored, warnings)
	}
	got, err := os.ReadFile(filepath.Join(dstWorkspace, "big.bin"))
	if err != nil {
		t.Fatalf("read restored big.bin: %v", err)
	}
	if !bytes.Equal(got, big) {
		t.Fatal("restored big.bin differs from the source bytes")
	}
}

// TestMirrorCapBreachesTheWrite keeps the "a cap breach fails the whole
// write" contract on the streamed path: a source file over the per-file
// mirror cap refuses the archive with safeio's TooLarge error.
func TestMirrorCapBreachesTheWrite(t *testing.T) {
	old := maxMirrorFileSize
	maxMirrorFileSize = 4
	t.Cleanup(func() { maxMirrorFileSize = old })

	workspace := writeTree(t, map[string]string{"big.txt": "0123456789"})
	var out bytes.Buffer
	_, _, err := WriteArchive(&out, fullSnapshot(t), SourceDirs{Workspace: workspace})
	if err == nil {
		t.Fatal("WriteArchive accepted a file over the mirror cap")
	}
	if !errors.Is(err, safeio.ErrTooLarge) {
		t.Fatalf("error is not a TooLarge refusal: %v", err)
	}
}

// TestRestoreFilesSkipsOversizedEntry exercises the read side of the mirror
// cap: an entry beyond it is skipped with a warning, leaves nothing on disk,
// and restores nothing.
func TestRestoreFilesSkipsOversizedEntry(t *testing.T) {
	workspace := writeTree(t, map[string]string{"f.bin": "0123456789"})
	buf, _ := writeArchiveToBuffer(t, fullSnapshot(t), SourceDirs{Workspace: workspace})
	a, _ := openSnapshot(t, buf)

	old := maxMirrorFileSize
	maxMirrorFileSize = 4
	t.Cleanup(func() { maxMirrorFileSize = old })

	base := t.TempDir()
	root := filepath.Join(base, "agent")
	dstWorkspace := filepath.Join(root, "projects", "p", "s", WorkspaceDirName)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	restored, _, warnings, err := a.RestoreFiles(root, map[string]string{
		WorkspaceDirName: dstWorkspace,
	})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if restored != 0 || len(warnings) != 1 {
		t.Fatalf("restored=%d warnings=%v, want 0 restored, 1 warning", restored, warnings)
	}
	if _, err := os.Lstat(filepath.Join(dstWorkspace, "f.bin")); !os.IsNotExist(err) {
		t.Fatalf("oversized entry left bytes behind: %v", err)
	}
}

func TestMirrorTreeSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "real.png"), []byte("R"), 0o644); err != nil {
		t.Fatalf("write real: %v", err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link.png")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	var written []string
	warnings, err := mirrorTree(dir, func(rel string, r io.ReadCloser) error {
		written = append(written, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("mirrorTree: %v", err)
	}
	if len(written) != 1 || written[0] != "real.png" {
		t.Fatalf("mirror wrote %v, want [real.png]", written)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "link.png") {
		t.Fatalf("symlink warning missing: %v", warnings)
	}
}

func TestValidateEntryName(t *testing.T) {
	// Platform-hostile filename characters (`:`, `\` on Windows) are the
	// warning class, not the zip-slip class — every POSIX-writable weird
	// name passes the security guard on every platform.
	ok := []string{"manifest.json", "images/a.png", "dumps/steps/s.jsonl.zst", "a:b", `a\b`}
	for _, name := range ok {
		if _, err := validateEntryName(name); err != nil {
			t.Errorf("validateEntryName(%q) = %v, want nil", name, err)
		}
	}
	bad := []string{"", "/a", "a/./b", "a/../b", "..", "a/", strings.Repeat("x", 3) + "\x00"}
	for _, name := range bad {
		if _, err := validateEntryName(name); err == nil {
			t.Errorf("validateEntryName(%q) = nil, want error", name)
		}
	}
}

func TestClassifyEntryNewSubtrees(t *testing.T) {
	cases := []struct {
		name string
		kind entryKind
	}{
		{"temp/scratch.bin", kindTemp},
		{"plans/plan-1.json", kindPlans},
		{"logs/session_s.log.zst", kindLogs},
		{"workspace/out/result.txt", kindWorkspace},
		{"tempish/x", kindUnknown},      // prefix is not a path component boundary
		{"workspace_only", kindUnknown}, // no slash: root-level unknown file
	}
	for _, tc := range cases {
		kind, _ := classifyEntry(tc.name)
		if kind != tc.kind {
			t.Errorf("classifyEntry(%q) kind = %v, want %v", tc.name, kind, tc.kind)
		}
		if got := kindDirName(kind); tc.kind != kindUnknown && got != strings.SplitN(tc.name, "/", 2)[0] {
			t.Errorf("kindDirName(%v) = %q, want the subtree prefix", kind, got)
		}
	}
	if got := kindDirName(kindUnknown); got != "" {
		t.Errorf("kindDirName(kindUnknown) = %q, want empty", got)
	}
	if got := kindDirName(kindKnownFile); got != "" {
		t.Errorf("kindDirName(kindKnownFile) = %q, want empty", got)
	}
}

func TestWriteMirrorsNewSubtreesByteForByte(t *testing.T) {
	bodies := map[string]string{ // archive entry name → body
		"images/i.png":             "IMG",
		"dumps/d.jsonl.zst":        "\x28\xb5\x2f\xfdraw-zstd",
		"temp/scratch.bin":         "\x00\x01binary",
		"temp/nested/a.txt":        "A",
		"plans/plan-1.json":        `{"steps":[]}`,
		"logs/session_s.log.zst":   "\x28\xb5\x2f\xfdraw-zstd-log",
		"workspace/out/result.txt": "agent wrote this",
	}
	dirs := SourceDirs{
		Images:    writeTree(t, map[string]string{"i.png": bodies["images/i.png"]}),
		Dumps:     writeTree(t, map[string]string{"d.jsonl.zst": bodies["dumps/d.jsonl.zst"]}),
		Temp:      writeTree(t, map[string]string{"scratch.bin": bodies["temp/scratch.bin"], "nested/a.txt": bodies["temp/nested/a.txt"]}),
		Plans:     writeTree(t, map[string]string{"plan-1.json": bodies["plans/plan-1.json"]}),
		Logs:      writeTree(t, map[string]string{"session_s.log.zst": bodies["logs/session_s.log.zst"]}),
		Workspace: writeTree(t, map[string]string{"out/result.txt": bodies["workspace/out/result.txt"]}),
	}

	buf, warnings := writeArchiveToBuffer(t, fullSnapshot(t), dirs)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	a, _ := openSnapshot(t, buf)
	if len(a.Warnings()) != 0 {
		t.Fatalf("new subtree entries must be known, got warnings: %v", a.Warnings())
	}

	m := a.Manifest()
	if m.SchemaMinor != SchemaMinor {
		t.Fatalf("manifest schema_minor = %d, want %d", m.SchemaMinor, SchemaMinor)
	}
	if m.Counts["temp_files"] != 2 || m.Counts["plans_files"] != 1 || m.Counts["logs_files"] != 1 || m.Counts["workspace_files"] != 1 {
		t.Fatalf("subtree counts mismatch: %+v", m.Counts)
	}

	// Restore into fresh destinations under one containment root and compare
	// byte-for-byte: mirrored payloads are raw bytes, never re-encoded.
	root := t.TempDir()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	dst := func(sub string) string { return filepath.Join(root, "s", sub) }
	restored, renamedFiles, warnings, err := a.RestoreFiles(root, map[string]string{
		ImagesDirName:    dst(ImagesDirName),
		DumpsDirName:     dst(DumpsDirName),
		TempDirName:      dst(TempDirName),
		PlansDirName:     dst(PlansDirName),
		LogsDirName:      dst(LogsDirName),
		WorkspaceDirName: dst(WorkspaceDirName),
	})
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected restore warnings: %v", warnings)
	}
	if len(renamedFiles) != 0 {
		t.Fatalf("unexpected restore renames: %v", renamedFiles)
	}
	if restored != len(bodies) {
		t.Fatalf("restored %d entries, want %d", restored, len(bodies))
	}
	for name, want := range bodies {
		prefix, rel, _ := strings.Cut(name, "/")
		got, err := os.ReadFile(filepath.Join(dst(prefix), filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read restored %s: %v", name, err)
		}
		if string(got) != want {
			t.Fatalf("restored %s is not byte-identical: %q want %q", name, got, want)
		}
	}
}

// writeBareArchive builds a minimal archive carrying just a manifest and
// session.json with the given manifest JSON — the open-time version-gate
// tests' fixture.
func writeBareArchive(t *testing.T, manifest string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeFile := func(name, body string) {
		t.Helper()
		f, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeFile(ManifestFileName, manifest)
	writeFile(SessionFileName, `{"name":"S","created_at":"2026-01-01T00:00:00Z"}`)
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestOpenAcceptsLegacyManifestWithoutMinor(t *testing.T) {
	data := writeBareArchive(t, `{"schema_version":1,"counts":{}}`)
	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	if m := a.Manifest(); m.SchemaMinor != 0 {
		t.Fatalf("legacy manifest minor = %d, want 0", m.SchemaMinor)
	}
	for _, w := range a.Warnings() {
		if strings.Contains(w, "newer than this build") {
			t.Fatalf("legacy archive must not warn about the schema minor: %v", a.Warnings())
		}
	}
}

func TestOpenWarnsOnNewerMinor(t *testing.T) {
	data := writeBareArchive(t, `{"schema_version":1,"schema_minor":2,"counts":{}}`)
	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	found := false
	for _, w := range a.Warnings() {
		if strings.Contains(w, "minor 2") {
			found = true
		}
	}
	if !found {
		t.Fatalf("newer-minor warning missing: %v", a.Warnings())
	}
}

// patchCentralDirSize rewrites one entry's declared uncompressed size in the
// central directory (uint32 at offset 24 of the PK\x01\x02 record). The
// archives under test sit far below the zip64 threshold, so the 32-bit field
// is the one the reader surfaces as UncompressedSize64.
func patchCentralDirSize(t *testing.T, data []byte, name string, size uint32) []byte {
	t.Helper()
	out := append([]byte(nil), data...)
	sig := []byte{0x50, 0x4b, 0x01, 0x02}
	for i := 0; i+46 <= len(out); {
		if !bytes.Equal(out[i:i+4], sig) {
			i++
			continue
		}
		nameLen := int(binary.LittleEndian.Uint16(out[i+28 : i+30]))
		extraLen := int(binary.LittleEndian.Uint16(out[i+30 : i+32]))
		commentLen := int(binary.LittleEndian.Uint16(out[i+32 : i+34]))
		if i+46+nameLen <= len(out) && string(out[i+46:i+46+nameLen]) == name {
			binary.LittleEndian.PutUint32(out[i+24:i+28], size)
			return out
		}
		i += 46 + nameLen + extraLen + commentLen
	}
	t.Fatalf("central directory entry %q not found", name)
	return nil
}

// writeLyingTargetArchive builds a two-entry archive (manifest + a
// session.json whose bulk hides in a field the row shape ignores) for the
// read-side cap tests. It is written through a Seeker-backed zip writer so
// the local headers are patched in place and NO data descriptors are
// emitted — with a descriptor, archive/zip cross-checks the declared size
// itself, which would mask the guard under test (production archives are
// written to files exactly this way).
func writeLyingTargetArchive(t *testing.T, noteBytes int) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create archive file: %v", err)
	}
	zw := zip.NewWriter(f)
	writeEntry := func(name, body string) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeEntry(ManifestFileName, `{"schema_version":1,"counts":{}}`)
	writeEntry(SessionFileName, fmt.Sprintf(`{"name":"S","created_at":"2026-01-01T00:00:00Z","note":%q}`, strings.Repeat("x", noteBytes)))
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close archive file: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read archive file: %v", err)
	}
	return data
}

// TestSnapshotRejectsDeclaredSizeLie pins the crafted-archive refusal: an
// archive whose central directory declares a tiny entry size passes the
// open-time declared-sum precheck, and Snapshot must refuse the entry whose
// stream disagrees. The first line of defense is archive/zip's own
// mid-read/EOF cross-check (its ErrFormat surfaces through our read-entry
// wrap); readEntry's explicit declared-vs-actual check keeps the same
// invariant on our boundary — the test asserts the property, not which
// layer fires.
func TestSnapshotRejectsDeclaredSizeLie(t *testing.T) {
	data := patchCentralDirSize(t, writeLyingTargetArchive(t, 4096), SessionFileName, 64)
	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenArchive (declared sums under the caps): %v", err)
	}
	_, snapErr := a.Snapshot()
	if snapErr == nil {
		t.Fatal("expected the declared-size lie to fail Snapshot")
	}
	if !strings.Contains(snapErr.Error(), SessionFileName) {
		t.Fatalf("error should name the lying entry: %v", snapErr)
	}
}

// TestSnapshotEnforcesTotalCapOnActualBytes pins the accumulated-bytes guard:
// with honestly declared sizes (the open-time precheck passes), decompressing
// past the total cap must still fail the read.
func TestSnapshotEnforcesTotalCapOnActualBytes(t *testing.T) {
	data := writeLyingTargetArchive(t, 2048)

	old := maxTotalUncompressed
	maxTotalUncompressed = 512
	t.Cleanup(func() { maxTotalUncompressed = old })

	a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("OpenArchive (declared sums under the cap): %v", err)
	}
	_, snapErr := a.Snapshot()
	if snapErr == nil {
		t.Fatal("expected the total cap to fire on decompressed bytes")
	}
	if !strings.Contains(snapErr.Error(), "total cap") {
		t.Fatalf("error should name the total cap: %v", snapErr)
	}
}

// TestStreamingTablePassEnforcesCaps pins the streaming table readers' own
// guards, beyond what Snapshot's corrupt-table and session.json cap tests
// already cover: a JSONL entry decompressing past the shrunk total cap must
// fail its pass naming the total cap, and a streamed entry whose declared
// size lies must be refused — by the streamed declared-vs-actual check or
// archive/zip's own mid-read cross-check (the test asserts the property, not
// which layer fires). These caps are what keep a table entry's decompressed
// bytes flowing through a bounded stream instead of ever materializing.
func TestStreamingTablePassEnforcesCaps(t *testing.T) {
	writeJSONLArchive := func(t *testing.T, rows int) []byte {
		t.Helper()
		// Written through a Seeker-backed zip writer so the local headers
		// are patched in place and NO data descriptors are emitted — with a
		// descriptor, archive/zip cross-checks the declared size itself,
		// which would mask the guard under test (production archives are
		// written to files exactly this way).
		path := filepath.Join(t.TempDir(), "a.zip")
		f, err := os.Create(path)
		if err != nil {
			t.Fatalf("create archive file: %v", err)
		}
		zw := zip.NewWriter(f)
		writeEntry := func(name, body string) {
			t.Helper()
			w, err := zw.Create(name)
			if err != nil {
				t.Fatalf("create %s: %v", name, err)
			}
			if _, err := w.Write([]byte(body)); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		writeEntry(ManifestFileName, `{"schema_version":1,"counts":{}}`)
		writeEntry(SessionFileName, `{"name":"S","created_at":"2026-01-01T00:00:00Z"}`)
		lines := make([]string, 0, rows)
		for i := range rows {
			line, err := json.Marshal(MessageRow{
				SourceID: int64(i + 1), Role: "user",
				Content: strings.Repeat("x", 512), Metadata: json.RawMessage(`{}`),
				CreatedAt: "2026-01-01T00:00:00Z",
			})
			if err != nil {
				t.Fatalf("marshal row: %v", err)
			}
			lines = append(lines, string(line))
		}
		writeEntry(MessagesFileName, strings.Join(lines, "\n")+"\n")
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close archive file: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read archive file: %v", err)
		}
		return data
	}

	t.Run("total cap on streamed table bytes", func(t *testing.T) {
		data := writeJSONLArchive(t, 64) // decompresses far past the shrunk cap
		old := maxTotalUncompressed
		maxTotalUncompressed = 4096
		t.Cleanup(func() { maxTotalUncompressed = old })

		a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatalf("OpenArchive (declared sums under the cap): %v", err)
		}
		err = a.EachMessage(func(MessageRow, int) error { return nil })
		if err == nil {
			t.Fatal("expected the total cap to fire on the streamed table bytes")
		}
		if !strings.Contains(err.Error(), "total cap") {
			t.Fatalf("error should name the total cap: %v", err)
		}
	})

	t.Run("declared size lie on a streamed table", func(t *testing.T) {
		data := writeJSONLArchive(t, 8)
		data = patchCentralDirSize(t, data, MessagesFileName, 16)
		a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatalf("OpenArchive (declared sums under the caps): %v", err)
		}
		err = a.EachMessage(func(MessageRow, int) error { return nil })
		if err == nil {
			t.Fatal("expected the declared-size lie to fail the streaming pass")
		}
		if !strings.Contains(err.Error(), MessagesFileName) {
			t.Fatalf("error should name the lying entry: %v", err)
		}
	})
}

// TestWriteArchiveLeavesCallerManifestUntouched pins the read-only-input
// contract: the write-side manifest fields land on a local copy, and the
// written archive still carries them.
func TestWriteArchiveLeavesCallerManifestUntouched(t *testing.T) {
	snap := fullSnapshot(t)
	images := writeTree(t, map[string]string{"a.png": "P"})
	buf, _ := writeArchiveToBuffer(t, snap, SourceDirs{Images: images})

	if snap.Manifest.SchemaVersion != 0 || snap.Manifest.SchemaMinor != 0 ||
		snap.Manifest.ExportedAt != "" || snap.Manifest.Counts != nil {
		t.Fatalf("WriteArchive mutated the caller's manifest: %+v", snap.Manifest)
	}

	a, _ := openSnapshot(t, buf)
	if a.Manifest().SchemaVersion != SchemaVersion || a.Manifest().SchemaMinor != SchemaMinor ||
		a.Manifest().ExportedAt == "" || a.Manifest().Counts["messages"] != 2 {
		t.Fatalf("written manifest incomplete: %+v", a.Manifest())
	}
}

// writeRawArchive builds an archive from ordered name/body pairs — the raw
// shape the refusal-class tests need (a map cannot carry duplicate names).
func writeRawArchive(t *testing.T, entries [][2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		f, err := zw.Create(e[0])
		if err != nil {
			t.Fatalf("create entry %q: %v", e[0], err)
		}
		if _, err := f.Write([]byte(e[1])); err != nil {
			t.Fatalf("write entry %q: %v", e[0], err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

// TestOpenRefusalTableCases pins the archive-level refusal classes the main
// flow never triggers: duplicate entry names, the entry-count cap, the
// manifest-size cap — and the drive-letter name that stays legal but is
// never restored (unknown entry).
func TestOpenRefusalTableCases(t *testing.T) {
	t.Run("duplicate entry name", func(t *testing.T) {
		data := writeRawArchive(t, [][2]string{
			{ManifestFileName, `{"schema_version":1,"counts":{}}`},
			{MessagesFileName, "{\"role\":\"user\"}\n"},
			{MessagesFileName, "{\"role\":\"user\"}\n"},
		})
		_, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
		if err == nil {
			t.Fatal("expected the duplicate-entry refusal")
		}
		if !strings.Contains(err.Error(), "duplicate entry") {
			t.Fatalf("error should name the duplicate: %v", err)
		}
	})

	t.Run("entry count cap", func(t *testing.T) {
		old := maxEntries
		maxEntries = 2
		t.Cleanup(func() { maxEntries = old })
		data := writeRawArchive(t, [][2]string{
			{ManifestFileName, `{"schema_version":1,"counts":{}}`},
			{SessionFileName, `{"name":"S"}`},
			{MessagesFileName, "{\"role\":\"user\"}\n"},
		})
		_, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
		if err == nil {
			t.Fatal("expected the entry-count refusal")
		}
		if !strings.Contains(err.Error(), "over the 2 cap") {
			t.Fatalf("error should name the cap: %v", err)
		}
	})

	t.Run("manifest size cap", func(t *testing.T) {
		old := maxManifestBytes
		maxManifestBytes = 8
		t.Cleanup(func() { maxManifestBytes = old })
		data := writeRawArchive(t, [][2]string{
			{ManifestFileName, `{"schema_version":1,"counts":{}}`},
		})
		_, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
		if err == nil {
			t.Fatal("expected the manifest-size refusal")
		}
		if !errors.Is(err, ErrMalformedManifest) || !strings.Contains(err.Error(), "byte limit") {
			t.Fatalf("error should be the manifest cap breach: %v", err)
		}
	})

	t.Run("drive letter entry stays contained", func(t *testing.T) {
		data := writeRawArchive(t, [][2]string{
			{ManifestFileName, `{"schema_version":1,"counts":{}}`},
			{SessionFileName, `{"name":"S","created_at":"2026-01-01T00:00:00Z"}`},
			{"C:/evil.txt", "x"},
		})
		a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatalf("drive-letter name must not refuse the archive: %v", err)
		}
		warned := false
		for _, w := range a.Warnings() {
			if strings.Contains(w, "C:/evil.txt") {
				warned = true
			}
		}
		if !warned {
			t.Fatalf("drive-letter entry must warn as unknown: %v", a.Warnings())
		}
		root := t.TempDir()
		restored, _, _, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: filepath.Join(root, WorkspaceDirName)})
		if err != nil {
			t.Fatalf("RestoreFiles: %v", err)
		}
		if restored != 0 {
			t.Fatalf("drive-letter entry must not restore anywhere, restored %d", restored)
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatalf("read root: %v", err)
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), ":") {
				t.Fatalf("drive-letter component leaked to disk: %s", e.Name())
			}
		}
	})
}

// TestJSONDocCapOnActualBytes pins the buffered single-document cap: a
// session.json or review.json entry over maxJSONDocBytes refuses at parse —
// a row-shaped document is never legitimately near the per-entry cap, and
// the read-then-unmarshal double buffer must not inflate one import's RSS.
func TestJSONDocCapOnActualBytes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry string
	}{
		{"session.json over cap", SessionFileName},
		{"review.json over cap", ReviewFileName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := maxJSONDocBytes
			maxJSONDocBytes = 16
			t.Cleanup(func() { maxJSONDocBytes = old })
			entries := [][2]string{{ManifestFileName, `{"schema_version":1,"counts":{}}`}}
			if tc.entry != SessionFileName {
				entries = append(entries, [2]string{SessionFileName, `{"name":"S","created_at":"2026-01-01T00:00:00Z"}`})
			}
			entries = append(entries, [2]string{tc.entry, `{"name":"` + strings.Repeat("x", 64) + `"}`})
			data := writeRawArchive(t, entries)
			a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatalf("OpenArchive: %v", err)
			}
			_, err = a.Snapshot()
			if err == nil {
				t.Fatalf("expected the %s cap refusal", tc.entry)
			}
			if !strings.Contains(err.Error(), "exceeds the 16 byte limit") {
				t.Fatalf("error should name the cap breach: %v", err)
			}
		})
	}
}

// TestWindowsReservedDeviceNamesRenamedOnRestore pins the reserved-device-
// name half of the platform class: under Windows name rules every entry
// dispatches to the sanitizer (its rule set covers classes the platform
// check does not), so workspace/NUL.txt restores as _NUL.txt with a rename
// report, a plain name restores verbatim with no report entry, and a
// component with no writable form is the one warn-and-skip left. Without
// the rules (POSIX) the same names import as ordinary files.
func TestWindowsReservedDeviceNamesRenamedOnRestore(t *testing.T) {
	writeArchive := func(t *testing.T) []byte {
		return writeRawArchive(t, [][2]string{
			{ManifestFileName, `{"schema_version":1,"counts":{}}`},
			{SessionFileName, `{"name":"S","created_at":"2026-01-01T00:00:00Z"}`},
			{"workspace/NUL.txt", "payload"},
			{"workspace/com1.cfg", "payload"},
			{"workspace/plain.txt", "plain-body"},
			{"workspace/...", "dots"},
		})
	}

	t.Run("windows rules rename on restore", func(t *testing.T) {
		patchWindowsNameRules(t, true)
		data := writeArchive(t)

		a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatalf("reserved names must not refuse the archive: %v", err)
		}
		for _, name := range []string{"workspace/NUL.txt", "workspace/com1.cfg"} {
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
		restored, renamed, warnings, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: filepath.Join(root, WorkspaceDirName)})
		if err != nil {
			t.Fatalf("RestoreFiles: %v", err)
		}
		if restored != 3 {
			t.Fatalf("restored %d entries, want 3 (two renamed, one plain)", restored)
		}
		if len(warnings) != 1 || !strings.Contains(warnings[0], "workspace/...") || !strings.Contains(warnings[0], "no writable form") {
			t.Fatalf("restore warnings = %v, want the unsalvageable dots-only component warned", warnings)
		}
		want := map[string]string{
			"workspace/NUL.txt":  "workspace/_NUL.txt",
			"workspace/com1.cfg": "workspace/_com1.cfg",
		}
		if len(renamed) != len(want) {
			t.Fatalf("rename report = %v, want the two device names only (the plain name is no rename)", renamed)
		}
		for _, r := range renamed {
			restoredName, ok := want[r.Original]
			if !ok {
				t.Fatalf("unexpected rename report entry: %+v", r)
			}
			if r.Restored != restoredName || !strings.Contains(r.Reason, "Windows reserved device name") {
				t.Fatalf("rename %q → %q (%q), want %q with the device reason", r.Original, r.Restored, r.Reason, restoredName)
			}
		}
		// The device-named files restore as real files (not devices) with
		// their bytes, and the plain name lands verbatim.
		for file, wantBody := range map[string]string{
			"_NUL.txt":  "payload",
			"_com1.cfg": "payload",
			"plain.txt": "plain-body",
		} {
			body, err := os.ReadFile(filepath.Join(root, WorkspaceDirName, file))
			if err != nil || string(body) != wantBody {
				t.Fatalf("file %s = %q / %v, want %q", file, body, err, wantBody)
			}
		}
	})

	t.Run("posix rules import verbatim", func(t *testing.T) {
		patchWindowsNameRules(t, false)
		data := writeArchive(t)

		a, err := OpenArchive(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatalf("OpenArchive: %v", err)
		}
		for _, w := range a.Warnings() {
			if strings.Contains(w, "cannot write") {
				t.Fatalf("POSIX rules must not warn about device names: %v", a.Warnings())
			}
		}
		if runtime.GOOS == "windows" {
			// The patched rule lies about this platform: a real Windows
			// write of NUL.txt targets the device, so the restore half of
			// this subtest is POSIX-only by construction.
			t.Skip("restore assertions are POSIX-only; the patched rule does not change the host")
		}
		root := t.TempDir()
		restored, renamed, warnings, err := a.RestoreFiles(root, map[string]string{WorkspaceDirName: filepath.Join(root, WorkspaceDirName)})
		if err != nil {
			t.Fatalf("RestoreFiles: %v", err)
		}
		if restored != 4 || len(warnings) != 0 || len(renamed) != 0 {
			t.Fatalf("restored %d with warnings %v and renames %v, want 4 clean", restored, warnings, renamed)
		}
		body, err := os.ReadFile(filepath.Join(root, WorkspaceDirName, "NUL.txt"))
		if err != nil || string(body) != "payload" {
			t.Fatalf("NUL.txt must restore byte-for-byte on POSIX: %q / %v", body, err)
		}
	})
}
