# ADR-166: Delta corpus assembly from the nearest published snapshot

## Status

Accepted — amends [ADR-104](104-content-addressed-vector-store.md) (§4: the
fresh-build path of the `EnsureCorpus` build callback)

## Context

[ADR-104](104-content-addressed-vector-store.md) stage 2 made every commit a
snapshot corpus built by ONE full pass under a single-flight lease, and its
§3 completion made the expensive part shareable: chunk records are
content-addressed per embedding generation, so an unchanged file's vectors
already exist on disk. A NEW commit still ran the whole pipeline over the
whole tree — walk, re-chunk, embed (the cache spares inference, not the
walk/chunk/commit), chromem commit, lexical build, chunk-record writes —
because the only unit the build callback knew was "the full pass". For the
common case, a commit touching a handful of files of a large tree, that is
O(tree) work for an O(diff) change, paid again on every attach of a new HEAD
(the deferred focus build after a commit, the first routed search, a worktree
at the new tip).

What makes a cheaper build correct now:

- an unchanged file's occurrence row is a pure function of its bytes and the
  chunker (K) — the row's chunk identities reference records the SAME
  generation already holds, so carrying the row verbatim is exact;
- the lexical leg is per-snapshot because BM25 statistics are corpus-shaped
  (ADR-104 §3), and a clone of the previous commit's index with the changed
  and removed entries pruned and the new entries upserted holds the same
  document set as a fresh build of the same corpus — the statistics
  aggregate over the snapshot's segments, not over how they were assembled.

## Decision

1. **The build callback decides: delta or full.** `Indexer.buildSnapshotCorpus`
   — the `EnsureCorpus` build callback — asks the registry for the nearest
   published corpus and runs `indexDelta` against it when it qualifies;
   anything doubtful runs the ordinary full pass. `EnsureCorpus`'s contract
   is unchanged (the per-key lease, the ADR-164 slot, the publication
   check, legacy promotion, the reset-before-build): the delta happens
   INSIDE the callback, under the same lease and slot — the base corpus's
   build lease, taken there, is the one sanctioned NON-BLOCKING lease
   acquisition under the slot (ADR-164 D1 as amended: a contended base
   degrades to a full build) — and publishes through
   the same gate.
2. **Nearest base** (`CorpusRegistry.NearestPublishedCorpus`): among the
   current generation's §3-published corpora — `table.json` present AND a
   live lexical leg, the servable shape `publishedCompatible` demands; a
   v1-only publication carries no rows and is never a base — excluding the
   key being built, the one with the newest `created_at`, a `refs/`-
   referenced corpus (a branch tip or a live root's view) winning a tie. The
   base is handed out UNDER ITS BUILD LEASE, which protects it from the
   reachability GC (`ProtectedKeys` counts every live lease) and from a
   concurrent writer for the delta's duration; the caller releases it. Only
   the nearest candidate is tried: a contended lease, an unloadable table or
   a foreign-era generation is a doubtful step and yields no base.
3. **Carry by blob hash.** The delta walks the tree with the current ignore
   policy and hashes every walked file's RAW bytes (the hash `processFile`
   records). A path whose hash equals the base row's blob hash is CARRIED:
   its row is copied verbatim (its chunk records are the base's — shared by
   content addressing) and its sidecar entry is seeded so the manifest
   covers it. Everything else the walk reached — new, edited, or unreadable
   at diff time — goes through the ordinary pipeline (re-chunk, embed via the
   cache, chromem commit, lexical upsert, chunk records). The base rows
   behind CHANGED paths (their previous chunk indices) and behind VANISHED
   paths (deleted, or excluded by the current policy) are pruned from the
   cloned lexical leg BEFORE the pipeline upserts, so a shorter new version
   never keeps the old version's tail indices alive. An ignore-fingerprint
   change needs no gate of its own: the walk re-decides membership and
   excluded files surface as removed rows.
4. **Gates and fallbacks.** The base's chunker fingerprint must equal the
   building service's — a mismatch means the rows' chunk boundaries belong
   to another chunker — and at least one file must be carried: a clone
   followed by deleting everything is worse than a full build. A declined
   diff, a failed clone, a failed bind, a pipeline or publish error: the
   caller discards whatever the attempt left (the working store, the
   unpublished snapshot directory — `DiscardUnpublishedCorpus`, reported,
   never assumed) and runs the full pass from an empty store. The discard is
   UNCONDITIONAL: the no-base branch discards too, because a delta that
   crashed in an earlier process leaves its cloned lexical leg (the base
   commit's superset) in the snapshot directory, and a full pass over it
   would publish that base's stale lexical rows. The delta
   therefore never changes WHAT is published, only how much work producing
   it takes.
5. **The same publication gate.** `PublishCorpus` writes the §3 table through
   `writeSnapshotTable` — every referenced chunk record, carried ones
   included, verified by read-back; a damaged carried record is not in the
   build store, so the publish fails and the caller builds fully, healing the
   record through the cache — and the count rule (`chunkRowsComplete`) is
   delta-aware by NAME: carried rows are excluded from the rows it matches
   against the working collection, every other row still counted.
6. **`delta_from`** names the base in BOTH publication records —
   `table.json` and `corpus.json` (`omitempty`; absent for a full build).
   Provenance only: neither record's completeness depends on it.
7. **The partial v1 leg is stripped** after the working store closes
   (`StripPartialV1CollectionLeg`). The delta's chromem collection holds only
   the changed files' documents; the handle cache re-serves a v1 handle
   without re-checking publication, so a partial v1 leg would be served as a
   complete corpus on a v2 fallback. `corpus.json` stays — the record shape a
   migrated snapshot reaches when the hygiene sweep reaps its v1 store.

## Consequences

- A one-file commit costs a fraction of a full build: on the acceptance
  fixture (160 files × 7 chunks) the delta's attach embeds at most a quarter
  of the chunks the full build embeds
  (`TestDeltaCorpus_OneFileCommit_AtMostQuarterOfFullEmbedWork`, bound 25% —
  a deterministic work count, not a wall-clock ratio; the same fixture
  measured 12–13% of the full build's attach wall-clock, logged for
  information only). The full build's per-chunk work (chromem commit,
  chunk-record write, lexical upsert) is replaced, for every unchanged file,
  by one read+hash; the clone is sequential I/O over the base's lexical
  bytes.
- Equivalence is pinned, not assumed: the delta and the full build publish
  byte-identical occurrence rows, equal header counts, and identical top-K
  results and scores wherever the scores are tie-free
  (`TestDeltaCorpus_EquivalentToFullBuild_RowsAndTopK`). Inside a tie group
  the engine's order is a property of segment assembly, not of the corpus.
- The delta is a pure optimization with a full-build fallback at every
  doubtful step (no base, chunker mismatch, clone error, nothing to carry —
  `TestDeltaCorpus_FallsBackToFullBuild`), so no new failure mode reaches a
  user: the worst case is a full build after a partial attempt's bounded
  waste (a walk, a clone).
- The base's build lease is held for the delta's duration: a concurrent
  quarantine repair of the BASE waits on it (bounded by its own
  `corpusBuildWait`), and the hygiene sweep's chunk-record reap defers while
  any lease is live — exactly as for any build.
- "Nearest" is a publication-time heuristic, not commit ancestry: after a
  branch switch the newest publication may be another branch's tip, and the
  delta then carries less (correct, merely less savings). An ancestry walk
  (`git rev-list` to the first published ancestor) is the sharper base
  selection and is left as a follow-up.
- The lexical clone happens BEFORE the target's exclusive open and reads a
  leg that only read-only openers hold: consistent by construction (no
  writer, no persister on a published leg), and the copy's gate file is a
  fresh inode.

## Alternatives Considered

- **Copying the unchanged files' chromem documents into the new working
  store (a complete v1 leg).** O(tree) gob writes and a per-snapshot vector
  copy on disk until the sweep reaps it — the multiplier §3 removed.
  Rejected.
- **Relaxing the count rule for delta builds.** The rule is the GC's safety
  (a table must never reference chunks that do not exist for its documents);
  excluding carried rows BY NAME keeps every other row counted. Rejected.
- **A delta-aware repair hook that re-chunks a carried file's source for a
  damaged record.** Viable, but a second chunking path beside the pipeline's;
  the full-build fallback heals the record through the cache in one pass.
  Rejected for now.
- **Selecting the base by commit ancestry.** The true nearest (the first
  published ancestor), but it needs git plumbing in the registry layer or a
  hint from the indexer; `created_at` + `refs/` is store-local and covers the
  common case. Deferred as a follow-up, not rejected on merit.
- **Sharing the lexical leg across snapshots instead of cloning.** BM25
  statistics are corpus-shaped (ADR-104 §3), and the delta must prune and
  upsert under an exclusive open — a shared leg would mutate the immutable
  base. Rejected.
- **Rebuilding the lexical index from the carried rows plus the new
  documents (no clone).** O(tree) analysis again; the clone is the saving.
  Rejected.
- **Serving the partial v1 leg and marking it in the manifest.** Every v1
  consumer would need to learn the mark; the handle cache bypasses
  publication checks, so one unmarked read is a silently partial corpus.
  Stripping the leg is the fail-closed shape the migrated snapshots already
  have. Rejected.

## Related

- [ADR-104](104-content-addressed-vector-store.md) — the shared corpus, its
  build lease, the §3 chunk-record store and the count rule this decision
  carries across snapshots.
- [ADR-164](164-corpus-build-slot-idle-first-lru-eviction.md) — the
  process-wide build slot the delta runs under like any build.
- [domains/workspace.md](../domains/workspace.md) — "Shared corpus + per-root
  overlays" (the delta build), the §3 chunk-record store bullet
  (`delta_from`), the publication invariant, Key Files.
- `core/vectorindex/corpus_delta.go` (`PublishedCorpus`,
  `CorpusRegistry.NearestPublishedCorpus`, `DiscardUnpublishedCorpus`,
  `StripPartialV1CollectionLeg`, `Service.SeedDeltaCorpus`),
  `core/vectorindex/indexer_delta.go` (`Indexer.buildSnapshotCorpus`,
  `indexDelta`, `deltaDiff`), `core/vectorindex/chunkstore_service.go`
  (`chunkRowsComplete`), `core/vectorindex/corpus_delta_test.go`.
