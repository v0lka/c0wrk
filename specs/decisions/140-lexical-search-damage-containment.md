# ADR-140: Lexical Search Damage Containment — Recover, Quarantine, Degrade

## Status

Accepted

## Context

On 2026-12-01 a c0wrk instance (v0.18.0-2-g79dc4489, remote session 6a92ec82) crashed the whole agent task with a Go panic escaping the lexical search leg:

```
panic: index out of range [1651] with length 1651
github.com/blevesearch/zapx/v17.(*memUvarintReader).ReadUvarint  memuvarint.go:53
```

The crash happened while decoding the postings of the single-character Cyrillic term «в» in a corpus lexical leg (`store/generations/0/snapshots/900e0970777345a6/lexical`, 119 742 documents). Forensics on the surviving segment (`00000000021c.zap`, ~27 MB):

- The term's postings chunk is 1 651 bytes and is **truncated mid-varint**: the reader walks the postings of df=4979 normally and panics after the 2 923rd document, exactly where the last varint runs past the end of the chunk bytes.
- `memUvarint.go:53` is the in-loop read `b := S[C]` with **no bounds check** — only the first byte is guarded by the pre-loop `r.C >= len(r.S)` exit, so any varint whose continuation bytes cross the chunk boundary panics instead of returning an error.
- The segment was written at 01:15 during an **ordinary build** with no preceding crash or unclean shutdown on record — the torn chunk is not explained by the "corruption from unclean shutdown" story alone; the writer side (or the storage layer beneath it) can emit a torn postings chunk on a healthy run.
- The failure is query-gated, not load-gated: a local harness over a copied index panics on every query containing the token «в», and the field trigger was a 300-byte auto-RAG hint query injected at task entry (`core/orchestrator.go` `injectVectorSearchHints`) — ordinary indexing traffic never touches the damaged postings.

This is a known upstream crash class (gitea#38210 — corrupted segment kills the search path; the upstream guidance is "recover + rebuild" on the search side). The escape was total because nothing between scorch and the app expected a panic: the panic crossed the bleve API boundary, crossed the hybrid-search leg goroutine, and reached the task-level recovery — one damaged 27 MB segment killed the whole task instead of one search.

**A dependency bump does not fix it.** The module-cache sources were compared directly: `memuvarint.go` is byte-identical across zapx v17.1.2, v17.1.6 and v17.2.5, and the freq/norm encoders (`posting.go`, `chunk.go`) are unchanged across the same span (the versions differ in faiss/geo/dict/intcoder code, unrelated to the varint reader). c0wrk pins zapx/v17 v17.1.2 via bleve v2.6.0; no pinned or unpinned v17 release removes the unguarded read.

## Decision

Contain the damage at three boundaries instead of waiting for upstream — **recover** the panic into a typed error, **quarantine** the store the damage names, **degrade** honestly when healing does not stick:

### 1. Recover: every bleve operation is panic-guarded

`core/vectorindex/lexical/index.go` wraps `Query`/`Upsert`/`Delete`/`Count`/`Close` in `defer/recover` guards. A scorch panic converts into a typed error carrying the exported sentinel `lexical.ErrSegmentDamaged` — `fmt.Errorf("lexical %s at %s: %w: %v", op, dir, ErrSegmentDamaged, r)` — plus exactly one Error-level log naming the directory, the operation and the panic value. Close is guarded like the rest because scorch's teardown walks the same on-disk segments the queries do (unpublish, refcount, unlock) — a segment damaged enough to panic a query can panic the teardown, typically on the fuse path where a provably damaged index is closed mid-incident; the guard's recover still nils the handle and releases the lock gate, so a half-closed index cannot keep the directory locked. The panic never escapes the bleve boundary; callers see an ordinary error with a class tag.

### 2. Recover: the hybrid-search leg goroutines are panic-guarded too

`core/vectorindex/hybrid.go` `guardLeg` wraps **all four** search legs — overlay vector, overlay lexical, corpus vector, corpus lexical — superset of the bleve side, because chromem and the corpus candidates panics arise there equally. The coverage is mode-independent: the single-mode paths run their legs under the same guards (vector-only search guards its chromem query and its corpus candidates; lexical-only search guards the overlay query plus each hit's chromem enrichment and the corpus candidates). A leg panic becomes that leg's error; the search always completes with a verdict.

### 3. Quarantine: a sentinel-carrying leg error triggers self-healing, honestly

`hybridSearchRRF`, `lexicalOnlySearch` and the count-time prechecks classify leg errors via `errors.Is(err, lexical.ErrSegmentDamaged)` into a typed `damagedLegError` that names the leg's scope — corpus leg → `QuarantineCorpusStore`, overlay leg → `QuarantineOverlayStore` — with the store keys captured under the search's read hold (the same stage-tagging discipline the attach path uses, ADR-104). The search itself **fails honestly**: the returned error carries the sentinel, so no caller ever receives partial results from a damaged index. Transient errors never match the sentinel and never quarantine anything.

### 4. Degrade: the two-strikes fuse bounds the heal loop

The heal runs in the search wrappers (`healDamagedLeg`) **after** the search has released its `s.mu` read hold — which is what makes the write-locked `QuarantineStoreView` legal. The FIRST damage of a store quarantines exactly that store (artifact removal + registry eviction, its own Warn). The SECOND **consecutive** damage of the same store trips the fuse: the overlay leg is closed (`Close()`, nil, availability republish) and excluded from searches; the corpus leg is excluded through a per-state flag — deliberately not by nil-ing the shared `CorpusHandle.lexical`, which other roots read without the registry lock — while the store still receives its final quarantine. A strike is counted only for damage that came from the store the state currently binds: the verdict carries the bound-store identity captured at classification time (`damagedLeg.overlayLexical` / `damagedLeg.corpusHandle`), and `healOneLeg` skips the increment when a previous heal has already swapped or closed that binding (the idempotent quarantine still runs). Two concurrent observers of one incident — a `semantic_search` tool call racing the task-entry auto-RAG hint, or two sessions on one project — therefore burn one strike, not two: one recoverable torn segment costs quarantine #1 plus a rebuild instead of permanently disabling the leg. A search that damages BOTH lexical legs carries both stores in one verdict (`damagedLegError` holds a per-leg list), so one healing pass quarantines — and, past the fuse, excludes — each; neither verdict is dropped with the other's return.

One healthy query resets the streak — precisely: the reset runs on the hybrid RRF path only, after the legs return, and only for a leg that was actually QUERIED (a tripped leg is never queried, so it never resets itself back into service). The count-time mode-resolution prechecks and the lexical-only searches classify and heal damage, but they do not reset the streak; in a workload that never issues a hybrid search, two damages of one store accumulate across arbitrarily many healthy searches in between and can trip the fuse over non-consecutive incidents — the conservative direction (a fuse slightly ahead of the defect). The reset itself is lock-free (`atomic.Store(0)` outside `legFuseMu`, while the healing path owns the paired increments under it), so a reset racing a heal can shift a trip by at most one incident in either direction; the budget stays bounded and the race is accepted as benign. A fused-off leg is never consulted again (a rebuilt store re-attached afterwards records zero queries), so a deterministically damaging store cannot livelock quarantine→rebuild: the repair budget is two quarantines per state lifetime.

Honest status accompanies the degrade: `Service.SearchLegHealth` (`core/vectorindex/service_view.go`) reports `OverlayDisabled`/`CorpusDisabled` with the human-readable cause ("…disabled after 2 consecutive segment damages: …"), a closed overlay leg drops the lexical flag from the index availability, and every manager-derived wire status — the `GetVectorIndexStatus` RPC, the focus re-sync and the stall snapshots (`VectorIndexStatus.Legs`) — carries the disabled legs and their cause while a fuse stands, omitted while healthy so an all-legs-alive payload stays unchanged. The fuse counters and flags live on `projectState` (`core/vectorindex/service.go`) under the leaf lock `legFuseMu`, never taken while holding `s.mu`.

### Follow-ups

- **Upstream issue** to `blevesearch/zapx`: `memUvarint.go:53` unguarded in-loop read, with this evidence — the version-identical sources (v17.1.2 ≡ v17.1.6 ≡ v17.2.5), the torn-chunk segment forensics (1 651-byte postings chunk cut mid-varint, written by a healthy build), the repro shape (term-gated panic), and gitea#38210 as prior art.
- **Optional experiment**: rebuild the corpus from source and check whether the writer re-emits a torn chunk — it would split "writer bug" from "storage-layer tear" and would sharpen the upstream report.

## Consequences

Positive:

- One damaged segment costs one failed search plus one bounded repair — never the task, never the process.
- Failures are honest: a damaged leg yields a sentinel-carrying error, the status surface names the disabled leg and its cause, and the availability flags follow the reality.
- The repair is bounded: two consecutive damages per state lifetime trip the fuse, so neither a flaky segment nor a deterministically re-damaging store can livelock quarantine→rebuild.
- The containment is independent of upstream: it works unchanged when zapx is eventually fixed, and until then.

Negative / accepted trade-offs:

- A fused-off leg degrades search quality (vector-only or overlay-only results) until the store is rebuilt; the degrade is visible in status, not in result provenance.
- The fuse budget is per state lifetime: a park-evicted and recreated state starts a fresh two-strike budget.
- The attach path's own quarantine ladder (open-time failures, ADR-120) keeps its retry-once semantics and does not share the fuse counter; only the search path is fused.
- The underlying zapx defect — the unguarded read and whatever produced the torn chunk — remains unfixed until upstream acts; this ADR makes it survivable, not nonexistent.

## Alternatives Considered

- **Bump zapx (v17.1.2 → v17.2.5) and call it fixed.** Rejected on evidence: `memuvarint.go` and the freq/norm encoders are byte-identical across all three releases; the panic survives the bump. A bump that does not change the crashing code is not a fix, and deferring to it would have left the process unprotected indefinitely.
- **Carry a one-line patch in a pinned fork.** Rejected: a fork of the whole zapx v17 line to change one bounds check is a permanent maintenance burden with release-pinning and CVE-review costs (the project already carries that class of burden only where unavoidable, e.g. the embedded-LLM runtimes). The upstream issue is the right channel; containment makes the wait survivable.
- **Serve the healthy legs and return partial results.** Rejected: dishonest. A hybrid query answered from the surviving legs silently hides the damage; the decision is a sentinel-carrying failure verdict plus a visible, honest degrade in status — the user sees the leg was disabled and why.
- **Unbounded quarantine→rebuild retry on every search-time damage.** Rejected: with a writer that can re-emit the tear, rebuilds reproduce the damage and the loop livelocks — every search paying a full quarantine + rebuild cycle. The fuse caps the automatic repair at two and hands the rest to the ADR-120 explicit rungs.
- **A generic app-level recover around all bleve use, without a typed sentinel.** Rejected: recovery without classification cannot scope the repair (which store? which leg?) and cannot distinguish proven store damage from a code bug; the typed sentinel is what routes the error into quarantine instead of a generic error message.

## Related

- [domains/workspace.md](../domains/workspace.md) (Vector Index) — the search-time damage policy bullet this ADR owns
- [decisions/120-vector-store-repair-ladder.md](./120-vector-store-repair-ladder.md) — the repair ladder this extends to the search path (attach/open-time ladder unchanged)
- [decisions/104-content-addressed-vector-store.md](./104-content-addressed-vector-store.md) — store scopes and the quarantine primitive (`QuarantineStoreView`, stage-tagged scope selection)
- [decisions/125-indexing-lock-model.md](./125-indexing-lock-model.md) — the staged lock model whose read-hold release makes the post-search quarantine legal
- [decisions/130-lexical-scorch-persister-deadlock.md](./130-lexical-scorch-persister-deadlock.md) — the writer-side lexical availability incident; this ADR is the reader-side counterpart
- `core/vectorindex/lexical/index.go` — the bleve panic guards and `ErrSegmentDamaged`
- `core/vectorindex/hybrid.go` — `guardLeg`, `damagedLegError`, `healDamagedLeg`
- `core/vectorindex/service_view.go`, `core/vectorindex/service.go` — `SearchLegHealth`, the fuse state
