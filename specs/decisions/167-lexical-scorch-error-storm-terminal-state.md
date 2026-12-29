# ADR-167: Lexical scorch error storm — a terminal writer state that rebuilds on the next open

## Status

Accepted

## Context

ADR-130 removed scorch's merger-catch-up persister pause and routed every scorch background failure — persister/merger/introducer loop panics, persist retries, cleanup failures — through a package-registered callback that logs them (`Error` for a panic, `Warn` otherwise). That made the loops diagnosable, but visibility is not a state. Nothing bounds what a failing loop does to the index it belongs to:

- A loop that fails on every tick keeps reporting against an index that stays open and keeps accepting batches. A panicking merger is harmless to availability since ADR-130 (disk growth, slower queries); a panicking persister or introducer makes every commit fail while the store on disk sits in whatever half-persisted state the storm left it. Each report is one log line — a storm of thousands is thousands of lines, and the writer is never retired.
- The next attach (`collection.go`, fail-soft) or the next open reopens the SAME store. Nothing tells the open that this directory's own background loops abandoned it.
- Independently of the storm, scorch's loader is fail-soft on a dangling reference: `loadFromBolt` → `loadSnapshot` opens each segment a persisted snapshot references, and a segment that fails to open logs `unable to load snapshot` and CONTINUES to an older snapshot — or, when none loads, to an empty index. A store whose referenced `.zap` file went missing therefore reopens as a quietly emptier index with no error anywhere; the pre-existing `checkZapFooters` guarded only the footers of the `.zap` files that DO exist.

The terminal state below is inferred from the report rate because scorch classifies nothing: every background failure arrives through one callback with a component name and an error, and no "this loop is dead" signal exists beyond a panic.

## Decision

### 1. The sink counts: a storm is five reports in one second, or any panic

`reportScorchAsyncError` (`core/vectorindex/lexical/scorch_options.go`) accounts every report against the index directory scorch names, in a sliding one-second window. **Five reports inside the window** (`stormThreshold`/`stormWindow`, constants — a loop failing faster than any real workload feeds it is wedged, not busy) or **any `scorch.ErrAsyncPanic`** (the goroutine is gone and nothing in scorch restarts it) flips that directory's entry TERMINAL. Below the threshold nothing changes: every report logs exactly as ADR-130 specified. A panic never reaches the sub-threshold path — it is terminal the moment it arrives.

### 2. Terminal: one Error line, the writer closed from a separate goroutine, the dir marked

The report that flips the entry owes exactly ONE `Error` line — `scorch background error storm: lexical index closed, it will be rebuilt on next open`, naming the directory, the report count, whether the trigger was a panic and the last error — and every later report of the same storm logs nothing more. The live writer registered for that directory is then closed **from a separate goroutine**: the callback runs on the very loop that reported the failure, and bleve's `Close` joins scorch's background loops, so closing in place would make that loop wait for itself. The teardown is the ordinary `Close` with one difference — a panic out of the engine during it is reported at `Warn`, because the storm already produced its Error line and the directory is already marked. The directory stays marked in a **process-level registry** (`stormRegistry`): the mark outlives the closed writer until the next open consumes it.

The registry keys on the INDEX directory, not the path scorch reports: bleve hands scorch `indexStorePath(dir)` — `<dir>/store` — as its path, so the callback reports that and the sink normalizes it back.

### 3. After the close: a typed verdict, never a nil-pointer panic, never a second log line

Operations on a terminated handle return `lexical.ErrIndexTerminated`, which wraps `ErrSegmentDamaged`: a store its own background loops abandoned is proven damage the ADR-140 heal ladder may quarantine and rebuild, never a transient fault to retry. The handle (`idx`, `gate`) is read and swapped under a mutex — the storm close runs concurrently with the owner's `Close` and with in-flight operations — so whichever caller takes the handle closes the engine, every other caller finds nil and returns (the owner's `Close` after a storm is an idempotent no-op), and a racing `Upsert`/`Query`/`Delete`/`Count` gets the typed error instead of a nil dereference. The terminal error path logs nothing: the storm's single Error line is the whole incident report.

### 4. The next open quarantines and rebuilds

`lexical.Open` of a marked directory — under the exclusive gate, so no other opener holds it — QUARANTINES the store: every entry of the directory is removed except the `.lockgate` sentinel (the open holds its flock, and keeping the file keeps that lock the lock of the directory bleve is about to write; a rename aside would orphan the lock on the old inode). The open then proceeds as a CREATE — a fresh index in the same directory, created with the async-error callback name (`createScorchOptions`) so the rebuilt index has a background-error sink from birth (the persister options stay on the writer OPEN, as ADR-130 decided and its Historical Note records) — logs one `Warn` (`quarantined a storm-damaged lexical index; rebuilding it from scratch`) and consumes the mark. This is the ADR-140 sense of quarantine applied to the writer's own store: the damaged construct is removed and rebuilt, never reopened. A mark whose directory no longer exists is stale (some other repair already removed the store) and dies on that open; a quarantine that fails keeps the mark, so the next open retries it.

A storm can also trip DURING an open: scorch starts its loops inside the constructor, before the open has a handle to attach for the sink to close. The open's own attach then finds the terminal entry, closes the fresh handle itself (on the opener's goroutine — no loop to self-join) and refuses with `ErrIndexTerminated`; the mark stands for the next open's rebuild. Read-only opens are exempt: no async-error callback is registered there, so a reader's background failure never reaches the sink even though scorch still starts its introducer loop, and a reader's own failure stays owned by the ADR-120 attach ladder.

### 5. The open verifies that referenced segments exist

`checkZapFooters` now also reads `store/root.bolt` read-only (bbolt, bounded flock wait — the gate serializes c0wrk's openers and a foreign plain-bleve holder must refuse within `gateWait`, never hang) and requires every segment path the persisted snapshots reference to be a regular file under the store directory. A dangling reference refuses the open with `ErrSegmentDamaged` (`snapshot references missing segment`) — the ADR-120/ADR-140 quarantine-and-rebuild class — instead of scorch's silent snapshot fallback. Orphan `.zap` files no snapshot references are not damage; scorch's own cleanup owns them, and the pre-existing footer scan of every `.zap` on disk is unchanged.

## Consequences

Positive:

- A storm costs one Error line, one closed writer and one rebuild of a derived cache — never unbounded noise against a half-dead index, never a reopen of the store its own loops abandoned.
- The rebuild needs no user action: the next open does it, under the gate, with the gate lock kept coherent.
- A torn or missing referenced segment can no longer masquerade as a healthy-but-emptier index; it surfaces as store damage the existing ladder heals.
- Healthy indexes are unchanged: sub-threshold reports log as before, an index with no storm never enters the registry's terminal state, and the orphan-segment case opens as it always did.

Negative / accepted trade-offs:

- The mark is process-level: a restart before the next open loses it, and the on-disk state is then owned by the ADR-120/ADR-140 ladder and the reference check — the storm already logged its evidence.
- The rebuilt overlay index is EMPTY. The next indexing pass re-lexes changed files; unchanged files stay unlexed until the ADR-140 heal (which removes the file-hash sidecar too) or the explicit `RebuildLexical` repair rung runs — the price of never reopening an abandoned store.
- Five-per-second is a heuristic constant, not config. A benign burst of five real background errors inside one second (a volume flipping read-only and back) trips the terminal state; the cost is one rebuild of a cache, which is accepted over a wedged writer.
- The open gains one read-only bbolt open of `root.bolt` under the gate (bounded by `gateWait`).

## Alternatives Considered

- **Keep ADR-130 as is (log only).** Rejected: noise without state — the writer stays half-dead and keeps accepting batches, and the next open reopens the same store.
- **Restart the scorch loops in place.** Rejected: scorch exposes no loop restart and the loops' state is internal to the index; the honest unit of recovery is the store, not the goroutine.
- **Rely on the ADR-120/ADR-140 ladder alone.** Rejected: the overlay lexical open (`collection.go`) is fail-soft and quarantines nothing, and no rung of the ladder observes a live writer's background storm — the ladder acts on a search-time or attach-time failure, which a dead persister may never produce until the next commit.
- **A configurable threshold.** Rejected: like ADR-124's backoff constants, there is nothing to tune it against, and a knob invites raising it past the point where it detects anything.
- **Quarantine by renaming the directory aside.** Rejected: the held gate's flock lives on the sentinel's inode inside the directory — a rename orphans the lock and lets a second opener in. Removing in place while keeping the sentinel keeps the gate the lock of the directory bleve writes.
- **Detect dangling references with scorch's own loader.** Rejected: it is fail-soft by design and would skip the very snapshot in question; a read-only bbolt walk over bleve's exported bucket keys is the smallest honest check.
- **Close the writer synchronously in the callback.** Rejected: bleve's `Close` joins scorch's background loops — the callback runs on one of them, so the close would wait for itself.

## Related

- [decisions/130-lexical-scorch-persister-deadlock.md](./130-lexical-scorch-persister-deadlock.md) — the writer-side availability decision this amends (persister options unchanged; the sink gains the terminal state)
- [decisions/140-lexical-search-damage-containment.md](./140-lexical-search-damage-containment.md) — the search-time heal that classifies `ErrIndexTerminated` as proven store damage and quarantines the leg's store
- [decisions/120-vector-store-repair-ladder.md](./120-vector-store-repair-ladder.md) — the attach-time ladder that owns the on-disk state when the process-level mark is gone
- [domains/workspace.md](../domains/workspace.md) (Vector Index) — the writer storm policy bullet this ADR owns
- `core/vectorindex/lexical/scorch_options.go` — the sink, the storm registry and the terminal action
- `core/vectorindex/lexical/index.go` — `Open`'s quarantine-and-rebuild, the mutex-guarded handle, `ErrIndexTerminated`
- `core/vectorindex/lexical/zap_footer.go` — the referenced-segment existence check
