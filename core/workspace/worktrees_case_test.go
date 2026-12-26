package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/internal/gittest"
	"github.com/v0lka/fl1nt/pathutil"
)

// swapCasePath returns path with the letter case of its last component
// inverted (ASCII), so that on a case-insensitive filesystem the result
// names the same on-disk entry.
func swapCasePath(t *testing.T, path string) string {
	t.Helper()
	dir, base := filepath.Split(path)
	b := []byte(base)
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z':
			b[i] = c - 'a' + 'A'
		case c >= 'A' && c <= 'Z':
			b[i] = c + 'a' - 'A'
		}
	}
	if string(b) == base {
		t.Fatalf("swapCasePath(%q): the last component has no letter to re-case", path)
	}
	return filepath.Join(dir, string(b))
}

// skipUnlessCaseInsensitiveFS skips a scenario that needs two letter-case
// spellings of one directory to resolve to the same entry.
func skipUnlessCaseInsensitiveFS(t *testing.T) {
	t.Helper()
	if !pathutil.DetectCaseInsensitive(t.TempDir()) {
		t.Skip("filesystem is case-sensitive: a differently-cased spelling denotes a different directory here")
	}
}

// TestFindWorktree_CaseAlias pins the membership comparison behind the
// Git-panel focus and the session-default re-apply: the listing carries
// git's on-disk spelling while the target may arrive in the project's
// registered casing, and the two must match on a case-insensitive
// filesystem — the returned entry keeps the LISTING's path, which the git
// primitives and ownership metadata key on.
func TestFindWorktree_CaseAlias(t *testing.T) {
	skipUnlessCaseInsensitiveFS(t)
	onDisk := filepath.Join(t.TempDir(), "Flawgate")
	if err := os.MkdirAll(onDisk, 0o755); err != nil {
		t.Fatal(err)
	}
	trees := []WorktreeInfo{
		{Path: onDisk, Name: "Flawgate", Kind: WorktreeMain},
		{Path: filepath.Join(t.TempDir(), "other"), Name: "other", Kind: WorktreeExternal},
	}
	aliased := swapCasePath(t, onDisk)

	got := FindWorktree(trees, aliased)
	if got == nil {
		t.Fatalf("FindWorktree(%q) = nil, want the main entry %q", aliased, onDisk)
	}
	if got.Path != onDisk {
		t.Errorf("FindWorktree(%q).Path = %q, want the listing's spelling %q", aliased, got.Path, onDisk)
	}
	if got.Kind != WorktreeMain {
		t.Errorf("FindWorktree(%q).Kind = %q, want %q", aliased, got.Kind, WorktreeMain)
	}
	// The on-disk spelling still matches, and a sibling whose name merely
	// shares a case-folded prefix never does.
	if got := FindWorktree(trees, onDisk); got == nil || got.Path != onDisk {
		t.Errorf("FindWorktree(%q) = %+v, want the main entry", onDisk, got)
	}
	if got := FindWorktree(trees, onDisk+"x"); got != nil {
		t.Errorf("FindWorktree(prefix sibling) = %+v, want nil", got)
	}
	if got := FindWorktree(trees, filepath.Join(filepath.Dir(onDisk), "Other")); got != nil {
		t.Errorf("FindWorktree(different directory) = %+v, want nil", got)
	}
}

// TestFindWorktree_SymlinkAlias pins the other aliasing family the same
// comparison covers: a target reached through a symlinked parent names the
// same directory as the listing's real path.
func TestFindWorktree_SymlinkAlias(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory symlinks on Windows require elevated privileges")
	}
	onDisk := filepath.Join(t.TempDir(), "Flawgate")
	if err := os.MkdirAll(onDisk, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(onDisk, alias); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	trees := []WorktreeInfo{{Path: onDisk, Name: "Flawgate", Kind: WorktreeMain}}

	got := FindWorktree(trees, alias)
	if got == nil || got.Path != onDisk {
		t.Fatalf("FindWorktree(symlink alias) = %+v, want the listing entry %q", got, onDisk)
	}
	if got := FindWorktree(trees, alias+string(filepath.Separator)); got == nil || got.Path != onDisk {
		t.Fatalf("FindWorktree(symlink alias, trailing separator) = %+v, want %q", got, onDisk)
	}
}

// TestFindWorktree_CaseSensitiveFilesystemStaysExact documents the gate: on
// a case-sensitive filesystem two spellings are two directories and must
// not match.
func TestFindWorktree_CaseSensitiveFilesystemStaysExact(t *testing.T) {
	if pathutil.DetectCaseInsensitive(t.TempDir()) {
		t.Skip("filesystem is case-insensitive: this scenario models Linux")
	}
	onDisk := filepath.Join(t.TempDir(), "Flawgate")
	if err := os.MkdirAll(onDisk, 0o755); err != nil {
		t.Fatal(err)
	}
	trees := []WorktreeInfo{{Path: onDisk, Kind: WorktreeMain}}
	aliased := strings.ToLower(onDisk)
	if got := FindWorktree(trees, aliased); got != nil {
		t.Errorf("FindWorktree(%q) = %+v on a case-sensitive filesystem, want nil", aliased, got)
	}
}

// TestRemoveWorktree_CaseAliasedTarget pins the end-to-end contract behind
// RemoveWorktree's location-based membership through the REAL git binary:
// the target may arrive in another letter case of the tree's directory (the
// project's registered spelling against git's on-disk one), passes
// FindWorktree on a case-insensitive filesystem, and the removal must then
// SUCCEED — every git primitive receives the LISTING's own path, the
// spelling git registered. Whether a given git build would itself
// re-resolve a case-aliased operand is not something this service relies on
// (the 2.56.1 build on macOS does); the argv-level pin that discriminates
// the operand rule is TestRemoveWorktree_HandsGitTheListingPath. Both git
// operands are exercised here: the removal itself and the unlock of a
// locked tree.
func TestRemoveWorktree_CaseAliasedTarget(t *testing.T) {
	skipUnlessCaseInsensitiveFS(t)

	add := func(t *testing.T) (*gittest.Repo, string, string) {
		t.Helper()
		repo := setupWorktreeRepo(t)
		managed := managedPath(repo.Root, "S1")
		if _, err := AddWorktree(context.Background(), repo.Root, managed, AddWorktreeOptions{
			Branch:       "wt-s1",
			CreateBranch: true,
		}); err != nil {
			t.Fatalf("AddWorktree: %v", err)
		}
		return repo, managed, swapCasePath(t, managed)
	}
	assertRemoved := func(t *testing.T, repo *gittest.Repo, managed string) {
		t.Helper()
		if _, err := os.Stat(managed); !os.IsNotExist(err) {
			t.Errorf("worktree dir still present (err=%v)", err)
		}
		trees, err := ListWorktrees(context.Background(), repo.Root)
		if err != nil {
			t.Fatalf("ListWorktrees after removal: %v", err)
		}
		if got := FindWorktree(trees, managed); got != nil {
			t.Errorf("worktree still listed after removal: %+v", got)
		}
		// The branch survives the removal, as with any other spelling.
		if got := rawGitOut(t, repo.Root, "rev-parse", "--verify", "refs/heads/wt-s1"); got == "" {
			t.Error("branch wt-s1 deleted by worktree removal")
		}
	}

	t.Run("clean tree", func(t *testing.T) {
		repo, managed, aliased := add(t)
		if err := RemoveWorktree(context.Background(), repo.Root, aliased, RemoveWorktreeOptions{}); err != nil {
			t.Fatalf("RemoveWorktree(case-aliased target): %v", err)
		}
		assertRemoved(t, repo, managed)
	})

	t.Run("locked tree", func(t *testing.T) {
		repo, managed, aliased := add(t)
		repo.Git(t, "worktree", "lock", "--reason", "session tree locked", managed)
		if err := RemoveWorktree(context.Background(), repo.Root, aliased, RemoveWorktreeOptions{Unlock: true}); err != nil {
			t.Fatalf("RemoveWorktree(case-aliased target, locked): %v", err)
		}
		assertRemoved(t, repo, managed)
	})
}

// TestRemoveWorktree_HandsGitTheListingPath pins the operand rule directly,
// independently of how the real git would resolve an aliased operand (the
// 2.56.1 build on macOS, for one, re-resolves a case-aliased path itself):
// membership may be established through an alias — here a symlinked parent —
// but `worktree unlock` and `worktree remove` must receive the LISTING's own
// path, never the caller's spelling. A recording git stand-in captures the
// argv of every non-listing invocation.
func TestRemoveWorktree_HandsGitTheListingPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory symlinks on Windows require elevated privileges")
	}
	repo := setupWorktreeRepo(t)
	realDir := filepath.Join(t.TempDir(), "real")
	listed := filepath.Join(realDir, "S1")
	if err := os.MkdirAll(listed, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(realDir, alias); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	target := filepath.Join(alias, "S1")
	const sha = "0123456789abcdef0123456789abcdef01234567"
	listing := fmt.Sprintf("worktree %s\nHEAD %s\nbranch refs/heads/main\n\nworktree %s\nHEAD %s\nbranch refs/heads/wt-s1\nlocked session tree locked\n\n",
		repo.Root, sha, listed, sha)
	logPath := filepath.Join(t.TempDir(), "argv.log")
	installRecordingGit(t, listing, logPath)

	if err := RemoveWorktree(context.Background(), repo.Root, target, RemoveWorktreeOptions{Force: true, Unlock: true}); err != nil {
		t.Fatalf("RemoveWorktree through a symlinked-parent alias: %v", err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading argv log: %v", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		t.Fatal("no git invocation recorded")
	}
	// One blank-line-separated record per invocation, one argument per line.
	records := strings.Split(strings.Trim(string(data), "\n"), "\n\n")
	calls := make([][]string, 0, len(records))
	for _, record := range records {
		calls = append(calls, strings.Split(record, "\n"))
	}
	// operand returns the path operand of the `git worktree <sub>` invocation
	// among the recorded calls: the token after the "--" that ends its flags.
	operand := func(sub string, wantFlags ...string) string {
		t.Helper()
		for _, call := range calls {
			i := slices.Index(call, "worktree")
			if i < 0 || i+1 >= len(call) || call[i+1] != sub {
				continue
			}
			rest := call[i+2:]
			if len(rest) != len(wantFlags)+2 || rest[len(wantFlags)] != "--" {
				t.Fatalf("git worktree %s argv = %q, want flags %q then \"-- <path>\"", sub, rest, wantFlags)
			}
			for j, f := range wantFlags {
				if rest[j] != f {
					t.Errorf("git worktree %s argv = %q, want %q at position %d", sub, rest, f, j)
				}
			}
			return rest[len(rest)-1]
		}
		t.Fatalf("git worktree %s not among the recorded invocations %q", sub, calls)
		return ""
	}
	if got := operand("unlock"); got != listed {
		t.Errorf("worktree unlock operand = %q, want the listing path %q", got, listed)
	}
	if got := operand("remove", "--force"); got != listed {
		t.Errorf("worktree remove operand = %q, want the listing path %q", got, listed)
	}
	for _, call := range calls {
		if slices.Contains(call, target) {
			t.Errorf("the caller's alias %q was handed to git (argv %q)", target, call)
		}
	}
}
