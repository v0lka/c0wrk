// SPDX-License-Identifier: Apache-2.0

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// seedReadOnlyTree lays out the shape the Go module cache leaves behind:
// every directory 0555 and every file 0444, nested so the slow path has to
// restore the write bit at more than one depth. Content is written first and
// the directories are tightened afterwards — a 0555 directory cannot be
// written into.
func seedReadOnlyTree(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		filepath.Join(root, "cache", "download", "mod", "v1.2.3.zip"):     "zip",
		filepath.Join(root, "cache", "download", "mod", "v1.2.3.mod"):     "mod",
		filepath.Join(root, "cache", "example.com", "pkg@v1.2.3", "a.go"): "package pkg",
		filepath.Join(root, "build.txt"):                                  "build",
	}
	for path, content := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		mode := os.FileMode(0o444)
		if d.IsDir() {
			mode = 0o555
		}
		return os.Chmod(p, mode)
	})
	if err != nil {
		t.Fatalf("tighten tree: %v", err)
	}
}

// restoreWritable puts the owner-write bit back on every directory under
// root so the test's TempDir cleanup can remove it. Register it BEFORE the
// tree is tightened: cleanups are LIFO, so it runs before TempDir's own
// RemoveAll.
func restoreWritable(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			// d.IsDir() is lstat-based: a symlink to a directory stays a
			// link and is never chmod-ed (its target is not ours).
			if err == nil && d.IsDir() {
				return os.Chmod(p, 0o755)
			}
			return nil
		})
	})
}

// assertPlainRemoveAllFails proves the fixture reproduces the bug on a probe
// copy: the stock os.RemoveAll must fail on it with a permission error where
// the platform enforces the mode. Root bypasses the check and Windows' own
// os.Remove clears the read-only attribute on files, so the premise cannot
// hold there — the read-only tests still assert their OUTCOME, only this
// fixture check is skipped.
func assertPlainRemoveAllFails(t *testing.T, root string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return
	}
	probe := filepath.Join(root, "probe")
	seedReadOnlyTree(t, probe)
	err := os.RemoveAll(probe)
	if err == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("fixture: os.RemoveAll on the 0555/0444 tree = %v, want a permission error (the premise of this test)", err)
	}
}

func TestRemoveAll_WritableTree(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "session")
	for _, dir := range []string{"logs", filepath.Join("temp", "nested"), "images"} {
		if err := os.MkdirAll(filepath.Join(tree, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"session.log", filepath.Join("temp", "nested", "a.txt"), filepath.Join("images", "img.jpg")} {
		if err := os.WriteFile(filepath.Join(tree, file), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveAll(tree); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if _, err := os.Stat(tree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tree must be gone, stat err=%v", err)
	}
	// The parent (the caller's directory) is untouched.
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("parent must survive: %v", err)
	}
}

func TestRemoveAll_ReadOnlyTree(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "session")
	restoreWritable(t, root)
	seedReadOnlyTree(t, tree)
	assertPlainRemoveAllFails(t, root)

	if err := RemoveAll(tree); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if _, err := os.Stat(tree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only tree must be gone, stat err=%v", err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("parent must survive: %v", err)
	}
}

func TestRemoveAll_SymlinkNotDereferenced(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires privileges on Windows")
	}
	root := t.TempDir()
	restoreWritable(t, root)
	// A read-only tree OUTSIDE the removed path, reached through a symlink
	// inside it: the link is unlinked as a link, the target is neither
	// descended into nor made writable.
	outside := filepath.Join(root, "outside")
	seedReadOnlyTree(t, outside)
	tree := filepath.Join(root, "session")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	// A read-only directory of our own forces the slow path on platforms
	// that enforce the mode, so the chmod walk runs past the link.
	seedReadOnlyTree(t, filepath.Join(tree, "cache"))

	if err := RemoveAll(tree); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if _, err := os.Lstat(tree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tree must be gone, lstat err=%v", err)
	}
	// The link target survived byte-for-byte and kept its read-only mode:
	// the chmod pass never followed the link.
	kept := filepath.Join(outside, "cache", "example.com", "pkg@v1.2.3", "a.go")
	data, err := os.ReadFile(kept)
	if err != nil {
		t.Fatalf("symlink target must survive: %v", err)
	}
	if string(data) != "package pkg" {
		t.Fatalf("symlink target content = %q, want %q", data, "package pkg")
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		fi, err := os.Stat(outside)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o555 {
			t.Fatalf("symlink target directory mode = %o, want 555 (must not be chmod-ed through the link)", fi.Mode().Perm())
		}
	}
}

func TestRemoveAll_MissingPathIsNoOp(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "never-existed")
	if err := RemoveAll(missing); err != nil {
		t.Fatalf("missing path must be a no-op, got %v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a no-op must not create anything, stat err=%v", err)
	}
}

func TestRemoveAll_RegularFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "session")
	if err := os.WriteFile(file, []byte("squatter"), 0o444); err != nil {
		t.Fatal(err)
	}
	// os.RemoveAll semantics: a file at path is removed, not rejected.
	if err := RemoveAll(file); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file must be gone, lstat err=%v", err)
	}
}
