# ADR-164: One corpus-build slot per process and idle-first per-root LRU eviction

## Status

Accepted

## Context

Two independent mechanisms of the vector index let a cold start do wasted
work, each for its own reason.

**Concurrent corpus builds.** Since [ADR-104](104-content-addressed-vector-store.md)
stage 2 every workspace root of a project attaches a snapshot-keyed shared
corpus through `CorpusRegistry.EnsureCorpus`, whose single-flight lease is
PER SNAPSHOT KEY: two roots at the same commit share one build, but two
roots at DIFFERENT commits — or two projects opened in a burst — each take
their own lease and run their full passes at the same time. A full pass is a
walk, chunking, and inference through the ONE process-wide ONNX inference
thread (the embedder supervisor bounds every call), so concurrent builds do
not run faster: they interleave on the inference thread, the prep workers and
the disk, each attach's progress slows down, and same-key attachers parked
behind a build (`corpusBuildWait`, 10 minutes) are likelier to time out on
congestion. Nothing serialized builds across keys — the lease only ever
guaranteed one WRITER per key.

**Plain-LRU eviction of indexing managers.** The per-root registry
([ADR-081](081-vector-per-root-registry.md)) keeps one `vectorindex.Manager`
per workspace root under a capacity bound (`vectorRootsCapacity`, 4; the
focus root pinned), evicting the least-recently-used non-focus manager on
overflow. The victim was chosen by `lastUsed` alone, regardless of whether
the manager was doing work: a root whose init was mid-flight — resolving its
snapshot, BUILDING its corpus under the lease, or running its background
pass — could be the LRU-oldest and get evicted. The eviction's `Shutdown`
cancels the init's context, so the corpus build aborts (its same-key
waiters settle on an unpublished store), the pass is discarded, and the next
search of that root rebuilds from scratch: exactly the work an LRU is meant
to avoid repeating, repeated. With sessions spread over several managed
worktrees, more roots can come live in a burst than the cap holds.

The displacement gate of [ADR-125](125-indexing-lock-model.md)
(`CloseWorkingStoreIfCurrent`, the ownership check on every working-store
release) was motivated by a race of the first kind — a second BUILD
rebinding the working store under a parked builder — and must keep holding
for the remaining rebind path (a published snapshot's view attach), which
this decision does not touch.

## Decision

1. **One corpus-build slot per process** (`CorpusRegistry.buildSlot`, a
   buffered channel of capacity one). `EnsureCorpus` runs its build
   callback — the damaged-store removal, the legacy promotion or the fresh
   build, publication check included — under
   `acquireBuildSlot(ctx)` / `releaseBuildSlot()`: at most one corpus build
   of any key, any store, any project runs in the process at a time. The
   slot is acquired ONLY from the `EnsureCorpus` build callback, which runs
   with no registry lock held; the per-key lease is taken BEFORE it and
   released AFTER it. Registry locks re-taken under it — `cs.mu` in
   `finishDamagedRemoval`/`publishedCompatible` (blocking), the base key's
   build lease on the ADR-166 delta path (non-blocking; a contended base
   degrades to a full build) — are leaf re-acquisitions, as are the
   higher-tier read locks the callback's delta/progress paths take, and
   nothing waits on the slot while holding any of them, so the documented
   lock order (`VectorRoots.mu → Manager.mu → Service.mu → lease mutex`) is
   unchanged. Waiting is ctx-bounded — a cancelled attach leaves
   the queue with an error that `Transient` classifies as congestion and
   `QuarantineScopeOf` maps to no store — and the slot is released on EVERY
   exit of the callback (success, failure, cancellation), so a settled build
   never wedges the next one behind it. The contended path logs one Debug
   line; the common uncontended path is silent.
2. **`Manager.Indexing() bool`** — the lock-free authority on whether a
   manager has an indexing pass in flight, backed by a counter
   (`indexingPasses`) that every pass launcher increments before its pass
   can run and decrements when the pass goroutine returns. It is true for
   the project init from `SwitchProject`'s SYNCHRONOUS launch (a reader
   meeting the manager in the registry never sees an about-to-index manager
   as idle) through the init's attach/build and its background full or
   incremental pass — handed off from the init goroutine to the pass
   goroutine, and dropped on every init exit that launches no pass (a
   cancellation, an init-fatal failure, a monitor that never started) —
   pinned by `TestManagerIndexing_DroppedWhenInitFailsBeforeLaunch`, the
   hand-off side by `TestManagerIndexing_CancelledInitCountReleasedByPassGoroutine` — for
   a debounce-armed incremental pass, for a git-monitor branch switch and
   for a Reindex. The store-migration sweep (ADR-104 stage 3) is NOT
   counted: it is replay-safe hygiene an eviction may cancel and the next
   attach replays.
3. **Idle-first eviction in the per-root LRU** (`VectorRoots.evictLocked`
   through the pure `popLRUVictim`). Beyond the cap the victim is the
   least-recently-used IDLE non-focus manager; an indexing manager is
   spared while any idle one exists. When every non-focus manager is
   indexing the capacity bound still holds — the least-recently-used one is
   evicted anyway, with one Info line per fallback victim naming the root.
   The focus root stays pinned; within the chosen class the order is still
   LRU; the eviction drain (`closing`, `ManagerForRoot`'s bounded wait) is
   unchanged.
4. **On-demand index creation and the deferred focus build.** A project
   switch (`switchProjectSetupVector`) or a Git-panel focus move
   (`ApplyFocus`) no longer creates the focus root's manager. `ApplyFocus`
   moves the STATUS source (the focus root and its generation — the
   `vector_index:status` invalidation) and arms ONE process-wide deferred
   build: a `time.AfterFunc` (re)armed under the same registry lock when the
   focus root CHANGES — a same-root re-apply keeps the running timer instead
   of postponing the build — stopped by a cleared focus, `Disable` and
   `ShutdownAll`, firing after `vectorFocusBuildDelay` (10 s). Its fire path re-validates
   under the lock — the generation it was armed for must still be the
   current focus, the registry must not be disabled or shutting down, a
   factory must have landed (`SetFactory` re-arms the parked focus when one
   does) — then DECLINES while the process corpus-build slot is busy
   (`CorpusRegistry.BuildSlotBusy`, an advisory, non-binding probe) and
   re-arms for the next quiet pause, so a background build never queues
   behind an unrelated cold build for a root the user may leave again.
   Otherwise it runs the ordinary `ManagerForRoot` path and publishes the
   focus snapshot. The index is otherwise created by the first ROUTED
   request: the `semantic_search` tool, RAG hints and the user-facing
   `SearchVectorStore`/`ReindexVectorIndex` all resolve through
   `ManagerForRoot`, which builds and initializes the manager under the
   decision-1 slot. Two reads are made LOOKUP-ONLY so they can never be the
   trigger: `GetVectorIndexStatus` resolves through `StatusManager`, which
   returns the live manager, a registry verdict, or the new `errVectorIdle`
   for a routable-but-unbuilt root (mapped to the `idle` wire state — no
   cause, no kind), after a routability read so a foreign root keeps its
   `no_target` cause; and `ManagerForCleanup` returns a live manager or nil,
   never a throwaway. With no live manager an ENABLED registry routes the
   switch-time branch prune and the delete-triggered purge through the
   Service form on a registry-only maintenance Service (the corpus
   registry's protected-key keep set, disk budget and ledger hygiene stay
   in force; the live-state protection is vacuous with nothing live), while
   only the DISABLED registry uses the manager-free FS forms — the
   released-tree cleanup is a plain filesystem removal either way. A
   disabled registry (`vector_index.enabled: false`) arms nothing and builds
   nothing.

## Consequences

- Fifteen sequential project switches create zero managers and log zero
  `project set for vector index` lines: the switch path builds nothing, and
  the switch-time prune no longer builds a throwaway cleanup manager either.
  The status surface reports `idle` for the last focus; the first search
  (agent-side or UI) or the deferred build produces the index.
- The deferred build is a UX affordance, not a correctness mechanism: a
  root that is never routed to and never stays focused for the pause stays
  unbuilt, and that is correct — nothing has asked for it. The pause is a
  constant, not config.
- A search issued while the focus root is `idle` is the build trigger: the
  RPC builds the manager and waits (bounded by `search_wait_timeout_ms`)
  for readiness; a cold build that outlives the bound fails as not-ready and
  the status stream's later `ready` re-runs the active query.
- The corpus-build slot's admission is now two-sided: ROUTED builds queue on
  it (a user asked), the DEFERRED build declines on it (nobody asked yet).
- Cold builds of different snapshots — two worktrees at two commits, two
  projects — run strictly one after the other; the inference thread, the
  prep workers and the disk serve one pass at a time and every attach's
  progress is predictable.
- A queued builder waits for an UNRELATED build: a second project's first
  open can wait for the first project's corpus build. The wait is
  ctx-bounded for the builder and `corpusBuildWait`-bounded for its own
  same-key waiters, whose bound now covers queue time plus build time — an
  expired wait is `errCorpusBuildOvertime`, the existing transient
  congestion verdict (retry), never a quarantine.
- An indexing manager is never the LRU victim while an idle one can go; the
  work an eviction would cancel is only ever cancelled when every
  non-focus manager is busy (logged), because the capacity bound is a
  resource bound (each manager holds a chromem decode and a lexical reader)
  and must hold.
- The displaced-build race that motivated ADR-125's ownership gate can no
  longer be produced by two BUILDS (the second queues on the slot instead
  of rebinding the store under the first). The gate itself stays load-bearing
  for the remaining rebind path — the view attach of an already-published
  snapshot — and its regression test drives the displacement through that
  path (`TestAttachSnapshot_DisplacedByPublishedAttach_DisplacedCleanupKeepsDisplacerAlive`).
- `Indexing()` is a preference, not a pin: a manager is never spared at the
  cost of the capacity bound, and the flag says nothing about the
  migration sweep by design.

## Alternatives Considered

- **A per-store slot instead of a process-wide one.** Two projects share the
  same single ONNX inference thread; per-store slots would still let their
  cold builds interleave on it. Rejected for the same reason the embedder
  supervisor is process-wide.
- **Taking the slot before the per-key lease.** Build leases are also held
  by non-`EnsureCorpus` paths (the quarantine repair, the store-migration
  sweep), so a slot holder could fail to take its lease, would have to
  release the slot and wait, and the bounded-wait semantics would split in
  two. Taking the slot inside the callback keeps the existing lease
  protocol byte-for-byte and adds one leaf wait. Rejected.
- **An unbounded wait on the slot.** A cancelled attach must leave the queue
  promptly; the ctx-bounded wait makes cancellation responsive without
  touching the store. Rejected.
- **Deriving `Indexing()` from the index status state.** The status is a UI
  projection written by progress callbacks: it has gaps before the first
  callback and can hold a stale busy state after a cancelled init. A
  counter owned by the pass launchers is authoritative and lock-free.
  Rejected.
- **Counting the store-migration sweep as indexing.** A long sweep would
  shield its manager from eviction for the sweep's duration, although the
  sweep is designed to be cancelled and replayed. Rejected.
- **Refusing to evict while every non-focus manager is indexing.** The live
  set would grow past `vectorRootsCapacity` without bound, multiplying the
  resident chromem decodes the cap exists to bound. The plain-LRU fallback
  with an Info line keeps the bound and keeps the event visible. Rejected.
- **Keeping the focus build synchronous (the pre-decision behavior) and
  relying on the slot alone.** Serializing builds does not remove the wasted
  work: fifteen project switches would still run fifteen full passes one
  after the other for roots the user never searched. Rejected.
- **Building from the status RPC (`GetVectorIndexStatus`).** The status read
  rides every focus move and every push; building there would recreate the
  synchronous behavior one RPC later and make the UI's own refresh the
  trigger. The read is lookup-only instead. Rejected.
- **Letting the deferred build queue on the corpus-build slot like a routed
  build.** A background build parked behind an unrelated cold build holds
  that build's inference thread longer for a root the user may have left
  again; declining and re-arming costs one timer tick. Rejected.
- **A dedicated goroutine with a reset channel instead of `time.AfterFunc`.**
  Equivalent semantics with a lifecycle to manage (stop, join, leak-check)
  for a single timer; the AfterFunc handle plus the generation check is the
  smaller surface. Rejected.
- **Keeping `ManagerForCleanup`'s throwaway manager.** Under on-demand
  indexing no manager is live after a switch, so every switch-time prune
  would build one — the exact behavior this decision removes — and a
  throwaway has no live state over the storage root anyway. The callers route
  through a registry-only maintenance Service instead (the manager-free FS
  forms stay for the disabled registry). Rejected.

## Related

- [ADR-081](081-vector-per-root-registry.md) — the per-root registry and
  its LRU whose victim choice this decision refines.
- [ADR-104](104-content-addressed-vector-store.md) — the shared corpus,
  its per-key single-flight lease and the store-migration sweep.
- [ADR-125](125-indexing-lock-model.md) — the staged lock model and the
  working-store displacement gate that remains on the view-attach path.
- [domains/workspace.md](../domains/workspace.md) — "Shared corpus + per-root
  overlays" (the build slot) and "Session-workspace routing" (the idle-first
  eviction, the on-demand creation and the deferred focus build).
- [domains/frontend/loading-states.md](../domains/frontend/loading-states.md)
  — the `idle` pill and the open search path for the on-demand surface.
- [contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — the
  `idle` wire state and the lookup-only `GetVectorIndexStatus`.
- `core/vectorindex/corpus.go` (`CorpusRegistry.buildSlot`,
  `EnsureCorpus`, `BuildSlotBusy`), `core/vectorindex/manager.go`
  (`Manager.Indexing`), `backend/vector_roots.go` (`evictLocked`,
  `popLRUVictim`, `ApplyFocus`, `focusBuildFired`, `StatusManager`,
  `ManagerForCleanup`), `backend/frontend_api_vector.go`
  (`readVectorIndexStatus`), `frontend/src/components/layout/IndexingStatus.tsx`,
  `frontend/src/lib/vectorStatusGate.ts`.
