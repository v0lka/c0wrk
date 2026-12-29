# ADR-165: Dead managed-worktree vector-index garbage collection

## Status

Accepted

## Context

A managed worktree's vector-index state is derived data with several on-disk
homes. Since [ADR-104](104-content-addressed-vector-store.md) stage 2 a tree
writes only its per-root overlay inside the PROJECT's shared store (the
chromem branch root, the lexical directory, the file-hash sidecar, the
content-less marker, the §3 root state dir) plus — stage 5 — its ownership
marker `refs/root_<fingerprint>.ref`. Pre-shared-store builds additionally
left a legacy per-tree storage root (`<project vector index>/worktrees/<name>`
with its embedded cache) and the pre-containment-fix cache-sibling entry
(`<embedding cache>-worktrees/<name>`, issue #137 step 1).

The app owns two removal paths — session release
(`cleanupReleasedTreeVectorData`) and the Git panel's `DeleteWorktree` — and
both clean every home synchronously through `deleteWorktreeVectorIndex`,
behind the resurrection guard (ADR-104 stage 5: a path that exists again is
a NEW tree and keeps its data). But a tree can leave without either path
running: `git worktree remove` or `git worktree prune` in a terminal, a tree
deleted while the app was not running, a tree removed by an older build that
predated the cleanup, a container moved by hand.

Nothing revisited such a tree. The stale-branch prune keys on branch names,
the store hygiene sweep reclaims snapshots and superseded generations (never
`roots/`), the reachability sweep collects a dead root's overlay only when
that project's store is next opened — never for an inactive project — and
no sweep at all touched the legacy per-tree roots or the cache sibling. The
artifacts therefore accumulated without bound on machines where trees are
removed outside the app, and every dead root's marker kept its overlay
pinned in the meantime.

## Decision

1. **A filesystem-truth GC over recorded tree names**
   (`backend/vector_dead_worktrees.go`). For a project the sweep enumerates
   the recorded tree names — the directory entries of
   `<project vector index>/worktrees/`, of `<embedding cache>-worktrees/`, and
   the workspace roots recorded by the shared store's ownership markers
   (`refs/root_*.ref`, taking `filepath.Base` of a root that lies inside one
   of the project's managed containers — the only name source for a tree a
   current build provisioned) — and derives EVERY path spelling a tree with
   that name may occupy: the legacy checkout-local container under the
   project row's stored
   and canonical checkout roots (`config.ManagedWorktreePath`), and the
   project-scoped container (`config.NewManagedWorktreesDir`) under the
   current `git.worktrees_root` override and, when an override is active,
   under the default projects base as well. A tree is **alive while ANY
   spelling is a directory**; a probe that fails on anything but
   "does not exist" keeps the tree (fail-closed: an unreadable path may be a
   live tree). Every spelling gone → the tree is dead → the ordinary release
   cleanup runs for it, exactly as if the app had removed the tree.
2. **The release primitive is generalized, not duplicated.**
   `deleteWorktreeVectorIndex(repoRoot, projectID, name, releasedPath...)`
   takes every spelling the tree was known under, in raw form (the overlay
   key is the fingerprint of the raw root) and canonical form (the registry
   key — a manager is built with the canonical root, so its overlay lives
   under that spelling). The resurrection guard runs per spelling BEFORE the
   manager release; ANY resurrected spelling skips the whole data cleanup
   (managers are still released — a manager is an in-process cache over
   durable data and rebuilds transparently). The primitive returns the
   regular-file bytes it removed, and `vectorindex.DeleteRootOverlay` returns
   the bytes it freed so the accounting has one source of truth for its
   victims. Callers passing zero or one released path behave as before, with
   one strictness change: a resurrected STORED-root spelling now also skips
   the primary spelling's cleanup — it is the same tree, and a deletion never
   removes a live root's data.
3. **Two triggers, one single-flight flag.** (a) The real-switch seam, beside
   `pruneAbsentBranchVectorIndexes`: `go f.sweepDeadWorktreeVectorIndexes(p)`
   for the project just activated. (b) Once after startup,
   `StartVectorDeadWorktreeGCBackground` → `runStartupDeadWorktreeGC` sweeps
   EVERY registered project — the inactive ones a switch never visits. It runs
   right after the vector launcher and needs nothing from the manager factory:
   every removal (overlay, marker, legacy per-tree root and cache) is a
   filesystem operation. Both triggers share the single-flight flag
   (`deadWorktreeGCInFlight`): a switch firing during the startup sweep is
   skipped, since that sweep covers its project too, while the startup sweep
   — the only trigger that covers every project — waits (bounded, 60 s) for an
   in-flight switch sweep to release the flag instead of being dropped.
4. **The legacy cache container goes once empty.** After a project's sweep,
   `embedding_cache-worktrees` is removed when no entry remains (live trees'
   entries keep it).
5. **Observability.** Debug for skips and keeps (including the fail-closed
   keep of an unprobeable spelling); one Info line per project sweep that
   actually freed something — tree count and `bytes_freed` (a dead candidate
   whose spelling resurrected before cleanup frees nothing and logs no Info).
   Never an Error line and never a UI signal: the data is derived and its
   removal cannot lose anything for a tree whose directory is gone; a failed
   removal is one Warn and a later sweep retries.
6. **No new locking.** The sweep does not take `managedTreeMu`. The only
   thing a racing adoption or deletion can interleave with is derived data,
   and the per-spelling resurrection guard narrows the window to the
   cleanup's own probe→remove gap; a tree re-created inside that gap indexes
   from scratch.

## Consequences

- A dead tree's artifacts disappear on the next real switch to its project
  or on the next launch — for every project, inactive ones included.
- A live tree is never touched, including the project-scoped layout whose
  legacy path never exists: a probe limited to `ManagedWorktreePath` would
  have collected every live tree of a new build. This is why the spelling
  set is the decision's core, not an implementation detail.
- The startup sweep runs right after the launcher (it needs nothing from the
  vector factory) and waits at most 60 s for an in-flight switch sweep to
  release the single-flight flag before running; a shutdown during the wait
  stops it (the app context ends) and the next launch resumes — the sweep is
  idempotent.
- `DeleteRootOverlay` changed its signature (`(int64, error)`); its callers
  are the release primitive and one package test.
- Byte accounting is a best-effort floor: regular files are measured before
  each removal and counted only when the removal succeeded; concurrent index
  writes can drift it either way.
- A dead tree's still-live manager is released as a side effect, which also
  clears a dangling Git-panel focus on that root (the focus moves on the
  next switch or focus RPC).

## Alternatives Considered

- **Rely on the store's reachability sweep.** It reclaims a dead root's
  overlay, but only when that project's store is next opened — never for an
  inactive project — and it never touches the legacy per-tree roots or the
  cache sibling. Incomplete; rejected.
- **Enumerate live trees with `git worktree list`.** Needs git on PATH and a
  readable repository; a tree unlinked by `git worktree prune` but still on
  disk would be classified dead and its live overlay removed. Filesystem
  truth is the same criterion the resurrection guard already uses;
  rejected.
- **Consult session bindings for liveness.** A binding whose tree is gone is
  exactly the restore-recreate case, whose index is rebuilt anyway; a binding
  must never keep dead artifacts alive. Not consulted.
- **Hold `managedTreeMu` for the sweep.** It would serialize every switch
  behind N projects' disk walks for the sake of derived data. Rejected.
- **A dedicated RPC or a settings toggle.** The GC removes only derived data
  of trees that no longer exist; there is nothing to configure. Rejected.

## Related

- [ADR-104](104-content-addressed-vector-store.md) — the shared store's
  owner/view overlays, stage-5 ownership markers and the resurrection guard
- [ADR-081](081-vector-per-root-registry.md) — the per-root registry
  (`Release`, `ManagerForCleanup`)
- [specs/domains/workspace.md](../domains/workspace.md) — Vector Index,
  Invariants
- [specs/domains/session-worktrees.md](../domains/session-worktrees.md) —
  Release, Invariants
