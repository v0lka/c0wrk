package session

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/fl1nt/ignore"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// resolvedTempDir returns a symlink-resolved temp dir, the form ignoreRootKey
// derives (macOS /var → /private/var), so a test can compare roots with
// Resolver.Root() and the builder seam's argument.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir := runtimeTempDir(t)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	return resolved
}

// newIgnoreTestManager is testManager with the manager's logger discarded:
// the t.Cleanup Shutdown record must not land in the test output.
func newIgnoreTestManager(t *testing.T) (manager *Manager, events chan Event, agentDir string) {
	t.Helper()
	manager, events, agentDir = testManager(t)
	manager.SetLogger(slog.New(slog.DiscardHandler))
	return manager, events, agentDir
}

// newQuietManager is a bare manager for synctest bubbles (no agent dir, no
// sessions) with its logger discarded, for the same reason.
func newQuietManager() *Manager {
	m := NewManager(nil, func(Event) {}, "")
	m.SetLogger(slog.New(slog.DiscardHandler))
	return m
}

// IgnoreResolver is the synchronous entry point over the manager's per-root
// lazy resolvers (the file tree's ListDirectory), while injectIgnoreChecker
// gathers them for the agent path. These tests pin the
// one-resolver-per-physical-root, error-retry and fail-closed construction
// contract of the lazy model (specs/decisions/162).

func TestIgnoreResolver_BuildsOnceAndCaches(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t)
	root := t.TempDir()

	var builds atomic.Int32
	m.ignoreResolverBuild = func(gotRoot string) (*ignore.Resolver, error) {
		builds.Add(1)
		return ignore.NewResolver(gotRoot)
	}

	r1, err := m.IgnoreResolver(root)
	if err != nil {
		t.Fatalf("first call: %v", err)
	}
	r2, err := m.IgnoreResolver(root)
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if r1 != r2 {
		t.Fatal("expected the same cached resolver instance")
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("builds = %d, want 1", got)
	}
}

// TestIgnoreResolver_SymlinkAliasSharesResolver: a root reached through a
// symlink and through its physical path share one resolver, keyed by the
// symlink-resolved root.
func TestIgnoreResolver_SymlinkAliasSharesResolver(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t)
	base := resolvedTempDir(t)
	physical := filepath.Join(base, "real")
	link := filepath.Join(base, "link")
	if err := os.Mkdir(physical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}

	var builds atomic.Int32
	m.ignoreResolverBuild = func(gotRoot string) (*ignore.Resolver, error) {
		builds.Add(1)
		return ignore.NewResolver(gotRoot)
	}

	viaLink, err := m.IgnoreResolver(link)
	if err != nil {
		t.Fatalf("IgnoreResolver(link): %v", err)
	}
	viaPhysical, err := m.IgnoreResolver(physical)
	if err != nil {
		t.Fatalf("IgnoreResolver(physical): %v", err)
	}
	if viaLink != viaPhysical {
		t.Fatal("a symlink alias must resolve to the same cached resolver")
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("builds = %d, want 1", got)
	}
	if got := viaLink.Root(); got != physical {
		t.Fatalf("resolver root = %q, want the physical path %q", got, physical)
	}
}

// TestIgnoreResolver_BuildErrorNotCached: a failed construction is returned
// to its caller and leaves no entry behind, so the next call retries.
func TestIgnoreResolver_BuildErrorNotCached(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t)
	root := t.TempDir()

	var builds atomic.Int32
	buildErr := errors.New("resolve failed")
	m.ignoreResolverBuild = func(gotRoot string) (*ignore.Resolver, error) {
		if builds.Add(1) == 1 {
			return nil, buildErr
		}
		return ignore.NewResolver(gotRoot)
	}

	if _, err := m.IgnoreResolver(root); !errors.Is(err, buildErr) {
		t.Fatalf("first call err = %v, want %v", err, buildErr)
	}
	r, err := m.IgnoreResolver(root)
	if err != nil {
		t.Fatalf("second call must retry the build, got %v", err)
	}
	if r == nil {
		t.Fatal("second call must return the built resolver")
	}
	if got := builds.Load(); got != 2 {
		t.Fatalf("builds = %d, want 2", got)
	}
}

func TestIgnoreResolver_EmptyRootErrors(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t)
	m.ignoreResolverBuild = func(string) (*ignore.Resolver, error) {
		t.Error("an empty root must be rejected before any build")
		return nil, errors.New("unexpected build")
	}
	if _, err := m.IgnoreResolver(""); err == nil {
		t.Fatal("an empty root must fail")
	}
}

// denyDirAccess removes every permission bit from dir and skips the test
// when the platform does not let mode bits deny access (Windows maps them
// onto the read-only attribute, which neither stops a directory being read
// nor its children being looked up; a privileged user bypasses them
// everywhere). The probe asks for a permission error on a child of dir, so
// a test asserting fail-closed behaviour under the directory is skipped
// instead of failing on a platform that cannot produce one.
func denyDirAccess(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Skipf("cannot deny access by mode on this platform: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := os.Lstat(filepath.Join(dir, "probe")); !errors.Is(err, os.ErrPermission) {
		t.Skip("mode bits do not deny directory access on this platform")
	}
}

// TestInjectIgnoreChecker_UnreadableSubtreeAttachesChecker is the property
// the retired asynchronous build existed for: a root containing an unreadable
// directory — the shape that failed the eager walk or ran for minutes, which
// sent SendMessage without a checker and burned CPU — gets its checker on
// the very call (construction never walks), the root's own rules apply, and
// every query under the unreadable subtree fails closed.
func TestInjectIgnoreChecker_UnreadableSubtreeAttachesChecker(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t)
	root := testWorkspacePath(t)
	if err := os.WriteFile(filepath.Join(root, ".aiignore"), []byte("secret.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"keep.txt", "secret.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	denyDirAccess(t, locked)

	ctx := m.injectIgnoreChecker(context.Background(), &Session{WorkspacePath: root}, nil)

	multi, ok := sdktools.IgnoreCheckerFrom(ctx).(*ignore.Multi)
	if !ok || multi == nil {
		t.Fatalf("expected an *ignore.Multi checker, got %T", sdktools.IgnoreCheckerFrom(ctx))
	}
	if !multi.IgnoredByAIIgnore(filepath.Join(root, "secret.txt"), false) {
		t.Error("the root's .aiignore must apply")
	}
	if multi.IgnoredByAIIgnore(filepath.Join(root, "keep.txt"), false) {
		t.Error("keep.txt must not be ignored")
	}
	// Fail closed under the unreadable subtree, on both queries.
	lockedFile := filepath.Join(locked, "file.txt")
	if !multi.IgnoredByAIIgnore(lockedFile, false) {
		t.Error("IgnoredByAIIgnore under an unreadable directory must fail closed")
	}
	if !multi.Ignored(lockedFile, false) {
		t.Error("Ignored under an unreadable directory must fail closed")
	}
}

// TestInjectIgnoreChecker_SkipsFailedRootKeepsOthers: one root whose
// resolver cannot be built drops only itself; the survivors still form the
// checker.
func TestInjectIgnoreChecker_SkipsFailedRootKeepsOthers(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t)
	good := resolvedTempDir(t)
	bad := resolvedTempDir(t)
	buildErr := errors.New("boom")
	m.ignoreResolverBuild = func(root string) (*ignore.Resolver, error) {
		if root == bad {
			return nil, buildErr
		}
		return ignore.NewResolver(root)
	}

	ctx := m.injectIgnoreChecker(context.Background(),
		&Session{WorkspacePath: good},
		[]core.WorkDirectory{{Path: bad}})

	multi, ok := sdktools.IgnoreCheckerFrom(ctx).(*ignore.Multi)
	if !ok || multi == nil {
		t.Fatalf("expected an *ignore.Multi checker, got %T", sdktools.IgnoreCheckerFrom(ctx))
	}
	got := multi.Resolvers()
	if len(got) != 1 || got[0].Root() != good {
		t.Fatalf("checker resolvers = %v, want only the good root's resolver", got)
	}
}

// TestInjectIgnoreChecker_NoRootsLeavesContextUnchanged: without a workspace
// or work directories nothing is built and no checker is attached.
func TestInjectIgnoreChecker_NoRootsLeavesContextUnchanged(t *testing.T) {
	m, _, _ := newIgnoreTestManager(t)
	m.ignoreResolverBuild = func(string) (*ignore.Resolver, error) {
		t.Error("no build may run without roots")
		return nil, errors.New("unexpected build")
	}

	ctx := m.injectIgnoreChecker(context.Background(), &Session{}, nil)
	if sdktools.IgnoreCheckerFrom(ctx) != nil {
		t.Fatal("no checker must be attached without roots")
	}
}
