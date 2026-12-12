package backend

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core/workspace"
)

// canonicalTempDir resolves the 8.3 short form Windows hands out for the
// per-run temp directory (C:\Users\RUNNER~1\...): with two spellings of the
// same directory in play, IsWithinPath's raw-vs-EvalSymlinks prefix
// resolution rejects admitted paths. On error the raw path is kept — the
// tests then exercise the same spelling they did before.
func canonicalTempDir(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		return resolved
	}
	return base
}

// --- resolveWorkspacePath tests ---

func TestResolveWorkspacePath_NoActiveProject(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	_, _, err := f.resolveWorkspacePath("/some/path")
	if err == nil {
		t.Fatal("expected error when no active project")
	}
}

func TestResolveWorkspacePath_PathOutsideWorkspace(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	_, _, err := f.resolveWorkspacePath("/etc/passwd")
	if err == nil {
		t.Fatal("expected error for path outside workspace")
	}
}

func TestResolveWorkspacePath_ValidPath(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	filePath := filepath.Join(tmpDir, "test.txt")
	absPath, absRoot, err := f.resolveWorkspacePath(filePath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if absRoot != tmpDir {
		t.Errorf("expected root %q, got %q", tmpDir, absRoot)
	}
	if absPath != filePath {
		t.Errorf("expected path %q, got %q", filePath, absPath)
	}
}

func TestResolveWorkspacePath_WorkspaceRootItself(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	absPath, absRoot, err := f.resolveWorkspacePath(tmpDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if absRoot != tmpDir {
		t.Errorf("expected root %q, got %q", tmpDir, absRoot)
	}
	if absPath != tmpDir {
		t.Errorf("expected path %q, got %q", tmpDir, absPath)
	}
}

// --- stripLineAnchor tests ---

func TestStripLineAnchor(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"L range with L suffix", "/abs/path/x.go#L20-L36", "/abs/path/x.go"},
		{"L range bare end", "/abs/path/x.go#L5-10", "/abs/path/x.go"},
		{"L range both L", "/abs/path/x.go#L5-L10", "/abs/path/x.go"},
		{"single L anchor", "/abs/path/x.go#L42", "/abs/path/x.go"},
		{"bare single anchor", "/abs/path/x.go#42", "/abs/path/x.go"},
		{"no anchor left intact", "/abs/path/x.go", "/abs/path/x.go"},
		{"version fragment not stripped", "/abs/path/spec#v2.md", "/abs/path/spec#v2.md"},
		{"numeric-only fragment not stripped", "/abs/path/file#123.txt", "/abs/path/file#123.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stripLineAnchor(tt.input); got != tt.want {
				t.Errorf("stripLineAnchor(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// --- ReadFile tests ---

func TestReadFile_NoActiveProject(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	_, err := f.ReadFile("/some/path")
	if err == nil {
		t.Fatal("expected error when no active project")
	}
}

// TestReadFile_OutsideWorkspaceReadable verifies the relaxed read path: the
// viewer may surface any file path the agent cites (e.g. SDK files, system
// files referenced in chat), so an out-of-workspace file must be readable.
func TestReadFile_OutsideWorkspaceReadable(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// ReadFile is now path-agnostic: the viewer may surface any file path
	// surfaced by the agent (e.g. SDK files, system files referenced in
	// chat). Create a temp file OUTSIDE the workspace subdir and assert it
	// is readable.
	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "external.txt")
	wantContent := "external content\n"
	if err := os.WriteFile(outsidePath, []byte(wantContent), 0o644); err != nil {
		t.Fatalf("failed to write external file: %v", err)
	}

	got, err := f.ReadFile(outsidePath)
	if err != nil {
		t.Fatalf("expected out-of-workspace path to be readable, got error: %v", err)
	}
	if got != wantContent {
		t.Errorf("expected content %q, got %q", wantContent, got)
	}
}

// TestReadFile_LineAnchorStripped verifies that a trailing "#L<n>-L<m>" line
// anchor fragment is stripped before os.ReadFile, so a viewer-provided path
// to an existing file plus an anchor does not surface "no such file".
func TestReadFile_LineAnchorStripped(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	filePath := filepath.Join(tmpDir, "x.go")
	wantContent := "package x\n"
	if err := os.WriteFile(filePath, []byte(wantContent), 0o644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	got, err := f.ReadFile(filePath + "#L20-L36")
	if err != nil {
		t.Fatalf("expected anchored path to read %q, got error: %v", filePath, err)
	}
	if got != wantContent {
		t.Errorf("expected content %q, got %q", wantContent, got)
	}
}

func TestReadFile_Success(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Create a test file
	testContent := "hello world\nline 2\n"
	filePath := filepath.Join(tmpDir, "test.txt")
	if err := os.WriteFile(filePath, []byte(testContent), 0o644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	content, err := f.ReadFile(filePath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if content != testContent {
		t.Errorf("expected content %q, got %q", testContent, content)
	}
}

func TestReadFile_FileNotFound(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	filePath := filepath.Join(tmpDir, "nonexistent.txt")
	_, err := f.ReadFile(filePath)
	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
}

// TestStatPath_Missing pins the probe's negative: an absent path is a clean
// Exists=false with no error, unlike ReadFile which surfaces a stat error.
func TestStatPath_Missing(t *testing.T) {
	f := &FrontendAPI{activeProjectPath: t.TempDir()}
	f.seedPublished.Store(true)

	stat, err := f.StatPath(filepath.Join(t.TempDir(), "nonexistent.txt"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stat.Exists {
		t.Error("expected Exists=false for a missing path")
	}
	if stat.IsDir {
		t.Error("expected IsDir=false for a missing path")
	}
}

func TestStatPath_RegularFile(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	filePath := filepath.Join(tmpDir, "a.md")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	stat, err := f.StatPath(filePath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !stat.Exists || stat.IsDir {
		t.Errorf("expected {Exists:true IsDir:false}, got %+v", stat)
	}
}

func TestStatPath_Directory(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	dirPath := filepath.Join(tmpDir, "sub")
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatalf("failed to mkdir: %v", err)
	}

	stat, err := f.StatPath(dirPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !stat.Exists || !stat.IsDir {
		t.Errorf("expected {Exists:true IsDir:true}, got %+v", stat)
	}
}

// TestStatPath_TooLargeStillExists is the probe contract's core: a file
// beyond the viewer's read cap must report Exists=true, so link resolution
// keeps the document-relative candidate and the viewer surfaces the "file
// too large" error — instead of the probe mistaking it for missing and
// silently opening a same-named workspace file.
func TestStatPath_TooLargeStillExists(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	bigPath := filepath.Join(tmpDir, "big.bin")
	if err := os.WriteFile(bigPath, nil, 0o644); err != nil {
		t.Fatalf("failed to create file: %v", err)
	}
	if err := os.Truncate(bigPath, maxViewerFileSize+1); err != nil {
		t.Fatalf("failed to create oversized file: %v", err)
	}

	if _, err := f.ReadFile(bigPath); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("precondition: ReadFile must refuse the oversized file, got %v", err)
	}
	stat, err := f.StatPath(bigPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !stat.Exists {
		t.Error("expected Exists=true for an oversized (but present) file")
	}
}

// TestStatPath_DanglingSymlink pins the symlink follow: a dangling symlink
// reports Exists=false, matching what the eventual ReadFile would see.
func TestStatPath_DanglingSymlink(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	linkPath := filepath.Join(tmpDir, "dangling")
	if err := os.Symlink(filepath.Join(tmpDir, "gone.txt"), linkPath); err != nil {
		t.Skipf("symlinks unsupported on this filesystem: %v", err)
	}

	stat, err := f.StatPath(linkPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stat.Exists {
		t.Error("expected Exists=false for a dangling symlink")
	}
}

func TestStatPath_LineAnchorStripped(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	filePath := filepath.Join(tmpDir, "a.md")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	stat, err := f.StatPath(filePath + "#L4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !stat.Exists {
		t.Errorf("expected the line anchor to be stripped before stat, got Exists=false for %q", filePath+"#L4")
	}
}

func TestReadFile_NestedPath(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Create nested directory and file
	nestedDir := filepath.Join(tmpDir, "sub", "dir")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("failed to create nested dir: %v", err)
	}
	testContent := "nested content"
	filePath := filepath.Join(nestedDir, "nested.txt")
	if err := os.WriteFile(filePath, []byte(testContent), 0o644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	content, err := f.ReadFile(filePath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if content != testContent {
		t.Errorf("expected content %q, got %q", testContent, content)
	}
}

// --- ReadImageAsDataURL / ReadFileAsDataURL tests ---

// TestReadImageAsDataURL_OutsideWorkspaceReadable verifies the relaxed
// (non-contained) contract of the image viewer's read path: an image the agent
// surfaced anywhere on disk must render, mirroring ReadFile for text.
func TestReadImageAsDataURL_OutsideWorkspaceReadable(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Small PNG signature bytes — content is opaque to the RPC.
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "plot.png")
	if err := os.WriteFile(outsidePath, png, 0o644); err != nil {
		t.Fatalf("failed to write image: %v", err)
	}

	got, err := f.ReadImageAsDataURL(outsidePath)
	if err != nil {
		t.Fatalf("expected out-of-workspace image to be readable, got error: %v", err)
	}
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestReadImageAsDataURL_FileNotFound(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	if _, err := f.ReadImageAsDataURL(filepath.Join(tmpDir, "missing.png")); err == nil {
		t.Fatal("expected error for nonexistent image")
	}
}

// TestReadImageAsDataURL_LineAnchorStripped mirrors ReadFile: a trailing
// "#L<n>" anchor from the viewer is stripped before the read.
func TestReadImageAsDataURL_LineAnchorStripped(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	png := []byte{0x89, 'P', 'N', 'G'}
	p := filepath.Join(tmpDir, "pic.png")
	if err := os.WriteFile(p, png, 0o644); err != nil {
		t.Fatalf("failed to write image: %v", err)
	}

	if _, err := f.ReadImageAsDataURL(p + "#L3"); err != nil {
		t.Fatalf("expected anchored path to read %q, got error: %v", p, err)
	}
}

// TestReadFileAsDataURL_RetainsContainment guards the security boundary: the
// markdown auto-render path must stay workspace-contained and reject an
// out-of-workspace file, unlike ReadImageAsDataURL.
func TestReadFileAsDataURL_RetainsContainment(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "secret.png")
	if err := os.WriteFile(outsidePath, []byte("x"), 0o644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	if _, err := f.ReadFileAsDataURL(outsidePath); err == nil {
		t.Fatal("expected containment error for out-of-workspace path")
	}
}

// TestReadFileAsDataURL_Contained verifies the happy path still encodes a
// contained file with an image MIME.
func TestReadFileAsDataURL_Contained(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	svg := []byte("<svg/>")
	p := filepath.Join(tmpDir, "pic.svg")
	if err := os.WriteFile(p, svg, 0o644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	got, err := f.ReadFileAsDataURL(p)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(svg)
	if got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

func TestReadFileAsDataURL_TooLarge(t *testing.T) {
	tmpDir := t.TempDir()
	p := filepath.Join(tmpDir, "big.bin")
	if err := os.WriteFile(p, make([]byte, 16), 0o644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	if _, err := readFileAsDataURL(p, "application/octet-stream", 8); err == nil {
		t.Fatal("expected size-guard error for oversized file")
	}
}

// TestMimeByExtension_ImageFormats pins the deterministic image MIME mapping so
// a host with a sparse mime.types registry still produces a paintable data URL.
func TestMimeByExtension_ImageFormats(t *testing.T) {
	cases := map[string]string{
		"a.png":  "image/png",
		"a.PNG":  "image/png",
		"a.jpg":  "image/jpeg",
		"a.jpeg": "image/jpeg",
		"a.gif":  "image/gif",
		"a.webp": "image/webp",
		"a.bmp":  "image/bmp",
		"a.ico":  "image/x-icon",
		"a.svg":  "image/svg+xml",
		"a.avif": "image/avif",
	}
	for path, want := range cases {
		if got := mimeByExtension(path); got != want {
			t.Errorf("mimeByExtension(%q) = %q, want %q", path, got, want)
		}
	}
	if got := mimeByExtension("a.unknownext"); got != "application/octet-stream" {
		t.Errorf("unknown extension: got %q, want application/octet-stream", got)
	}
}

// --- ReadDocumentAsDataURL tests ---

// TestReadDocumentAsDataURL_MimePinning drives every extension in
// documentMimeByExt through the RPC and asserts the EXACT data URL: the
// MIME is pinned, never a host-registry lookup and never
// application/octet-stream — a sparse mime.types host must not make the
// document viewer refuse to render. The uppercase case pins the gate's
// case-insensitivity.
func TestReadDocumentAsDataURL_MimePinning(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	payload := []byte("%PDF-1.7 fake document bytes") // opaque to the RPC
	for ext, wantMime := range documentMimeByExt {
		p := filepath.Join(tmpDir, "doc"+ext)
		if err := os.WriteFile(p, payload, 0o644); err != nil {
			t.Fatalf("write %s: %v", ext, err)
		}
		got, err := f.ReadDocumentAsDataURL(p)
		if err != nil {
			t.Fatalf("ReadDocumentAsDataURL(%q): %v", p, err)
		}
		want := "data:" + wantMime + ";base64," + base64.StdEncoding.EncodeToString(payload)
		if got != want {
			t.Errorf("ReadDocumentAsDataURL(%q) = %q, want %q", p, got, want)
		}
	}

	upper := filepath.Join(tmpDir, "Report.PDF")
	if err := os.WriteFile(upper, payload, 0o644); err != nil {
		t.Fatalf("write uppercase doc: %v", err)
	}
	got, err := f.ReadDocumentAsDataURL(upper)
	if err != nil {
		t.Fatalf("ReadDocumentAsDataURL(%q): %v", upper, err)
	}
	want := "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(payload)
	if got != want {
		t.Errorf("uppercase extension: got %q, want %q", got, want)
	}
}

// TestReadDocumentAsDataURL_ExtensionGate pins the fail-closed gate: a
// non-document extension — including an image the image-RPC would happily
// encode — yields an actionable error naming the supported set, never a
// generic binary data-URL path.
func TestReadDocumentAsDataURL_ExtensionGate(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	for _, name := range []string{"notes.txt", "plot.png", "archive.zip", "noext"} {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		_, err := f.ReadDocumentAsDataURL(p)
		if err == nil {
			t.Fatalf("ReadDocumentAsDataURL(%q): expected an unsupported-extension error, got none", p)
		}
		if !strings.Contains(err.Error(), "unsupported document type") || !strings.Contains(err.Error(), ".pdf") {
			t.Errorf("ReadDocumentAsDataURL(%q): error must name the gate and the supported extensions, got %q", p, err)
		}
	}
}

// TestReadDocumentAsDataURL_OutsideWorkspaceReadable mirrors the image RPC's
// relaxed contract: a document the agent surfaced anywhere on disk must
// render, so an out-of-workspace document encodes instead of erroring.
func TestReadDocumentAsDataURL_OutsideWorkspaceReadable(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	payload := []byte("%PDF-1.7 outside")
	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "paper.pdf")
	if err := os.WriteFile(outsidePath, payload, 0o644); err != nil {
		t.Fatalf("failed to write document: %v", err)
	}

	got, err := f.ReadDocumentAsDataURL(outsidePath)
	if err != nil {
		t.Fatalf("expected out-of-workspace document to be readable, got error: %v", err)
	}
	want := "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(payload)
	if got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

// TestReadDocumentAsDataURL_LineAnchorStripped mirrors ReadFile: a trailing
// "#L<n>" anchor from the viewer is stripped before the extension gate, so
// an anchored spelling of a document resolves and classifies by its real
// extension.
func TestReadDocumentAsDataURL_LineAnchorStripped(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	payload := []byte("%PDF-1.7")
	p := filepath.Join(tmpDir, "paper.pdf")
	if err := os.WriteFile(p, payload, 0o644); err != nil {
		t.Fatalf("failed to write document: %v", err)
	}

	got, err := f.ReadDocumentAsDataURL(p + "#L3")
	if err != nil {
		t.Fatalf("expected anchored path to read %q, got error: %v", p, err)
	}
	want := "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(payload)
	if got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

// TestReadDocumentAsDataURL_RejectsAboveCap pins the 64 MiB cap: the stat
// rejects the oversized document before any read (the sparse truncate keeps
// the test allocation-free), and the error carries the actionable
// open-in-external-editor hint. The boundary itself (a file of exactly the
// cap reads) is pinned at small scale through the shared helper.
func TestReadDocumentAsDataURL_RejectsAboveCap(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)

	if maxDocumentDataURLSize != 64<<20 {
		t.Errorf("maxDocumentDataURLSize = %d, want the documented 64 MiB cap (%d)", maxDocumentDataURLSize, 64<<20)
	}

	big := filepath.Join(tmpDir, "big.pdf")
	if err := os.WriteFile(big, nil, 0o644); err != nil {
		t.Fatalf("failed to create file: %v", err)
	}
	if err := os.Truncate(big, maxDocumentDataURLSize+1); err != nil {
		t.Fatalf("failed to create oversized file: %v", err)
	}

	_, err := f.ReadDocumentAsDataURL(big)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected a file-too-large error, got %v", err)
	}
	if !strings.Contains(err.Error(), "external editor") {
		t.Errorf("expected the actionable open-externally hint, got %q", err)
	}

	// Boundary semantics at helper scale: a payload of exactly maxSize reads.
	exact := filepath.Join(tmpDir, "exact.pdf")
	payload := []byte("0123456789abcdef")
	if err := os.WriteFile(exact, payload, 0o644); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}
	got, err := readFileAsDataURL(exact, "application/pdf", int64(len(payload)))
	if err != nil {
		t.Fatalf("file of exactly the cap must read: %v", err)
	}
	want := "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(payload)
	if got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

// --- GetFileDiff tests ---

func TestGetFileDiff_NoActiveProject(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// No active project at all means projectPath is empty, so any path is
	// out-of-workspace → no git baseline. Consistent with the relaxed read
	// path, GetFileDiff returns ("", nil) rather than an error.
	diff, err := f.GetFileDiff("/some/path")
	if err != nil {
		t.Fatalf("expected no error with no active project, got: %v", err)
	}
	if diff != "" {
		t.Errorf("expected empty diff with no active project, got %q", diff)
	}
}

// TestGetFileDiff_OutsideWorkspaceNoBaseline verifies that out-of-workspace
// paths return ("", nil): there is no git baseline to diff against, so the
// frontend does not render a diff panel (and no error is surfaced).
func TestGetFileDiff_OutsideWorkspaceNoBaseline(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Out-of-workspace paths have no git baseline — GetFileDiff returns
	// ("", nil) instead of an error.
	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "external.txt")
	if err := os.WriteFile(outsidePath, []byte("external\n"), 0o644); err != nil {
		t.Fatalf("failed to write external file: %v", err)
	}

	diff, err := f.GetFileDiff(outsidePath)
	if err != nil {
		t.Fatalf("expected no error for out-of-workspace path, got: %v", err)
	}
	if diff != "" {
		t.Errorf("expected empty diff for out-of-workspace path, got %q", diff)
	}
}

func TestGetFileDiff_NotGitRepo(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Create a test file (no git repo)
	filePath := filepath.Join(tmpDir, "test.txt")
	if err := os.WriteFile(filePath, []byte("content"), 0o644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	// Non-git paths have no git baseline to diff against, so GetFileDiff
	// returns an empty string — no synthetic --no-index diff, no hunk-staging
	// panel in the file viewer.
	diff, err := f.GetFileDiff(filePath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if diff != "" {
		t.Errorf("expected empty diff for non-git path, got %q", diff)
	}
}

func TestGetFileDiff_UntrackedFileInGitRepo(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Initialize git repo
	gitInit(t, tmpDir)

	// Create an untracked file (not git add-ed)
	filePath := filepath.Join(tmpDir, "newfile.txt")
	if err := os.WriteFile(filePath, []byte("hello world\n"), 0o644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	diff, err := f.GetFileDiff(filePath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if diff == "" {
		t.Error("expected non-empty diff for untracked file")
	}
	if !strings.Contains(diff, "+++ b/newfile.txt") {
		t.Errorf("expected diff to contain +++ b/newfile.txt, got %q", diff)
	}
}

func TestGetFileDiff_TrackedFileNoChanges(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Initialize git repo
	gitInit(t, tmpDir)

	// Create and commit a file so it is tracked
	filePath := filepath.Join(tmpDir, "tracked.txt")
	if err := os.WriteFile(filePath, []byte("tracked content\n"), 0o644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	cmd := exec.CommandContext(context.Background(), "git", "add", "tracked.txt")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		t.Fatalf("git add failed: %v", err)
	}
	cmd = exec.CommandContext(context.Background(), "git", "commit", "-m", "initial")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		t.Fatalf("git commit failed: %v", err)
	}

	// No modifications — diff should be empty
	diff, err := f.GetFileDiff(filePath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if diff != "" {
		t.Errorf("expected empty diff for tracked file with no changes, got %q", diff)
	}
}

// --- isHidden tests ---

func TestIsHidden(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		expect bool
	}{
		{"normal file", "main.go", false},
		{"dotfile", ".gitignore", true},
		{"dot dir", ".vscode", true},
		{"hidden with space", ". hidden", true},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := workspace.IsHidden(tt.input); got != tt.expect {
				t.Errorf("workspace.IsHidden(%q) = %v, want %v", tt.input, got, tt.expect)
			}
		})
	}
}

// --- listDirectoryFlat tests ---

func TestListDirectoryFlat_HiddenAndGitIgnored(t *testing.T) {
	tmpDir := t.TempDir()

	// Create files and dirs
	_ = os.Mkdir(filepath.Join(tmpDir, "visible_dir"), 0o755)
	_ = os.Mkdir(filepath.Join(tmpDir, ".hidden_dir"), 0o755)
	_ = os.WriteFile(filepath.Join(tmpDir, "visible.txt"), []byte("v"), 0o644)
	_ = os.WriteFile(filepath.Join(tmpDir, ".hidden.txt"), []byte("h"), 0o644)
	_ = os.WriteFile(filepath.Join(tmpDir, "ignored.txt"), []byte("i"), 0o644)

	// Init git and ignore ignored.txt
	gitInit(t, tmpDir)
	_ = os.WriteFile(filepath.Join(tmpDir, ".gitignore"), []byte("ignored.txt\n"), 0o644)

	nodes, err := workspace.ListDirFlat(tmpDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	paths := make([]string, len(nodes))
	for i, n := range nodes {
		paths[i] = n.Path
	}
	flags, err := workspace.FilterGitIgnoredPaths(context.Background(), tmpDir, paths)
	if err != nil {
		t.Fatalf("FilterGitIgnoredPaths: %v", err)
	}
	for i := range nodes {
		if flags[nodes[i].Path] {
			nodes[i].GitIgnored = true
		}
	}

	byName := make(map[string]FileNode)
	for _, n := range nodes {
		byName[n.Name] = n
	}

	if d, ok := byName["visible_dir"]; !ok || d.Hidden || d.GitIgnored {
		t.Errorf("visible_dir: unexpected flags hidden=%v gitignored=%v", d.Hidden, d.GitIgnored)
	}
	if d, ok := byName[".hidden_dir"]; !ok || !d.Hidden || d.GitIgnored {
		t.Errorf(".hidden_dir: expected hidden=true gitignored=false, got hidden=%v gitignored=%v", d.Hidden, d.GitIgnored)
	}
	if d, ok := byName["visible.txt"]; !ok || d.Hidden || d.GitIgnored {
		t.Errorf("visible.txt: unexpected flags hidden=%v gitignored=%v", d.Hidden, d.GitIgnored)
	}
	if d, ok := byName[".hidden.txt"]; !ok || !d.Hidden || d.GitIgnored {
		t.Errorf(".hidden.txt: expected hidden=true gitignored=false, got hidden=%v gitignored=%v", d.Hidden, d.GitIgnored)
	}
	if d, ok := byName["ignored.txt"]; !ok || d.Hidden || !d.GitIgnored {
		t.Errorf("ignored.txt: expected hidden=false gitignored=true, got hidden=%v gitignored=%v", d.Hidden, d.GitIgnored)
	}
}

func TestListDirectoryWalk_HiddenAndGitIgnored(t *testing.T) {
	tmpDir := t.TempDir()

	// Create nested structure
	_ = os.MkdirAll(filepath.Join(tmpDir, "sub", ".hidden_sub"), 0o755)
	_ = os.WriteFile(filepath.Join(tmpDir, "sub", "visible.txt"), []byte("v"), 0o644)
	_ = os.WriteFile(filepath.Join(tmpDir, "sub", ".hidden.txt"), []byte("h"), 0o644)
	_ = os.WriteFile(filepath.Join(tmpDir, "sub", "ignored.txt"), []byte("i"), 0o644)

	// Init git and ignore ignored.txt at root level
	gitInit(t, tmpDir)
	_ = os.WriteFile(filepath.Join(tmpDir, ".gitignore"), []byte("sub/ignored.txt\nsub/.hidden.txt\n"), 0o644)

	nodes, err := workspace.ListDirRecursive(tmpDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	paths := make([]string, len(nodes))
	for i, n := range nodes {
		paths[i] = n.Path
	}
	flags, err := workspace.FilterGitIgnoredPaths(context.Background(), tmpDir, paths)
	if err != nil {
		t.Fatalf("FilterGitIgnoredPaths: %v", err)
	}
	for i := range nodes {
		if flags[nodes[i].Path] {
			nodes[i].GitIgnored = true
		}
	}

	byPath := make(map[string]FileNode)
	for _, n := range nodes {
		byPath[n.Path] = n
	}

	visibleDir := filepath.Join(tmpDir, "sub")
	if n, ok := byPath[visibleDir]; !ok || n.Hidden || n.GitIgnored {
		t.Errorf("sub: unexpected flags hidden=%v gitignored=%v", n.Hidden, n.GitIgnored)
	}
	hiddenDir := filepath.Join(tmpDir, "sub", ".hidden_sub")
	if n, ok := byPath[hiddenDir]; !ok || !n.Hidden || n.GitIgnored {
		t.Errorf("sub/.hidden_sub: expected hidden=true gitignored=false, got hidden=%v gitignored=%v", n.Hidden, n.GitIgnored)
	}
	visibleFile := filepath.Join(tmpDir, "sub", "visible.txt")
	if n, ok := byPath[visibleFile]; !ok || n.Hidden || n.GitIgnored {
		t.Errorf("sub/visible.txt: unexpected flags hidden=%v gitignored=%v", n.Hidden, n.GitIgnored)
	}
	hiddenFile := filepath.Join(tmpDir, "sub", ".hidden.txt")
	if n, ok := byPath[hiddenFile]; !ok || !n.Hidden || !n.GitIgnored {
		t.Errorf("sub/.hidden.txt: expected hidden=true gitignored=true, got hidden=%v gitignored=%v", n.Hidden, n.GitIgnored)
	}
	ignoredFile := filepath.Join(tmpDir, "sub", "ignored.txt")
	if n, ok := byPath[ignoredFile]; !ok || n.Hidden || !n.GitIgnored {
		t.Errorf("sub/ignored.txt: expected hidden=false gitignored=true, got hidden=%v gitignored=%v", n.Hidden, n.GitIgnored)
	}
}

// --- ListDirectory .aiignore flagging tests ---

// TestListDirectory_AiignoreFlagsFiles verifies that files matched by a root
// .aiignore are flagged with GitIgnored=true, identically to .gitignore-ignored
// files, while non-matched files remain unflagged. The workspace is a git repo
// so the ignore resolver is built.
func TestListDirectory_AiignoreFlagsFiles(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Seed a few files: one matched by .aiignore, one matched by .gitignore,
	// and one visible.
	if err := os.WriteFile(filepath.Join(tmpDir, "visible.txt"), []byte("v"), 0o644); err != nil {
		t.Fatalf("write visible: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "aiignored.log"), []byte("a"), 0o644); err != nil {
		t.Fatalf("write aiignored: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "gitignored.tmp"), []byte("g"), 0o644); err != nil {
		t.Fatalf("write gitignored: %v", err)
	}

	// .aiignore covers a pattern .gitignore does not.
	if err := os.WriteFile(filepath.Join(tmpDir, ".aiignore"), []byte("*.log\n"), 0o644); err != nil {
		t.Fatalf("write .aiignore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".gitignore"), []byte("*.tmp\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}

	gitInit(t, tmpDir)

	nodes, err := f.ListDirectory(tmpDir, false)
	if err != nil {
		t.Fatalf("ListDirectory: %v", err)
	}

	byName := make(map[string]FileNode, len(nodes))
	for _, n := range nodes {
		byName[n.Name] = n
	}

	// .aiignore-matched file must be flagged exactly like a .gitignored file.
	if n, ok := byName["aiignored.log"]; !ok {
		t.Error("aiignored.log missing from listing")
	} else if !n.GitIgnored {
		t.Errorf("aiignored.log: expected GitIgnored=true (matched by .aiignore), got false")
	}

	// .gitignore behaviour is unchanged.
	if n, ok := byName["gitignored.tmp"]; !ok {
		t.Error("gitignored.tmp missing from listing")
	} else if !n.GitIgnored {
		t.Errorf("gitignored.tmp: expected GitIgnored=true, got false")
	}

	// Visible file stays unflagged.
	if n, ok := byName["visible.txt"]; !ok {
		t.Error("visible.txt missing from listing")
	} else if n.GitIgnored {
		t.Errorf("visible.txt: expected GitIgnored=false, got true")
	}
}

// TestListDirectory_AiignoreRecursiveAndDirs confirms the .aiignore flag is
// applied in recursive listings and honours directory patterns (a directory
// pattern flags both the directory and its contents).
func TestListDirectory_AiignoreRecursiveAndDirs(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// build/ directory with contents, plus a loose file.
	if err := os.MkdirAll(filepath.Join(tmpDir, "build", "out"), 0o755); err != nil {
		t.Fatalf("mkdir build: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "build", "out", "artifact.bin"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "keep.txt"), []byte("k"), 0o644); err != nil {
		t.Fatalf("write keep: %v", err)
	}

	// Directory-only pattern: build/ is ignored by .aiignore.
	if err := os.WriteFile(filepath.Join(tmpDir, ".aiignore"), []byte("build/\n"), 0o644); err != nil {
		t.Fatalf("write .aiignore: %v", err)
	}

	gitInit(t, tmpDir)

	nodes, err := f.ListDirectory(tmpDir, true)
	if err != nil {
		t.Fatalf("ListDirectory recursive: %v", err)
	}

	byPath := make(map[string]FileNode, len(nodes))
	for _, n := range nodes {
		byPath[n.Path] = n
	}

	// The ignored directory and everything beneath it must be flagged.
	buildDir := filepath.Join(tmpDir, "build")
	if n, ok := byPath[buildDir]; !ok {
		t.Error("build dir missing from listing")
	} else if !n.GitIgnored {
		t.Errorf("build/: expected GitIgnored=true, got false")
	}
	artifact := filepath.Join(tmpDir, "build", "out", "artifact.bin")
	if n, ok := byPath[artifact]; !ok {
		t.Error("build/out/artifact.bin missing from listing")
	} else if !n.GitIgnored {
		t.Errorf("build/out/artifact.bin: expected GitIgnored=true (under ignored dir), got false")
	}

	// Unrelated file is untouched.
	if n, ok := byPath[filepath.Join(tmpDir, "keep.txt")]; !ok {
		t.Error("keep.txt missing from listing")
	} else if n.GitIgnored {
		t.Errorf("keep.txt: expected GitIgnored=false, got true")
	}
}

// TestListDirectory_AiignoreNonGitNoError verifies the No-Project / non-git
// path: when the workspace is not a git repository, ListDirectory returns no
// error and applies no spurious GitIgnored flags.
func TestListDirectory_AiignoreNonGitNoError(t *testing.T) {
	tmpDir := t.TempDir()
	// NOTE: no gitInit — this is a non-git workspace. No .aiignore is honoured
	// here either (resolver is only built for git repos), matching the task
	// requirement that the No-Project / non-git path is unchanged.
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	if err := os.WriteFile(filepath.Join(tmpDir, "plain.txt"), []byte("p"), 0o644); err != nil {
		t.Fatalf("write plain: %v", err)
	}

	nodes, err := f.ListDirectory(tmpDir, false)
	if err != nil {
		t.Fatalf("ListDirectory on non-git workspace: unexpected error: %v", err)
	}

	for _, n := range nodes {
		if n.GitIgnored {
			t.Errorf("non-git workspace: %s should not be flagged GitIgnored, got true", n.Name)
		}
	}
}

// --- ListDirectory icon attachment test ---

func TestListDirectory_IconsAttached(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// Create test files with known extensions
	goFile := filepath.Join(tmpDir, "main.go")
	pngFile := filepath.Join(tmpDir, "image.png")
	dirPath := filepath.Join(tmpDir, "subdir")
	if err := os.WriteFile(goFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write go file: %v", err)
	}
	if err := os.WriteFile(pngFile, []byte("\x89PNG\x0d\x0a\x1a\x0a"), 0o644); err != nil {
		t.Fatalf("write png file: %v", err)
	}
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	nodes, err := f.ListDirectory(tmpDir, false)
	if err != nil {
		t.Fatalf("ListDirectory: %v", err)
	}

	byName := make(map[string]FileNode)
	for _, n := range nodes {
		byName[n.Name] = n
	}

	// Directories should have empty icon.
	if d, ok := byName["subdir"]; ok {
		if d.Icon != "" {
			t.Errorf("subdir: expected empty icon, got %q", d.Icon)
		}
	} else {
		t.Error("subdir missing from listing")
	}

	// Files should have non-empty icon and icon color.
	if f, ok := byName["main.go"]; ok {
		if f.Icon == "" {
			t.Error("main.go: expected non-empty icon")
		}
		if f.IconColor == "" {
			t.Error("main.go: expected non-empty icon color")
		}
	} else {
		t.Error("main.go missing from listing")
	}

	if f, ok := byName["image.png"]; ok {
		if f.Icon == "" {
			t.Error("image.png: expected non-empty icon")
		}
		if f.IconColor == "" {
			t.Error("image.png: expected non-empty icon color")
		}
	} else {
		t.Error("image.png missing from listing")
	}
}

// --- GetFileIcon tests ---

func TestGetFileIcon_OutsideWorkspace(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	// GetFileIcon is now path-agnostic: the viewer may request an icon for
	// any file path surfaced by the agent (e.g. SDK files).
	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "external.go")

	resp, err := f.GetFileIcon(outsidePath)
	if err != nil {
		t.Fatalf("expected icon for out-of-workspace path, got error: %v", err)
	}
	if resp.Icon == "" {
		t.Error("expected non-empty icon for out-of-workspace .go path")
	}
}

// --- GetGitStatus tests ---

func TestGetGitStatus(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	gitInit(t, tmpDir)

	// Commit an initial file so we have a HEAD.
	initial := filepath.Join(tmpDir, "initial.txt")
	if err := os.WriteFile(initial, []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write initial: %v", err)
	}
	runGit(t, tmpDir, "add", "initial.txt")
	runGit(t, tmpDir, "commit", "-m", "initial")

	// Staged modification (M in x) -> status M, staged=true
	// Set this up before adding other staged files so the commit only picks up staged_mod.
	stagedMod := filepath.Join(tmpDir, "staged_mod.txt")
	if err := os.WriteFile(stagedMod, []byte("a\n"), 0o644); err != nil {
		t.Fatalf("write staged_mod: %v", err)
	}
	runGit(t, tmpDir, "add", "staged_mod.txt")
	runGit(t, tmpDir, "commit", "-m", "add staged_mod")
	if err := os.WriteFile(stagedMod, []byte("b\n"), 0o644); err != nil {
		t.Fatalf("write staged_mod v2: %v", err)
	}
	runGit(t, tmpDir, "add", "staged_mod.txt")

	// Untracked (??) -> status A, staged=false
	untracked := filepath.Join(tmpDir, "untracked.txt")
	if err := os.WriteFile(untracked, []byte("new\n"), 0o644); err != nil {
		t.Fatalf("write untracked: %v", err)
	}

	// Staged new file (A in index) -> status A, staged=true
	addedFile := filepath.Join(tmpDir, "added.txt")
	if err := os.WriteFile(addedFile, []byte("added\n"), 0o644); err != nil {
		t.Fatalf("write added: %v", err)
	}
	runGit(t, tmpDir, "add", "added.txt")

	// Modified in work tree (M in y) -> status M, staged=false
	modifiedWT := filepath.Join(tmpDir, "initial.txt")
	if err := os.WriteFile(modifiedWT, []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("write modified: %v", err)
	}

	status, err := f.GetGitStatus(tmpDir)
	if err != nil {
		t.Fatalf("GetGitStatus: %v", err)
	}

	// Untracked -> A, staged=false
	if e, ok := status[untracked]; !ok {
		t.Error("untracked.txt missing from status")
	} else if e.Status != "A" || e.Staged {
		t.Errorf("untracked.txt: got %q staged=%v, want A staged=false", e.Status, e.Staged)
	}

	// Staged new -> A, staged=true
	if e, ok := status[addedFile]; !ok {
		t.Error("added.txt missing from status")
	} else if e.Status != "A" || !e.Staged {
		t.Errorf("added.txt: got %q staged=%v, want A staged=true", e.Status, e.Staged)
	}

	// Modified in work tree -> M, staged=false
	if e, ok := status[modifiedWT]; !ok {
		t.Error("initial.txt (modified) missing from status")
	} else if e.Status != "M" {
		t.Errorf("initial.txt: got %q, want M", e.Status)
	}

	// Staged modification -> M, staged=true
	if e, ok := status[stagedMod]; !ok {
		t.Error("staged_mod.txt missing from status")
	} else if e.Status != "M" || !e.Staged {
		t.Errorf("staged_mod.txt: got %q staged=%v, want M staged=true", e.Status, e.Staged)
	}
}

func TestGetGitStatus_RenamedAndCopied(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	gitInit(t, tmpDir)

	// Renamed file (R) -> status R, uses destination path
	renSrc := filepath.Join(tmpDir, "old_name.txt")
	if err := os.WriteFile(renSrc, []byte("rename\n"), 0o644); err != nil {
		t.Fatalf("write rename src: %v", err)
	}
	runGit(t, tmpDir, "add", "old_name.txt")
	runGit(t, tmpDir, "commit", "-m", "add old_name")
	runGit(t, tmpDir, "mv", "old_name.txt", "new_name.txt")

	status, err := f.GetGitStatus(tmpDir)
	if err != nil {
		t.Fatalf("GetGitStatus: %v", err)
	}

	renDst := filepath.Join(tmpDir, "new_name.txt")
	if e, ok := status[renDst]; !ok {
		t.Error("new_name.txt (rename dest) missing from status")
	} else if e.Status != "R" {
		t.Errorf("new_name.txt: got %q, want R", e.Status)
	}
	// Original path should NOT be present
	if _, ok := status[renSrc]; ok {
		t.Error("old_name.txt (rename src) should not be in status")
	}
}

func TestGetGitStatus_Unmerged(t *testing.T) {
	tmpDir := t.TempDir()
	f := &FrontendAPI{activeProjectPath: tmpDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	gitInit(t, tmpDir)

	// Create and commit a file on the default branch so both branches share a common ancestor.
	conflictFile := filepath.Join(tmpDir, "conflict.txt")
	if err := os.WriteFile(conflictFile, []byte("base\n"), 0o644); err != nil {
		t.Fatalf("write conflict: %v", err)
	}
	runGit(t, tmpDir, "add", "conflict.txt")
	runGit(t, tmpDir, "commit", "-m", "base conflict")

	// Save default branch name before switching.
	defaultBranch := gitDefaultBranch(t, tmpDir)

	// On the conflict branch, modify the file.
	runGit(t, tmpDir, "checkout", "-b", "conflict")
	if err := os.WriteFile(conflictFile, []byte("branch\n"), 0o644); err != nil {
		t.Fatalf("write conflict: %v", err)
	}
	runGit(t, tmpDir, "add", "conflict.txt")
	runGit(t, tmpDir, "commit", "-m", "conflict branch")

	// On the default branch, also modify the file (differently) to cause a conflict.
	runGit(t, tmpDir, "checkout", defaultBranch)
	if err := os.WriteFile(conflictFile, []byte("master\n"), 0o644); err != nil {
		t.Fatalf("write conflict master: %v", err)
	}
	runGit(t, tmpDir, "add", "conflict.txt")
	runGit(t, tmpDir, "commit", "-m", "conflict master")

	// Merge will conflict — ignore the exit code.
	mergeCmd := exec.CommandContext(context.Background(), "git", "merge", "conflict")
	mergeCmd.Dir = tmpDir
	_ = mergeCmd.Run()

	status, err := f.GetGitStatus(tmpDir)
	if err != nil {
		t.Fatalf("GetGitStatus: %v", err)
	}

	// Conflict file should have status U (both-modified = UU in porcelain)
	if e, ok := status[conflictFile]; !ok {
		t.Error("conflict.txt missing from status")
	} else if e.Status != "U" {
		t.Errorf("conflict.txt: got %q, want U", e.Status)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		t.Skipf("git %s failed: %v", strings.Join(args, " "), err)
	}
}

func gitDefaultBranch(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", "symbolic-ref", "--short", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "master"
	}
	return strings.TrimSpace(string(out))
}

func gitInit(t *testing.T, dir string) {
	t.Helper()

	cmd := exec.CommandContext(context.Background(), "git", "init")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		t.Skipf("git init failed: %v", err)
	}

	// Configure user for commits
	cmd = exec.CommandContext(context.Background(), "git", "config", "user.email", "test@test.com")
	cmd.Dir = dir
	_ = cmd.Run()
	cmd = exec.CommandContext(context.Background(), "git", "config", "user.name", "Test")
	cmd.Dir = dir
	_ = cmd.Run()
}

// --- WriteFile: admitted-root re-validation (#146) + symlink refusal (#27) ---

func newWriteFileTestAPI(t *testing.T, agentDir, projectID, projectPath string) *FrontendAPI {
	t.Helper()
	f := &FrontendAPI{agentDir: agentDir}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	f.activeProjectMu.Lock()
	f.activeProjectID = projectID
	f.activeProjectPath = projectPath
	f.activeProjectMu.Unlock()
	return f
}

// A session-infra path (<pid>/<sid>/plans/...) is admitted by
// resolveWorkspacePath with absRoot = the project data dir. The re-validation
// must check that SAME root: re-checking SessionWorkspaceRoot
// (<pid>/Workspace) rejected every plan write, silently swallowing the plan
// editor's auto-save (#146).
func TestWriteFile_SessionInfraPlanPath_Admitted(t *testing.T) {
	base := canonicalTempDir(t)
	pid, sid := "proj-1", "sess-1"
	ws := filepath.Join(base, "projects", pid, "Workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	f := newWriteFileTestAPI(t, base, pid, ws)

	planPath := filepath.Join(base, "projects", pid, sid, "plans", "plan_x.md")
	if err := f.WriteFile(sid, planPath, "# plan"); err != nil {
		t.Fatalf("session-infra plan write rejected: %v", err)
	}
	data, err := os.ReadFile(planPath)
	if err != nil || string(data) != "# plan" {
		t.Fatalf("plan content not persisted: %v (%q)", err, string(data))
	}
}

// An EXTERNAL project's workspace is its external checkout, not
// <agentDir>/projects/<pid>/Workspace — the write must be validated against
// the root resolveWorkspacePath admitted (#146).
func TestWriteFile_ExternalProjectWorkspace_Admitted(t *testing.T) {
	checkout := t.TempDir()
	base := t.TempDir()
	pid := "ext-1"
	f := newWriteFileTestAPI(t, base, pid, checkout)

	p := filepath.Join(checkout, "src", "main.go")
	if err := f.WriteFile("sess-1", p, "package main"); err != nil {
		t.Fatalf("external-workspace write rejected: %v", err)
	}
}

// No Project keeps the per-session isolation: a CHAT session may write its
// own workspace and its own plans//temp/, but never another session's tree.
func TestWriteFile_NoProject_CrossSessionRejected(t *testing.T) {
	base := canonicalTempDir(t)
	projectDir := config.ProjectDir(base, project.NoProjectID)
	if err := os.MkdirAll(filepath.Join(projectDir, "other-session", "workspace"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	f := newWriteFileTestAPI(t, base, project.NoProjectID, projectDir)

	foreign := filepath.Join(projectDir, "other-session", "workspace", "x.txt")
	if err := f.WriteFile("my-session", foreign, "data"); err == nil {
		t.Fatal("cross-session write in No Project mode must be rejected")
	}

	own := filepath.Join(projectDir, "my-session", "workspace", "x.txt")
	if err := f.WriteFile("my-session", own, "data"); err != nil {
		t.Fatalf("own-workspace write rejected: %v", err)
	}
	ownPlan := filepath.Join(projectDir, "my-session", "plans", "plan.md")
	if err := f.WriteFile("my-session", ownPlan, "# plan"); err != nil {
		t.Fatalf("own session-infra write rejected: %v", err)
	}
}

// A symlink at the final path component must be refused, never written
// through (#27): os.WriteFile would truncate the link's target.
func TestWriteFile_RefusesSymlinkAtFinalComponent(t *testing.T) {
	if runtime.GOOS == "windows" {
		// safeio.OpenFileNoFollow still follows the final symlink on Windows
		// (fl1nt/safeio parity limitation); the refusal this pins is
		// unix-specific.
		t.Skip("no-follow symlink refusal is unix-specific")
	}
	ws := t.TempDir()
	victim := filepath.Join(ws, "real.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatalf("seed victim: %v", err)
	}
	link := filepath.Join(ws, "link.txt")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	f := newWriteFileTestAPI(t, t.TempDir(), "p", ws)

	if err := f.WriteFile("s", link, "clobber"); err == nil {
		t.Fatal("write through a symlinked final component must be refused")
	}
	data, err := os.ReadFile(victim)
	if err != nil || string(data) != "keep" {
		t.Fatalf("symlink target was clobbered: %v (%q)", err, string(data))
	}
}

// A dangling symlink INSIDE the workspace (the repo-shipped shape: the link
// exists, its target does not) must not redirect the create outside the
// workspace (#27) — neither the parent MkdirAll nor the final open.
func TestWriteFile_RefusesCreateThroughDanglingSymlink(t *testing.T) {
	ws := t.TempDir()
	outsideDir := filepath.Join(t.TempDir(), "escape")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir escape dir: %v", err)
	}
	link := filepath.Join(ws, "evil")
	if err := os.Symlink(outsideDir, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	f := newWriteFileTestAPI(t, t.TempDir(), "p", ws)

	through := filepath.Join(link, "created.txt")
	if err := f.WriteFile("s", through, "data"); err == nil {
		t.Fatal("create through a symlinked directory must be refused")
	}
	if _, statErr := os.Stat(filepath.Join(outsideDir, "created.txt")); !os.IsNotExist(statErr) {
		t.Fatal("file was created outside the workspace through the symlink")
	}
}

// --- ReadFile: the 8 MiB viewer cap (#131) ---

func TestReadFile_RejectsFileAboveViewerCap(t *testing.T) {
	tmp := t.TempDir()
	big := filepath.Join(tmp, "big.bin")
	if err := os.WriteFile(big, make([]byte, maxViewerFileSize+1), 0o644); err != nil {
		t.Fatalf("seed big file: %v", err)
	}
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)

	if _, err := f.ReadFile(big); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected a file-too-large error, got %v", err)
	}

	exact := filepath.Join(tmp, "exact.bin")
	if err := os.WriteFile(exact, make([]byte, maxViewerFileSize), 0o644); err != nil {
		t.Fatalf("seed exact file: %v", err)
	}
	if _, err := f.ReadFile(exact); err != nil {
		t.Fatalf("file of exactly the cap must read: %v", err)
	}
}

// --- WatchDirectory (No Project): renderer-supplied paths are gated (#63) ---

func TestWatchDirectory_NoProject_RejectsUncontainedPath(t *testing.T) {
	base := t.TempDir()
	noProjectDir := config.ProjectDir(base, project.NoProjectID)
	f := newWriteFileTestAPI(t, base, project.NoProjectID, noProjectDir)

	cases := []string{
		filepath.Join(base, "outside", "dir"),                               // outside the project dir
		filepath.Join(noProjectDir, "sess-1", "logs"),                       // session dir, but not <sid>/workspace
		filepath.Join(noProjectDir, "sess-1", "other-session", "workspace"), // wrong structure
	}
	for _, dir := range cases {
		if err := f.WatchDirectory(dir); err == nil {
			t.Fatalf("WatchDirectory accepted uncontained path %q", dir)
		}
	}

	// The legitimate shape — the active session's workspace — is admitted and
	// re-roots the watcher there (cleanup: close the created watcher).
	legit := filepath.Join(noProjectDir, "sess-1", "workspace")
	if err := f.WatchDirectory(legit); err != nil {
		t.Fatalf("legitimate session workspace rejected: %v", err)
	}
	f.watcherMu.Lock()
	if f.watcher == nil {
		f.watcherMu.Unlock()
		t.Fatal("expected the watcher to be re-scoped to the session workspace")
	}
	_ = f.watcher.Close()
	f.watcher = nil
	f.watcherMu.Unlock()
}
