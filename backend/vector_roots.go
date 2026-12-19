// frontend_api_vector_roots.go — the per-root vector-index registry (ADR-081):
// one Manager per workspace root instead of the singleton-era re-pointing.
// Agent-side routing is context-borne, user-side routing follows the Git-panel
// focus. See specs/domains/workspace.md (session-workspace routing) and
// specs/decisions/081-vector-per-root-registry.md.
package backend

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core/vectorindex"
	"github.com/v0lka/fl1nt/pathutil"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// vectorRootsCapacity bounds the live per-root managers; the focus root is
// pinned, least-recently-used others are shut down and reopen transparently
// from their persisted state on the next search.
const vectorRootsCapacity = 4

// vectorRootsEvictWait bounds the wait for an in-flight eviction's Shutdown
// drain; it sits above the manager's own two 10 s grace periods. A registry
// may override the bound through evictWait (tests only; 0 = this default).
const vectorRootsEvictWait = 25 * time.Second

// errVectorStillLoading is the pre-init surface: the background ONNX init has
// not produced the manager factory yet. Text is part of the semantic_search
// tool's error contract (tests and prompts reference the retry hint).
var errVectorStillLoading = errors.New("vector search not ready (index backend still loading); retry semantic_search later or use ripgrep/glob")

// errVectorUnavailable is the post-init surface when the embedder never came
// up (model files missing, ONNX load failure) — no manager can ever be built.
var errVectorUnavailable = errors.New("vector search unavailable (embedding backend failed to initialize; see vector_index:status events or the session log)")

// errVectorDisabled is the switched-off surface: vector_index.enabled is
// false, the registry was Disable()d, and every routing path (semantic_search
// tool, RAG hints, user-facing search) fails fast with it until the
// restartable init re-wires a factory (UpdateIndexingSettings enabled=true).
var errVectorDisabled = errors.New("vector search is disabled (vector_index.enabled is false)")

// errVectorNoTarget is the legacy "nothing to search with" surface: no
// workspace in context and no focus root resolved.
var errVectorNoTarget = errors.New("vector search not available")

// errVectorRestarting is the LRU-eviction window surface: the root's previous
// manager is still draining over the very storage a fresh one would open, so
// the root is momentarily unsearchable but comes back on its own. It is
// deliberately NOT errVectorUnavailable — nothing failed and nothing was
// lost, so a status built from it reports "loading/restarting", never the
// terminal "index unavailable".
var errVectorRestarting = errors.New("vector search is restarting (this root's index is still shutting down); retry shortly")

// errVectorShuttingDown is the process-exit surface: the registry has been
// shut down and will not build another manager.
var errVectorShuttingDown = errors.New("vector search is shutting down")

// vectorRootEntry is one live per-root manager with its LRU bookkeeping.
type vectorRootEntry struct {
	mgr       *vectorindex.Manager
	projectID string
	lastUsed  time.Time
}

// VectorRoots owns one vectorindex.Manager per workspace root and the
// Git-panel focus the user-facing RPCs follow. Manager creation is
// single-flight per root under mu — two managers must never open the same
// chromem persistent storage.
type VectorRoots struct {
	f *FrontendAPI

	// corpus is the process-level shared-corpus registry (ADR-104 stage 2):
	// snapshot-keyed corpora shared read-only by every root of a project —
	// the owner side of the owner/view contract. Nil only in tests that
	// build VectorRoots structs literally.
	corpus *vectorindex.CorpusRegistry

	statusEmitMu sync.Mutex // orders focus changes and event handoff; acquired before mu
	mu           sync.Mutex
	roots        map[string]*vectorRootEntry // key: canonicalRoot(root) — pathutil.CanonicalPath (cleaned, symlink-resolved, on-disk letter case)
	// closing tracks in-flight LRU evictions: canonical root (the same
	// canonicalRoot key as roots) → channel closed when the evicted manager's
	// Shutdown has RETURNED. ManagerForRoot waits (bounded) on it before
	// building a fresh manager, so single-flight-per-root holds across the
	// eviction window — a reopen during the drain would otherwise build a
	// second manager over the same chromem storage.
	closing map[string]chan struct{}
	// evictWait overrides vectorRootsEvictWait when positive. Tests only:
	// the production bound sits above the manager's own grace periods and can
	// only be observed through the "still shutting down" retry surface.
	evictWait       time.Duration
	focus           string // canonical focus root; "" = none yet
	focusGeneration uint64 // under mu; identifies the focused status source (specs/domains/frontend/loading-states.md)

	// factory builds a fresh manager wired to the process-global embedder; nil
	// until the desktop background ONNX init succeeds. Once ready is closed
	// with factory still nil, the embedder is known dead and ManagerForRoot
	// fails with errVectorUnavailable instead of waiting.
	factory func() (*vectorindex.Manager, error)
	ready   <-chan struct{}
	// closeEmbedder releases the process-global embedder exactly once, after
	// every manager is shut down (ShutdownAll); per-manager CloseFn stays nil
	// — an LRU eviction must never close the shared ONNX runtime.
	closeEmbedder func() error

	// disabled is the live off-switch set by Disable() (UpdateIndexingSettings
	// enabled=false, or the startup skip when the config boots with
	// vector_index.enabled: false). While set, every path returns
	// errVectorDisabled and FactoryReady reports false; SetFactory (the
	// restartable desktop init) clears it.
	disabled bool

	shutdown bool
}

func newVectorRoots(f *FrontendAPI) *VectorRoots {
	return &VectorRoots{
		f:       f,
		roots:   make(map[string]*vectorRootEntry),
		closing: make(map[string]chan struct{}),
		// The process-level shared-corpus owner (ADR-104 §4: one store
		// owner per project store per process): every manager the factory
		// builds participates — the checkout and each managed worktree of a
		// project share one snapshot-keyed corpus per commit, read-only,
		// with per-root overlays as their working stores.
		corpus: vectorindex.NewCorpusRegistry(f.log()),
	}
}

// CorpusRegistry exposes the process-level shared-corpus registry (wired
// into every manager build by the desktop factory). The desktop layer's
// manager factory passes it as ManagerConfig.Corpus.
func (vr *VectorRoots) CorpusRegistry() *vectorindex.CorpusRegistry {
	if vr == nil {
		return nil
	}
	return vr.corpus
}

// vectorCorpusRegistry is the in-package accessor for the process-level
// shared-corpus registry (ManagerConfig.Corpus). Nil before the registry is
// constructed. The desktop layer reaches the registry through the
// FrontendAPILifecycle variant — this method stays off the Wails RPC surface.
func (f *FrontendAPI) vectorCorpusRegistry() *vectorindex.CorpusRegistry {
	if f.vectorRoots == nil {
		return nil
	}
	return f.vectorRoots.CorpusRegistry()
}

// SetFactory wires the manager factory from the desktop background ONNX init,
// with the readiness channel and the once-guarded embedder close. Called once
// from the desktop layer; if ShutdownAll already ran, the embedder is closed
// right here — nobody else would release it. The close deliberately runs
// AFTER vr.mu is released, the same outside-the-lock rule ShutdownAll and
// Disable follow: emb.Close blocks on the embedder's internal lock, which a
// runtime degrade callback holds while it flips the recorded provider facts
// (taking the facts' lock under it) — a close parked under vr.mu would hold
// the registry's mutex behind that native lock for the whole wait, so the
// registry's lock edges never point toward the embedder's own lock.
func (vr *VectorRoots) SetFactory(factory func() (*vectorindex.Manager, error), ready <-chan struct{}, closeEmbedder func() error) {
	vr.statusEmitMu.Lock()
	vr.mu.Lock()
	if vr.shutdown {
		vr.mu.Unlock()
		vr.statusEmitMu.Unlock()
		vr.f.log().Warn("vector roots: factory wired after shutdown; closing the embedder")
		if closeEmbedder != nil {
			if err := closeEmbedder(); err != nil {
				vr.f.log().Warn("vector roots: failed to close the embedder", "error", err)
			}
		}
		return
	}
	vr.factory = factory
	vr.ready = ready
	vr.closeEmbedder = closeEmbedder
	// A factory landing here is the restartable init's success path
	// (startup or an UpdateIndexingSettings enabled=true restart): the
	// registry is back on, so a previous Disable() no longer applies.
	vr.disabled = false
	vr.focusGeneration++
	vr.unlockStatusTransition(true)
}

// FactoryReady reports whether the registry can build managers: the factory
// is set, or the background init has settled (in which case creation fails
// fast with errVectorUnavailable). The project-switch handshake uses this to
// decide between applying and deferring a switch's vector setup. A disabled
// registry reports false: there is nothing to set up now, and the switch's
// deferral is drained by the restart when the user re-enables indexing.
func (vr *VectorRoots) FactoryReady() bool {
	if vr == nil {
		return false
	}
	vr.mu.Lock()
	defer vr.mu.Unlock()
	if vr.disabled {
		return false
	}
	return vr.factory != nil || vr.readySettledLocked()
}

// readySettledLocked reports whether the background init has finished
// (successfully or not). Caller holds vr.mu.
func (vr *VectorRoots) readySettledLocked() bool {
	if vr.ready == nil {
		return false
	}
	select {
	case <-vr.ready:
		return true
	default:
		return false
	}
}

// canonicalRoot normalizes a workspace root into the registry key:
// pathutil.CanonicalPath — lexically cleaned, symlink-resolved, and
// re-spelled in the on-disk letter case. Each half closes one aliasing
// family that would otherwise fork the registry:
//
//   - symlinks: a project opened through a symlinked (or
//     moved-behind-an-alias) parent must land on the same key as its real
//     path — otherwise the registry builds a second manager over the same
//     storage and the project lookup misses, surfacing as the "Index
//     unavailable" state.
//   - letter case: on a case-insensitive filesystem (APFS, NTFS)
//     EvalSymlinks preserves the caller's spelling, so a project row the
//     user registered as "…/Flawgate" and the "…/flawgate" git reports
//     (worktree listings, .git pointers) are the same directory spelled two
//     ways. Without the re-spelling the two fork separate keys and the
//     focus handed over by the Git panel's own listing fails the project
//     lookup with "not a registered project checkout".
//
// A root that does not exist yet keeps its lexical tail (no on-disk case to
// recover), which is exactly the pre-existing behavior the watcher and
// pre-provision probes rely on. On a case-sensitive filesystem the
// re-spelling is a no-op and the result is the symlink-resolved form as
// before.
func canonicalRoot(root string) string {
	if root == "" {
		return ""
	}
	return pathutil.CanonicalPath(root)
}

// ---------------------------------------------------------------------------
// Indexing policy: live-config snapshot for the manager factory
// ---------------------------------------------------------------------------

// VectorIndexingPolicy is the resolved indexing-policy half of
// vector_index.* — the fields a manager factory must read from the LIVE
// config (under configMu), never from the startup snapshot, because
// UpdateIndexingSettings persists them at runtime:
//
//   - IgnoreFiles selects the honoured ignore files for the index walk
//     (nil = both .gitignore and .aiignore; a non-nil slice is the exact
//     honoured set; an empty non-nil slice honours neither).
//   - ExcludePatterns are the subtractive exclude-only globs.
//   - IncludeSubmodules toggles nested-repo (submodule) directories.
//
// It maps 1:1 onto vectorindex.ManagerConfig's IgnoreFiles /
// ExcludePatterns / IncludeSubmodules.
type VectorIndexingPolicy struct {
	IgnoreFiles       []string
	ExcludePatterns   []string
	IncludeSubmodules bool
}

// ResolveVectorIndexingPolicy maps the config section's pointer-bool gates
// onto the indexer's ignore-file selection: both respected → nil (the
// historical default), either one off → the exact honoured set, both off →
// the empty non-nil slice (the noop-ignore sentinel). The resolved values
// are the ones ApplyDefaults would materialize, so this works on both the
// live config and a freshly loaded one.
func ResolveVectorIndexingPolicy(vi config.VectorIndexConfig) VectorIndexingPolicy {
	git, ai := vi.ShouldRespectGitIgnore(), vi.ShouldRespectAIIgnore()
	var ignoreFiles []string
	switch {
	case git && ai:
		ignoreFiles = nil
	case git:
		ignoreFiles = []string{".gitignore"}
	case ai:
		ignoreFiles = []string{".aiignore"}
	default:
		ignoreFiles = []string{}
	}
	return VectorIndexingPolicy{
		IgnoreFiles:       ignoreFiles,
		ExcludePatterns:   vi.ExcludePatterns,
		IncludeSubmodules: vi.ShouldIndexSubmodules(),
	}
}

// indexingPolicySnapshotLocked reads the live indexing policy under
// configMu. The exclude list is cloned so a later settings save that
// replaces the config's slice cannot race a manager build reading the
// snapshot.
func (f *FrontendAPI) indexingPolicySnapshotLocked() VectorIndexingPolicy {
	if f.config == nil {
		return ResolveVectorIndexingPolicy(config.VectorIndexConfig{})
	}
	pol := ResolveVectorIndexingPolicy(f.config.VectorIndex)
	pol.ExcludePatterns = slices.Clone(pol.ExcludePatterns)
	return pol
}

// awaitReady gates on the background ONNX init: when block is set it waits
// until the init settles or ctx expires (still-loading hint on expiry);
// otherwise it checks readiness without ever blocking (the fail-fast
// sentinel path).
func (vr *VectorRoots) awaitReady(ctx context.Context, block bool) error {
	vr.mu.Lock()
	ready := vr.ready
	disabled := vr.disabled
	vr.mu.Unlock()
	if disabled {
		return errVectorDisabled
	}
	if ready == nil {
		return errVectorStillLoading
	}
	if !block {
		select {
		case <-ready:
			return nil
		default:
			return errVectorStillLoading
		}
	}
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		return errVectorStillLoading
	}
}

// vectorRootMatch is one registered project that claims a workspace root:
// as the checkout itself or as the owner of the managed tree the root is.
type vectorRootMatch struct {
	proj     project.ProjectInfo
	checkout bool // the record's CHECKOUT is the root (vs. a managed tree of it)
	exact    bool // the record's stored path spells the requested root verbatim
}

// resolveRootPlan derives (projectID, storage, cache) for a workspace root:
// a registered project's checkout or a managed worktree of one — vector
// indexing is a CODE-project feature. ctx bounds the one store round-trip
// (the projects listing); everything after it stays time-bounded, not
// ctx-bounded.
func (f *FrontendAPI) resolveRootPlan(ctx context.Context, root string) (projectID, storagePath, cachePath string, err error) {
	f.seedAcquire()
	if f.projectManager == nil {
		return "", "", "", errors.New("no project manager wired")
	}
	readCtx, cancel := context.WithTimeout(ctx, sessionStoreOpTimeout)
	defer cancel()
	projects, err := f.projectManager.ListProjectsCtx(readCtx)
	if err != nil {
		return "", "", "", fmt.Errorf("listing projects for vector routing: %w", err)
	}
	picked, ok := f.pickRootProject(root, projects)
	if !ok {
		return "", "", "", fmt.Errorf("%w: %s is not a registered project checkout or managed worktree", errVectorNoTarget, root)
	}
	return picked.ID, config.ProjectVectorIndexPath(f.agentDir, picked.ID), config.ProjectEmbeddingCachePath(f.agentDir, picked.ID), nil
}

// pickRootProject decides which registered project owns a workspace root —
// the routing decision behind every per-root manager.
//
// BOTH sides are compared in their resolved form (canonicalRoot), so a
// project row spelling its checkout through a symlinked or aliased parent
// still matches the physical root the app was handed, its managed worktrees
// stay recognizable (config.ManagedWorktreeNameFromPath receives the
// resolved checkout and the resolved tree), and a row the user registered
// as "…/Flawgate" matches the "…/flawgate" the Git panel's own listing
// hands over on a case-insensitive filesystem — canonicalRoot re-spells
// every existing component in its on-disk case, so the two spellings land
// on one form. There is NO letter-case fold on top of that: a root whose
// canonical form could not be derived (a vanished checkout, an unreadable
// ancestor) has no on-disk case to recover and must NOT match a row by
// spelling alone — fail-closed — and folding here would mean probing the
// filesystem's case-sensitivity per routing decision (DetectCaseInsensitive
// creates a file; resolveRootPlan runs from ManagerForRoot, ApplyFocus,
// Release and the prune path).
//
// Several records can claim one root (a legacy alias row beside the
// canonical one, or a duplicate registration). The pick is deterministic and
// independent of listing order: a checkout match outranks a managed-tree
// match, an exact spelling of the requested path outranks a merely-resolved
// one, the freshest last_active_at settles the rest, and the project id is
// the final tie-break. Multiple claimants are logged at Warn with the full
// candidate list — a duplicate registration is a data defect with no other
// surface.
func (f *FrontendAPI) pickRootProject(root string, projects []project.ProjectInfo) (project.ProjectInfo, bool) {
	resolvedRoot := canonicalRoot(root)
	// The exact-spelling test ignores purely lexical noise (a trailing
	// separator) but not a different path: only an identical spelling earns
	// the preference.
	lexicalRoot := filepath.Clean(root)
	var matches []vectorRootMatch
	for _, p := range projects {
		if p.IsNoProject {
			continue
		}
		exact := p.WorkspacePath == lexicalRoot
		resolvedProject := canonicalRoot(p.WorkspacePath)
		// Pass 1: the checkout itself.
		if resolvedProject == resolvedRoot {
			matches = append(matches, vectorRootMatch{proj: p, checkout: true, exact: exact})
			continue
		}
		// Pass 2: managed worktrees. ADR-104 stage 2 (owner/view): a managed
		// worktree shares the PROJECT's store — snapshot-keyed corpora carry
		// the bulk content (read-only), the tree's own overlay
		// (root-fingerprint keyed) carries its divergence, and the embedding
		// cache is the project's single content-addressed cache (no per-tree
		// copy, no re-embed). Membership is still decided by the .worktrees
		// container: a tree can only belong to the project whose container
		// holds it.
		if _, nameErr := config.ManagedWorktreeNameFromPath(resolvedProject, resolvedRoot); nameErr != nil {
			continue
		}
		matches = append(matches, vectorRootMatch{proj: p, exact: exact})
	}
	if len(matches) == 0 {
		return project.ProjectInfo{}, false
	}
	slices.SortFunc(matches, compareRootMatches)
	picked := matches[0].proj
	if len(matches) > 1 {
		candidates := make([]string, 0, len(matches))
		for _, m := range matches {
			candidates = append(candidates, m.proj.ID+"="+m.proj.WorkspacePath)
		}
		f.log().Warn("vector roots: several project records claim this root; routing to the best candidate",
			"root", resolvedRoot, "project", picked.ID, "candidates", candidates)
	}
	return picked, true
}

// compareRootMatches orders candidates best-first: checkout over managed
// tree, exact path spelling over resolved-only, freshest last_active_at, then
// project id for a total order that never depends on listing order.
func compareRootMatches(a, b vectorRootMatch) int {
	if a.checkout != b.checkout {
		if a.checkout {
			return -1
		}
		return 1
	}
	if a.exact != b.exact {
		if a.exact {
			return -1
		}
		return 1
	}
	at, bt := projectActivityTime(a.proj.LastActiveAt), projectActivityTime(b.proj.LastActiveAt)
	if !at.Equal(bt) {
		if at.After(bt) {
			return -1
		}
		return 1
	}
	return cmp.Compare(a.proj.ID, b.proj.ID)
}

// projectActivityTime parses a project's last_active_at; an absent or
// malformed value sinks to the zero time, leaving the id tie-break to keep
// the pick deterministic.
func projectActivityTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	ts, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return ts
}

// ManagerForRoot returns the live manager for root, creating and initializing
// it on first touch. Creation is single-flight per root under vr.mu (see
// VectorRoots.closing for the eviction window); the heavy init runs
// asynchronously inside the manager.
func (vr *VectorRoots) ManagerForRoot(ctx context.Context, root string) (*vectorindex.Manager, error) {
	root = canonicalRoot(root)
	if root == "" {
		return nil, errVectorNoTarget
	}

	vr.mu.Lock()
	defer vr.mu.Unlock()
	if vr.shutdown {
		return nil, errVectorShuttingDown
	}
	if vr.disabled {
		return nil, errVectorDisabled
	}
	if e, ok := vr.roots[root]; ok {
		e.lastUsed = time.Now()
		return e.mgr, nil
	}
	if ch, evicting := vr.closing[root]; evicting {
		// An eviction of this root is still draining over the very storage a
		// fresh manager would open: wait (bounded) for the drain, then re-read
		// the map — this keeps creation single-flight across the window.
		vr.mu.Unlock()
		select {
		case <-ch:
		case <-time.After(vr.evictWaitDuration()):
			vr.mu.Lock()
			return nil, fmt.Errorf("%w: %s", errVectorRestarting, root)
		}
		vr.mu.Lock()
		// Re-validate after reacquiring the lock: the wait may have raced a
		// concurrent creator, a fresh eviction, or ShutdownAll.
		if vr.shutdown {
			return nil, errVectorShuttingDown
		}
		if vr.disabled {
			return nil, errVectorDisabled
		}
		if e, ok := vr.roots[root]; ok {
			e.lastUsed = time.Now()
			return e.mgr, nil
		}
		if _, evicting = vr.closing[root]; evicting {
			return nil, fmt.Errorf("%w: %s", errVectorRestarting, root)
		}
	}
	if vr.factory == nil {
		if vr.readySettledLocked() {
			return nil, errVectorUnavailable
		}
		return nil, errVectorStillLoading
	}

	projectID, storagePath, cachePath, err := vr.f.resolveRootPlan(ctx, root)
	if err != nil {
		return nil, err
	}

	mgr, err := vr.factory()
	if err != nil {
		return nil, fmt.Errorf("building vector index manager for %s: %w", root, err)
	}
	err = mgr.SwitchProject(projectID, root, storagePath, vr.rootCallbacks(root, mgr), cachePath)
	if err != nil {
		mgr.Shutdown()
		return nil, fmt.Errorf("initializing vector index for %s: %w", root, err)
	}
	vr.roots[root] = &vectorRootEntry{mgr: mgr, projectID: projectID, lastUsed: time.Now()}
	vr.evictLocked()
	return mgr, nil
}

// evictWaitDuration is the bounded wait ManagerForRoot applies to an in-flight
// eviction drain: the test override when set, the production bound otherwise.
func (vr *VectorRoots) evictWaitDuration() time.Duration {
	if vr.evictWait > 0 {
		return vr.evictWait
	}
	return vectorRootsEvictWait
}

// evictLocked enforces vectorRootsCapacity: shut down the least-recently-used
// non-focus managers beyond the cap. Shutdown is dispatched to a goroutine so
// a search path never pays the drain; the goroutine's exit is that bounded
// Shutdown returning.
func (vr *VectorRoots) evictLocked() {
	overflow := len(vr.roots) - vectorRootsCapacity
	if overflow <= 0 {
		return
	}
	type victim struct {
		root string
		mgr  *vectorindex.Manager
		used time.Time
	}
	candidates := make([]victim, 0, len(vr.roots))
	for root, e := range vr.roots {
		if root == vr.focus {
			continue
		}
		candidates = append(candidates, victim{root: root, mgr: e.mgr, used: e.lastUsed})
	}
	for ; overflow > 0 && len(candidates) > 0; overflow-- {
		oldest := 0
		for i := range candidates {
			if candidates[i].used.Before(candidates[oldest].used) {
				oldest = i
			}
		}
		v := candidates[oldest]
		candidates = append(candidates[:oldest], candidates[oldest+1:]...)
		delete(vr.roots, v.root)
		// Park the root in the closing set until Shutdown has returned — see
		// VectorRoots.closing for why "gone from the map" and "safe to
		// rebuild" are one atomic transition for any waiter.
		closed := make(chan struct{})
		if vr.closing == nil {
			vr.closing = make(map[string]chan struct{})
		}
		vr.closing[v.root] = closed
		vr.f.log().Debug("vector roots: evicting least-recently-used root manager", "root", v.root)
		go func() {
			v.mgr.Shutdown()
			vr.mu.Lock()
			if ch, ok := vr.closing[v.root]; ok && ch == closed {
				delete(vr.closing, v.root)
			}
			close(closed)
			vr.mu.Unlock()
		}()
	}
}

// carryStatusReason reports whether a progress push must carry the manager's
// recorded cause pair: every unavailable report explains itself (the
// long-standing rule), and — ADR-122 — so does every push emitted while the
// incremental circuit breaker's suspended verdict stands. A failing
// branch-switch pass over a live collection ends in a terminal ready report
// (the indexer's ready-vs-unavailable contract), and without the pair that
// push would repaint the silent suspension as a bare, healthy ready in the
// UI's event stream — exactly the surface ADR-122's wrapProgress gate
// prevents on the stored status; this is its stream counterpart.
func carryStatusReason(state vectorindex.IndexState, kind string) bool {
	return state == vectorindex.IndexStateUnavailable ||
		kind == string(vectorindex.IndexErrorKindSuspended)
}

// emitFocusedStatus samples search health in publication order. The reader
// must be lock-free: a progress producer can hold the service's write lock.
func (vr *VectorRoots) emitFocusedStatus(root string, mgr *vectorindex.Manager, snapshot func() VectorIndexStatus, searchStatus func() vectorindex.SearchStatusSnapshot) {
	focusedRoot, generation := vr.statusFocus()
	if focusedRoot == root {
		vr.emitStatusForVisit(root, generation, mgr, snapshot(), searchStatus)
	}
}

func (vr *VectorRoots) emitStatusForVisit(root string, generation uint64, mgr *vectorindex.Manager, st VectorIndexStatus, searchStatus func() vectorindex.SearchStatusSnapshot) {
	vr.f.applyEmbedderInfo(&st)
	vr.statusEmitMu.Lock()
	defer vr.statusEmitMu.Unlock()

	vr.mu.Lock()
	entry := vr.roots[root]
	focused := vr.focus == root && vr.focusGeneration == generation &&
		(mgr == nil || (!vr.disabled && !vr.shutdown && entry != nil && entry.mgr == mgr))
	vr.mu.Unlock()
	if !focused || vr.f.emitEvent == nil {
		return
	}
	st.FocusGeneration = generation
	if searchStatus != nil {
		applySearchStatus(&st, searchStatus())
	}
	vr.f.emitEvent(EventVectorIndexStatus, st)
}

// rootCallbacks builds the SwitchProject status callbacks for root: the
// vector_index:status stream is a single UI channel, so only the focus root
// emits — non-focus managers log the same facts instead.
//
// mgr is the manager the callbacks belong to; it is the single source of the
// recorded failure reason, so a status that reports "unavailable" always
// carries the cause and its kind — the pill must never render a bare broken
// state.
func (vr *VectorRoots) rootCallbacks(root string, mgr *vectorindex.Manager) vectorindex.ProjectCallbacks {
	var searchStatus func() vectorindex.SearchStatusSnapshot
	if mgr != nil && mgr.Service() != nil {
		searchStatus = mgr.Service().SearchStatus
	}
	readStatus := func() VectorIndexStatus { return vr.f.vectorIndexStatusFromManager(mgr) }
	// reasonOf reads the manager's recorded explanation. Used for any emission
	// that reports "unavailable": the cause is recorded before the callback
	// runs (notifyInitFailure writes it under statusMu, wrapProgress records a
	// defensive one), so the event and GetVectorIndexStatus tell the same
	// story.
	reasonOf := func() (string, string) {
		if mgr == nil {
			return "", ""
		}
		status := mgr.GetIndexStatus()
		return status.LastError, string(status.ErrorKind)
	}
	return vectorindex.ProjectCallbacks{
		OnProgress: func(phase vectorindex.IndexPhase, state vectorindex.IndexState, indexed, total int, file string) {
			vr.emitFocusedStatus(root, mgr, func() VectorIndexStatus {
				st := VectorIndexStatus{
					State:        string(state),
					Phase:        string(phase),
					Progress:     progressFraction(indexed, total),
					FilesIndexed: indexed,
					TotalFiles:   total,
					CurrentFile:  file,
				}
				// reasonOf is read for every push (not just unavailable ones): the
				// carry decision needs the stored kind — the ADR-122 suspension
				// rides even a terminal ready report, so the UI's event stream
				// can never repaint the silent suspension as a bare, healthy
				// ready.
				if lastErr, kind := reasonOf(); carryStatusReason(state, kind) {
					st.LastError, st.ErrorKind = lastErr, kind
				}
				return st
			}, searchStatus)
		},
		OnSearchStatusChange: func() {
			vr.emitFocusedStatus(root, mgr, readStatus, searchStatus)
		},
		OnStallChange: func(snap vectorindex.StallSnapshot) {
			vr.emitFocusedStatus(root, mgr, readStatus, searchStatus)
		},
		OnFailure: func(err error) {
			focused, generation := vr.statusFocus()
			vr.f.log().Warn("vector index init failed; search unavailable for this root",
				"root", root, "error", err)
			if focused != root {
				return
			}
			lastErr, kind := reasonOf()
			if lastErr == "" {
				// The manager records the cause before invoking us; a bare
				// emission here would still have to explain itself.
				lastErr = vectorindex.InitFailureReason(err)
				kind = string(vectorindex.ClassifyInitError(err))
			}
			vr.emitStatusForVisit(root, generation, mgr, VectorIndexStatus{
				State:     string(vectorindex.IndexStateUnavailable),
				Indices:   []string{},
				LastError: lastErr,
				ErrorKind: kind,
			}, nil)
		},
	}
}

// ApplyFocus moves the Git-panel focus root, ensures a manager exists for it,
// and emits its current status snapshot so the UI stream re-syncs. The
// outgoing focus manager stays running: a background session keeps searching
// its own tree.
func (vr *VectorRoots) ApplyFocus(ctx context.Context, root string) error {
	root = canonicalRoot(root)
	if root == "" {
		return errVectorNoTarget
	}
	return vr.refreshFocusStatus(ctx, root, vr.changeStatusFocus(root))
}

func (vr *VectorRoots) refreshFocusStatus(ctx context.Context, root string, generation uint64) error {
	mgr, err := vr.ManagerForRoot(ctx, root)
	if err != nil {
		vr.f.log().Warn("vector roots: focus manager unavailable", "root", root, "error", err)
		vr.emitStatusForVisit(root, generation, nil, vr.f.vectorIndexStatusFromRegistryError(err), nil)
		return err
	}
	st := vr.f.vectorIndexStatusFromManager(mgr)
	vr.emitStatusForVisit(root, generation, mgr, st, mgr.Service().SearchStatus)
	return nil
}

// LeaveFocus clears the focus (No Project / CHAT mode: nothing is visible to
// search against). Live managers are untouched — their sessions keep running
// and searching their own trees.
func (vr *VectorRoots) LeaveFocus() {
	vr.changeStatusFocus("")
}

func (vr *VectorRoots) changeStatusFocus(root string) uint64 {
	vr.statusEmitMu.Lock()
	vr.mu.Lock()
	changed := vr.setFocusLocked(root)
	generation := vr.focusGeneration
	vr.unlockStatusTransition(changed)
	return generation
}

func (vr *VectorRoots) setFocusLocked(root string) bool {
	if vr.focus == root {
		return false
	}
	vr.focus = root
	vr.focusGeneration++
	return true
}

type vectorStatusInvalidation struct {
	FocusGeneration uint64 `json:"focus_generation"`
}

// unlockStatusTransition publishes the source change before another handoff can pass it.
func (vr *VectorRoots) unlockStatusTransition(changed bool) {
	generation := vr.focusGeneration
	vr.mu.Unlock()
	defer vr.statusEmitMu.Unlock()
	if changed && vr.f != nil && vr.f.emitEvent != nil {
		vr.f.emitEvent(EventVectorIndexStatus, vectorStatusInvalidation{FocusGeneration: generation})
	}
}

func (vr *VectorRoots) statusFocus() (root string, generation uint64) {
	vr.mu.Lock()
	defer vr.mu.Unlock()
	return vr.focus, vr.focusGeneration
}

// FocusRoot returns the current focus root ("" when unset).
func (vr *VectorRoots) FocusRoot() string {
	vr.mu.Lock()
	defer vr.mu.Unlock()
	return vr.focus
}

// FocusManager returns (creating if needed) the manager for the current focus
// root — the manager the user-facing RPCs operate on.
func (vr *VectorRoots) FocusManager(ctx context.Context) (*vectorindex.Manager, error) {
	root := vr.FocusRoot()
	if root == "" {
		return nil, errVectorNoTarget
	}
	return vr.ManagerForRoot(ctx, root)
}

// LiveManager returns the already-live manager for root WITHOUT creating one —
// the lookup-only path for notification and status probes. A hit refreshes the
// entry's LRU recency.
func (vr *VectorRoots) LiveManager(root string) *vectorindex.Manager {
	root = canonicalRoot(root)
	if root == "" {
		return nil
	}
	vr.mu.Lock()
	defer vr.mu.Unlock()
	e, ok := vr.roots[root]
	if !ok {
		return nil
	}
	e.lastUsed = time.Now()
	return e.mgr
}

// liveRootsForTest reports how many managers are currently live. Test-only
// introspection over the registry's internal state.
func (vr *VectorRoots) liveRootsForTest() int {
	vr.mu.Lock()
	defer vr.mu.Unlock()
	return len(vr.roots)
}

// ManagerForCleanup returns a manager usable for persisted-storage cleanup
// (DeleteProjectData is a plain fs operation, so ANY manager can run it): the
// focus manager when live, any live manager otherwise, or a THROWAWAY one the
// caller must Shutdown (disposable=true). Nil when nothing is available.
func (vr *VectorRoots) ManagerForCleanup() (mgr *vectorindex.Manager, disposable bool) {
	vr.mu.Lock()
	var live *vectorindex.Manager
	for _, e := range vr.roots {
		live = e.mgr
		break
	}
	factory := vr.factory
	settled := vr.readySettledLocked()
	vr.mu.Unlock()
	if live != nil {
		return live, false
	}
	if factory == nil || !settled {
		return nil, false
	}
	m, err := factory()
	if err != nil {
		vr.f.log().Debug("vector roots: cleanup manager build failed", "error", err)
		return nil, false
	}
	return m, true
}

// ManagerForContext is the agent-side routing primitive: it resolves the
// manager for the executor context's workspace root (the session's own tree),
// falling back to the focus root when the context carries none.
func (vr *VectorRoots) ManagerForContext(ctx context.Context) (*vectorindex.Manager, error) {
	root := canonicalRoot(sdktools.WorkspacePathFrom(ctx))
	if root == "" {
		root = vr.FocusRoot()
	}
	if root == "" {
		return nil, errVectorNoTarget
	}
	return vr.ManagerForRoot(ctx, root)
}

// NotifyFileChangeForRoot triggers debounced incremental re-indexing on the
// manager of root ("" = focus root). Lookup-only: a root with no live manager
// is skipped — it will index from scratch when next routed to.
func (vr *VectorRoots) NotifyFileChangeForRoot(root string) {
	if root = canonicalRoot(root); root == "" {
		root = vr.FocusRoot()
	}
	if root == "" {
		return
	}
	vr.mu.Lock()
	e, ok := vr.roots[root]
	vr.mu.Unlock()
	if ok && e.mgr != nil {
		e.mgr.NotifyFileChange()
	}
}

// Release shuts down and forgets the manager for root, returning it so the
// caller can clean the root's persisted data. Nil when none was live.
func (vr *VectorRoots) Release(root string) *vectorindex.Manager {
	root = canonicalRoot(root)
	vr.statusEmitMu.Lock()
	vr.mu.Lock()
	e, ok := vr.roots[root]
	delete(vr.roots, root)
	changed := ok && vr.focus == root && vr.setFocusLocked("")
	var closed chan struct{}
	if ok {
		// Park the root in the closing set around the Shutdown drain,
		// exactly like ReleaseProject and the LRU eviction (see
		// VectorRoots.closing): a ManagerForRoot racing this drain must
		// wait instead of rebuilding a second manager over the same chromem
		// storage. The drain stays synchronous — callers rely on the
		// returned manager being fully shut down (Windows handle-close).
		closed = make(chan struct{})
		if vr.closing == nil {
			vr.closing = make(map[string]chan struct{})
		}
		vr.closing[root] = closed
	}
	vr.unlockStatusTransition(changed)
	if !ok {
		return nil
	}
	e.mgr.Shutdown()
	vr.mu.Lock()
	if ch, isClosing := vr.closing[root]; isClosing && ch == closed {
		delete(vr.closing, root)
	}
	close(closed)
	vr.mu.Unlock()
	return e.mgr
}

// ReleaseProject shuts down and forgets every manager belonging to projectID,
// returning them for the caller's data cleanup.
func (vr *VectorRoots) ReleaseProject(projectID string) []*vectorindex.Manager {
	vr.statusEmitMu.Lock()
	vr.mu.Lock()
	var released []*vectorindex.Manager
	type closingEntry struct {
		root   string
		closed chan struct{}
	}
	var closing []closingEntry
	changed := false
	for root, e := range vr.roots {
		if e.projectID != projectID {
			continue
		}
		released = append(released, e.mgr)
		delete(vr.roots, root)
		if vr.focus == root {
			changed = vr.setFocusLocked("")
		}
		// Park the root in the closing set exactly like the LRU eviction
		// above (see VectorRoots.closing): a search issued while this
		// Shutdown is still draining must not rebuild over the same chromem
		// storage.
		closed := make(chan struct{})
		if vr.closing == nil {
			vr.closing = make(map[string]chan struct{})
		}
		vr.closing[root] = closed
		closing = append(closing, closingEntry{root: root, closed: closed})
	}
	vr.unlockStatusTransition(changed)
	for i, mgr := range released {
		mgr.Shutdown()
		e := closing[i]
		vr.mu.Lock()
		if ch, ok := vr.closing[e.root]; ok && ch == e.closed {
			delete(vr.closing, e.root)
		}
		close(e.closed)
		vr.mu.Unlock()
	}
	return released
}

// ShutdownAll shuts down every live manager and then closes the
// process-global embedder once. Idempotent; called from
// FrontendAPILifecycle.Cleanup.
func (vr *VectorRoots) ShutdownAll() {
	if vr == nil {
		return
	}
	vr.statusEmitMu.Lock()
	vr.mu.Lock()
	if vr.shutdown {
		vr.mu.Unlock()
		vr.statusEmitMu.Unlock()
		return
	}
	vr.shutdown = true
	managers := make([]*vectorindex.Manager, 0, len(vr.roots))
	for root, e := range vr.roots {
		managers = append(managers, e.mgr)
		delete(vr.roots, root)
	}
	closeEmbedder := vr.closeEmbedder
	vr.focus = ""
	vr.focusGeneration++
	vr.unlockStatusTransition(true)

	for _, mgr := range managers {
		mgr.Shutdown()
	}
	// The corpus registry's residency slots die with the process: managers
	// have drained (their corpus refs released into retention), so Close
	// settles every retained handle and retires any straggler (it closes at
	// its last release). A Disable() deliberately does NOT do this — the
	// restartable enable/disable cycle reuses the retained corpora.
	if vr.corpus != nil {
		vr.corpus.Close()
	}
	if closeEmbedder != nil {
		if err := closeEmbedder(); err != nil {
			vr.f.log().Warn("failed to close vector embedder", "error", err)
		}
	}
}

// Disable is the live off-switch behind UpdateIndexingSettings enabled=false
// (and the startup skip when the config boots with indexing off): it shuts
// down every live manager, releases the process-global embedder, drops the
// factory, and parks the registry so every routing path fails fast with
// errVectorDisabled until the restartable init re-wires a factory
// (SetFactory clears the flag). Unlike ShutdownAll it is NOT final — the
// focus root is kept (it describes the Git panel, not a manager) and the
// shutdown flag stays clear so a later enable works. Idempotent: a second
// call on an already-disabled registry finds no managers and a nil
// closeEmbedder and is a pure no-op. The desktop launcher hook must
// invalidate any in-flight init BEFORE this runs (see
// SetVectorIndexEnabledHook): a late SetFactory would otherwise resurrect a
// factory after Disable unwound it.
func (vr *VectorRoots) Disable() {
	if vr == nil {
		return
	}
	vr.statusEmitMu.Lock()
	vr.mu.Lock()
	if vr.shutdown || vr.disabled {
		vr.unlockStatusTransition(false)
		return
	}
	vr.disabled = true
	vr.focusGeneration++
	managers := make([]*vectorindex.Manager, 0, len(vr.roots))
	for root, e := range vr.roots {
		managers = append(managers, e.mgr)
		delete(vr.roots, root)
	}
	closeEmbedder := vr.closeEmbedder
	// Drop the wiring: factory/ready must read as "nothing wired" so
	// FactoryReady() reports false (the project-switch deferral path) and a
	// stray awaitReady waiter (blocked on the OLD channel) still unblocks —
	// it re-checks the disabled flag above on its next call.
	vr.factory = nil
	vr.ready = nil
	vr.closeEmbedder = nil
	vr.unlockStatusTransition(true)

	for _, mgr := range managers {
		mgr.Shutdown()
	}
	if closeEmbedder != nil {
		if err := closeEmbedder(); err != nil {
			vr.f.log().Warn("failed to close vector embedder on disable", "error", err)
		}
	}
}

// Disabled reports whether the registry is parked by Disable (vector_index.
// enabled: false). Exposed for status surfaces.
func (vr *VectorRoots) Disabled() bool {
	if vr == nil {
		return false
	}
	vr.mu.Lock()
	defer vr.mu.Unlock()
	return vr.disabled
}

// ReloadPolicy applies an indexing-policy change (exclude_patterns /
// index_submodules / respect_gitignore / respect_aiignore) while indexing
// stays enabled: every live manager is released — each one baked the
// previous policy into its Indexer at SwitchProject — and the focus root's
// manager is rebuilt immediately so the next (incremental) pass applies the
// new policy and evicts files the new exclude set covers. Non-focus roots
// pick the policy up when next routed to (their managers are built from the
// live config by the factory). Roots whose Shutdown is still draining are
// parked in the closing set exactly like an eviction, so a concurrent search
// cannot rebuild a second manager over the same chromem storage.
func (vr *VectorRoots) ReloadPolicy(ctx context.Context) {
	if vr == nil {
		return
	}
	vr.statusEmitMu.Lock()
	vr.mu.Lock()
	if vr.shutdown || vr.disabled {
		vr.unlockStatusTransition(false)
		return
	}
	changed := vr.roots[vr.focus] != nil
	if changed {
		vr.focusGeneration++
	}
	type closingEntry struct {
		root   string
		closed chan struct{}
	}
	released := make([]*vectorindex.Manager, 0, len(vr.roots))
	closing := make([]closingEntry, 0, len(vr.roots))
	for root, e := range vr.roots {
		released = append(released, e.mgr)
		delete(vr.roots, root)
		closed := make(chan struct{})
		if vr.closing == nil {
			vr.closing = make(map[string]chan struct{})
		}
		vr.closing[root] = closed
		closing = append(closing, closingEntry{root: root, closed: closed})
	}
	vr.unlockStatusTransition(changed)

	for i, mgr := range released {
		mgr.Shutdown()
		e := closing[i]
		vr.mu.Lock()
		if ch, ok := vr.closing[e.root]; ok && ch == e.closed {
			delete(vr.closing, e.root)
		}
		close(e.closed)
		vr.mu.Unlock()
	}
	if len(released) > 0 {
		vr.f.log().Info("vector roots: released live managers for an indexing-policy change", "count", len(released))
	}
	// Rebuild the focus root so the UI streams the fresh pass and the new
	// policy takes effect without waiting for the next routed search. The
	// factory snapshots the live config, so the rebuilt manager carries the
	// policy that was just persisted.
	if focus, generation := vr.statusFocus(); focus != "" {
		if err := vr.refreshFocusStatus(ctx, focus, generation); err != nil {
			vr.f.log().Warn("vector roots: focus rebuild after policy change failed", "root", focus, "error", err)
		}
	}
}

// worktreeStorageNames lists the per-tree storage roots under a project
// vector index's worktrees container. A read error (missing container — the
// project never indexed a managed tree) yields nil: nothing to enumerate.
func worktreeStorageNames(viRoot string) []string {
	entries, err := os.ReadDir(filepath.Join(viRoot, "worktrees"))
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, filepath.Join(viRoot, "worktrees", e.Name()))
	}
	return out
}

// ---------------------------------------------------------------------------
// Router: the shared search closures (semantic_search tool + RAG hints)
// ---------------------------------------------------------------------------

// SetVectorRoots late-binds the per-root registry onto the Application; the
// search closures resolve it at call time and report the still-loading error
// until this wiring lands (microseconds later in startup, and before any
// session can run a tool).
func (app *Application) SetVectorRoots(vr *VectorRoots) {
	app.vectorRootsPtr.Store(vr)
}

// vectorRootsRegistry returns the late-bound registry (nil before wiring).
func (app *Application) vectorRootsRegistry() *VectorRoots {
	return app.vectorRootsPtr.Load()
}

// buildVectorRouter produces the per-root VectorSearchFunc /
// VectorSearchWaitFunc pair. waitFunc is THE bounded readiness waiter under
// one searchWaitTimeout deadline; searchFunc never waits for index readiness;
// waitTimeout <= 0 is the explicit fail-fast sentinel.
func (app *Application) buildVectorRouter(waitTimeout time.Duration) (builtins.VectorSearchFunc, builtins.VectorSearchWaitFunc) {
	resolve := func(ctx context.Context) (*VectorRoots, *vectorindex.Manager, error) {
		vr := app.vectorRootsRegistry()
		if vr == nil {
			return nil, nil, errVectorStillLoading
		}
		mgr, err := vr.ManagerForContext(ctx)
		return vr, mgr, err
	}

	searchFunc := builtins.VectorSearchFunc(func(ctx context.Context, opts builtins.VectorSearchOptions) ([]builtins.VectorSearchResult, error) {
		// The timeout wrap bounds query execution only (embedding, scan,
		// fuse) — defense-in-depth, not a readiness wait; readiness is the
		// caller's bounded step (waitFunc for the tool, the shared-deadline
		// pre-wait for RAG hints).
		if waitTimeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, waitTimeout)
			defer cancel()
		}
		vr, mgr, err := resolve(ctx)
		if err != nil {
			return nil, err
		}
		if err := vr.awaitReady(ctx, waitTimeout > 0); err != nil {
			return nil, err
		}
		// Never a blocking readiness wait here: a pass starting between the
		// caller's gate and this call must fail fast, not block.
		results, err := mgr.Service().HybridSearchNoWait(ctx, vectorindex.SearchOptions{
			Query:       opts.Query,
			TopK:        opts.TopK,
			Mode:        vectorindex.ParseMode(opts.Mode),
			FilePattern: opts.FilePattern,
			MustMatch:   opts.MustMatch,
		})
		if err != nil {
			if errors.Is(err, vectorindex.ErrNotReady) {
				return nil, mgr.NotReadyError()
			}
			return nil, err
		}
		out := make([]builtins.VectorSearchResult, len(results))
		for i, r := range results {
			out[i] = builtins.VectorSearchResult{
				FilePath:    r.FilePath,
				FileName:    r.FileName,
				Content:     r.Content,
				Score:       r.Score,
				StartLine:   r.StartLine,
				EndLine:     r.EndLine,
				Language:    r.Language,
				VectorRank:  r.VectorRank,
				LexicalRank: r.LexicalRank,
			}
		}
		return out, nil
	})

	waitFunc := builtins.VectorSearchWaitFunc(func(ctx context.Context) error {
		if waitTimeout <= 0 {
			// Fail-fast: non-blocking readiness checks only, zero waiting.
			vr, mgr, err := resolve(ctx)
			if err != nil {
				return err
			}
			if err := vr.awaitReady(ctx, false); err != nil {
				return err
			}
			if !mgr.Service().IsReady() {
				return mgr.NotReadyError()
			}
			return nil
		}
		// One deadline covers both stages: the embedder wait (background
		// init) and the per-root index readiness (Service.WaitReady).
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, waitTimeout)
		defer cancel()
		vr, mgr, err := resolve(ctx)
		if err != nil {
			return err
		}
		if err := vr.awaitReady(ctx, true); err != nil {
			return err
		}
		if err := mgr.Service().WaitReady(ctx); err != nil {
			return mgr.NotReadyError()
		}
		return nil
	})

	return searchFunc, waitFunc
}
