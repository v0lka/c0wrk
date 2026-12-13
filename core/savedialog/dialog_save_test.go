package savedialog

import (
	"os"
	"path/filepath"
	"testing"
)

// TestEnsureMarkdownExtension verifies that the .md guarantee holds for every
// filename shape the native dialog can return.
func TestEnsureMarkdownExtension(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "already .md", in: "/tmp/notes.md", want: "/tmp/notes.md"},
		{name: "uppercase .MD preserved", in: "/tmp/notes.MD", want: "/tmp/notes.MD"},
		{name: "no extension gets .md", in: "/tmp/notes", want: "/tmp/notes.md"},
		{name: "other extension gets .md appended", in: "/tmp/notes.txt", want: "/tmp/notes.txt.md"},
		{name: "trailing dot gets .md", in: "/tmp/notes.", want: "/tmp/notes..md"},
		{name: "directory-like name", in: "/tmp/dir/file", want: "/tmp/dir/file.md"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ensureMarkdownExtension(tt.in); got != tt.want {
				t.Errorf("ensureMarkdownExtension(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestPickSaveDialogDir verifies the default-directory precedence: an existing
// project directory wins, otherwise the remembered last dialog directory is
// used. A stale (deleted) project directory must fall through to the memory —
// Wails validates DefaultDirectory and refuses to show the dialog when it
// does not exist.
func TestPickSaveDialogDir(t *testing.T) {
	existing := t.TempDir()
	missing := filepath.Join(t.TempDir(), "gone")
	lastDir := t.TempDir()

	tests := []struct {
		name       string
		projectDir string
		lastDir    string
		want       string
	}{
		{name: "existing project dir wins", projectDir: existing, lastDir: lastDir, want: existing},
		{name: "missing project dir falls back to last dir", projectDir: missing, lastDir: lastDir, want: lastDir},
		{name: "empty project dir falls back to last dir", projectDir: "", lastDir: lastDir, want: lastDir},
		{name: "file instead of dir falls back", projectDir: filepath.Join(existing, "f"), lastDir: lastDir, want: lastDir},
		{name: "both empty yields empty", projectDir: "", lastDir: "", want: ""},
	}

	// Create the regular file used by the "file instead of dir" case.
	if err := os.WriteFile(filepath.Join(existing, "f"), []byte("x"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pickSaveDialogDir(tt.projectDir, tt.lastDir); got != tt.want {
				t.Errorf("pickSaveDialogDir(%q, %q) = %q, want %q", tt.projectDir, tt.lastDir, got, tt.want)
			}
		})
	}
}

// TestResolveWritePath verifies the .md normalization plus the overwrite
// guard: the native dialog's overwrite confirmation covers only the literal
// name the user typed, so when normalization changes that name, an existing
// normalized file must fail closed instead of being silently overwritten.
func TestResolveWritePath(t *testing.T) {
	dir := t.TempDir()

	existingMD := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(existingMD, []byte("original"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	existingTxtMD := filepath.Join(dir, "notes.txt.md")
	if err := os.WriteFile(existingTxtMD, []byte("original"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}

	t.Run("verbatim .md name passes through even when it exists", func(t *testing.T) {
		// The dialog's own overwrite prompt covered this exact name.
		got, err := resolveWritePath(existingMD)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != existingMD {
			t.Errorf("got %q, want %q", got, existingMD)
		}
	})

	t.Run("extensionless name normalizes to a free .md path", func(t *testing.T) {
		want := filepath.Join(dir, "fresh.md")
		got, err := resolveWritePath(filepath.Join(dir, "fresh"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("existing normalized target fails closed and stays untouched", func(t *testing.T) {
		if _, err := resolveWritePath(filepath.Join(dir, "notes")); err == nil {
			t.Fatal("expected an error when the .md-normalized target exists")
		}
		data, err := os.ReadFile(existingMD)
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if string(data) != "original" {
			t.Errorf("existing file was modified: %q", data)
		}
	})

	t.Run("other extension with existing normalized target fails closed", func(t *testing.T) {
		if _, err := resolveWritePath(filepath.Join(dir, "notes.txt")); err == nil {
			t.Fatal("expected an error when the .md-normalized target exists")
		}
	})
}

// TestEnsureZipExtension verifies that the .zip guarantee holds for every
// filename shape the native dialog can return during session export.
func TestEnsureZipExtension(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "already .zip", in: "/tmp/export.zip", want: "/tmp/export.zip"},
		{name: "uppercase .ZIP preserved", in: "/tmp/export.ZIP", want: "/tmp/export.ZIP"},
		{name: "no extension gets .zip", in: "/tmp/export", want: "/tmp/export.zip"},
		{name: "other extension gets .zip appended", in: "/tmp/export.tar", want: "/tmp/export.tar.zip"},
		{name: "trailing dot gets .zip", in: "/tmp/export.", want: "/tmp/export..zip"},
		{name: "directory-like name", in: "/tmp/dir/file", want: "/tmp/dir/file.zip"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ensureZipExtension(tt.in); got != tt.want {
				t.Errorf("ensureZipExtension(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestResolveZipWritePath verifies the .zip normalization plus the same
// fail-closed overwrite guard as the .md resolver: the native dialog's
// overwrite confirmation covers only the literal name the user typed, so
// when normalization changes that name, an existing normalized file must
// fail closed instead of being silently overwritten.
func TestResolveZipWritePath(t *testing.T) {
	dir := t.TempDir()

	existingZip := filepath.Join(dir, "session.zip")
	if err := os.WriteFile(existingZip, []byte("original"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	existingTarZip := filepath.Join(dir, "session.tar.zip")
	if err := os.WriteFile(existingTarZip, []byte("original"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}

	t.Run("verbatim .zip name passes through even when it exists", func(t *testing.T) {
		// The dialog's own overwrite prompt covered this exact name.
		got, err := resolveZipWritePath(existingZip)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != existingZip {
			t.Errorf("got %q, want %q", got, existingZip)
		}
	})

	t.Run("extensionless name normalizes to a free .zip path", func(t *testing.T) {
		want := filepath.Join(dir, "fresh.zip")
		got, err := resolveZipWritePath(filepath.Join(dir, "fresh"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("existing normalized target fails closed and stays untouched", func(t *testing.T) {
		if _, err := resolveZipWritePath(filepath.Join(dir, "session")); err == nil {
			t.Fatal("expected an error when the .zip-normalized target exists")
		}
		data, err := os.ReadFile(existingZip)
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if string(data) != "original" {
			t.Errorf("existing file was modified: %q", data)
		}
	})

	t.Run("other extension with existing normalized target fails closed", func(t *testing.T) {
		if _, err := resolveZipWritePath(filepath.Join(dir, "session.tar")); err == nil {
			t.Fatal("expected an error when the .zip-normalized target exists")
		}
	})
}

// TestArtifactExtension verifies the format-token → extension mapping and
// its fail-closed default: the token crosses the renderer boundary, so the
// binding re-validates it.
func TestArtifactExtension(t *testing.T) {
	tests := []struct {
		name    string
		format  string
		want    string
		wantErr bool
	}{
		{name: "text", format: "text", want: ".txt"},
		{name: "json", format: "json", want: ".json"},
		{name: "empty", format: "", wantErr: true},
		{name: "unknown", format: "yaml", wantErr: true},
		{name: "case-sensitive", format: "JSON", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ArtifactExtension(tt.format)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ArtifactExtension(%q) = %q, want an error", tt.format, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ArtifactExtension(%q): %v", tt.format, err)
			}
			if got != tt.want {
				t.Errorf("ArtifactExtension(%q) = %q, want %q", tt.format, got, tt.want)
			}
		})
	}
}

// TestResolveArtifactWritePath verifies the .txt/.json normalization plus
// the shared fail-closed overwrite guard, for both export formats.
func TestResolveArtifactWritePath(t *testing.T) {
	dir := t.TempDir()

	existingJSON := filepath.Join(dir, "table.json")
	if err := os.WriteFile(existingJSON, []byte("original"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	existingMdTxt := filepath.Join(dir, "notes.md.txt")
	if err := os.WriteFile(existingMdTxt, []byte("original"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}

	t.Run("verbatim .json name passes through even when it exists", func(t *testing.T) {
		got, err := ResolveArtifactWritePath(existingJSON, ".json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != existingJSON {
			t.Errorf("got %q, want %q", got, existingJSON)
		}
	})

	t.Run("uppercase .JSON suffix is recognized", func(t *testing.T) {
		in := filepath.Join(dir, "TABLE.JSON")
		got, err := ResolveArtifactWritePath(in, ".json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != in {
			t.Errorf("got %q, want %q (case-insensitive suffix must not re-append)", got, in)
		}
	})

	t.Run("extensionless name normalizes to a free .txt path", func(t *testing.T) {
		want := filepath.Join(dir, "fresh.txt")
		got, err := ResolveArtifactWritePath(filepath.Join(dir, "fresh"), ".txt")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("json-normalized .txt target appends .json", func(t *testing.T) {
		want := filepath.Join(dir, "data.txt.json")
		got, err := ResolveArtifactWritePath(filepath.Join(dir, "data.txt"), ".json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("existing normalized target fails closed and stays untouched", func(t *testing.T) {
		if _, err := ResolveArtifactWritePath(filepath.Join(dir, "table"), ".json"); err == nil {
			t.Fatal("expected an error when the .json-normalized target exists")
		}
		data, err := os.ReadFile(existingJSON)
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if string(data) != "original" {
			t.Errorf("existing file was modified: %q", data)
		}
	})

	t.Run("txt: other extension with existing normalized target fails closed", func(t *testing.T) {
		// "notes.md" normalizes to the existing "notes.md.txt" — the
		// confirmed name differs from the written one, so the write must
		// refuse instead of landing on the existing file silently.
		if _, err := ResolveArtifactWritePath(filepath.Join(dir, "notes.md"), ".txt"); err == nil {
			t.Fatal("expected an error when the .txt-normalized target exists")
		}
		data, err := os.ReadFile(existingMdTxt)
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if string(data) != "original" {
			t.Errorf("existing file was modified: %q", data)
		}
	})
}
