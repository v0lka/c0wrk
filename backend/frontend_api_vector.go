package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core/vectorindex"
	"github.com/v0lka/c0wrk/core/vectorindex/embedding"
)

const defaultVectorBrowseTopK = 50

// vectorIndexReindexReadyWait bounds ReindexVectorIndex's wait for a freshly
// created manager's initialization before it starts the pass.
const vectorIndexReindexReadyWait = 30 * time.Second

// vectorIndexTarget is the resolved (workspace root, storage root) pair the
// vector index must target: the workspace the indexer walks and the branch is
// detected from, plus the per-target storage root for its collections.
type vectorIndexTarget struct {
	workspacePath string
	storagePath   string
}

// resolveVectorIndexTarget resolves the effective vector-index target for
// project p: a managed-worktree session of p targets its OWN tree root with
// worktree-scoped storage; every other case keeps the checkout. Membership is
// decided by containment inside THIS project's .worktrees container. This is
// the INITIAL focus resolution at project switch (the root is handed to
// ApplyFocus). See specs/domains/workspace.md (session-workspace routing).
func (f *FrontendAPI) resolveVectorIndexTarget(switchCtx context.Context, p *project.ProjectInfo) vectorIndexTarget {
	base := vectorIndexTarget{
		workspacePath: p.WorkspacePath,
		storagePath:   config.ProjectVectorIndexPath(f.agentDir, p.ID),
	}
	if p.IsNoProject || f.appCell() == nil || f.app.Manager() == nil {
		return base
	}
	// Both reads below are bounded by terminalPathLookupTimeout:
	// Manager.WorkspacePathFor's contract makes the CALLER bound the
	// session-row read, and the bound derives from the switch-section
	// deadline so a saturated pool cannot stack budgets inside the critical
	// section. A timeout degrades to base — the fail-soft default of every
	// negative branch here.
	ctx, cancel := context.WithTimeout(switchCtx, terminalPathLookupTimeout)
	defer cancel()
	savedID := ""
	if f.projStore != nil {
		if st, err := f.projStore.LoadUIState(ctx, p.ID); err == nil && st != nil {
			savedID = strings.TrimSpace(st.SavedSessionID)
		}
	}
	if savedID == "" {
		return base
	}
	ws, ok := f.app.Manager().WorkspacePathFor(ctx, savedID)
	if !ok || ws == "" || ws == p.WorkspacePath {
		return base
	}
	target, ok := f.managedWorktreeVectorTarget(p, ws)
	if !ok {
		return base
	}
	return target
}

// managedWorktreeVectorTarget derives the worktree's vector target: the
// workspace is the tree root itself; storage is the PROJECT's shared store
// (ADR-104 stage 2 owner/view — the tree reads the snapshot-keyed corpus
// read-only and writes only its per-root overlay; the embedding cache is the
// project's single content-addressed cache). Membership is decided by
// containment inside THIS project's .worktrees container.
func (f *FrontendAPI) managedWorktreeVectorTarget(p *project.ProjectInfo, ws string) (vectorIndexTarget, bool) {
	f.seedAcquire()
	if _, err := config.ManagedWorktreeNameFromPath(p.WorkspacePath, ws); err != nil {
		return vectorIndexTarget{}, false
	}
	return vectorIndexTarget{
		workspacePath: ws,
		storagePath:   config.ProjectVectorIndexPath(f.agentDir, p.ID),
	}, true
}

// storedProjectRoot returns the project row's stored (unresolved) workspace
// path — the registration form — for legacy-form comparisons. Fail-soft:
// ok=false when the manager is unwired or the row is unreadable.
func (f *FrontendAPI) storedProjectRoot(projectID string) (string, bool) {
	if f.projectManager == nil {
		return "", false
	}
	p, err := f.projectManager.GetProject(projectID)
	if err != nil || p == nil {
		f.log().Debug("vector index: cannot read the project row for the stored root",
			"project", projectID, "error", err)
		return "", false
	}
	return p.WorkspacePath, true
}

// deleteWorktreeVectorIndex releases a managed tree's per-root manager and
// removes its persisted vector-index state (worktree-scoped storage root plus
// per-tree embedding cache). Best-effort by design — the tree is already gone.
// releasedPath lists EVERY on-disk spelling the tree was known under — the
// dead-worktree GC (vector_dead_worktrees.go) probes them all before calling,
// the release paths pass the binding's tree path; with none, the legacy
// checkout-local path derived from repoRoot is the single spelling. The
// registry Release happens FIRST: it shuts the manager down (dropping open
// chromem handles) before DeleteProjectData wipes the storage, so the removal
// works on Windows too. Returns the regular-file bytes it removed — 0 when
// nothing was removed, or a resurrected spelling kept the tree's data.
func (f *FrontendAPI) deleteWorktreeVectorIndex(repoRoot, projectID, name string, releasedPath ...string) int64 {
	f.seedAcquire()
	vr := f.vectorRootsRegistry()
	derived, derivErr := config.ManagedWorktreePath(repoRoot, name)
	if derivErr != nil {
		f.log().Debug("vector index: cannot derive worktree root for release",
			"project", projectID, "worktree", name, "error", derivErr)
		derived = filepath.Join(config.ManagedWorktreesDir(repoRoot), name)
	}
	// Every spelling the tree was ever keyed under: the raw form (the
	// overlay key is the fingerprint of the raw root) and the canonical form
	// (the registry key — a manager is built with the canonical root, so its
	// overlay lives under that spelling).
	spellings := make([]string, 0, 2*(len(releasedPath)+2))
	addSpelling := func(treePath string) {
		if treePath == "" {
			return
		}
		for _, existing := range spellings {
			if existing == treePath {
				return
			}
		}
		spellings = append(spellings, treePath)
	}
	for _, treePath := range releasedPath {
		addSpelling(treePath)
		addSpelling(canonicalWorktreeRoot(treePath))
	}
	if len(spellings) == 0 {
		addSpelling(derived)
		addSpelling(canonicalWorktreeRoot(derived))
	}
	// Legacy rows keep a symlinked ancestor in their stored root: AGENT
	// routing keys a tree's live manager under the raw stored spelling, while
	// the repo root here is canonical. Release the stored spelling too, so the
	// delete shuts the legacy-keyed manager down as well. Fail-soft: an
	// unreadable project row only skips the second key.
	if stored, ok := f.storedProjectRoot(projectID); ok && stored != repoRoot {
		alt, altErr := config.ManagedWorktreePath(stored, name)
		if altErr != nil {
			alt = filepath.Join(config.ManagedWorktreesDir(stored), name)
		}
		addSpelling(alt)
		addSpelling(canonicalWorktreeRoot(alt))
	}

	// RESURRECTION GUARD (ADR-104 stage 5), inner half: a tree path that
	// exists again is a NEW tree (a racing adoption's Recreate — or, for the
	// GC sweep, a tree re-created between its liveness probe and this
	// cleanup), and its overlay, ownership marker and legacy storage are the
	// live tree's data. The os.Stat probe must run BEFORE vr.Release —
	// Release removes the root's manager, so a LiveManager probe after it is
	// nil by construction and could never fire. The manager releases still
	// happen for every spelling (callers rely on the synchronous drain for
	// Windows handle-close, and a manager is an in-process cache over
	// durable data — a resurrected root transparently rebuilds its manager
	// on next use); the DATA cleanup is skipped entirely when ANY spelling
	// is resurrected, deferring it to that tree's own next release.
	overlayPaths := make([]string, 0, len(spellings))
	var mgr *vectorindex.Manager
	resurrected := false
	for _, treePath := range spellings {
		if info, err := os.Stat(treePath); err == nil && info.IsDir() {
			f.log().Debug("vector index: released worktree resurrected before cleanup; keeping its vector data",
				"project", projectID, "worktree", name, "root", treePath)
			resurrected = true
		} else {
			overlayPaths = append(overlayPaths, treePath)
		}
		if m := vr.Release(treePath); m != nil && mgr == nil {
			mgr = m
		}
	}
	if resurrected {
		// The resurrected tree's overlay, marker AND legacy per-tree storage
		// are its live data — skip the whole vector cleanup, exactly like
		// the outer guard, deferring it to that tree's own next release.
		return 0
	}

	var freed int64
	// ADR-104 stage 2 (owner/view): the tree's per-root overlay inside the
	// PROJECT's shared store goes away with the tree; the snapshot corpora
	// stay (the checkout and other trees may still view them). Overlay keys
	// are fingerprinted off the raw tree path, so every spelling the tree
	// was ever keyed under is cleaned — except the resurrected spellings the
	// guard above already left out of overlayPaths.
	sharedRoot := config.ProjectVectorIndexPath(f.agentDir, projectID)
	for _, treePath := range overlayPaths {
		removed, err := vectorindex.DeleteRootOverlay(sharedRoot, treePath)
		freed += removed
		if err != nil {
			f.log().Warn("vector index: failed to remove released worktree overlay from the shared store",
				"project", projectID, "worktree", name, "error", err)
		}
	}

	// Legacy per-tree storage roots (pre-shared-store builds) still get
	// their best-effort cleanup.
	storage, err := config.WorktreeVectorIndexPath(f.agentDir, projectID, name)
	if err != nil {
		f.log().Debug("vector index: cannot derive worktree storage path for cleanup",
			"project", projectID, "worktree", name, "error", err)
		return freed
	}
	clean, disposable := mgr, false
	if clean == nil {
		// No live manager for this tree (and none anywhere, under on-demand
		// indexing — ManagerForCleanup never builds a throwaway). The tree's
		// own managers were released and drained synchronously above, so no
		// live or parked state holds handles over this legacy storage root
		// and DeleteProjectData's park-slot fixup would be vacuous: the
		// removal is the plain fs operation either way — a live manager runs
		// it through DeleteProjectData, otherwise removeDirAccounting does
		// the same bytes. Neither an enabled-but-unbuilt nor a disabled
		// registry may strand the tree's index storage.
		clean, disposable = vr.ManagerForCleanup()
	}
	switch {
	case clean != nil:
		before := dirBytes(storage)
		if err := clean.DeleteProjectData(storage); err != nil {
			f.log().Warn("vector index: failed to remove released worktree index data",
				"project", projectID, "worktree", name, "error", err)
		} else {
			freed += before
		}
		if disposable {
			clean.Shutdown()
		}
	default:
		freed += f.removeDirAccounting(storage, "released worktree index data", projectID, name)
	}

	// The per-tree cache lives INSIDE the tree's storage root, so the
	// DeleteProjectData removal above already dropped it; the explicit removal
	// stays as belt-and-braces. The LEGACY sibling location (pre-containment-
	// fix builds, issue #137 step 1) is removed too: those trees carry seed
	// copies nothing ever read.
	if cache, cerr := config.WorktreeEmbeddingCachePath(f.agentDir, projectID, name); cerr == nil {
		freed += f.removeDirAccounting(cache, "released worktree embedding cache", projectID, name)
	}
	if legacy, lerr := config.LegacyWorktreeEmbeddingCachePath(f.agentDir, projectID, name); lerr == nil {
		freed += f.removeDirAccounting(legacy, "legacy worktree embedding cache", projectID, name)
	}
	return freed
}

// SearchVectorStore searches the vector store, routed to the Git-panel FOCUS
// tree's manager — the user's search follows the tree the panel displays (see
// specs/domains/workspace.md, session-workspace routing). An empty req.Query
// browses arbitrary chunks through BrowseWithFilter; otherwise it dispatches
// to Service.HybridSearch with the requested mode (hybrid | vector | lexical;
// empty defaults to hybrid with auto-fallback to vector when the lexical
// index is empty). req.TopK defaults to 50 when <= 0.
func (f *FrontendAPI) SearchVectorStore(req SearchRequest) ([]VectorStoreEntry, error) {
	// No Project (CHAT mode): the vector index is disabled. Empty results,
	// not an error, so the frontend renders an empty state.
	if f.isNoProject() {
		return []VectorStoreEntry{}, nil
	}

	vm, err := f.vectorRootsRegistry().FocusManager(f.ctx())
	if err != nil {
		// Carry the routing cause instead of a bare refusal, so the frontend
		// can branch on the sentinel (the sibling ReindexVectorIndex's shape).
		return nil, fmt.Errorf("vector search: %w", err)
	}

	topK := req.TopK
	if topK <= 0 {
		topK = defaultVectorBrowseTopK
	}

	vectorSvc := vm.Service()

	var results []vectorindex.SearchResult

	// Defense-in-depth: bound the readiness wait with the same knob that
	// bounds the semantic_search tool (vector_index.search_wait_timeout_ms),
	// so the RPC can never block unboundedly while a full index is stuck. The
	// fail-fast sentinel (0) dispatches to the NoWait variants: a not-ready
	// index errors immediately AND a pass starting between the readiness
	// state and the call cannot block the RPC.
	ctx := f.ctx()
	failFast := false
	if wait := vm.SearchWaitTimeout(); wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	} else {
		failFast = true
	}

	if req.Query == "" {
		if failFast {
			results, err = vectorSvc.BrowseWithFilterNoWait(ctx, topK, req.FilePattern)
		} else {
			results, err = vectorSvc.BrowseWithFilter(ctx, topK, req.FilePattern)
		}
	} else {
		opts := vectorindex.SearchOptions{
			Query:       req.Query,
			TopK:        topK,
			Mode:        vectorindex.ParseMode(req.Mode),
			FilePattern: req.FilePattern,
			MustMatch:   req.MustMatch,
		}
		if failFast {
			results, err = vectorSvc.HybridSearchNoWait(ctx, opts)
		} else {
			results, err = vectorSvc.HybridSearch(ctx, opts)
		}
	}
	if err != nil {
		// Fail-fast observed a not-ready index (including the
		// pass-started-after-gate race): surface the actionable status.
		if errors.Is(err, vectorindex.ErrNotReady) {
			return nil, vm.NotReadyError()
		}
		// The wait bound expired before readiness: same actionable status.
		if !vectorSvc.IsReady() {
			return nil, vm.NotReadyError()
		}
		return nil, err
	}

	out := make([]VectorStoreEntry, len(results))
	for i, r := range results {
		out[i] = VectorStoreEntry{
			FilePath:     r.FilePath,
			FileName:     r.FileName,
			Content:      r.Content,
			Score:        r.Score,
			StartLine:    r.StartLine,
			EndLine:      r.EndLine,
			Language:     r.Language,
			VectorScore:  r.VectorScore,
			LexicalScore: r.LexicalScore,
			VectorRank:   r.VectorRank,
			LexicalRank:  r.LexicalRank,
		}
	}

	return out, nil
}

// Status literals for GetVectorIndexStatus's non-manager branches. The
// manager reports its own states (ready/indexing/reindexing/loading/...);
// these name the routing outcomes the registry contributes.
const (
	// vectorStateUnavailable is the terminal "nothing to search" state — the
	// index cannot answer for this target. Every such snapshot carries a
	// non-empty LastError, so the UI never renders a bare broken state.
	vectorStateUnavailable = "unavailable"
	// vectorStateLoading is the non-failure window: the embedder init has not
	// settled yet, or the root's manager is being replaced (LRU eviction).
	// Neither is a broken index — both resolve on their own.
	vectorStateLoading = "loading"
	// vectorStateIdle is the on-demand surface (ADR-164 follow-up): the focus
	// root is routable and nothing is wrong, but no manager has been built
	// for it yet. The index is created by the next routed request
	// (semantic_search, RAG hints, the UI search) or by the deferred focus
	// build; the status RPC itself only looks, never builds. Not a failure
	// and not a window: no cause, no kind, no progress.
	vectorStateIdle = "idle"
)

// Vector status error kinds the registry contributes (VectorIndexStatus.
// ErrorKind). The manager's own values come from vectorindex.IndexErrorKind
// (repairable / transient / fatal / unknown, plus the incremental circuit
// breaker's "suspended"); these name the routing and window outcomes that
// never reach a manager.
const (
	// vectorErrorKindLoading — the background embedder init has not produced
	// a manager factory yet.
	vectorErrorKindLoading = "loading"
	// vectorErrorKindRestarting — the root's manager is still draining from
	// an LRU eviction over the same storage; the next request finds it live.
	vectorErrorKindRestarting = "restarting"
	// vectorErrorKindNoTarget — no focus root resolved (or a foreign root):
	// there is nothing to search against.
	vectorErrorKindNoTarget = "no_target"
	// vectorErrorKindShuttingDown — the registry is shutting down (app exit).
	vectorErrorKindShuttingDown = "shutting_down"
)

// vectorIndexNoProjectReason is the cause attached to the dormant subsystem's
// status in No Project (CHAT) mode — the same string on every path that
// reports it, so the UI can render one coherent explanation.
const vectorIndexNoProjectReason = "vector index is unavailable in No Project mode (there is no workspace to index)"

// GetVectorIndexStatus returns the current state and progress of the
// vector index for the FOCUS tree (the Git-panel focus root; ADR-080).
func (f *FrontendAPI) GetVectorIndexStatus() VectorIndexStatus {
	vr := f.vectorRootsRegistry()
	for {
		root, generation := vr.statusFocus()
		noProject := f.isNoProject()
		st := f.readVectorIndexStatus(vr, root, noProject)
		f.applyEmbedderInfo(&st)
		if _, current := vr.statusFocus(); current == generation && f.isNoProject() == noProject {
			st.FocusGeneration = generation
			return st
		}
	}
}

func (f *FrontendAPI) readVectorIndexStatus(vr *VectorRoots, root string, noProject bool) VectorIndexStatus {
	if noProject {
		return VectorIndexStatus{
			State:     vectorStateUnavailable,
			Indices:   []string{},
			LastError: vectorIndexNoProjectReason,
			ErrorKind: vectorErrorKindNoTarget,
		}
	}
	if root == "" {
		if vr.Disabled() {
			return f.vectorIndexStatusFromRegistryError(errVectorDisabled)
		}
		return f.vectorIndexStatusFromRegistryError(errVectorNoTarget)
	}
	// Lookup-only: the status RPC never builds (ADR-164 follow-up). An
	// unbuilt-but-routable focus root reports `idle`; a live manager reports
	// its own state; every registry verdict keeps its honest mapping.
	vm, err := vr.StatusManager(f.ctx(), root)
	if errors.Is(err, errVectorIdle) {
		return f.vectorIndexStatusIdle()
	}
	if err != nil {
		return f.vectorIndexStatusFromRegistryError(err)
	}
	return f.vectorIndexStatusFromManager(vm)
}

// vectorIndexStatusIdle is the wire shape of the on-demand surface: the
// focus root is routable, nothing is wrong, and no manager exists yet. No
// cause and no kind (it is neither a failure nor a window), no progress —
// the index is built by the next routed request or the deferred focus build.
func (f *FrontendAPI) vectorIndexStatusIdle() VectorIndexStatus {
	return VectorIndexStatus{State: vectorStateIdle, Indices: []string{}}
}

// applyStallToWire maps the manager's pass-liveness snapshot onto the wire
// status: an open window surfaces as stalled + stage + whole-second silence;
// a resolved or absent one zeroes the fields, so the wire never reports a
// stale stall (omitempty drops them, and "stalled" is visible exactly while
// it exists).
func applyStallToWire(result *VectorIndexStatus, stall vectorindex.StallSnapshot) {
	if !stall.Stalled {
		result.Stalled = false
		result.StallStage = ""
		result.StallSeconds = 0
		return
	}
	result.Stalled = true
	result.StallStage = stall.Stage
	result.StallSeconds = int(stall.SilentFor / time.Second)
}

// vectorIndexStatusFromRegistryError maps a FocusManager/routing failure onto
// the wire status. The contract is asymmetric on purpose:
//
//   - a disabled registry is a USER state, not a failure — "disabled" with no
//     cause (the switch IS the explanation);
//   - the still-loading window and an LRU-eviction drain are NOT failures —
//     "loading" (kind loading / restarting), never "unavailable": the index
//     was never broken and both resolve without user action;
//   - every genuinely unavailable outcome carries its cause and kind, so the
//     "unavailable always explains itself" invariant holds for foreign/no
//     targets, a shutting-down registry, a dead embedder and any wrapped
//     build/init error alike.
func (f *FrontendAPI) vectorIndexStatusFromRegistryError(err error) VectorIndexStatus {
	result := VectorIndexStatus{Indices: []string{}}
	switch {
	case errors.Is(err, errVectorDisabled):
		result.State = vectorStateDisabled
	case errors.Is(err, errVectorStillLoading):
		result.State = vectorStateLoading
		result.ErrorKind = vectorErrorKindLoading
		result.LastError = err.Error()
	case errors.Is(err, errVectorRestarting):
		result.State = vectorStateLoading
		result.ErrorKind = vectorErrorKindRestarting
		result.LastError = err.Error()
	case errors.Is(err, errVectorNoTarget):
		result.State = vectorStateUnavailable
		result.ErrorKind = vectorErrorKindNoTarget
		result.LastError = err.Error()
	case errors.Is(err, errVectorShuttingDown):
		result.State = vectorStateUnavailable
		result.ErrorKind = vectorErrorKindShuttingDown
		result.LastError = err.Error()
	default:
		// Building/initializing a manager failed: the embedder never came up
		// or the store rejected the root. The kind rides the SAME taxonomy
		// the manager's own failures use (ClassifyInitError), so one cause
		// keeps one verdict whichever layer surfaced it — an EACCES/ENOSPC
		// while creating the storage directories stays `transient` (a retry
		// after the fault clears can succeed), and only genuinely settled
		// failures read `fatal`. A nil error cannot reach this branch; the
		// fallback keeps the wire kind non-empty regardless.
		result.State = vectorStateUnavailable
		kind := vectorindex.ClassifyInitError(err)
		if kind == "" {
			kind = vectorindex.IndexErrorKindUnknown
		}
		result.ErrorKind = string(kind)
		result.LastError = vectorindex.InitFailureReason(err)
	}
	return result
}

// vectorIndexStatusFromManager builds the wire status from a manager's live
// index state; embedder-info enrichment stays with the callers via
// applyEmbedderInfo.
func (f *FrontendAPI) vectorIndexStatusFromManager(vm *vectorindex.Manager) VectorIndexStatus {
	st := vm.GetIndexStatus()
	result := VectorIndexStatus{
		State:        string(st.State),
		Phase:        string(st.Phase),
		FilesIndexed: st.FilesIndexed,
		TotalFiles:   st.TotalFiles,
		CurrentFile:  st.CurrentFile,
		Branch:       st.Branch,
		LastError:    st.LastError,
		ErrorKind:    string(st.ErrorKind),
	}

	// The pass-liveness sub-status (core passStallTimeout): carried only
	// while the stall window is open — a resolved or absent stall maps to
	// the zero fields, so "stalled" is visible exactly while it exists.
	applyStallToWire(&result, st.Stall)

	// Compute progress as a fraction.
	if st.TotalFiles > 0 {
		result.Progress = float64(st.FilesIndexed) / float64(st.TotalFiles)
	}

	if svc := vm.Service(); svc != nil {
		applySearchStatus(&result, svc.SearchStatus())
	} else {
		result.Indices = []string{}
	}

	// The §5 disk ledger (ADR-104): the registry's cached snapshot for the
	// manager's physical store — populated by the hygiene pass; omitted
	// until then. The root comes from the MANAGER (lock-free for status:
	// the service's own StorageRoot takes the service read lock an
	// in-flight indexing pass holds — ADR-104 §4's never-block contract).
	if reg := f.vectorCorpusRegistry(); reg != nil {
		if root := vm.StorageRoot(); root != "" {
			result.Store = reg.StoreLedgerSnapshot(root)
		}
	}
	return result
}

func applySearchStatus(result *VectorIndexStatus, status vectorindex.SearchStatusSnapshot) {
	result.Indices = make([]string, 0, 2)
	result.Legs = nil
	if status.Vector {
		result.Indices = append(result.Indices, "vector")
	}
	if status.Lexical {
		result.Indices = append(result.Indices, "lexical")
	}
	if status.Legs.OverlayDisabled || status.Legs.CorpusDisabled {
		result.Legs = &status.Legs
	}
}

// ReindexVectorIndex forces a full reindex of the FOCUS tree's vector index,
// reconciling it against the workspace (full build when no index exists). The
// pass runs in the background and streams progress through
// vector_index:status events; an error is returned when the index is
// unavailable (No Project, no focus root, embedder still loading or failed).
//
// Since the store can be left unopenable by an incomplete publication (a
// corpus whose lexical leg is gone, a foreign era, torn §3 tables), the same
// action is the user-facing REPAIR for a stuck "unavailable" index: with no
// live collection the manager re-attaches the snapshot view, which makes the
// publication predicate reject the unopenable corpus and rebuild it from
// source (cache-spared) instead of silently doing nothing. The frontend keeps
// the action enabled in `unavailable` for exactly this reason.
func (f *FrontendAPI) ReindexVectorIndex() error {
	// No Project (CHAT mode): the vector index is disabled — nothing to reindex.
	if f.isNoProject() {
		return errors.New("vector index is unavailable in No Project mode")
	}

	vm, err := f.vectorRootsRegistry().FocusManager(f.ctx())
	if err != nil {
		// Carry the routing cause instead of a bare refusal: the frontend
		// surfaces the rejection (a runtime_error toast), and the honest
		// cause names the actual remedy (a dead embedder, a missing focus
		// root, the shutdown window) instead of a generic "not available".
		return fmt.Errorf("vector index not available: %w", err)
	}
	// A freshly created manager initializes asynchronously: SwitchProject
	// launches initProject and returns while the manager's pass count covers
	// that init. Wait (bounded) for the init before Reindex checks for an
	// active indexer, so a click on an idle root does not race the init it
	// just launched and fail with a false "no active workspace indexer; open
	// a project first". An already-initialized manager is ready already; a
	// never-initialized one (no init in flight) has nothing to wait for.
	if svc := vm.Service(); svc != nil && !svc.IsReady() && vm.Indexing() {
		waitCtx, cancel := context.WithTimeout(f.ctx(), vectorIndexReindexReadyWait)
		defer cancel()
		if err := svc.WaitReady(waitCtx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("vector index not ready yet: %w", errVectorStillLoading)
			}
			return fmt.Errorf("vector index not ready: %w", err)
		}
	}

	return vm.Reindex(f.ctx())
}

// VectorIndexDiagnosticsDump is the result of DumpVectorIndexDiagnostics: one
// on-demand diagnostics bundle the backend wrote to disk at the user's
// explicit request.
type VectorIndexDiagnosticsDump struct {
	// Path is the bundle file the RPC wrote (under
	// ~/.c0wrk/diagnostics/, a UTC-timestamped name).
	Path string `json:"path"`
	// Bytes is the bundle size in bytes.
	Bytes int64 `json:"bytes"`
	// Truncated reports the goroutine dump hit its 512 KiB cap (the
	// backend's fixed bound) — the evidence is complete for the captured
	// prefix only.
	Truncated bool `json:"truncated"`
}

// DumpVectorIndexDiagnostics writes one on-demand vector-index diagnostics
// bundle and returns where it landed. The bundle pairs the focus root's live
// status snapshot (the stalled sub-status included) with the same capped
// all-goroutine stack dump the pass-stall watchdog logs as evidence — the
// on-demand "collect diagnostics" action: the user can capture the
// blocking-call evidence without waiting for a stall Warn, and the file gives
// support one artifact instead of a log hunt. Nothing here is automatic; the
// only writer is this RPC.
//
// The routing is LOOKUP-ONLY: No Project and every registry routing failure
// reject with the carried cause, so a click that cannot produce diagnostics
// says why instead of writing an empty bundle; an idle focus root (no live
// manager) writes the bundle with the idle status and says so in the header
// instead of building the index the click was meant to observe (ADR-164 D4).
func (f *FrontendAPI) DumpVectorIndexDiagnostics() (VectorIndexDiagnosticsDump, error) {
	if f.isNoProject() {
		return VectorIndexDiagnosticsDump{}, errors.New("vector index diagnostics are unavailable in No Project mode")
	}
	vr := f.vectorRootsRegistry()
	root, _ := vr.statusFocus()
	vm, err := vr.StatusManager(f.ctx(), root)
	if err != nil && !errors.Is(err, errVectorIdle) {
		return VectorIndexDiagnosticsDump{}, fmt.Errorf("vector index not available: %w", err)
	}
	if f.agentDir == "" {
		return VectorIndexDiagnosticsDump{}, errors.New("agent directory not set")
	}

	var st VectorIndexStatus
	if errors.Is(err, errVectorIdle) {
		st = f.vectorIndexStatusIdle()
	} else {
		st = f.vectorIndexStatusFromManager(vm)
	}
	f.applyEmbedderInfo(&st)
	dump, truncated := vectorindex.GoroutineDump()

	bundle := vectorDiagnosticsBundle(st, dump, truncated)
	dir := config.DiagnosticsDir(f.agentDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return VectorIndexDiagnosticsDump{}, fmt.Errorf("create diagnostics directory: %w", err)
	}
	// Nanosecond timestamp: two collections inside one second must not
	// silently overwrite each other.
	name := "vector-index-" + time.Now().UTC().Format("20060102T150405.000000000Z") + ".txt"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		return VectorIndexDiagnosticsDump{}, fmt.Errorf("write diagnostics bundle: %w", err)
	}

	f.log().Info("vector index diagnostics collected", "path", path, "bytes", len(bundle), "dump_truncated", truncated)
	return VectorIndexDiagnosticsDump{Path: path, Bytes: int64(len(bundle)), Truncated: truncated}, nil
}

// vectorDiagnosticsBundle renders the diagnostics file: a small human-readable
// header (the stall evidence in words), the full status snapshot as JSON (the
// self-contained machine part — future additions ride along), then the
// all-goroutine stack dump. Content mirrors what the pass watchdog logs; the
// bundle only adds the status snapshot around it.
func vectorDiagnosticsBundle(st VectorIndexStatus, dump string, truncated bool) []byte {
	var sb strings.Builder
	sb.WriteString("c0wrk vector-index diagnostics\n")
	sb.WriteString("collected: " + time.Now().UTC().Format(time.RFC3339Nano) + "\n")
	if st.State == vectorStateIdle {
		sb.WriteString("manager: none — the focus root is idle; nothing built yet\n")
	}
	if st.Stalled {
		fmt.Fprintf(&sb,
			"stalled: stage %q, no progress for %d s (threshold: 5 m)\n",
			st.StallStage, st.StallSeconds,
		)
	} else {
		sb.WriteString("stalled: no\n")
	}
	if truncated {
		sb.WriteString("goroutine dump: TRUNCATED at the 512 KiB cap\n")
	}
	sb.WriteString("\n## status\n")
	if b, err := json.MarshalIndent(st, "", "  "); err == nil {
		sb.Write(b)
		sb.WriteString("\n")
	} else {
		sb.WriteString("(status marshal failed: " + err.Error() + ")\n")
	}
	sb.WriteString("\n## goroutines\n")
	sb.WriteString(dump)
	if !strings.HasSuffix(dump, "\n") {
		sb.WriteString("\n")
	}
	return []byte(sb.String())
}

// ListVectorIndexGPUs enumerates the GPUs visible on the machine for the
// vector-index settings device picker — the lazy, on-demand counterpart to the
// startup probe. Delegates to embedding.ListGPUDevices: NVIDIA via nvidia-smi
// (provider "cuda"), Intel via vulkaninfo (provider "openvino", always
// device_id 0 — the only value the plugin surface accepts), and the macOS
// CoreML entry (provider "coreml") on darwin; see specs/domains/workspace.md.
//
// The response also carries the per-OS selectable-provider list
// (supported_providers) the settings UI renders its provider options from —
// data instead of a frontend host check, so the macOS host sees CoreML
// offered and a hardware-less host keeps the controls muted from the same
// payload.
//
// Devices: no probe tool in PATH → an empty, non-nil slice with a nil error
// ("no GPUs to offer", not a failure). Probes found but failing with no source
// answering → nil slice with the wrapped error, so the UI distinguishes "no
// hardware" from "hardware present, probe failed"; a healthy source wins over
// a failing one. Independent of the running embedder — its facts travel in
// VectorIndexStatus via applyEmbedderInfo.
func (f *FrontendAPI) ListVectorIndexGPUs() (VectorGPUListResponse, error) {
	devices, err := embedding.ListGPUDevices(f.ctx())
	if err != nil {
		return VectorGPUListResponse{}, err
	}

	out := make([]GPUDeviceResponse, len(devices))
	for i, d := range devices {
		out[i] = GPUDeviceResponse{
			Index:    d.Index,
			Name:     d.Name,
			Provider: d.Provider,
		}
	}
	return VectorGPUListResponse{
		Devices:            out,
		SupportedProviders: embedding.SupportedExecutionProviders(runtime.GOOS),
	}, nil
}
