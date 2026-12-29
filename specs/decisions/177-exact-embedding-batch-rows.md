# ADR-177: Exact row counts for embedding batches

## Status

Accepted — supersedes the zero-padded tail and final-only underfill rule in decision 1 of [ADR-036](036-vector-index-embedding-optimization-policy.md).

## Context

A partial batch used to execute the entire configured capacity even though pooling discarded the extra rows. Masking tokens does not avoid running the model on empty rows. Counting documents before cache lookup and deduplication also fragments CoreML work: even a full document batch can leave fewer than eight misses. The earlier unbounded dynamic-shape experiment also allocated a whole new output per run.

## Decision

Treat `BatchSize` as an upper bound. Execute each chunk with exactly its real row count, including a one-row tail. Keep the sequence length fixed per session, reuse an eager query session and one lazy batch session in the default serial path. Bind exact-size input and output views over bounded, session-owned storage. Count only submitted tensor rows in inference telemetry. Do not change provider selection, tokenization, pooling, or cache keys.

CoreML specialization: for serial CoreML without length buckets and with capacity ≥8, use one lazy MLProgram session for full groups of eight and the eager dynamic CPU session for queries and tails of 1–7 rows. The selected provider describes bulk work. CPU query and tail outcomes neither increment nor reset the CoreML inference failure streak. The bundled self-contained model uses three rank-two inputs with `batch_size` and `sequence_length`; fix both in a private bounded copy (regular file ≤512 MiB) before ORT creates the session. Reject incompatible input metadata rather than partially specializing. The installed model and weights remain intact. The optional pipeline, length buckets and capacities below eight retain dynamic sessions.

Only the static `MLProgram` uses the best-effort compiled-model cache, separate from document vectors. Retry failed cached session creation without caching. If the lazy session still cannot open, `auto` degrades to CPU with a warning and callback; explicit `coreml` returns the error.

The shared `indexPrepared` batch accumulator samples `PreferredBatchMultiple()` once per pass through the supervisor. The supervisor releases its lock before querying the live embedder. Static CoreML returns 8; a busy, closed, missing or unsupported embedder supplies no hint. Without a usable hint, batch by document count as before.

For a multiple greater than one that fits `min(BatchSize, 200)`, round that bound down to the nearest multiple. Carry unique normalized cache misses across files until this target, a safety drain at 200 waiting documents, or the final pass drain. Resolve each plan once, preserving order and mapping duplicates back to their documents. Cache hits and pre-embedded documents consume waiting slots only. Keep chromem commits independently bounded at 200 documents.

## Consequences

Both safety and final drains can produce CPU tails. Indexer `BatchFill` measures unique misses against the aligned target for nonempty grouped work (zero-miss drains are omitted), otherwise documents against configured capacity. ONNX telemetry measures actual tensor rows, not accumulator fill.

Dynamic sessions require a variable batch axis. Changing the row count requires new tensor handles, not new model sessions. Runtime-internal allocations are provider-dependent; see [indexing measurements](../../core/vectorindex/BENCHMARKS.md). The length-bucket, pipeline and parallel-session gates remain unchanged.

## Alternatives Considered

- One session per batch size duplicates model state and increases initialization costs.
- Rounding to powers of two still computes empty rows.
- Allocating variable-length outputs for the entire corpus repeats the memory risk in ADR-036.
- Waiting indefinitely for aligned misses lets duplicate-heavy or fully cached input grow the pending queue without bound.
