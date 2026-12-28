//go:build windows

package core

import (
	"os"
	"path/filepath"
	"testing"
)

// A replacement that preserves both size and modification time must change
// the eagerly captured identity. The lazy os.SameFile route misses exactly
// this case on Windows: it re-resolves the stale FileInfo's saved path at
// comparison time, so both sides resolve to the replacement and compare
// equal.
func TestFileIdentityCapturedAtStatTime(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "AGENT.md")
	if err := os.WriteFile(path, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	before := newFileIdentity(path, info)

	stage := t.TempDir()
	replacement := filepath.Join(stage, "AGENT.md")
	if err := os.WriteFile(replacement, []byte("later"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	fresh, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	after := newFileIdentity(path, fresh)

	if !sameFileIdentity(before, before) || !sameFileIdentity(after, after) {
		t.Fatal("a file's identity must compare equal to itself")
	}
	if sameFileIdentity(before, after) {
		t.Fatal("the identity of a same-path replacement must differ from the pre-replacement identity")
	}
}
