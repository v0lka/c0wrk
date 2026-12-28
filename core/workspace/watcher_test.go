package workspace

import (
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// Synchronization in this file is event-driven, never a fixed sleep: every
// assertion waits for the debounced onChange batch (writeUntilFlush /
// awaitFlush / awaitBatch) and the only timer is a hang watchdog. Negative
// assertions are expressed as batch contents — a path that must not reach
// onChange is asserted absent from the batch that a later real write flushes —
// because a bounded timer can never prove absence.

func TestNewWatcher_WatchesRoot(t *testing.T) {
	dir := t.TempDir()

	events, onChange := newEventChan()
	w, err := NewWatcher(dir, onChange)
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	// A file created in the root directory must reach onChange.
	file := filepath.Join(dir, "test.txt")
	writeUntilFlush(t, file, []byte("hello"), events, file)
}

func TestWatcher_WatchDir_UnwatchDir(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "subdir")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}

	events, onChange := newEventChan()
	w, err := NewWatcher(root, onChange)
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	// A subdirectory is not watched by construction (fsnotify is not
	// recursive): WatchDir is what makes its own files visible, so the file's
	// batch can only arrive through the WatchDir registration.
	if err := w.WatchDir(sub); err != nil {
		t.Fatalf("WatchDir: %v", err)
	}
	file := filepath.Join(sub, "file.txt")
	writeUntilFlush(t, file, []byte("data"), events, file)

	// UnwatchDir's effect is watch-list state, so it is observed directly: no
	// quiet window and no later event could prove it (the root watch still
	// reports the subdirectory's own mtime churn after the unwatch).
	if err := w.UnwatchDir(sub); err != nil {
		t.Fatalf("UnwatchDir: %v", err)
	}
	w.mu.Lock()
	_, stillWatched := w.watched[sub]
	w.mu.Unlock()
	if stillWatched {
		t.Fatal("UnwatchDir left the directory registered: a later WatchDir would short-circuit on the stale entry and never re-add the kernel watch")
	}
}

// TestWatcher_Debounce pins the coalescing contract: writes issued inside one
// debounce window arrive as a merged batch (an editor save + format must not
// be processed twice), and the batch carries the changed paths. The window is
// pinned wide (1s) so the ten back-to-back writes provably fall inside one
// window — real fsnotify and a real kernel, so no virtual clock applies, and
// no retry loop is needed: the batch is awaited and its contents asserted.
func TestWatcher_Debounce(t *testing.T) {
	dir := t.TempDir()
	const window = time.Second

	var gotEmpty atomic.Bool
	events, send := newEventChan()
	w, err := NewWatcherWithDebounce(dir, func(paths []string) {
		if len(paths) == 0 {
			gotEmpty.Store(true)
		}
		send(paths)
	}, window)
	if err != nil {
		t.Fatalf("NewWatcherWithDebounce: %v", err)
	}
	defer func() { _ = w.Close() }()

	// Prove delivery works before measuring coalescing, so a slow first event
	// cannot be mistaken for a debounce split.
	probe := filepath.Join(dir, "probe.txt")
	writeUntilFlush(t, probe, []byte("probe"), events, probe)

	// The burst: ten writes back to back, far inside one debounce window.
	names := make([]string, 10)
	want := make(map[string]struct{}, len(names))
	for i := range names {
		names[i] = filepath.Join(dir, "file"+strconv.Itoa(i)+".txt")
		want[names[i]] = struct{}{}
	}
	for _, name := range names {
		if err := os.WriteFile(name, []byte("data"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}

	// Coalescing is observed as one batch naming ALL of the burst's files: the
	// debounce timer restarts on every event, so the window in force merges
	// the whole burst. Per-event delivery (no debounce) cannot produce it.
	batch := awaitBatch(t, events)
	named := 0
	for _, p := range batch {
		if _, ok := want[p]; ok {
			named++
		}
	}
	if named != len(names) {
		t.Fatalf("debounced batch named %d of the burst's %d paths (batch: %q); rapid writes are no longer coalesced into one window", named, len(names), batch)
	}

	if gotEmpty.Load() {
		t.Error("expected changed paths to be passed to onChange (got empty)")
	}
}

func TestWatcher_Close(t *testing.T) {
	dir := t.TempDir()

	w, err := NewWatcher(dir, func(_ []string) {})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Double close should not panic.
	if err := w.Close(); err != nil {
		t.Fatalf("Double Close: %v", err)
	}
}

func TestWatcher_PathValidation(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	w, err := NewWatcher(root, func(_ []string) {})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	err = w.WatchDir(outside)
	if err == nil {
		t.Error("expected error when watching path outside root")
	}

	err = w.WatchTree(outside)
	if err == nil {
		t.Error("expected error when watchTree-ing path outside root")
	}
}

// TestWatcher_WatchTree_NestedDirs verifies the core fix for the research-panel
// bug: WatchTree recursively watches subdirectories so edits to deeply-nested
// files are detected. fsnotify is NOT recursive (it only reports events for
// explicitly-added directories, even on macOS), so without WatchTree a change
// in root/a/b/c/file.go goes unnoticed.
func TestWatcher_WatchTree_NestedDirs(t *testing.T) {
	root := t.TempDir()
	// Create a nested subtree before watching.
	deep := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	events, onChange := newEventChan()
	w, err := NewWatcher(root, onChange)
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	// WatchTree registers every existing directory synchronously, and the
	// write below waits for its own batch — no settle window is needed.
	if err := w.WatchTree(root); err != nil {
		t.Fatalf("WatchTree: %v", err)
	}

	// Edit a file three levels deep — must be detected now; without the
	// subtree registration fsnotify reports nothing and the write retries
	// until the deadline.
	file := filepath.Join(deep, "file.go")
	writeUntilFlush(t, file, []byte("x"), events, file)
}

// TestWatcher_WatchTree_AutoAddNewDir verifies that a directory created inside
// a recursive root after WatchTree is automatically added to the watch list,
// so a growing tree (e.g. a new R-NNN research project) stays fully watched.
func TestWatcher_WatchTree_AutoAddNewDir(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "research")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	events, onChange := newEventChan()
	w, err := NewWatcher(root, onChange)
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	// Report every directory that enters the watch set: the auto-add of a
	// nested directory runs on the mkdir's Create event, so the test parks on
	// the observer and writes the file only once the watch exists.
	added := make(chan string, 8)
	w.SetWatchObserver(func(dir string) {
		select {
		case added <- dir:
		default:
		}
	})

	if err := w.WatchTree(tree); err != nil {
		t.Fatalf("WatchTree: %v", err)
	}

	// Create a brand-new nested directory inside the watched tree.
	newDir := filepath.Join(tree, "R-002", "hypotheses")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatalf("MkdirAll new dir: %v", err)
	}
	// Park until the new directory is watched (hang watchdog only): the file
	// write below can then only be missed if the kernel dropped it.
	watchdog := time.NewTimer(15 * time.Second)
	defer watchdog.Stop()
	for live := false; !live; {
		select {
		case dir := <-added:
			live = dir == newDir
		case <-watchdog.C:
			t.Fatal("hang: the new nested directory never entered the watch set")
		}
	}
	file := filepath.Join(newDir, "H-001.md")
	writeUntilFlush(t, file, []byte("# H-001"), events, file)
}

// newEventChan returns a buffered channel and the onChange handler that
// forwards debounce batches into it. The send is non-blocking: a test that
// stopped reading (a failed assertion leaves batches undrained) must never
// wedge the watcher's event loop, and the buffered headroom keeps a burst's
// batches intact for the assertions that follow.
func newEventChan() (chan []string, ChangeHandler) {
	events := make(chan []string, 256)
	return events, func(paths []string) {
		select {
		case events <- paths:
		default:
		}
	}
}

// writeUntilFlush writes path and waits for the watcher to flush a debounce
// batch containing want. Delivery is event-driven: the kernel queues the
// event, fsnotify delivers it, the debounce window closes and the batch
// arrives — so the wait is a channel receive and the only timer is a hang
// watchdog. A batch that does not name want keeps the receive armed instead of
// rewriting the file.
func writeUntilFlush(t *testing.T, path string, data []byte, ch <-chan []string, want string) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	awaitFlush(t, ch, want)
}

// awaitFlush blocks (hang watchdog only) until a debounced onChange batch
// names want, and returns every path the watcher delivered so far. Callers
// assert on the returned paths — including paths that are supposed to be
// absent — instead of sampling a quiet window, which a bounded timer can never
// prove.
func awaitFlush(t *testing.T, ch <-chan []string, want string) []string {
	t.Helper()
	watchdog := time.NewTimer(15 * time.Second)
	defer watchdog.Stop()
	var seen []string
	for {
		select {
		case batch := <-ch:
			seen = append(seen, batch...)
			for _, p := range batch {
				if p == want {
					return seen
				}
			}
		case <-watchdog.C:
			t.Fatalf("hang: no onChange batch ever carried %s (delivered so far: %q)", want, seen)
		}
	}
}

// awaitBatch blocks (hang watchdog only) until the watcher flushes its next
// onChange batch and returns it. It never retries on a timer — the caller
// asserts on the batch it got.
func awaitBatch(t *testing.T, ch <-chan []string) []string {
	t.Helper()
	watchdog := time.NewTimer(15 * time.Second)
	defer watchdog.Stop()
	select {
	case batch := <-ch:
		return batch
	case <-watchdog.C:
		t.Fatal("hang: the watcher never flushed an onChange batch")
		return nil
	}
}

// TestNewWatcher_WatchesLinkedWorktreeGitDir pins the linked-worktree half of
// the .git watch: <tree>/.git is a regular "gitdir:" pointer file there, and
// the tree's own git metadata — the index (staging) and HEAD (commits, ref
// updates) — lives in the per-worktree git directory the pointer names,
// OUTSIDE the watched root (the layout `git worktree add` produces; the
// watcher root follows the session, so a managed tree is the common case).
// The pointer must be resolved and that directory watched, or agent-side git
// churn in the tree produces no events at all.
func TestNewWatcher_WatchesLinkedWorktreeGitDir(t *testing.T) {
	base := t.TempDir()
	commonDir := filepath.Join(base, "repo", ".git")
	wtGitDir := filepath.Join(commonDir, "worktrees", "wt-1")
	tree := filepath.Join(base, "agent-container", "wt-1")
	for _, d := range []string{wtGitDir, tree} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("MkdirAll %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatalf("write .git pointer: %v", err)
	}

	ch := make(chan []string, 64)
	w, err := NewWatcher(tree, func(paths []string) { ch <- paths })
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	// `git add` in the managed tree rewrites the per-worktree index — the
	// event must arrive even though the path is outside the watcher root.
	index := filepath.Join(wtGitDir, "index")
	writeUntilFlush(t, index, []byte("index"), ch, index)

	// A commit/checkout updates HEAD the same way.
	head := filepath.Join(wtGitDir, "HEAD")
	writeUntilFlush(t, head, []byte("ref: refs/heads/main\n"), ch, head)
}

// TestNewWatcher_MalformedGitPointerFailsSoft: an unparseable .git entry must
// not fail watcher construction — the working-tree watch keeps working and
// only the git-metadata watch is skipped (best-effort, logged).
func TestNewWatcher_MalformedGitPointerFailsSoft(t *testing.T) {
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir:\n"), 0o644); err != nil {
		t.Fatalf("write .git pointer: %v", err)
	}

	ch := make(chan []string, 64)
	w, err := NewWatcher(tree, func(paths []string) { ch <- paths })
	if err != nil {
		t.Fatalf("NewWatcher must tolerate a malformed .git pointer: %v", err)
	}
	defer func() { _ = w.Close() }()

	f := filepath.Join(tree, "file.txt")
	writeUntilFlush(t, f, []byte("x"), ch, f)
}
