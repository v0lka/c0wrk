package core

import (
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/pathutil"
	"github.com/v0lka/fl1nt/skills"
)

// CapabilityKind is a bit set over the capability families a catalog directory
// serves.
type CapabilityKind uint8

const (
	CapabilitySkills CapabilityKind = 1 << iota // Agent Skills (SKILL.md)
	CapabilityAgents                            // Subagent Profiles (AGENT.md)
)

// Has reports whether k includes other.
func (k CapabilityKind) Has(other CapabilityKind) bool { return k&other != 0 }

// CapabilityChangeHandler receives (kind, dir) once per change a directory's
// own watcher reports, outside the catalog lock.
type CapabilityChangeHandler func(kind CapabilityKind, dir string)

// DirWatcher is the slice of the workspace watcher the catalog drives. It is
// injected rather than constructed because core/workspace imports core; the
// backend wires workspace.NewWatcher as the production implementation.
type DirWatcher interface {
	WatchDir(path string) error
	Close() error
}

// DirWatcherFactory creates a debounced watcher on root. A nil factory yields
// a catalog that caches but never observes changes (invalidation only through
// the Invalidate* entry points).
type DirWatcherFactory func(root string, onChange func(changedPaths []string), logger *slog.Logger) (DirWatcher, error)

// defaultWatchRetryBackoff bounds how soon a directory whose watcher could not
// be created is probed again on lookup; CapabilityCatalog.watchRetryBackoff
// carries the effective value (a test seam).
const defaultWatchRetryBackoff = 10 * time.Second

// CapabilityCatalog caches a read-only SkillManager / AgentManager per
// ordered directory SET, shared by every session. Watcher events, probes
// and explicit invalidations trigger lazy rescans. Each existing
// directory gets one watcher for the life of the process; a directory that
// does not exist yet is probed on every lookup and watched from the first one
// that finds it. Returned managers are shared: callers must never Scan() them.
// See specs/domains/capabilities.md and specs/decisions/168-capability-catalog.md.
type CapabilityCatalog struct {
	logger *slog.Logger
	watch  DirWatcherFactory
	// watchRetryBackoff is how long a directory whose watcher creation failed
	// is left unwatched before a lookup retries it. Set by the constructor
	// from defaultWatchRetryBackoff; a test seam so the retry half of the
	// backoff is reachable without waiting out the production 10 s.
	watchRetryBackoff time.Duration

	mu        sync.Mutex
	handler   CapabilityChangeHandler
	dirs      map[string]*catalogDir
	skillSets map[string]*catalogSkillSet
	agentSets map[string]*catalogAgentSet
	building  map[string]*sync.Mutex
	scans     map[string]int
	closed    bool
}

type catalogSkillSet struct {
	dirs []string
	gens map[string]uint64
	mgr  *skills.SkillManager
}

type catalogAgentSet struct {
	dirs []string
	gens map[string]uint64
	mgr  *agents.AgentManager
}

// catalogDir is the per-directory record. gen is bumped on every invalidation
// and snapshotted by the set entries built from it.
type catalogDir struct {
	gen           uint64
	kinds         CapabilityKind
	watcher       DirWatcher
	existed       bool                       // the directory existed at the last probe
	watchFailedAt time.Time                  // last failed watcher attempt; zero after success
	unwatched     map[string]definitionStamp // definition path → last observed stamp
}

// NewCapabilityCatalog creates an empty catalog; nothing is watched or
// scanned until a directory is registered or looked up.
func NewCapabilityCatalog(logger *slog.Logger, watch DirWatcherFactory) *CapabilityCatalog {
	return &CapabilityCatalog{
		logger:            logger,
		watch:             watch,
		watchRetryBackoff: defaultWatchRetryBackoff,
		dirs:              make(map[string]*catalogDir),
		skillSets:         make(map[string]*catalogSkillSet),
		agentSets:         make(map[string]*catalogAgentSet),
		building:          make(map[string]*sync.Mutex),
		scans:             make(map[string]int),
	}
}

func (c *CapabilityCatalog) log() *slog.Logger {
	if c.logger != nil {
		return c.logger
	}
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

// SetChangeHandler installs the change callback. Call once, before the first
// lookup or any directory watch — the first lookup or invalidation registers
// directories and arms their watchers, and a change observed while the handler
// is still nil is dropped. A nil handler disables notification.
func (c *CapabilityCatalog) SetChangeHandler(h CapabilityChangeHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handler = h
}

// SkillManager returns the read-only SkillManager for an ordered discovery
// set (highest priority first), nil for an empty set. After Close the set is
// scanned on every call and nothing is cached.
func (c *CapabilityCatalog) SkillManager(dirs []string) *skills.SkillManager {
	dirs = dedupeSkillDirs(dirs)
	if len(dirs) == 0 {
		return nil
	}
	key := setKey(dirs)
	if mgr := c.cachedSkillSet(key); mgr != nil {
		return mgr
	}
	build := c.buildLock(key)
	build.Lock()
	defer build.Unlock()
	if mgr := c.cachedSkillSet(key); mgr != nil {
		return mgr
	}
	gens, caching := c.begin(dirs, CapabilitySkills)
	mgr := skills.NewSkillManager(dirs, c.log())
	if err := mgr.Scan(); err != nil {
		c.log().Warn("capability catalog skill scan failed", "error", err, "dirs", dirs)
	}
	if caching {
		c.commit(key, dirs, gens, func() {
			c.skillSets[key] = &catalogSkillSet{dirs: dirs, gens: gens, mgr: mgr}
		})
	}
	return mgr
}

// AgentManager is SkillManager for Subagent Profiles.
func (c *CapabilityCatalog) AgentManager(dirs []string) *agents.AgentManager {
	dirs = dedupeSkillDirs(dirs)
	if len(dirs) == 0 {
		return nil
	}
	key := setKey(dirs)
	if mgr := c.cachedAgentSet(key); mgr != nil {
		return mgr
	}
	build := c.buildLock(key)
	build.Lock()
	defer build.Unlock()
	if mgr := c.cachedAgentSet(key); mgr != nil {
		return mgr
	}
	gens, caching := c.begin(dirs, CapabilityAgents)
	mgr := agents.NewAgentManager(dirs, c.log())
	if err := mgr.Scan(); err != nil {
		c.log().Warn("capability catalog agent scan failed", "error", err, "dirs", dirs)
	}
	if caching {
		c.commit(key, dirs, gens, func() {
			c.agentSets[key] = &catalogAgentSet{dirs: dirs, gens: gens, mgr: mgr}
		})
	}
	return mgr
}

// SkillDescriptors lists the skills of an ordered discovery set (name-sorted).
func (c *CapabilityCatalog) SkillDescriptors(dirs []string) []skills.SkillDescriptor {
	if sm := c.SkillManager(dirs); sm != nil {
		return sm.List()
	}
	return nil
}

// AgentDescriptors lists the Subagent Profiles of an ordered discovery set.
func (c *CapabilityCatalog) AgentDescriptors(dirs []string) []agents.AgentDescriptor {
	if am := c.AgentManager(dirs); am != nil {
		return am.List()
	}
	return nil
}

// CachedSkillDescriptors returns the skill descriptors of an ordered discovery
// set ONLY when a current set is already cached — never probing, scanning,
// arming a watcher or building. This is the pure read the diagnostics bundle
// needs (specs/domains/diagnostics.md): a dump must not change the state it
// reports. ok is false when the set is cold or stale.
func (c *CapabilityCatalog) CachedSkillDescriptors(dirs []string) (desc []skills.SkillDescriptor, ok bool) {
	dirs = dedupeSkillDirs(dirs)
	if len(dirs) == 0 {
		return nil, false
	}
	c.mu.Lock()
	e := c.skillSets[setKey(dirs)]
	current := e != nil && c.gensCurrent(e.gens)
	var mgr *skills.SkillManager
	if current {
		mgr = e.mgr
	}
	c.mu.Unlock()
	if !current {
		return nil, false
	}
	return mgr.List(), true
}

// CachedAgentDescriptors is CachedSkillDescriptors for Subagent Profiles.
func (c *CapabilityCatalog) CachedAgentDescriptors(dirs []string) (desc []agents.AgentDescriptor, ok bool) {
	dirs = dedupeSkillDirs(dirs)
	if len(dirs) == 0 {
		return nil, false
	}
	c.mu.Lock()
	e := c.agentSets[setKey(dirs)]
	current := e != nil && c.gensCurrent(e.gens)
	var mgr *agents.AgentManager
	if current {
		mgr = e.mgr
	}
	c.mu.Unlock()
	if !current {
		return nil, false
	}
	return mgr.List(), true
}

// WatchSkillDirs registers global skill directories: watched from now on when
// they exist, otherwise from the first lookup that finds them.
func (c *CapabilityCatalog) WatchSkillDirs(dirs []string) {
	c.watchDirs(dirs, CapabilitySkills)
}

// WatchAgentDirs is WatchSkillDirs for Subagent Profile directories.
func (c *CapabilityCatalog) WatchAgentDirs(dirs []string) {
	c.watchDirs(dirs, CapabilityAgents)
}

// InvalidateSkillDirs drops every cached set containing one of dirs, so the
// next lookup rescans it — the forced path behind RefreshSkills. Silent: the
// caller returns the fresh result itself.
func (c *CapabilityCatalog) InvalidateSkillDirs(dirs []string) {
	c.invalidateDirs(dirs, CapabilitySkills)
}

// InvalidateAgentDirs is InvalidateSkillDirs for Subagent Profile directories.
func (c *CapabilityCatalog) InvalidateAgentDirs(dirs []string) {
	c.invalidateDirs(dirs, CapabilityAgents)
}

// InvalidatePaths is the workspace-watcher fallback for directories whose own
// watcher could not be created: it drops the cached sets of every such known
// directory one of paths touches (the directory itself or something beneath
// it) and returns their kinds so the caller can emit the change event those
// directories cannot. Watched directories are skipped — their own fsnotify
// callback is the one invalidation and event source.
func (c *CapabilityCatalog) InvalidatePaths(paths []string) CapabilityKind {
	c.mu.Lock()
	defer c.mu.Unlock()
	var affected CapabilityKind
	for dir, d := range c.dirs {
		if d.watcher != nil {
			continue
		}
		if !anyPathTouches(dir, paths) {
			continue
		}
		d.gen++
		c.dropSetsLocked(dir)
		affected |= d.kinds
	}
	return affected
}

// ScansFor reports how many times dir has been scanned (one per set rebuild
// that includes it) — the diagnostic behind the "at most one scan per
// directory" contract.
func (c *CapabilityCatalog) ScansFor(dir string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scans[filepath.Clean(dir)]
}

// CapabilityCatalogDiagnostics is a read-only snapshot of the catalog's
// bookkeeping for the app-level diagnostics bundle
// (specs/domains/diagnostics.md): every directory it knows with its watcher
// state and scan count, plus the cached set counts. Nothing here is a live
// handle — the snapshot is safe to marshal and hand to a file.
type CapabilityCatalogDiagnostics struct {
	// Closed reports the catalog was closed: watchers released, lookups
	// scan per call.
	Closed bool `json:"closed"`
	// Directories lists every known directory, sorted by path.
	Directories []CapabilityCatalogDirDiagnostics `json:"directories"`
	// SkillSets / AgentSets count the cached discovery sets.
	SkillSets int `json:"skill_sets"`
	AgentSets int `json:"agent_sets"`
}

// CapabilityCatalogDirDiagnostics is one known directory's record.
type CapabilityCatalogDirDiagnostics struct {
	Dir   string   `json:"dir"`
	Kinds []string `json:"kinds"`
	// Existed mirrors the catalog's own bookkeeping flag — true after a
	// touch that found the directory on disk, whether or not its watcher
	// could be armed; WatchFailed says why a watcher is missing.
	Existed bool `json:"existed"`
	// Watched reports a live watcher on the directory.
	Watched bool `json:"watched"`
	// Generation counts this directory's generation bumps: first sighting,
	// re-appearance, disappearance and every invalidation.
	Generation uint64 `json:"generation"`
	// Scans counts the set rebuilds that scanned this directory over the
	// process lifetime (never reset by invalidation or Close).
	Scans int `json:"scans"`
	// WatchFailed reports the last watcher attempt failed (the directory
	// exists, is not watched, and the retry backoff is running).
	WatchFailed bool `json:"watch_failed"`
}

// Diagnostics snapshots the catalog under its lock. Pure read: no probe, no
// scan, no watcher touch.
func (c *CapabilityCatalog) Diagnostics() CapabilityCatalogDiagnostics {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := CapabilityCatalogDiagnostics{
		Closed:      c.closed,
		Directories: make([]CapabilityCatalogDirDiagnostics, 0, len(c.dirs)),
		SkillSets:   len(c.skillSets),
		AgentSets:   len(c.agentSets),
	}
	for dir, d := range c.dirs {
		kinds := make([]string, 0, 2)
		if d.kinds.Has(CapabilitySkills) {
			kinds = append(kinds, "skills")
		}
		if d.kinds.Has(CapabilityAgents) {
			kinds = append(kinds, "agents")
		}
		scans := c.scans[dir]
		if scans == 0 {
			scans = c.scans[filepath.Clean(dir)]
		}
		out.Directories = append(out.Directories, CapabilityCatalogDirDiagnostics{
			Dir:         dir,
			Kinds:       kinds,
			Existed:     d.existed,
			Watched:     d.watcher != nil,
			Generation:  d.gen,
			Scans:       scans,
			WatchFailed: d.watcher == nil && !d.watchFailedAt.IsZero(),
		})
	}
	sort.Slice(out.Directories, func(i, j int) bool {
		return out.Directories[i].Dir < out.Directories[j].Dir
	})
	return out
}

// Close stops every directory watcher and drops the caches. Later lookups
// still serve correct managers, scanned per call. Idempotent.
func (c *CapabilityCatalog) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	for dir, d := range c.dirs {
		if d.watcher != nil {
			if err := d.watcher.Close(); err != nil {
				c.log().Warn("capability catalog: failed to close directory watcher", "dir", dir, "error", err)
			}
		}
	}
	c.dirs = make(map[string]*catalogDir)
	c.skillSets = make(map[string]*catalogSkillSet)
	c.agentSets = make(map[string]*catalogAgentSet)
	c.building = make(map[string]*sync.Mutex)
}

// --- lookup protocol ---

// begin touches every directory of the set under the lock and snapshots their
// generations BEFORE the scan, so an invalidation landing mid-scan leaves the
// entry stale (one extra scan) rather than serving pre-change content. The
// boolean is false once the catalog is closed (nothing may be cached).
func (c *CapabilityCatalog) begin(dirs []string, kind CapabilityKind) (map[string]uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, false
	}
	gens := make(map[string]uint64, len(dirs))
	for _, dir := range dirs {
		c.touchDirLocked(dir, kind)
		d := c.dirs[dir]
		if d.watcher != nil {
			// A cold scan for another project may share a cached root.
			c.probeDefinitionsLocked(d, dir)
			c.watchRootLocked(d, dir)
			c.registerSubDirsLocked(d, dir)
		}
		gens[dir] = d.gen
	}
	return gens, true
}

// commit stores a freshly built set entry and counts one scan per directory.
func (c *CapabilityCatalog) commit(key string, dirs []string, gens map[string]uint64, store func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	for _, dir := range dirs {
		c.scans[dir]++
	}
	store()
}

// cachedSkillSet returns the cached manager for key when every directory it
// was built against is still current. A directory that was MISSING at build
// time — or that has no watcher of its own — is re-probed here: a cache hit
// must not hide a directory that appeared or disappeared since (the "picked
// up on first access" contract).
func (c *CapabilityCatalog) cachedSkillSet(key string) *skills.SkillManager {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.skillSets[key]
	if e == nil {
		return nil
	}
	c.reprobeLocked(e.gens, CapabilitySkills)
	if c.gensCurrent(e.gens) {
		return e.mgr
	}
	return nil
}

func (c *CapabilityCatalog) cachedAgentSet(key string) *agents.AgentManager {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.agentSets[key]
	if e == nil {
		return nil
	}
	c.reprobeLocked(e.gens, CapabilityAgents)
	if c.gensCurrent(e.gens) {
		return e.mgr
	}
	return nil
}

// reprobeLocked checks only roots and definitions without watch coverage.
func (c *CapabilityCatalog) reprobeLocked(gens map[string]uint64, kind CapabilityKind) {
	for dir := range gens {
		d := c.dirs[dir]
		if d == nil {
			continue
		}
		if d.needsReprobe() {
			c.touchDirLocked(dir, kind)
		}
		c.probeDefinitionsLocked(d, dir)
	}
}

// definitionStamp is the metadata snapshot of one tracked definition file,
// taken at the moment it was observed. The identity half (fileIdentity)
// must be captured eagerly, at observation time: on Windows os.SameFile
// resolves a FileInfo's saved path at COMPARISON time (its fast Stat path
// never loads the file id), so a same-path replacement would compare equal
// to the stale stamp — see capcatalog_fileid_windows.go.
type definitionStamp struct {
	absent bool
	id     fileIdentity
	size   int64
	mode   os.FileMode
	mtime  time.Time
}

// statDefinition snapshots the definition at path; absent when it does not
// resolve.
func statDefinition(path string) definitionStamp {
	info, err := os.Stat(path)
	if err != nil {
		return definitionStamp{absent: true}
	}
	return definitionStamp{
		id:    newFileIdentity(path, info),
		size:  info.Size(),
		mode:  info.Mode(),
		mtime: info.ModTime(),
	}
}

// sameDefinition reports whether two stamps describe the same file state:
// the same identity (when the platform resolved one) and size, mode and
// modification time.
func sameDefinition(prev, cur definitionStamp) bool {
	if prev.absent || cur.absent {
		return prev.absent && cur.absent
	}
	return sameFileIdentity(prev.id, cur.id) &&
		prev.size == cur.size && prev.mode == cur.mode && prev.mtime.Equal(cur.mtime)
}

// A rejected subdirectory watch leaves the root watcher live but blind to
// edits inside that directory. Check metadata without loading any file bodies.
func (c *CapabilityCatalog) probeDefinitionsLocked(d *catalogDir, dir string) {
	for path, prev := range d.unwatched {
		if sameDefinition(prev, statDefinition(path)) {
			continue
		}
		d.gen++
		c.dropSetsLocked(dir)
		d.unwatched = nil // the next scan establishes a new baseline
		return
	}
}

// needsReprobe reports whether the directory must be probed again on a cache
// hit: it was missing at the last probe, or it has no watcher of its own (a
// nil watcher factory, or a watcher creation that has not succeeded yet) and
// therefore no other way to notice a change in it. Caller holds c.mu.
func (d *catalogDir) needsReprobe() bool {
	return !d.existed || d.watcher == nil
}

// gensCurrent reports whether every directory generation an entry was built
// against is still the live one. Caller holds c.mu.
func (c *CapabilityCatalog) gensCurrent(gens map[string]uint64) bool {
	for dir, gen := range gens {
		if d := c.dirs[dir]; d == nil || d.gen != gen {
			return false
		}
	}
	return true
}

func (c *CapabilityCatalog) buildLock(key string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.building[key]; b != nil {
		return b
	}
	b := &sync.Mutex{}
	c.building[key] = b
	return b
}

// --- directories ---

// touchDirLocked records that dir serves kind and keeps its watcher in step
// with the directory: a directory that appeared since the previous probe
// bumps its generation (sets built while it was missing scanned nothing from
// it) and is watched from here when a watcher can be created; one that
// disappeared bumps its generation too — a cached set must stop serving a
// directory that is gone — and releases its dead watcher so a later recreate
// is watched again. Caller holds c.mu.
func (c *CapabilityCatalog) touchDirLocked(dir string, kind CapabilityKind) {
	d := c.dirs[dir]
	if d == nil {
		d = &catalogDir{}
		c.dirs[dir] = d
	}
	d.kinds |= kind
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		if d.existed {
			// A disappearance invalidates like any other change: the read path
			// re-probes only directories that were MISSING at build time, so
			// without the bump a cached set would keep serving deleted content.
			d.gen++
			c.dropSetsLocked(dir)
		}
		if d.watcher != nil {
			_ = d.watcher.Close()
			d.watcher = nil
		}
		d.existed = false
		d.unwatched = nil
		return
	}
	// Book-keeping BEFORE the watcher attempt: an appearance must fail
	// gensCurrent and force exactly one rescan whether or not a watcher can
	// be armed, or the set built while the directory was missing is served
	// for good (ADR-168 D3 — the probe is what notices the late directory).
	if !d.existed {
		d.gen++
	}
	d.existed = true
	if d.watcher == nil && c.watch != nil {
		if time.Since(d.watchFailedAt) < c.watchRetryBackoff {
			return
		}
		if err := c.startWatcherLocked(d, dir); err != nil {
			d.watchFailedAt = time.Now()
			c.log().Warn("capability catalog: failed to watch directory", "dir", dir, "error", err)
		}
	}
}

func (c *CapabilityCatalog) startWatcherLocked(d *catalogDir, dir string) error {
	w, err := c.watch(dir, func([]string) { c.dirChanged(dir) }, c.log())
	if err != nil {
		return err
	}
	d.watcher = w
	d.watchFailedAt = time.Time{}
	c.registerSubDirsLocked(d, dir)
	return nil
}

// watchRootLocked re-issues the root's own watch. The workspace watcher
// forgets a path whose kernel watch was dropped on Remove/Rename and its
// WatchDir is the only way back — a no-op for a path still watched. Caller
// holds c.mu.
func (c *CapabilityCatalog) watchRootLocked(d *catalogDir, dir string) {
	if err := d.watcher.WatchDir(dir); err != nil {
		c.log().Debug("capability catalog: failed to re-watch directory", "dir", dir, "error", err)
	}
}

// registerSubDirsLocked puts every immediate subdirectory of dir on its
// watcher. Re-run before each scan and on every change, so a skill directory
// created after the last scan is watched before its SKILL.md lands; the
// registration is re-issued unconditionally, not only for subdirectories not
// seen before, because the watcher forgets a path whose kernel watch a
// Remove/Rename dropped and WatchDir is the only way back (it is a no-op for
// a path still watched). Caller holds c.mu.
func (c *CapabilityCatalog) registerSubDirsLocked(d *catalogDir, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	previous := d.unwatched
	d.unwatched = nil
	for _, entry := range entries {
		sub := filepath.Join(dir, entry.Name())
		if !entry.IsDir() {
			if entry.Type()&os.ModeSymlink == 0 {
				continue
			}
			if info, err := os.Stat(sub); err != nil || !info.IsDir() {
				// A dangling link can become discoverable without a root event.
				d.trackDefinitions(sub, previous)
				continue
			}
		}
		if err := d.watcher.WatchDir(sub); err != nil {
			c.log().Debug("capability catalog: failed to watch subdirectory", "dir", sub, "error", err)
			d.trackDefinitions(sub, previous)
		}
	}
}

// Preserve known stamps across re-registration so an intervening edit
// cannot silently become the baseline of a still-cached manager.
func (d *catalogDir) trackDefinitions(sub string, previous map[string]definitionStamp) {
	if d.unwatched == nil {
		d.unwatched = make(map[string]definitionStamp)
	}
	track := func(name string) {
		path := filepath.Join(sub, name)
		if prev, known := previous[path]; known {
			d.unwatched[path] = prev
			return
		}
		d.unwatched[path] = statDefinition(path)
	}
	if d.kinds.Has(CapabilitySkills) {
		track("SKILL.md")
	}
	if d.kinds.Has(CapabilityAgents) {
		track("AGENT.md")
	}
}

// dirChanged is the per-directory fsnotify callback (debounced by the
// watcher): one generation bump, one notification — never more — per batch.
// The watch itself is re-issued in the same pass: a batch that removed or
// renamed the directory left the kernel without it, and a batch inside it
// may have removed a watched subdirectory, so the root and its subdirectories
// are re-registered (or, for a vanished root, the dead watcher released so
// the next probe re-arms it).
func (c *CapabilityCatalog) dirChanged(dir string) {
	c.mu.Lock()
	d := c.dirs[dir]
	if d == nil || c.closed {
		c.mu.Unlock()
		return
	}
	d.gen++
	c.dropSetsLocked(dir)
	d.unwatched = nil
	if d.watcher != nil {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			_ = d.watcher.Close()
			d.watcher = nil
			d.existed = false
		} else {
			c.watchRootLocked(d, dir)
			c.registerSubDirsLocked(d, dir)
		}
	}
	kinds := d.kinds
	c.mu.Unlock()
	c.notify(kinds, dir)
}

// dropSetsLocked removes every cached set built over dir. Caller holds c.mu.
func (c *CapabilityCatalog) dropSetsLocked(dir string) {
	for key, e := range c.skillSets {
		if _, ok := e.gens[dir]; ok {
			delete(c.skillSets, key)
		}
	}
	for key, e := range c.agentSets {
		if _, ok := e.gens[dir]; ok {
			delete(c.agentSets, key)
		}
	}
}

func (c *CapabilityCatalog) notify(kinds CapabilityKind, dir string) {
	c.mu.Lock()
	h := c.handler
	c.mu.Unlock()
	if h == nil {
		return
	}
	if kinds.Has(CapabilitySkills) {
		h(CapabilitySkills, dir)
	}
	if kinds.Has(CapabilityAgents) {
		h(CapabilityAgents, dir)
	}
}

func (c *CapabilityCatalog) watchDirs(dirs []string, kind CapabilityKind) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, dir := range dedupeSkillDirs(dirs) {
		c.touchDirLocked(dir, kind)
	}
}

func (c *CapabilityCatalog) invalidateDirs(dirs []string, kind CapabilityKind) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, dir := range dedupeSkillDirs(dirs) {
		c.touchDirLocked(dir, kind)
		c.dirs[dir].gen++
		c.dropSetsLocked(dir)
	}
}

// anyPathTouches reports whether any of paths is dir or lies beneath it.
func anyPathTouches(dir string, paths []string) bool {
	for _, p := range paths {
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		if p == dir {
			return true
		}
		if within, err := pathutil.IsWithinPath(dir, p); err == nil && within {
			return true
		}
	}
	return false
}

func setKey(dirs []string) string {
	return strings.Join(dirs, "\n")
}
