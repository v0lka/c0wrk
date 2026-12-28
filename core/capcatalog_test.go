package core

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/skills"
)

// fakeDirWatcher stands in for the workspace watcher: it records WatchDir
// registrations and lets a test fire the debounced change callback itself, so
// the catalog's invalidation protocol runs without OS timing. The real
// fsnotify path (one batch → one event → one rescan) is covered in
// backend/frontend_api_skills_test.go, where core/workspace is importable.
type fakeDirWatcher struct {
	root     string
	onChange func([]string)

	mu      sync.Mutex
	watched []string
	closes  int
}

func (w *fakeDirWatcher) WatchDir(path string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watched = append(w.watched, path)
	return nil
}

func (w *fakeDirWatcher) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closes++
	return nil
}

// fire reports one debounced change batch for the watched directory.
func (w *fakeDirWatcher) fire() { w.onChange([]string{filepath.Join(w.root, "x", "SKILL.md")}) }

// watchedDir reports whether path is among the registered WatchDir paths.
func (w *fakeDirWatcher) watchedDir(path string) bool {
	for _, got := range w.watchedDirs() {
		if got == path {
			return true
		}
	}
	return false
}

// watchCount counts how many times path was registered — the re-issue the
// catalog owes a path whose kernel watch the watcher forgot.
func (w *fakeDirWatcher) watchCount(path string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, got := range w.watched {
		if got == path {
			n++
		}
	}
	return n
}

// forget drops a registered path, modelling the workspace watcher's
// Remove/Rename bookkeeping: the kernel dropped the watch and the watcher
// deleted its `watched` entry, so only a fresh WatchDir restores it.
func (w *fakeDirWatcher) forget(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	kept := w.watched[:0]
	for _, got := range w.watched {
		if got != path {
			kept = append(kept, got)
		}
	}
	w.watched = kept
}

// closeCount reports how many times the watcher was closed.
func (w *fakeDirWatcher) closeCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closes
}

func (w *fakeDirWatcher) watchedDirs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.watched...)
}

// fakeWatcherFactory is a DirWatcherFactory whose watchers a test can fire.
type fakeWatcherFactory struct {
	mu       sync.Mutex
	watchers map[string]*fakeDirWatcher
	failFor  map[string]error // roots whose watcher creation fails
	calls    map[string]int   // creation attempts per root, failed ones included
}

func newFakeWatcherFactory() *fakeWatcherFactory {
	return &fakeWatcherFactory{
		watchers: map[string]*fakeDirWatcher{},
		failFor:  map[string]error{},
		calls:    map[string]int{},
	}
}

func (f *fakeWatcherFactory) new(root string, onChange func([]string), _ *slog.Logger) (DirWatcher, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[root]++
	if err := f.failFor[root]; err != nil {
		return nil, err
	}
	w := &fakeDirWatcher{root: root, onChange: onChange}
	f.watchers[root] = w
	return w, nil
}

// attempts reports how many watcher creations were tried for root.
func (f *fakeWatcherFactory) attempts(root string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[root]
}

func (f *fakeWatcherFactory) watcher(root string) *fakeDirWatcher {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.watchers[root]
}

// changeLog records the catalog's change callbacks.
type changeLog struct {
	mu    sync.Mutex
	calls []string // "kind:dir"
}

func (l *changeLog) handle(kind CapabilityKind, dir string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, kindName(kind)+":"+dir)
}

func (l *changeLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

func kindName(kind CapabilityKind) string {
	switch kind {
	case CapabilitySkills:
		return "skills"
	case CapabilityAgents:
		return "agents"
	default:
		return "both"
	}
}

// newTestCatalog builds a catalog over the fake factory with its change
// handler wired to a log.
func newTestCatalog(t *testing.T, ff *fakeWatcherFactory) (*CapabilityCatalog, *changeLog) {
	t.Helper()
	cat := NewCapabilityCatalog(quietLogger(), ff.new)
	log := &changeLog{}
	cat.SetChangeHandler(log.handle)
	t.Cleanup(cat.Close)
	return cat, log
}

// catalogBuilder returns a zero-value builder whose discovery goes through
// cat, with the given shared skill and agent dirs.
func catalogBuilder(cat *CapabilityCatalog, skillDirs, agentDirs []string) *OrchestratorBuilder {
	b := &OrchestratorBuilder{logger: quietLogger()}
	b.SetSkillDirs(skillDirs)
	b.SetAgentDirs(agentDirs)
	b.SetCapabilityCatalog(cat)
	return b
}

func writeTestAgent(t *testing.T, dir, name, desc string) {
	t.Helper()
	agentDir := filepath.Join(dir, name)
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", agentDir, err)
	}
	md := "---\nname: " + name + "\ndescription: \"" + desc + "\"\n---\n\nBody.\n"
	if err := os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte(md), 0o644); err != nil {
		t.Fatalf("write AGENT.md: %v", err)
	}
}

// TestCapabilityCatalog_ScansOncePerSetAcrossSessions pins the contract the
// catalog exists for: fifteen session builds and fifteen listing/resolving
// reads over one discovery set cost ONE scan of each of its directories, and
// every session shares the same read-only manager instance. Agents are
// symmetric.
func TestCapabilityCatalog_ScansOncePerSetAcrossSessions(t *testing.T) {
	ws := t.TempDir()
	projectSkills := filepath.Join(ws, ".agents", "skills")
	writeTestSkill(t, projectSkills, "project-skill", "Project")
	globalSkills := t.TempDir()
	writeTestSkill(t, globalSkills, "global-skill", "Global")
	projectAgents := filepath.Join(ws, AgentsRelativePath)
	writeTestAgent(t, projectAgents, "reviewer", "Reviews")
	globalAgents := t.TempDir()
	writeTestAgent(t, globalAgents, "global-agent", "Global")

	cat, _ := newTestCatalog(t, newFakeWatcherFactory())
	b := catalogBuilder(cat, []string{globalSkills}, []string{globalAgents})

	var firstSkill *skills.SkillManager
	var firstAgent *agents.AgentManager
	for i := 0; i < 15; i++ {
		sm := b.buildSessionSkillManager(ws, ws, quietLogger())
		if sm == nil {
			t.Fatal("buildSessionSkillManager returned nil")
		}
		if i == 0 {
			firstSkill = sm
		} else if sm != firstSkill {
			t.Fatal("sessions did not share the cached SkillManager instance")
		}
		if _, ok := sm.Get("project-skill"); !ok {
			t.Fatal("project-skill not resolvable from the session manager")
		}
		if _, ok := sm.Get("global-skill"); !ok {
			t.Fatal("global-skill not resolvable from the session manager")
		}
		if got := skillNamesFor(t, b.GetSkillDescriptors(b.SkillDirsForWorkspace(ws, ws))); !reflect.DeepEqual(got, []string{"global-skill", "project-skill"}) {
			t.Fatalf("GetSkillDescriptors = %v", got)
		}
		if _, err := b.ResolveSkillResourcePath(ws, "project-skill", "SKILL.md"); err != nil {
			t.Fatalf("ResolveSkillResourcePath: %v", err)
		}
		am := b.buildSessionAgentManager(ws, quietLogger())
		if am == nil {
			t.Fatal("buildSessionAgentManager returned nil")
		}
		if i == 0 {
			firstAgent = am
		} else if am != firstAgent {
			t.Fatal("sessions did not share the cached AgentManager instance")
		}
		if got := len(b.GetAgentDescriptors(b.AgentDirsForWorkspace(ws))); got != 2 {
			t.Fatalf("GetAgentDescriptors = %d entries, want project + global", got)
		}
	}
	for _, dir := range []string{projectSkills, globalSkills, projectAgents, globalAgents} {
		if n := cat.ScansFor(dir); n != 1 {
			t.Fatalf("scans of %s after 15 sessions = %d, want 1", dir, n)
		}
	}
}

// TestCapabilityCatalog_InvalidationIsPerDirectory: a change in one directory
// drops only the sets built over it — a sibling set sharing the global dir
// keeps its entry — and notifies exactly once, for that directory's family.
func TestCapabilityCatalog_InvalidationIsPerDirectory(t *testing.T) {
	dirA := t.TempDir()
	writeTestSkill(t, dirA, "a-skill", "A")
	dirB := t.TempDir()
	writeTestSkill(t, dirB, "b-skill", "B")
	global := t.TempDir()
	writeTestSkill(t, global, "global-skill", "Global")

	ff := newFakeWatcherFactory()
	cat, log := newTestCatalog(t, ff)
	setA := dedupeSkillDirs([]string{dirA, global})
	setB := dedupeSkillDirs([]string{dirB, global})

	cat.SkillDescriptors(setA)
	cat.SkillDescriptors(setB)
	wantScans(t, cat, map[string]int{dirA: 1, dirB: 1, global: 2})

	ff.watcher(dirA).fire()
	if got := log.snapshot(); !reflect.DeepEqual(got, []string{"skills:" + dirA}) {
		t.Fatalf("change callbacks = %v, want exactly one for %s", got, dirA)
	}

	// Rebuilding A rescans A and the global dir it shares; B stays cached.
	cat.SkillDescriptors(setA)
	wantScans(t, cat, map[string]int{dirA: 2, dirB: 1, global: 3})
	cat.SkillDescriptors(setB)
	wantScans(t, cat, map[string]int{dirA: 2, dirB: 1, global: 3})

	// An explicit Refresh-style invalidation of B is silent and drops only B.
	cat.InvalidateSkillDirs([]string{dirB})
	cat.SkillDescriptors(setB)
	wantScans(t, cat, map[string]int{dirA: 2, dirB: 2, global: 4})
	if got := log.snapshot(); len(got) != 1 {
		t.Fatalf("InvalidateSkillDirs must not notify, got %v", got)
	}
}

// TestCapabilityCatalog_ChangeRescansExactlyOnceOnNextRead: the callback
// invalidates lazily — no scan until the next read, then exactly one.
func TestCapabilityCatalog_ChangeRescansExactlyOnceOnNextRead(t *testing.T) {
	dir := t.TempDir()
	writeTestSkill(t, dir, "s", "v1")
	ff := newFakeWatcherFactory()
	cat, _ := newTestCatalog(t, ff)

	cat.SkillDescriptors([]string{dir})
	ff.watcher(dir).fire()
	ff.watcher(dir).fire() // a second batch before any read: still one rebuild
	wantScans(t, cat, map[string]int{dir: 1})

	cat.SkillDescriptors([]string{dir})
	cat.SkillDescriptors([]string{dir})
	wantScans(t, cat, map[string]int{dir: 2})
}

// TestCapabilityCatalog_LateDirectoryPickedUpOnFirstAccess: a directory that
// does not exist at the first read is scanned as empty; the first read after
// it appears rescans, sees its content and starts its watcher.
func TestCapabilityCatalog_LateDirectoryPickedUpOnFirstAccess(t *testing.T) {
	late := filepath.Join(t.TempDir(), "late-skills")
	ff := newFakeWatcherFactory()
	cat, _ := newTestCatalog(t, ff)
	cat.WatchSkillDirs([]string{late})
	if w := ff.watcher(late); w != nil {
		t.Fatal("a missing directory must not get a watcher")
	}

	if got := cat.SkillDescriptors([]string{late}); len(got) != 0 {
		t.Fatalf("descriptors before the directory exists = %v", got)
	}
	writeTestSkill(t, late, "late-skill", "Late")
	got := cat.SkillDescriptors([]string{late})
	if names := skillNamesFor(t, got); !reflect.DeepEqual(names, []string{"late-skill"}) {
		t.Fatalf("descriptors after the directory appeared = %v, want the late skill", names)
	}
	if w := ff.watcher(late); w == nil {
		t.Fatal("the directory must be watched from the read that found it")
	} else if !w.watchedDir(filepath.Join(late, "late-skill")) {
		t.Fatalf("the immediate skill subdirectory must be watched, got %v", w.watchedDirs())
	}
	wantScans(t, cat, map[string]int{late: 2})
}

// TestCapabilityCatalog_InvalidatePathsCoversOnlyUnwatchedDirs: the
// workspace-watcher fallback acts only on known directories without their own
// watcher, reports their families, and leaves watched ones to their watcher.
func TestCapabilityCatalog_InvalidatePathsCoversOnlyUnwatchedDirs(t *testing.T) {
	unwatched := t.TempDir()
	writeTestSkill(t, unwatched, "u", "U")
	writeTestAgent(t, unwatched, "ua", "UA")
	watched := t.TempDir()
	writeTestSkill(t, watched, "w", "W")
	unrelated := t.TempDir()
	ff := newFakeWatcherFactory()
	ff.failFor[unwatched] = errors.New("fsnotify: too many open files")
	cat, _ := newTestCatalog(t, ff)

	cat.SkillDescriptors([]string{unwatched})
	cat.AgentDescriptors([]string{unwatched})
	cat.SkillDescriptors([]string{watched})

	// A path under the unwatched directory invalidates both of its families.
	kinds := cat.InvalidatePaths([]string{filepath.Join(unwatched, "u", "SKILL.md")})
	if kinds != CapabilitySkills|CapabilityAgents {
		t.Fatalf("kinds = %v, want skills+agents", kinds)
	}
	cat.SkillDescriptors([]string{unwatched})
	cat.AgentDescriptors([]string{unwatched})
	wantScans(t, cat, map[string]int{unwatched: 4}) // 2 per family

	// A path under the watched directory is that watcher's business.
	if kinds := cat.InvalidatePaths([]string{filepath.Join(watched, "w", "SKILL.md")}); kinds != 0 {
		t.Fatalf("watched directory must be skipped, got kinds %v", kinds)
	}
	// Unknown paths touch nothing.
	if kinds := cat.InvalidatePaths([]string{filepath.Join(unrelated, "x.md"), ""}); kinds != 0 {
		t.Fatalf("unknown path must touch nothing, got kinds %v", kinds)
	}
	cat.SkillDescriptors([]string{watched})
	wantScans(t, cat, map[string]int{watched: 1})
}

// TestCapabilityCatalog_WatchFailureRetriesAfterBackoff: a failed watcher
// creation never blocks discovery, the backoff keeps lookups from retrying on
// every read, and the window's expiry retries the creation until it succeeds
// — the path that leaves a directory unwatched until restart if it never
// retries (ADR-168 D3).
func TestCapabilityCatalog_WatchFailureRetriesAfterBackoff(t *testing.T) {
	dir := t.TempDir()
	writeTestSkill(t, dir, "s", "S")
	ff := newFakeWatcherFactory()
	ff.failFor[dir] = errors.New("boom")
	cat, _ := newTestCatalog(t, ff)
	cat.watchRetryBackoff = time.Hour // a closed window: no read may retry

	if got := cat.SkillDescriptors([]string{dir}); len(got) != 1 {
		t.Fatalf("descriptors = %v with a failing watcher", got)
	}
	if got := cat.SkillDescriptors([]string{dir}); len(got) != 1 {
		t.Fatalf("second read = %v", got)
	}
	wantScans(t, cat, map[string]int{dir: 1})
	// Still within the backoff: the failure is not retried, the entry stays.
	if got := ff.attempts(dir); got != 1 {
		t.Fatalf("watcher creation attempts inside the backoff = %d, want 1 (not retried per read)", got)
	}
	if w := ff.watcher(dir); w != nil {
		t.Fatal("watcher must not be retried inside the backoff window")
	}

	// The window expires and the failure was transient: the next lookup
	// retries and the directory is watched again — without a rescan, since
	// nothing in the directory changed.
	delete(ff.failFor, dir)
	cat.watchRetryBackoff = 0
	if got := cat.SkillDescriptors([]string{dir}); len(got) != 1 {
		t.Fatalf("read after the window = %v", got)
	}
	if w := ff.watcher(dir); w == nil {
		t.Fatal("a lookup after the backoff must retry the watcher creation")
	}
	if got := ff.attempts(dir); got != 2 {
		t.Fatalf("watcher creation attempts after the retry = %d, want 2", got)
	}
	wantScans(t, cat, map[string]int{dir: 1})
}

// TestCapabilityCatalog_AppearanceRescansWithoutAWatcher: a directory that
// appears while its watcher CANNOT be created still fails gensCurrent and is
// rescanned — the appearance bookkeeping must not sit behind the watcher
// attempt, or the set built while the directory was missing would be served
// for good (ADR-168 D3).
func TestCapabilityCatalog_AppearanceRescansWithoutAWatcher(t *testing.T) {
	late := filepath.Join(t.TempDir(), "late-skills")
	ff := newFakeWatcherFactory()
	ff.failFor[late] = errors.New("fsnotify: too many open files")
	cat, _ := newTestCatalog(t, ff)

	if got := cat.SkillDescriptors([]string{late}); len(got) != 0 {
		t.Fatalf("descriptors before the directory exists = %v", got)
	}
	writeTestSkill(t, late, "late-skill", "Late")
	got := cat.SkillDescriptors([]string{late})
	if names := skillNamesFor(t, got); !reflect.DeepEqual(names, []string{"late-skill"}) {
		t.Fatalf("descriptors after the directory appeared (watcher refused) = %v, want the late skill", names)
	}
	if w := ff.watcher(late); w != nil {
		t.Fatal("no watcher may exist for a directory whose creation the factory refused")
	}
	wantScans(t, cat, map[string]int{late: 2})
}

// TestCapabilityCatalog_DisappearanceInvalidatesCachedSets: a directory the
// read path observes to be gone drops the sets built over it — a cached set
// must never keep serving a deleted directory's skills (ADR-168 D2).
func TestCapabilityCatalog_DisappearanceInvalidatesCachedSets(t *testing.T) {
	// A nil factory: no watcher reports the removal, so the read probe is the
	// only observer.
	dir := filepath.Join(t.TempDir(), "skills")
	writeTestSkill(t, dir, "gone-skill", "Gone")
	cat := NewCapabilityCatalog(quietLogger(), nil)
	t.Cleanup(cat.Close)

	if got := skillNamesFor(t, cat.SkillDescriptors([]string{dir})); !reflect.DeepEqual(got, []string{"gone-skill"}) {
		t.Fatalf("descriptors = %v, want gone-skill", got)
	}
	wantScans(t, cat, map[string]int{dir: 1})

	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if got := cat.SkillDescriptors([]string{dir}); len(got) != 0 {
		t.Fatalf("descriptors after the directory was deleted = %v, want none", got)
	}
	wantScans(t, cat, map[string]int{dir: 2})

	// Re-created: its content is picked up again.
	writeTestSkill(t, dir, "gone-skill", "Back")
	if got := skillNamesFor(t, cat.SkillDescriptors([]string{dir})); !reflect.DeepEqual(got, []string{"gone-skill"}) {
		t.Fatalf("descriptors after the directory came back = %v, want gone-skill", got)
	}
	wantScans(t, cat, map[string]int{dir: 3})
}

// TestCapabilityCatalog_ReissuesDroppedWatches: the watcher forgets a path
// whose kernel watch a Remove/Rename dropped and its WatchDir is the only way
// back, so the catalog re-issues the root and its immediate subdirectories on
// every change — not only for paths it has not registered before (ADR-168
// D3: subdirectories are re-registered before every scan and on every change).
func TestCapabilityCatalog_ReissuesDroppedWatches(t *testing.T) {
	dir := t.TempDir()
	writeTestSkill(t, dir, "s", "S")
	sub := filepath.Join(dir, "s")
	ff := newFakeWatcherFactory()
	cat, _ := newTestCatalog(t, ff)

	cat.SkillDescriptors([]string{dir})
	w := ff.watcher(dir)
	if w == nil || !w.watchedDir(sub) {
		t.Fatalf("the immediate subdirectory must be watched from the first scan, got %v", w.watchedDirs())
	}

	// The kernel dropped both watches (a delete+recreate the watcher saw as a
	// Remove/Rename): the next change batch must re-issue them.
	w.forget(sub)
	w.forget(dir)
	before := w.watchCount(sub)
	w.fire()

	if !w.watchedDir(sub) {
		t.Fatalf("subdirectory watch was not re-issued after a change, got %v", w.watchedDirs())
	}
	if got := w.watchCount(sub); got <= before {
		t.Fatalf("subdirectory WatchDir calls = %d, want a re-issue past %d", got, before)
	}
	if !w.watchedDir(dir) {
		t.Fatalf("the root's own watch was not re-issued after a change, got %v", w.watchedDirs())
	}
}

// TestCapabilityCatalog_PrecedenceUnchanged pins discovery priority through
// the catalog: project-local outranks the framework dir, which outranks the
// shared base dirs — for skills and for agents.
func TestCapabilityCatalog_PrecedenceUnchanged(t *testing.T) {
	ws := t.TempDir()
	writeTestSkill(t, filepath.Join(ws, ".claude", "skills"), "dup", "Framework copy")
	writeTestSkill(t, filepath.Join(ws, ".agents", "skills"), "dup", "Project copy")
	globalSkills := t.TempDir()
	writeTestSkill(t, globalSkills, "dup", "Stale global copy")
	globalAgents := t.TempDir()
	writeTestAgent(t, globalAgents, "reviewer", "Global agent")
	writeTestAgent(t, filepath.Join(ws, AgentsRelativePath), "reviewer", "Project agent")

	cat, _ := newTestCatalog(t, newFakeWatcherFactory())
	b := catalogBuilder(cat, []string{globalSkills}, []string{globalAgents})

	sm := b.buildSessionSkillManager(ws, ws, quietLogger())
	s, ok := sm.Get("dup")
	if !ok || s.Metadata.Description != "Project copy" {
		t.Fatalf("skill precedence through the catalog = %q (ok=%v), want the project copy", s.Metadata.Description, ok)
	}
	am := b.buildSessionAgentManager(ws, quietLogger())
	a, ok := am.Get("reviewer")
	if !ok || a.Metadata.Description != "Project agent" {
		t.Fatalf("agent precedence through the catalog = %q (ok=%v), want the project agent", a.Metadata.Description, ok)
	}
}

// TestCapabilityCatalog_CloseIsIdempotentAndKeepsServing: Close stops every
// watcher once; later reads still return correct managers, uncached.
func TestCapabilityCatalog_CloseIsIdempotentAndKeepsServing(t *testing.T) {
	dir := t.TempDir()
	writeTestSkill(t, dir, "s", "S")
	ff := newFakeWatcherFactory()
	cat, _ := newTestCatalog(t, ff)
	cat.SkillDescriptors([]string{dir})
	w := ff.watcher(dir)

	cat.Close()
	cat.Close()
	if w.closeCount() != 1 {
		t.Fatalf("watcher closed %d times, want 1", w.closeCount())
	}
	sm1 := cat.SkillManager([]string{dir})
	sm2 := cat.SkillManager([]string{dir})
	if sm1 == nil || sm1 == sm2 {
		t.Fatal("after Close every read must scan afresh (distinct uncached managers)")
	}
	if got := skillNamesFor(t, sm1.List()); !reflect.DeepEqual(got, []string{"s"}) {
		t.Fatalf("post-close read = %v", got)
	}
	wantScans(t, cat, map[string]int{dir: 1})
}

// TestCapabilityCatalog_NilFactoryCachesWithoutWatching: a catalog without a
// watcher factory still serves the one-scan contract and honours the explicit
// invalidation paths.
func TestCapabilityCatalog_NilFactoryCachesWithoutWatching(t *testing.T) {
	dir := t.TempDir()
	writeTestSkill(t, dir, "s", "v1")
	cat := NewCapabilityCatalog(quietLogger(), nil)
	t.Cleanup(cat.Close)

	cat.SkillDescriptors([]string{dir})
	cat.SkillDescriptors([]string{dir})
	wantScans(t, cat, map[string]int{dir: 1})
	if kinds := cat.InvalidatePaths([]string{filepath.Join(dir, "s", "SKILL.md")}); kinds != CapabilitySkills {
		t.Fatalf("without watchers InvalidatePaths must cover the dir, got %v", kinds)
	}
	cat.SkillDescriptors([]string{dir})
	wantScans(t, cat, map[string]int{dir: 2})
}

func wantScans(t *testing.T, cat *CapabilityCatalog, want map[string]int) {
	t.Helper()
	for dir, n := range want {
		if got := cat.ScansFor(dir); got != n {
			t.Fatalf("scans of %s = %d, want %d", dir, got, n)
		}
	}
}

type rootOnlyWatcher struct{ *fakeDirWatcher }

func (w rootOnlyWatcher) WatchDir(path string) error {
	if path != w.root {
		return os.ErrPermission
	}
	return w.fakeDirWatcher.WatchDir(path)
}

func newRootOnlyCatalog(t *testing.T) *CapabilityCatalog {
	t.Helper()
	cat := NewCapabilityCatalog(quietLogger(), func(root string, onChange func([]string), _ *slog.Logger) (DirWatcher, error) {
		return rootOnlyWatcher{&fakeDirWatcher{root: root, onChange: onChange}}, nil
	})
	t.Cleanup(cat.Close)
	return cat
}

func TestCapabilityCatalog_UnwatchedDefinitions(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "review")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cat := newRootOnlyCatalog(t)
	dirs := []string{root}
	check := func(want string, scans int) {
		t.Helper()
		for range 2 {
			got, ok := cat.AgentManager(dirs).Get("review")
			if ok != (want != "") || (ok && got.Metadata.Description != want) {
				t.Fatalf("profile = %v (ok=%v), want description %q", got, ok, want)
			}
		}
		if n := cat.ScansFor(root); n != scans {
			t.Fatalf("scans = %d, want %d", n, scans)
		}
	}
	check("", 1)
	writeTestAgent(t, root, "review", "Before")
	if cached, ok := cat.CachedAgentDescriptors(dirs); !ok || len(cached) != 0 {
		t.Fatal("diagnostics must not probe for changes")
	}
	check("Before", 2)

	// A replacement can preserve both size and modification time.
	path := filepath.Join(dir, "AGENT.md")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	writeTestAgent(t, stage, "review", "Second")
	replacement := filepath.Join(stage, "review", "AGENT.md")
	if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	check("Second", 3)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("", 4)
	writeTestAgent(t, root, "review", "Restored")
	check("Restored", 5)
}

// A checkout can restore a dangling target and then edit just the instructions,
// leaving the visible descriptors and even the file lengths unchanged.
func TestCapabilityCatalog_LinkedInstructions(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "review")
	// Arm the link while the target exists, then remove the target. os.Symlink
	// classifies the link by the target's state at creation: on Windows a link
	// created against a missing target is a FILE link that can never be
	// traversed as a directory, even after the target later appears (the
	// documented os.Symlink contract). Creating the link against a live
	// directory makes it a directory link on every platform; removing the
	// target afterwards leaves it dangling exactly as the scenario requires.
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "review")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	cat := newRootOnlyCatalog(t)
	dirs := []string{root}
	if len(cat.SkillDescriptors(dirs)) != 0 || len(cat.AgentDescriptors(dirs)) != 0 {
		t.Fatal("dangling link should start empty")
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, body := range []string{"First", "Later"} {
		for _, name := range []string{"SKILL.md", "AGENT.md"} {
			path := filepath.Join(target, name)
			md := "---\nname: review\ndescription: Review code\n---\n\n" + body + "\n"
			if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
				t.Fatal(err)
			}
			stamp := time.Date(2025, 1, i+1, 0, 0, 0, 0, time.UTC)
			if err := os.Chtimes(path, stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
		if s, ok := cat.SkillManager(dirs).Get("review"); !ok || strings.TrimSpace(s.Body) != body {
			t.Errorf("skill = %v, want instructions %q", s, body)
		}
		if a, ok := cat.AgentManager(dirs).Get("review"); !ok || strings.TrimSpace(a.Body) != body {
			t.Errorf("profile = %v, want instructions %q", a, body)
		}
	}
}
