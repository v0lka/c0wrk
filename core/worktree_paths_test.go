package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/pathutil"
)

func TestManagedWorktreeContainerOwnership(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	container, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(container, "tree")
	if IsManagedWorktreePath(repo, target) {
		t.Errorf("IsManagedWorktreePath(unmarked %q) = true, want false", target)
	}
	if err := MarkWorktreeContainer(repo, container); err != nil {
		t.Fatal(err)
	}
	if !IsManagedWorktreePath(repo, target) {
		t.Errorf("IsManagedWorktreePath(marked missing %q) = false, want true", target)
	}
	if IsManagedWorktreePath(repo, filepath.Join(target, "nested")) {
		t.Error("IsManagedWorktreePath(nested) = true, want false")
	}
	other := t.TempDir()
	if IsManagedWorktreePath(other, target) {
		t.Error("IsManagedWorktreePath(foreign repo) = true, want false")
	}
	if err := MarkWorktreeContainer(other, container); err == nil {
		t.Error("MarkWorktreeContainer(foreign repo) = nil, want refusal")
	}
	if err := os.Symlink(other, target); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if IsManagedWorktreePath(repo, target) {
		t.Error("IsManagedWorktreePath(symlink tree) = true, want false")
	}
}

func TestManagedWorktreeMarkerSymlinkRefused(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	container, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(repo, "payload")
	if err := os.WriteFile(payload, []byte(repo+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(payload, filepath.Join(container, WorktreeRepositoryMarker)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := MarkWorktreeContainer(repo, container); err == nil {
		t.Error("MarkWorktreeContainer(symlink marker) = nil, want refusal")
	}
	if IsManagedWorktreePath(repo, filepath.Join(container, "tree")) {
		t.Error("IsManagedWorktreePath(symlink marker) = true, want false")
	}
}

// TestManagedWorktreeContainerOwnership_CaseAliasedRoot pins the marker and
// legacy-container comparisons against the two spellings one repository
// legitimately carries on a case-insensitive filesystem: the project's
// registered casing and git's on-disk casing (worktree listings, .git
// pointers). The marker is written in the on-disk spelling; a root arriving
// in either spelling must recognize its marked container AND its legacy
// <root>/.worktrees container, while a foreign repository stays refused
// under every spelling.
func TestManagedWorktreeContainerOwnership_CaseAliasedRoot(t *testing.T) {
	if !pathutil.DetectCaseInsensitive(t.TempDir()) {
		t.Skip("filesystem is case-sensitive: a differently-cased spelling denotes a different directory here")
	}
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo = filepath.Join(repo, "Flawgate")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	aliased := filepath.Join(filepath.Dir(repo), "fLAWGATE")
	container, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := MarkWorktreeContainer(repo, container); err != nil {
		t.Fatal(err)
	}
	// The marker records the canonical (on-disk) spelling.
	data, err := os.ReadFile(filepath.Join(container, WorktreeRepositoryMarker))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(data)), pathutil.CanonicalPath(repo); got != want {
		t.Errorf("marker = %q, want the canonical spelling %q", got, want)
	}

	target := filepath.Join(container, "tree")
	for name, root := range map[string]string{"on-disk": repo, "alias": aliased} {
		if !IsManagedWorktreePath(root, target) {
			t.Errorf("IsManagedWorktreePath(%s root %q, marked container) = false, want true", name, root)
		}
	}
	// Re-marking through the alias is idempotent: the marker names the same
	// repository, so it is honored rather than refused or rewritten.
	if err := MarkWorktreeContainer(aliased, container); err != nil {
		t.Errorf("MarkWorktreeContainer(alias root) = %v, want the existing marker honored", err)
	}

	// The legacy checkout-local container, spelled through either root.
	legacyTree := filepath.Join(aliased, WorktreesRelativePath, "s-abcdef01")
	if err := os.MkdirAll(legacyTree, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{"on-disk": repo, "alias": aliased} {
		if !IsManagedWorktreePath(root, legacyTree) {
			t.Errorf("IsManagedWorktreePath(%s root %q, legacy container) = false, want true", name, root)
		}
		if !IsManagedWorktreePath(root, filepath.Join(repo, WorktreesRelativePath, "s-abcdef01")) {
			t.Errorf("IsManagedWorktreePath(%s root %q, legacy container in the on-disk spelling) = false, want true", name, root)
		}
	}

	// A foreign repository is refused under every spelling of both sides.
	other := filepath.Join(filepath.Dir(repo), "Other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if IsManagedWorktreePath(other, target) {
		t.Error("IsManagedWorktreePath(foreign repo, marked container) = true, want false")
	}
	if err := MarkWorktreeContainer(other, container); err == nil {
		t.Error("MarkWorktreeContainer(foreign repo) = nil, want refusal")
	}
}
