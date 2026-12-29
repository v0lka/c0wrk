package session

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/v0lka/fl1nt/ignore"
)

// InvalidateIgnoreDir forwards watcher-reported ignore-file changes to the
// manager's cached lazy resolvers (specs/decisions/162): no eviction, no
// rebuild — the containing resolver drops the changed directory's cached
// rule entry and reloads it on the next query. These tests run inside a
// synctest bubble, whose fake clock is the resolver's own time source: it
// advances only where a test says so, so "still stale" and "revalidated by
// the TTL" are both deterministic without a wall-clock sleep.

func writeIgnoreFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func touchFile(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
		t.Fatalf("touch %s: %v", name, err)
	}
}

func assertAIIgnored(t *testing.T, r *ignore.Resolver, path string, want bool) {
	t.Helper()
	if got := r.IgnoredByAIIgnore(path, false); got != want {
		t.Errorf("IgnoredByAIIgnore(%q) = %v, want %v", path, got, want)
	}
}

// TestInvalidateIgnoreDir_RootIgnoreEditVisibleImmediately: an .aiignore edit
// followed by the watcher forwarding makes the very next query reflect the
// edit — while an unforwarded edit is still served stale, because the
// bubble's clock has not moved past the resolver's TTL.
func TestInvalidateIgnoreDir_RootIgnoreEditVisibleImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newQuietManager()
		defer m.Shutdown()
		root := t.TempDir()
		writeIgnoreFile(t, root, ".aiignore", "secret.txt\n")
		touchFile(t, root, "secret.txt")
		touchFile(t, root, "normal.txt")

		r, err := m.IgnoreResolver(root)
		if err != nil {
			t.Fatalf("IgnoreResolver: %v", err)
		}
		secret := filepath.Join(root, "secret.txt")
		normal := filepath.Join(root, "normal.txt")
		assertAIIgnored(t, r, secret, true) // caches the root's rules at the fake t0
		assertAIIgnored(t, r, normal, false)

		writeIgnoreFile(t, root, ".aiignore", "normal.txt\n")
		assertAIIgnored(t, r, secret, true) // stale: TTL not expired, nothing forwarded
		assertAIIgnored(t, r, normal, false)

		m.InvalidateIgnoreDir([]string{filepath.Join(root, ".aiignore")})

		assertAIIgnored(t, r, secret, false)
		assertAIIgnored(t, r, normal, true)
	})
}

// TestInvalidateIgnoreDir_TTLRevalidatesAnUnforwardedEdit pins the safety
// net that replaced the watcher-re-scope eviction: an edit no watcher
// reported (another project was active) becomes visible on the first query
// after the resolver's TTL, with no forwarding at all. The sleep advances the
// bubble's fake clock — no wall-clock wait.
func TestInvalidateIgnoreDir_TTLRevalidatesAnUnforwardedEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newQuietManager()
		defer m.Shutdown()
		root := t.TempDir()
		writeIgnoreFile(t, root, ".aiignore", "secret.txt\n")
		touchFile(t, root, "secret.txt")
		touchFile(t, root, "brand-new-target.txt")

		r, err := m.IgnoreResolver(root)
		if err != nil {
			t.Fatalf("IgnoreResolver: %v", err)
		}
		secret := filepath.Join(root, "secret.txt")
		assertAIIgnored(t, r, secret, true)

		writeIgnoreFile(t, root, ".aiignore", "brand-new-target.txt\n")
		assertAIIgnored(t, r, secret, true) // stale inside the TTL

		time.Sleep(2 * time.Second) // virtual: past the resolver's 1 s TTL

		assertAIIgnored(t, r, secret, false)
		assertAIIgnored(t, r, filepath.Join(root, "brand-new-target.txt"), true)
	})
}

// TestInvalidateIgnoreDir_NestedIgnoreFileInvalidatesItsDirectory: a nested
// ignore file is forwarded as its DIRECTORY, so that directory's entry is
// dropped while the root's entry (and its rules) stays in place.
func TestInvalidateIgnoreDir_NestedIgnoreFileInvalidatesItsDirectory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newQuietManager()
		defer m.Shutdown()
		root := t.TempDir()
		pkg := filepath.Join(root, "pkg")
		if err := os.Mkdir(pkg, 0o755); err != nil {
			t.Fatal(err)
		}
		writeIgnoreFile(t, root, ".aiignore", "root-only.txt\n")
		writeIgnoreFile(t, pkg, ".aiignore", "nested.txt\n")
		for _, p := range []string{"root-only.txt", filepath.Join("pkg", "nested.txt"), filepath.Join("pkg", "other.txt")} {
			touchFile(t, root, p)
		}

		r, err := m.IgnoreResolver(root)
		if err != nil {
			t.Fatalf("IgnoreResolver: %v", err)
		}
		nested := filepath.Join(pkg, "nested.txt")
		other := filepath.Join(pkg, "other.txt")
		assertAIIgnored(t, r, nested, true)
		assertAIIgnored(t, r, other, false)

		writeIgnoreFile(t, pkg, ".aiignore", "other.txt\n")
		m.InvalidateIgnoreDir([]string{filepath.Join(pkg, ".aiignore")})

		assertAIIgnored(t, r, nested, false)
		assertAIIgnored(t, r, other, true)
		// The root's own rules are untouched by the nested forwarding.
		assertAIIgnored(t, r, filepath.Join(root, "root-only.txt"), true)
	})
}

// TestInvalidateIgnoreDir_ForwardsOnlyToContainingRoots: the changed file's
// directory is matched against every cached root; only the containing root's
// resolver is forwarded, and the other root keeps serving its cached entry.
func TestInvalidateIgnoreDir_ForwardsOnlyToContainingRoots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newQuietManager()
		defer m.Shutdown()
		rootA := t.TempDir()
		rootB := t.TempDir()
		for _, root := range []string{rootA, rootB} {
			writeIgnoreFile(t, root, ".aiignore", "secret.txt\n")
			touchFile(t, root, "secret.txt")
		}
		rA, err := m.IgnoreResolver(rootA)
		if err != nil {
			t.Fatalf("IgnoreResolver(A): %v", err)
		}
		rB, err := m.IgnoreResolver(rootB)
		if err != nil {
			t.Fatalf("IgnoreResolver(B): %v", err)
		}
		secretA := filepath.Join(rootA, "secret.txt")
		secretB := filepath.Join(rootB, "secret.txt")
		assertAIIgnored(t, rA, secretA, true)
		assertAIIgnored(t, rB, secretB, true)

		writeIgnoreFile(t, rootA, ".aiignore", "other.txt\n")
		writeIgnoreFile(t, rootB, ".aiignore", "other.txt\n")

		m.InvalidateIgnoreDir([]string{filepath.Join(rootA, ".aiignore")})
		assertAIIgnored(t, rA, secretA, false)
		assertAIIgnored(t, rB, secretB, true) // B was not forwarded: still stale

		m.InvalidateIgnoreDir([]string{filepath.Join(rootB, ".aiignore")})
		assertAIIgnored(t, rB, secretB, false)
	})
}

// TestInvalidateIgnoreDir_IgnoresNonIgnoreFilesAndEmptyInput: only
// .gitignore/.aiignore/.ignore changes are forwarded; empty batches and
// batches of regular files leave the cached entries (and their verdicts)
// untouched.
func TestInvalidateIgnoreDir_IgnoresNonIgnoreFilesAndEmptyInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newQuietManager()
		defer m.Shutdown()
		root := t.TempDir()
		writeIgnoreFile(t, root, ".aiignore", "secret.txt\n")
		touchFile(t, root, "secret.txt")
		touchFile(t, root, "main.go")

		r, err := m.IgnoreResolver(root)
		if err != nil {
			t.Fatalf("IgnoreResolver: %v", err)
		}
		secret := filepath.Join(root, "secret.txt")
		assertAIIgnored(t, r, secret, true)

		writeIgnoreFile(t, root, ".aiignore", "other.txt\n")
		m.InvalidateIgnoreDir(nil)
		m.InvalidateIgnoreDir([]string{})
		m.InvalidateIgnoreDir([]string{filepath.Join(root, "main.go"), filepath.Join(root, "README.md")})
		assertAIIgnored(t, r, secret, true) // nothing above was an ignore-file change

		m.InvalidateIgnoreDir([]string{filepath.Join(root, "src", "app.go"), filepath.Join(root, ".aiignore")})
		assertAIIgnored(t, r, secret, false) // the mixed batch carried the .aiignore
	})
}

// TestInvalidateIgnoreDir_NeverConstructsAResolver: forwarding touches only
// resolvers that already exist — nothing is evicted, warmed or rebuilt, so a
// change under a root no task has used yet constructs nothing.
func TestInvalidateIgnoreDir_NeverConstructsAResolver(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t)
	root := testWorkspacePath(t)
	var builds atomic.Int32
	m.ignoreResolverBuild = func(gotRoot string) (*ignore.Resolver, error) {
		builds.Add(1)
		return ignore.NewResolver(gotRoot)
	}

	m.InvalidateIgnoreDir([]string{filepath.Join(root, ".aiignore")})

	if got := builds.Load(); got != 0 {
		t.Fatalf("builds = %d, want 0 (forwarding must not construct resolvers)", got)
	}
}
