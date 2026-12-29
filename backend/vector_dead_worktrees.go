package backend

// Dead managed-worktree vector-index GC (ADR-165).
//
// A managed worktree removed OUTSIDE the app's removal RPCs — `git worktree
// remove` in a terminal, `git worktree prune`, an older build — leaves its
// persisted vector state behind: the per-root overlay inside the project's
// shared store plus its ownership marker (ADR-104 stage 2/5), the legacy
// per-tree storage root and its embedding caches (pre-shared-store builds).
// The session-release and DeleteWorktree paths clean up synchronously, but
// nothing revisited a tree the app never saw being removed, so the artifacts
// lived forever. This is the garbage collector: for every recorded tree name
// whose EVERY on-disk spelling is gone, the release cleanup
// (deleteWorktreeVectorIndex) runs as if the app had removed the tree.
//
// Two triggers: the real-switch seam (beside the stale-branch prune) and one
// startup sweep over EVERY registered project — the inactive ones included,
// which a switch never visits. Both share one single-flight flag: a switch
// firing during the startup sweep is skipped, and the startup sweep waits for
// an in-flight switch sweep instead of being dropped (it is the only trigger
// that covers every project). The sweep is idempotent (a second run finds
// nothing to remove). Neither trigger needs anything from the vector manager
// factory: every removal is a plain filesystem operation.
//
// Liveness is filesystem truth: a tree is alive while ANY of its possible
// path spellings exists — the legacy checkout-local container under the
// resolved and the stored checkout root, the project-scoped container under
// the current git.worktrees_root override and under the default base. The
// index is derived data, so removing it for a tree whose directory is gone
// loses nothing; a LIVE tree's overlay must never be touched, so an
// unprobeable spelling keeps the tree (fail-closed), and
// deleteWorktreeVectorIndex re-probes every spelling at cleanup time (the
// resurrection guard: a tree re-created between the sweep's probe and the
// cleanup is a new live tree).
//
// See specs/decisions/165-dead-worktree-vector-index-gc.md and
// specs/domains/session-worktrees.md.

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core/vectorindex"
)

const (
	// vectorDeadWorktreeGCWait bounds how long the startup sweep waits for an
	// in-flight switch sweep to release the shared single-flight flag before
	// giving up. The startup run is the only trigger that covers every
	// registered project, so it waits instead of being dropped; past the bound
	// it logs at Debug (the switch sweep covered only its own project, and the
	// next launch retries idempotently).
	vectorDeadWorktreeGCWait = 60 * time.Second
)

// deadWorktreeGCResult reports what one project's sweep removed.
type deadWorktreeGCResult struct {
	trees int
	bytes int64
}

// sweepDeadWorktreeVectorIndexes is the switch-triggered entry point: one
// detached, single-flighted, failure-silent sweep for the project the
// switch just activated — the switch has already committed, so nothing here
// can fail it. A sweep already in flight absorbs this trigger (the startup
// sweep covers every project, and two switch sweeps would only duplicate
// idempotent work). See specs/decisions/165-dead-worktree-vector-index-gc.md.
func (f *FrontendAPI) sweepDeadWorktreeVectorIndexes(p *project.ProjectInfo) {
	f.seedAcquire()
	if p == nil || p.IsNoProject {
		return
	}
	if _, ok := f.tryAcquireDeadWorktreeGC(); !ok {
		return
	}
	defer f.releaseDeadWorktreeGC()
	f.gcDeadWorktreeVectorIndexes(p)
}

// tryAcquireDeadWorktreeGC takes the dead-worktree GC's single-flight flag.
// On success it returns (nil, true); when another sweep holds the flag it
// returns the channel closed when that sweep releases it and false, so a
// caller that must not be dropped (the startup sweep) can wait for it.
func (f *FrontendAPI) tryAcquireDeadWorktreeGC() (chan struct{}, bool) {
	f.deadWorktreeGCStateMu.Lock()
	defer f.deadWorktreeGCStateMu.Unlock()
	if f.deadWorktreeGCInFlight {
		return f.deadWorktreeGCDone, false
	}
	f.deadWorktreeGCInFlight = true
	f.deadWorktreeGCDone = make(chan struct{})
	return nil, true
}

// releaseDeadWorktreeGC releases the single-flight flag and wakes any waiter.
func (f *FrontendAPI) releaseDeadWorktreeGC() {
	f.deadWorktreeGCStateMu.Lock()
	f.deadWorktreeGCInFlight = false
	if f.deadWorktreeGCDone != nil {
		close(f.deadWorktreeGCDone)
		f.deadWorktreeGCDone = nil
	}
	f.deadWorktreeGCStateMu.Unlock()
}

// runStartupDeadWorktreeGC is the startup sweep: it runs the per-project GC
// for EVERY registered project. It needs nothing from the vector manager
// factory — every removal is a filesystem operation — so it runs right after
// the launcher. It must not be dropped when a switch sweep holds the shared
// single-flight flag (that sweep covers only its own project): it waits
// (bounded) for the flag and then runs. A switch firing meanwhile is skipped,
// since this sweep covers that project too. Safe to run again; returns when
// the last project is done, and a shutdown (the app context ending) stops it
// early — the next launch resumes, idempotently. Unexported: the desktop
// startup adapter (StartVectorDeadWorktreeGCBackground) and the in-package
// tests are the only callers — an exported FrontendAPI method would join the
// bound Wails RPC surface.
func (f *FrontendAPI) runStartupDeadWorktreeGC() {
	f.seedAcquire()
	if f.projectManager == nil {
		return
	}
	deadline := time.NewTimer(vectorDeadWorktreeGCWait)
	defer deadline.Stop()
	for {
		done, ok := f.tryAcquireDeadWorktreeGC()
		if ok {
			break
		}
		if f.deadWorktreeGCWaitHook != nil {
			f.deadWorktreeGCWaitHook()
		}
		select {
		case <-done:
		case <-f.ctx().Done():
			return
		case <-deadline.C:
			f.log().Debug("vector index: dead-worktree startup sweep skipped: another sweep still in flight")
			return
		}
	}
	defer f.releaseDeadWorktreeGC()

	ctx, cancel := context.WithTimeout(f.ctx(), sessionStoreOpTimeout)
	defer cancel()
	projects, err := f.projectManager.ListProjectsCtx(ctx)
	if err != nil {
		f.log().Debug("vector index: dead-worktree sweep skipped: cannot list projects", "error", err)
		return
	}
	for i := range projects {
		if f.ctx().Err() != nil {
			f.log().Debug("vector index: dead-worktree sweep stopped: app shutting down")
			return
		}
		if projects[i].IsNoProject {
			continue
		}
		f.gcDeadWorktreeVectorIndexes(&projects[i])
	}
}

// gcDeadWorktreeVectorIndexes is the synchronous per-project sweep behind
// both triggers. It enumerates the recorded tree names — the legacy per-tree
// storage container, the legacy cache sibling, and the shared store's
// ownership records (<vector index>/refs/root_*.ref, the current layout's
// only name source) — keeps every tree that still has a live spelling, and
// runs the release cleanup for the rest. The legacy cache container itself
// goes once no entry remains. Returns what it actually removed.
func (f *FrontendAPI) gcDeadWorktreeVectorIndexes(p *project.ProjectInfo) deadWorktreeGCResult {
	f.seedAcquire()
	if p == nil || p.IsNoProject || p.WorkspacePath == "" {
		return deadWorktreeGCResult{}
	}
	viRoot := config.ProjectVectorIndexPath(f.agentDir, p.ID)
	legacyCacheDir := config.LegacyWorktreeEmbeddingCacheDir(f.agentDir, p.ID)
	names := deadWorktreeCandidates(viRoot, legacyCacheDir, f.deadWorktreeRefCandidates(p, viRoot))
	var res deadWorktreeGCResult
	for _, name := range names {
		if f.ctx().Err() != nil {
			return res
		}
		paths := f.worktreeTreeSpellings(p, name)
		if len(paths) == 0 {
			// Not a portable tree name: never a managed tree this app
			// provisioned, so its directory is left alone (the same rule the
			// store migration applies to unrecognized units).
			f.log().Debug("vector index: dead-worktree sweep skipping unrecognized entry",
				"project", p.ID, "entry", name)
			continue
		}
		if alive, unknown := anyTreeSpellingAlive(paths); alive || unknown {
			if alive {
				f.log().Debug("vector index: managed worktree still on disk; keeping its vector data",
					"project", p.ID, "worktree", name)
			} else {
				// Fail-closed keep: a spelling whose probe failed for a
				// reason other than ENOENT (unreadable container, ELOOP, an
				// over-long spelling) is recorded so support can diagnose
				// why the sweep declined.
				f.log().Debug("vector index: managed worktree spelling unprobeable; keeping its vector data",
					"project", p.ID, "worktree", name)
			}
			continue
		}
		// Count actual removals, not dead candidates: a spelling that
		// resurrected inside the probe→cleanup gap frees nothing and must
		// not produce an Info line claiming it removed a tree.
		if freed := f.deleteWorktreeVectorIndex(p.WorkspacePath, p.ID, name, paths...); freed > 0 {
			res.trees++
			res.bytes += freed
		}
	}
	// The legacy cache sibling container: with every dead tree's entry gone,
	// an empty container has no live reference left and goes too.
	if empty, err := dirIsEmpty(legacyCacheDir); err == nil && empty {
		if err := os.Remove(legacyCacheDir); err != nil && !errors.Is(err, os.ErrNotExist) {
			f.log().Debug("vector index: failed to remove empty legacy worktree cache container",
				"project", p.ID, "error", err)
		}
	}
	if res.trees > 0 {
		f.log().Info("vector index: removed index data of managed worktrees deleted outside the app",
			"project", p.ID, "worktrees", res.trees, "bytes_freed", res.bytes)
	}
	return res
}

// deadWorktreeCandidates lists the recorded tree names of a project: the
// directory entries of the legacy per-tree storage container
// (<vector index>/worktrees/), those of the legacy cache sibling
// (<embedding cache>-worktrees/), plus the extra names the caller derived
// from the shared store's ownership records (<vector index>/refs/root_*.ref —
// the current build's only name source). Sorted and deduplicated; an
// unreadable or missing container contributes nothing.
func deadWorktreeCandidates(viRoot, legacyCacheDir string, extra []string) []string {
	var names []string
	seen := map[string]bool{}
	add := func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		names = append(names, name)
	}
	for _, dir := range []string{filepath.Join(viRoot, "worktrees"), legacyCacheDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			// Directories only, symlinks never followed: a tree's artifacts
			// are directories the app created.
			if !e.IsDir() {
				continue
			}
			add(e.Name())
		}
	}
	for _, name := range extra {
		add(name)
	}
	sort.Strings(names)
	return names
}

// deadWorktreeRefCandidates lists the managed tree names recorded by the
// shared store's ownership markers (<vector index>/refs/root_*.ref), keeping
// only names the markers record UNDER one of this project's managed
// containers (see worktreeRefCandidateName). A tree provisioned by the
// current build leaves no legacy per-tree artifact, so these records are the
// only place its name survives.
func (f *FrontendAPI) deadWorktreeRefCandidates(p *project.ProjectInfo, viRoot string) []string {
	var names []string
	for _, root := range vectorindex.RootRefWorkspaceRoots(viRoot) {
		if name := f.worktreeRefCandidateName(p, root); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// worktreeRefCandidateName returns the tree name of a recorded ownership root
// when that root lies inside one of project p's managed containers (the
// stored, canonical, current-override and default-base spellings the spelling
// set covers); "" otherwise. A foreign root's marker never supplies a
// candidate.
func (f *FrontendAPI) worktreeRefCandidateName(p *project.ProjectInfo, recordedRoot string) string {
	name := filepath.Base(recordedRoot)
	if name == "" || name == "." || name == string(filepath.Separator) {
		return ""
	}
	if err := config.ValidateManagedWorktreeName(name); err != nil {
		return ""
	}
	canonical := canonicalRoot(recordedRoot)
	for _, spelling := range f.worktreeTreeSpellings(p, name) {
		if spelling == recordedRoot || canonicalRoot(spelling) == canonical {
			return name
		}
	}
	return ""
}

// worktreeTreeSpellings derives every path a managed tree of this project
// with this name may occupy, in probe order:
//
//   - the legacy checkout-local container, under the project row's stored
//     checkout spelling (p.WorkspacePath — the registration form) and under
//     its canonical (symlink-resolved, on-disk case) form;
//   - the project-scoped container under the CURRENT git.worktrees_root
//     override (or the default projects base), and — when an override is
//     active — the default-base container too (a tree provisioned before the
//     override was set).
//
// Filesystem-only (no store read). Nil when the name is not a portable
// managed-worktree name.
func (f *FrontendAPI) worktreeTreeSpellings(p *project.ProjectInfo, name string) []string {
	if err := config.ValidateManagedWorktreeName(name); err != nil {
		return nil
	}
	var paths []string
	add := func(path string) {
		if path == "" {
			return
		}
		for _, existing := range paths {
			if existing == path {
				return
			}
		}
		paths = append(paths, path)
	}
	addLegacy := func(repoRoot string) {
		if repoRoot == "" {
			return
		}
		// ManagedWorktreePath hardens the container (refuses a symlinked or
		// non-directory container); the plain join stays as the probe
		// fallback — a path that exists in a refused container is still a
		// tree the sweep must not touch.
		if path, err := config.ManagedWorktreePath(repoRoot, name); err == nil {
			add(path)
		} else {
			add(filepath.Join(config.ManagedWorktreesDir(repoRoot), name))
		}
	}
	addLegacy(p.WorkspacePath)
	addLegacy(canonicalWorktreeRoot(p.WorkspacePath))

	f.configMu.RLock()
	override := ""
	if f.config != nil {
		override = f.config.Git.WorktreesRoot
	}
	f.configMu.RUnlock()
	bases := []string{override}
	if override != "" {
		bases = append(bases, "")
	}
	for _, base := range bases {
		container, err := config.NewManagedWorktreesDir(f.agentDir, p.ID, base)
		if err != nil {
			continue
		}
		if path, err := config.WorktreePathInContainer(container, name); err == nil {
			add(path)
		} else {
			add(filepath.Join(container, name))
		}
	}
	return paths
}

// anyTreeSpellingAlive probes one tree's spellings. alive reports a spelling
// that is a directory on disk; unknown reports a probe that failed on
// anything but "does not exist" — the sweep keeps such a tree (fail-closed:
// a path it cannot read may well be a live tree).
func anyTreeSpellingAlive(paths []string) (alive, unknown bool) {
	for _, path := range paths {
		info, err := os.Stat(path)
		switch {
		case err == nil:
			if info.IsDir() {
				return true, false
			}
		case errors.Is(err, os.ErrNotExist):
			// Gone: the spelling this sweep is looking for.
		default:
			return false, true
		}
	}
	return false, false
}

// dirBytes sums the regular-file sizes under path (0 for a missing or
// unreadable path — the accounting is best-effort like the removal).
func dirBytes(path string) int64 {
	entries, err := os.ReadDir(path)
	if err != nil {
		return 0
	}
	var bytes int64
	for _, e := range entries {
		full := filepath.Join(path, e.Name())
		if e.IsDir() {
			bytes += dirBytes(full)
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		bytes += info.Size()
	}
	return bytes
}

// dirIsEmpty reports whether a directory exists and has no entries.
func dirIsEmpty(path string) (bool, error) {
	if path == "" {
		return false, os.ErrNotExist
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false, err
	}
	return len(entries) == 0, nil
}

// removeDirAccounting removes a directory tree and reports the regular-file
// bytes it freed. Best-effort: a removal failure is logged at Warn (the
// tree is gone; the artifact is disk garbage a later sweep retries) and
// counts nothing.
func (f *FrontendAPI) removeDirAccounting(path, what, projectID, name string) int64 {
	before := dirBytes(path)
	if err := os.RemoveAll(path); err != nil {
		f.log().Warn("vector index: failed to remove "+what,
			"project", projectID, "worktree", name, "error", err)
		return 0
	}
	return before
}

// startVectorDeadWorktreeGCBackground launches the startup dead-worktree
// sweep once after the backend is ready (mirroring
// startUpdateCheckerBackground); a panic is contained and logged, never
// fatal — the sweep only ever removes derived data. See
// specs/decisions/165-dead-worktree-vector-index-gc.md.
func startVectorDeadWorktreeGCBackground(f *FrontendAPI, log *slog.Logger) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error("dead-worktree vector sweep panicked", "panic", r)
			}
		}()
		f.runStartupDeadWorktreeGC()
	}()
}

// StartVectorDeadWorktreeGCBackground forwards to
// startVectorDeadWorktreeGCBackground for the desktop startup adapter.
func StartVectorDeadWorktreeGCBackground(f *FrontendAPI, log *slog.Logger) {
	startVectorDeadWorktreeGCBackground(f, log)
}
