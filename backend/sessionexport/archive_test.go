package sessionexport

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fullOptions turns every optional part on.
func fullOptions() Options {
	return Options{
		IncludeImages:      true,
		IncludeTerminal:    true,
		IncludeBookmarks:   true,
		IncludeSuggestions: true,
		IncludeDumps:       true,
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

func writeArchiveToBuffer(t *testing.T, snap *Snapshot, imagesDir, dumpsDir string) (buf *bytes.Buffer, warnings []string) {
	t.Helper()
	var out bytes.Buffer
	written, warnings, err := WriteArchive(&out, snap, imagesDir, dumpsDir)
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

	buf, warnings := writeArchiveToBuffer(t, snap, images, dumps)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}

	a, got := openSnapshot(t, buf)

	m := a.Manifest()
	if m.SchemaVersion != SchemaVersion || m.SourceProject.Name != "Proj" || m.Session.Name != "S" {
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
	snap.Manifest.Options = Options{IncludeImages: false, IncludeTerminal: false, IncludeBookmarks: false, IncludeSuggestions: false, IncludeDumps: false}
	snap.Review = nil

	buf, warnings := writeArchiveToBuffer(t, snap, t.TempDir(), t.TempDir())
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
		if strings.HasPrefix(f.Name, ImagesDirName+"/") || strings.HasPrefix(f.Name, DumpsDirName+"/") {
			t.Fatalf("opted-out subtree present: %s", f.Name)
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
		"images/..\\evil.txt",
		"images/C:/evil.txt",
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

func TestRestoreFilesWritesSubtrees(t *testing.T) {
	images := writeTree(t, map[string]string{"tool-a.png": "PNGA", "sub/b.jpg": "JPGB"})
	dumps := writeTree(t, map[string]string{"session_s_llm_dump.jsonl.zst": "ZSTD"})
	buf, _ := writeArchiveToBuffer(t, fullSnapshot(t), images, dumps)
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

	restored, warnings, err := a.RestoreFiles(root, dstImg, dstDumps)
	if err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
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
	warnings, err := mirrorTree(dir, func(rel string, data []byte) error {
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
	ok := []string{"manifest.json", "images/a.png", "dumps/steps/s.jsonl.zst"}
	for _, name := range ok {
		if _, err := validateEntryName(name); err != nil {
			t.Errorf("validateEntryName(%q) = %v, want nil", name, err)
		}
	}
	bad := []string{"", "a\\b", "a:b", "/a", "a/./b", "a/../b", "..", "a/", strings.Repeat("x", 3) + "\x00"}
	for _, name := range bad {
		if _, err := validateEntryName(name); err == nil {
			t.Errorf("validateEntryName(%q) = nil, want error", name)
		}
	}
}
