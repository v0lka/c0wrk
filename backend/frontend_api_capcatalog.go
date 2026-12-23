package backend

import (
	"log/slog"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/workspace"
)

// installCapabilityChangeHandler wires the catalog's change callback. It must
// run BEFORE any directory can be watched or looked up: the startup pack seed
// (seedGlobalPacks) invalidates the c0wrk-owned pack directories, which
// registers them and arms their watchers — a filesystem event observed while
// the handler is still nil would be dropped with no skills:changed /
// agents:changed emitted. Init therefore calls this first, before the seed.
func (f *FrontendAPI) installCapabilityChangeHandler() {
	if cat := f.capabilityCatalogOf(); cat != nil {
		cat.SetChangeHandler(f.onCapabilityChanged)
	}
}

// startCapabilityWatchers wires the capability catalog (ADR-168): the GLOBAL
// skill/agent directories, watched from startup when they exist. Project-local
// and framework directories are watched by the catalog itself on first lookup.
// The change handler is already installed (installCapabilityChangeHandler runs
// before the pack seed, so no watcher can be armed ahead of it). A builder
// without a catalog (bare test builders) leaves nothing to wire.
func (f *FrontendAPI) startCapabilityWatchers(skillDirs, agentDirs []string) {
	cat := f.capabilityCatalogOf()
	if cat == nil {
		return
	}
	cat.WatchSkillDirs(skillDirs)
	cat.WatchAgentDirs(agentDirs)
}

// onCapabilityChanged is the catalog's change callback: one event per
// capability family the changed directory serves. It runs on the catalog's
// fsnotify goroutine, so both emitters are nil-guarded.
func (f *FrontendAPI) onCapabilityChanged(kind core.CapabilityKind, _ string) {
	if kind.Has(core.CapabilitySkills) {
		f.emitSkillsChanged()
	}
	if kind.Has(core.CapabilityAgents) {
		f.emitAgentsChanged()
	}
}

// invalidateCapabilitiesForPaths is the workspace watcher's share of the
// catalog: project-local skills and agents live under the watched workspace's
// .agents/ (and framework directories inside it), so a change batch is handed
// to the catalog, which acts only on KNOWN skill/agent directories — never
// on unrelated workspace churn. A directory with its own watcher is left to
// that watcher (one invalidation, one event per change); only a directory the
// catalog could not watch is invalidated here, and the event is emitted for
// exactly those families.
func (f *FrontendAPI) invalidateCapabilitiesForPaths(changedPaths []string) {
	cat := f.capabilityCatalogOf()
	if cat == nil {
		return
	}
	if kinds := cat.InvalidatePaths(changedPaths); kinds != 0 {
		f.onCapabilityChanged(kinds, "")
	}
}

// invalidateSeededCapabilityDirs forces a rescan of the c0wrk-owned global
// packs' directories after a sidebar gate seeded or unseeded them: the
// catalog's watchers also report the writes, but a toggle's own RPC answer
// must not wait on their debounce.
func (f *FrontendAPI) invalidateSeededCapabilityDirs(skillsDir, agentsDir string) {
	cat := f.capabilityCatalogOf()
	if cat == nil {
		return
	}
	cat.InvalidateSkillDirs([]string{skillsDir})
	cat.InvalidateAgentDirs([]string{agentsDir})
}

// closeCapabilityWatchers stops every catalog directory watcher at shutdown.
// Idempotent; the catalog keeps serving (uncached) afterwards.
func (f *FrontendAPI) closeCapabilityWatchers() {
	if cat := f.capabilityCatalogOf(); cat != nil {
		cat.Close()
	}
}

// capabilityCatalogOf returns the builder's catalog, or nil when the backend
// is not ready or discovery scans directly.
func (f *FrontendAPI) capabilityCatalogOf() *core.CapabilityCatalog {
	b := f.builder()
	if b == nil {
		return nil
	}
	return b.CapabilityCatalog()
}

// newCapabilityCatalog is the production constructor: the catalog watches
// through the hardened workspace watcher (debounce, Chmod and directory-Write
// suppression); core cannot import it (core/workspace imports core).
func newCapabilityCatalog(logger *slog.Logger) *core.CapabilityCatalog {
	return core.NewCapabilityCatalog(logger, func(root string, onChange func([]string), logger *slog.Logger) (core.DirWatcher, error) {
		return workspace.NewWatcher(root, onChange, logger)
	})
}
