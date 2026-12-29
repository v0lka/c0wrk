package vectorindex

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	chromem "github.com/philippgille/chromem-go"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/vectorindex/embedding"
	"github.com/v0lka/fl1nt/pathutil"
	"github.com/v0lka/fl1nt/safeio"
)

// ErrEmbeddingDisabled is returned by NewManager when no EmbeddingFunc is
// provided, indicating vector search is intentionally not configured.
var ErrEmbeddingDisabled = errors.New("vector search disabled: no embedding function provided")

// ErrManagerShutdown is returned by SwitchProject on a manager Shutdown has
// sealed: a late switch would either Add to a WaitGroup the drain (or the
// zombie closer behind it) Wait()s on — a fatal sync.WaitGroup misuse — or
// point fresh init state at resources that are closed or closing. A caller
// that legitimately wants the project indexed again builds a fresh manager.
var ErrManagerShutdown = errors.New("vector index manager shut down")

// Resource-consumption defaults for indexing/search — the historical hardcoded
// values, now exposed as vector_index.* config defaults; backend/config/
// defaults.go references them, so a config without the block resolves to
// exactly the pre-knob behaviour.
const (
	// DefaultDebounce is the watcher debounce window before one incremental
	// pass runs (vector_index.debounce_ms), coalescing file-change bursts
	// into a single pass.
	DefaultDebounce = 1 * time.Second

	// DefaultPrepWorkers is the number of parallel file-preparation workers
	// (vector_index.prep_workers): read/hash/chunk overlaps with embedding,
	// which stays single-threaded under the service write lock.
	DefaultPrepWorkers = 2

	// DefaultSearchWaitTimeout is the default readiness-wait bound for search
	// (vector_index.search_wait_timeout_ms); the explicit 0 "fail fast"
	// sentinel is applied only at the config layer, never here.
	DefaultSearchWaitTimeout = 3 * time.Second

	// DefaultEmbeddingCacheMaxBytes caps each project's branch-independent
	// content-addressed embedding cache at 512 MiB.
	DefaultEmbeddingCacheMaxBytes int64 = 512 << 20

	// DefaultParkCapacity (vector_index.park_capacity): balances the memory
	// cost of resident parked states against the avoided chromem gob-decode
	// on the return path.
	DefaultParkCapacity = 3

	// DefaultParkBudgetBytes (vector_index.park_budget_mb): the summed
	// estimateStateBytes of the parked states is kept under this budget, so
	// RAM-rich machines can raise it alongside park_capacity; negative (the
	// config disable sentinel) leaves park_capacity as the only bound. See
	// specs/decisions/049-vector-index-memory-reduction.md.
	DefaultParkBudgetBytes int64 = 1024 << 20

	// DefaultCorpusResidencyCapacity (vector_index.corpus_residency_capacity):
	// how many zero-reference shared corpus handles the process-level owner
	// retains (ADR-104 §5). The default 0 (with the byte budget's 0) keeps
	// retention of inactive views OFF — a released corpus closes at once,
	// the pre-residency behavior; raising either bound opts in.
	DefaultCorpusResidencyCapacity = 0

	// DefaultCorpusResidencyBudgetBytes
	// (vector_index.corpus_residency_budget_mb → bytes): the summed
	// estimateCorpusHandleBytes of the RETAINED corpus handles. Unlike the
	// park knobs there are no zero/negative sentinels: 0 simply means "no
	// bound of this kind" and negatives are rejected at config load.
	DefaultCorpusResidencyBudgetBytes int64 = 0
)

// Incremental-failure backoff and circuit breaker for debounce-armed passes
// (see specs/decisions/124-vector-incremental-failure-backoff.md): a failed
// pass backs the NEXT debounce arm off exponentially, and consecutive
// failures suspend automatic file-change indexing instead of retrying
// forever. Constants, not config: the behavior is a safety property, not a
// tuning knob.
const (
	// incrementalFailureBackoffStart is the delay applied to the debounce
	// arm following the first failed incremental pass (the first backoff
	// step; the unbacked arm stays at the configured debounce window).
	incrementalFailureBackoffStart = 5 * time.Second

	// incrementalFailureBackoffMax caps the exponential growth of the
	// per-failure arm delay. With the shipped breaker threshold the shipped
	// arms (5s, 10s, 20s, 40s — the 80s arm would follow the 5th failure,
	// but that failure trips the breaker instead) never reach it; the cap
	// keeps the formula bounded if the threshold or the step ever changes.
	incrementalFailureBackoffMax = 10 * time.Minute

	// incrementalFailureBreakerThreshold is the number of CONSECUTIVE failed
	// debounce-armed passes that trips the circuit breaker: file-change
	// arming suspends, and the status reports the suspension honestly with
	// IndexErrorKindSuspended. Cancelled passes never count.
	incrementalFailureBreakerThreshold = 5
)

// DefaultEmbeddingBatchSize mirrors embedding.DefaultBatchSize — the
// fixed row capacity of the embedder's persistent batch ONNX session
// (vector_index.embedding_batch_size). Assigned, not duplicated, so the two
// can never drift.
const DefaultEmbeddingBatchSize = embedding.DefaultBatchSize

// shutdownIndexGracePeriod bounds Shutdown's wait for background init/indexing
// goroutines after cancellation. A goroutine stuck in non-interruptible work
// (a synchronous chromem gob-decode or ONNX inference ignoring ctx.Done())
// cannot be interrupted, so Shutdown waits this period, then proceeds and
// skips the blocking service.Close()/closeFn(), letting the OS reclaim.
//
// SwitchProject deliberately never drains the init goroutine on this (or any)
// bound: it only cancels the previous init and relies on initProject's
// per-step ctx checks plus s.mu for serialization, so the project-switch RPC
// never blocks on a stuck init. See SwitchProject.
// See specs/domains/workspace.md (bounded shutdown drain).
const shutdownIndexGracePeriod = 10 * time.Second

// ManagerConfig holds configuration for creating a Manager. The caller creates
// the embedder and passes EmbeddingFunc; the config no longer depends on model
// paths, so the package works with any embedding backend.
type ManagerConfig struct {
	EmbeddingFunc chromem.EmbeddingFunc // Required: embedding function for vector storage
	BatchEmbedder BatchEmbedder         // Optional: batched document embedding; nil = legacy per-doc path via chromem
	CloseFn       func() error          // Optional: called in Shutdown (e.g., embedder.Close)
	// EmbedderWedged is the authoritative liveness probe of the process-wide
	// ONNX inference thread (embedding.Embedder.Wedged): true when a
	// job has been running on that thread long enough that no healthy call
	// could still be in flight. Shutdown consults it when the drain grace
	// expires so the stuck-goroutine diagnosis names the actual culprit
	// instead of leaving the cause to be inferred from a streak of
	// consecutive timeouts. The probe itself — not this package — owns the
	// wedge bound (the healthy-inference envelope; production is the
	// supervisor's embed call deadline): the drain grace bounds only how
	// long Shutdown WAITS, and healthy inference can legitimately run tens
	// of seconds past that short grace, so a grace-bounded probe would
	// fabricate wedge verdicts for normal slow batches. Nil (CPU-provider
	// embedders, tests) means "diagnosis unavailable" — the generic
	// grace-expiry warning runs alone.
	EmbedderWedged   func() bool
	ChunkFn          ChunkFunc    // Optional: defaults to adapter over embedding.ChunkFile
	HashFn           HashFunc     // Optional: defaults to embedding.ComputeFileHash
	HybridConfig     HybridConfig // RRF tuning + pre-fusion score thresholds (zero = defaults, thresholds off)
	MaxFileSize      int64        // Optional: defaults to DefaultMaxIndexableFileSize (4 MiB)
	MaxChunkSize     int          // Optional: defaults to DefaultMaxChunkSize (1500 chars)
	MaxChunksPerFile int          // Optional: defaults to DefaultMaxChunksPerFile (4000)

	// ContentFilter controls deterministic early rejection of generated,
	// minified, and pathological files before chunking; nil selects
	// DefaultContentFilterConfig, non-nil is used exactly as supplied. The
	// resolved policy feeds the chunker fingerprint, so policy changes
	// invalidate sidecar entries like chunk-size changes.
	ContentFilter *ContentFilterConfig

	// IgnoreFiles selects which ignore files the indexing walks honour:
	// nil (the zero value) = both .gitignore and .aiignore; a non-nil slice
	// is the exact honoured set (".gitignore"/".aiignore"); an empty
	// non-nil slice honours neither file (vector_index.respect_gitignore /
	// respect_aiignore). Forwarded to the per-project IndexerConfig.
	IgnoreFiles []string

	// ExcludePatterns are subtractive gitignore-style patterns layered on
	// top of the honoured ignore files (vector_index.exclude_patterns);
	// a previously-indexed file a new pattern covers is dropped by the next
	// incremental pass. Forwarded to the per-project IndexerConfig.
	ExcludePatterns []string

	// IncludeSubmodules controls whether nested-repository directories
	// (a checked-out submodule: .git is a regular gitdir-pointer file) are
	// indexed (vector_index.index_submodules; default false). Forwarded to
	// the per-project IndexerConfig.
	IncludeSubmodules bool

	// EmbeddingBatchSize is the fixed row capacity of the embedder's batch
	// ONNX session (embedding.EmbedderConfig.BatchSize); the embedder
	// is constructed by the caller (desktop startup) with the same value,
	// and the Manager forwards it to the Service. 0 →
	// DefaultEmbeddingBatchSize (32).
	EmbeddingBatchSize int

	// EmbeddingCacheFingerprint identifies model/tokenizer bytes and all
	// vector-producing parameters. Empty disables persistent embedding reuse.
	EmbeddingCacheFingerprint string
	// EmbeddingDimension is checked against every cached vector.
	EmbeddingDimension int
	// EmbeddingCacheMaxBytes is the per-project disk cap. Non-positive disables
	// the cache.
	EmbeddingCacheMaxBytes int64

	// PrepWorkers is the number of parallel file-preparation workers
	// (read/hash/chunk), forwarded to IndexerConfig.PrepWorkers in
	// initProject; 0 → DefaultPrepWorkers (2), 1 = the historical strictly
	// serial pipeline.
	PrepWorkers int

	// Debounce is how long file-change notifications wait before a single
	// incremental pass runs; 0 → DefaultDebounce (1s, the historical value).
	Debounce time.Duration

	// ChunkOverlap is the character overlap between adjacent chunks, passed
	// into IndexerConfig.Overlap; 0 → DefaultChunkOverlap (200, historical).
	ChunkOverlap int

	// SearchWaitTimeout bounds how long search callers may wait for index
	// readiness; 0 means "fail fast" — no default here, the config layer
	// resolves an unset key to DefaultSearchWaitTimeout, so production
	// wiring always carries an explicit value.
	SearchWaitTimeout time.Duration

	// ParkCapacity is the max number of recently-closed projects whose
	// vector-index state stays resident so returning skips the chromem
	// gob-decode (vector_index.park_capacity); 0/negative disables parking.
	// No default here — the config layer resolves unset → DefaultParkCapacity
	// (so zero means "disabled" for zero-value literals). See
	// specs/domains/workspace.md (park LRU).
	ParkCapacity int

	// ParkBudgetBytes is the cumulative byte budget of the park LRU
	// (vector_index.park_budget_mb → bytes): the effective bound is
	// min(ParkCapacity, ParkBudgetBytes); ≤0 (the config disable sentinel)
	// applies ParkCapacity alone. NO default here; forwarded verbatim to
	// ServiceConfig.ParkBudgetBytes. See
	// specs/decisions/049-vector-index-memory-reduction.md.
	ParkBudgetBytes int64

	// Corpus, when non-nil, wires the shared-corpus owner/view model
	// (ADR-104 stage 2) into the manager: it attaches snapshot-keyed shared
	// corpora read-only and keeps the root's private overlay as its working
	// store. Nil keeps the historical single store per root (tests,
	// standalone services).
	Corpus *CorpusRegistry

	// ShutdownGrace overrides the shutdown drain grace (0 = the production
	// shutdownIndexGracePeriod). Tests that create managers with PERSISTED
	// storage and then remove it (TempDir) should set a generous grace:
	// Shutdown skips Close() when the bounded drain expires — by design for
	// app shutdown (the OS reclaims) — and the skipped Close leaves store
	// files open, which a Windows TempDir cleanup then cannot unlink
	// (observed as a CI-only flake). A large-but-bounded grace keeps the
	// drain bounded while making the skip path unreachable for realistic
	// CI scheduling stalls.
	ShutdownGrace time.Duration

	Logger    *slog.Logger
	Telemetry *Telemetry
}

// ProjectCallbacks holds callbacks for project-level indexing events.
type ProjectCallbacks struct {
	OnProgress           ProgressCallback
	OnSearchStatusChange func()
	// OnStallChange is invoked on every pass-stall watchdog transition of
	// this project's passes: Stalled=true when a pass crossed the 5-minute
	// no-progress threshold, false when its next progress point resolved the
	// window (and never after the pass ended). The consumer re-reads the
	// manager's status to build the event payload, so the push stream and
	// GetIndexStatus tell the same story. Optional — nil skips it.
	OnStallChange func(StallSnapshot)
	// OnFailure is invoked when asynchronous project initialization fails on
	// an init-fatal step (DB open, branch detect, branch collection switch)
	// so the caller can surface the terminal "unavailable" status
	// (specs/domains/workspace.md, pre-open announcement). Other failures are
	// swallowed inside the init goroutine — SwitchProject has already
	// returned. NOT called for non-fatal git-monitor creation/start failures:
	// those leave search functional (only branch-switch re-indexing degrades).
	OnFailure func(err error)
}

// Manager owns the full vector-indexing lifecycle: service management,
// per-project indexing, git monitoring, orderly shutdown. The embedder
// lifecycle is the caller's, via ManagerConfig.CloseFn.
type Manager struct {
	service *Service

	indexer *Indexer
	// projectCallbacks carries the SwitchProject status callbacks (the
	// backend's focused-root emitters) so a LATER pass on the same project —
	// the Reindex repair — can surface a terminal failure exactly like
	// initProject does, instead of leaving the status in whatever busy state
	// the failed pass last reported. Replaced under m.mu on every
	// SwitchProject; the No-Project reset clears it.
	projectCallbacks ProjectCallbacks
	gitMonitor       *GitMonitor
	indexCancel      context.CancelFunc
	indexCtx         context.Context
	mu               sync.RWMutex

	debounceMu    sync.Mutex
	debounceTimer *time.Timer
	// afterFunc is an immutable instance-local timer factory for tests; nil
	// uses time.AfterFunc. Set it before any file notifications or workers.
	afterFunc func(time.Duration, func()) *time.Timer
	// debounce is the configured watcher debounce window
	// (ManagerConfig.Debounce); zero falls back to DefaultDebounce at arm
	// time (effectiveDebounce), so zero-value Manager literals keep the
	// historical 1s behaviour.
	debounce time.Duration
	// incFailStreak counts consecutive FAILED debounce-armed incremental
	// passes (a cancelled pass never counts — it is not a verdict). While
	// positive it backs the next arm off exponentially
	// (incrementalArmDelayLocked); at incrementalFailureBreakerThreshold it
	// trips incSuspended. Guarded by debounceMu (arming decisions read it
	// under that lock); the trip's status write happens after debounceMu is
	// released — these fields never participate in lock nesting.
	incFailStreak int
	// incSuspended is the tripped circuit breaker: set when incFailStreak
	// reaches incrementalFailureBreakerThreshold. While set, NotifyFileChange
	// never arms and a late timer fire runs no pass; a successful pass, an
	// explicit Reindex, or a manager-lifecycle restart (SwitchProject — the
	// per-root registry calls it only at manager creation; a Git-panel focus
	// switch deliberately keeps the suspension) clears it, and tearing the
	// manager down resets structurally (the vector_index.enabled toggle
	// rebuilds managers, as do LRU eviction and an app restart). While set it
	// also holds the suspend status pair against terminal ready reports (the
	// wrapProgress gate): a pair erased beside a live incSuspended would
	// repaint the silent suspension as a healthy ready.
	// Guarded by debounceMu.
	incSuspended bool
	// indexing coalesces trailing incremental passes: embedding is already
	// serialized by the service write lock, so this flag's narrower job is
	// avoiding a redundant trailing pass — while a pass is in flight a
	// newly-armed debounce re-arms instead of launching a serial no-op,
	// coalescing late-arriving changes into a single final run.
	indexing atomic.Bool

	// indexingPasses counts the indexing passes in flight — the authority
	// behind Indexing() (ADR-164): the project init from SwitchProject's
	// synchronous launch until its background pass settles, a
	// debounce-armed incremental pass, a git-monitor branch switch and a
	// Reindex. Each launcher takes a count before its pass can run and
	// drops it when the pass goroutine returns, so the counter never reads
	// zero while a pass an eviction would cancel is in flight. The
	// store-migration sweep is replay-safe hygiene (canceled by an
	// eviction, replayed by the next attach) and is deliberately NOT
	// counted here — evictions must not wait on hygiene — but it is
	// tracked by migrationInFlight for the quiescence barrier
	// (WaitIndexingIdle). Guarded by atomics only: the per-root registry
	// reads it under its own lock, so it must never take a manager lock.
	indexingPasses atomic.Int64

	// migrationInFlight reports whether the store-migration sweep's
	// goroutine (kickStoreMigration) is running. The sweep's git spawns
	// run with their working directory INSIDE the workspace
	// (workspace.GitCmdInRepo sets cmd.Dir = repoPath) and its source
	// reads open workspace files, so on Windows a caller that removes the
	// workspace tree while a sweep is still running hits a sharing
	// violation on the directory. WaitIndexingIdle therefore parks while
	// this flag is set even though the sweep never counts toward
	// Indexing(): evictions stay pass-only (ADR-164) while the QUIESCENCE
	// barrier covers every member of the manager's background work set.
	// Set before the sweep goroutine is spawned — kickStoreMigration only
	// runs from initProject, under the live init count, so a waiter that
	// observes the count at zero has already observed the flag (atomics
	// are sequentially consistent); cleared by endMigrationSweep.
	migrationInFlight atomic.Bool

	// indexingIdleMu guards indexingIdleCh, the broadcast channel
	// WaitIndexingIdle parks on: it is created by a waiter and closed (and
	// cleared) by whichever waker — the last endIndexingPass or
	// endMigrationSweep — observes the fully idle state (no pass AND no
	// migration sweep in flight). The count itself stays atomic —
	// Indexing() is read under the per-root registry's lock and must never
	// take a manager lock — so the channel and the idle re-check are
	// synchronized on this mutex alone.
	indexingIdleMu sync.Mutex
	indexingIdleCh chan struct{}

	logger    *slog.Logger
	telemetry *Telemetry

	// Index status tracking for the frontend GetVectorIndexStatus API.
	statusMu     sync.RWMutex
	currentState IndexState
	currentPhase IndexPhase
	filesIndexed int
	totalFiles   int
	currentFile  string
	branch       string
	// lastError / lastErrorKind explain WHY the status is what it is: a
	// terminal init failure records its cause and taxonomy here, and a
	// subsequent successful attach or ready report clears them. A status
	// surface must never render a bare "unavailable" — this pair is the
	// reason. Guarded by statusMu.
	lastError     string
	lastErrorKind IndexErrorKind
	// stall is the pass-liveness sub-status recorded by the pass watchdog's
	// OnStallChange consumer (recordStall): the zero value is a live (or
	// absent) pass; a fired snapshot carries the stage/file evidence, and
	// stallSince is the silence start so GetIndexStatus can compute
	// SilentFor live. Any progress callback (wrapProgress) or status reset
	// (setStatus) clears it — progress is the liveness proof. Guarded by
	// statusMu.
	stall      StallSnapshot
	stallSince time.Time

	// workspacePath is the active project's workspace, stored during
	// SwitchProject so NotifyFileChange can trigger incremental indexing
	// without the caller supplying the path (the PostExecuteHook has no
	// access to it).
	workspacePath string

	// storageRoot is the active project's vector-index storage root (the
	// §3 store's physical root), stored at the same publication points as
	// workspacePath. Read by StorageRoot for status surfaces that must
	// never block behind indexing (the service's own StorageRoot takes
	// the service read lock, which an in-flight pass holds).
	storageRoot string

	// Chunk and hash functions for indexing.
	chunkFn          ChunkFunc
	hashFn           HashFunc
	maxFileSize      int64
	maxChunkSize     int
	maxChunksPerFile int
	contentFilter    ContentFilterConfig

	// ignoreFiles / excludePatterns / includeSubmodules are the resolved
	// ignore policy (ManagerConfig.IgnoreFiles / ExcludePatterns /
	// IncludeSubmodules via vector_index.respect_gitignore /
	// respect_aiignore / exclude_patterns / index_submodules), forwarded to
	// the per-project IndexerConfig in initProject.
	ignoreFiles       []string
	excludePatterns   []string
	includeSubmodules bool

	// chunkOverlap is the resolved character overlap between adjacent chunks,
	// passed into IndexerConfig.Overlap in initProject.
	chunkOverlap int

	// embeddingBatchSize is the resolved batch row capacity, forwarded to the
	// Service (see ServiceConfig.EmbeddingBatchSize).
	embeddingBatchSize int

	// prepWorkers is the resolved number of parallel file-preparation
	// workers, forwarded to IndexerConfig.PrepWorkers in initProject.
	prepWorkers int

	// searchWaitTimeout bounds how long search callers may wait for index
	// readiness; reserved for the search-path wiring. 0 means "fail fast".
	searchWaitTimeout time.Duration

	// indexingWG tracks ALL background indexing goroutines (the
	// initProject-launched pass, any Reindex/debounce/branch-switch
	// goroutine, and the store-migration sweep kickStoreMigration
	// registers there). They hold the service write lock during
	// AddDocuments, so Shutdown must join them before service.Close(). See
	// Shutdown and addIndexingWork for the Add-vs-Wait ordering rule.
	indexingWG sync.WaitGroup

	// initCancel cancels the in-flight async init (initProject); the next
	// SwitchProject / Shutdown cancels it so a stale init can't touch a
	// freshly-switched (or closed) service. Set under m.mu.
	initCancel context.CancelFunc
	// migrationCancel cancels the in-flight store-migration sweep
	// (kickStoreMigration); SwitchProject / Shutdown cancel it so a stale
	// sweep never outlives its manager. The sweep itself is replay-safe —
	// the next attach of any root of the store resumes it from its persisted
	// per-unit state. Set under m.mu.
	migrationCancel context.CancelFunc
	// initWG tracks the initProject goroutine. Only Shutdown waits on it
	// (bounded), so the init goroutine never operates on a closed service.
	// SwitchProject cancels initCtx but never waits: initProject aborts at
	// its per-step ctx checks and s.mu serializes any residual overlap.
	initWG sync.WaitGroup

	// wgMu guards wgClosed and serializes every initWG/indexingWG Add
	// against Shutdown's Wait (and the zombie closer waiting behind it): a
	// positive Add concurrent with Wait is a fatal sync.WaitGroup misuse,
	// so late registration goes through addInitWork/addIndexingWork,
	// refused once Shutdown sealed the manager — an Add therefore either
	// happens-before the Wait or never happens.
	// See specs/domains/workspace.md (indexing-work seal).
	wgMu sync.Mutex
	// wgClosed is set by Shutdown (under wgMu) before it drains initWG.
	wgClosed bool

	// closeFn is called during Shutdown to release the embedder (if provided).
	closeFn func() error

	// embedderWedged is ManagerConfig.EmbedderWedged — the authoritative
	// ONNX-thread liveness probe consulted by Shutdown's drain diagnosis.
	// Bound-free by contract: the probe owns its wedge bound (see
	// ManagerConfig.EmbedderWedged), never the drain grace.
	embedderWedged func() bool

	// shutdownGrace overrides shutdownIndexGracePeriod when non-zero
	// (ManagerConfig.ShutdownGrace): in-package tests shrink it to verify
	// the bounded-wait Shutdown logic without the full 10 s production
	// default, while out-of-package fixtures with persisted storage widen
	// it so the skip-Close leak path stays unreachable on CI runners.
	shutdownGrace time.Duration

	// initTestHook, when non-nil, is called by initProject at two labelled
	// stages — "pre-branch-detect" (immediately before CurrentBranch runs) and
	// "pre-publish" (inside the unlocked check-to-publish gap, just before
	// publishInitState takes m.mu). It is the test-only seam that lets a test
	// place a cancellation at an exact point of the init protocol instead of
	// racing the goroutine with a wall-clock wait. Set before the SwitchProject
	// that launches the init; never mutated afterwards, so the init goroutine's
	// reads need no lock. Nil in production.
	initTestHook func(stage string)
}

// NewManager creates a Manager from the provided EmbeddingFunc and config.
// Returns nil, ErrEmbeddingDisabled when EmbeddingFunc is nil (vector search disabled).
func NewManager(cfg ManagerConfig) (*Manager, error) {
	if cfg.EmbeddingFunc == nil {
		return nil, ErrEmbeddingDisabled //nolint:nilnil // intentional: vector search is optional
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	// Resolve chunk and hash functions with defaults.
	chunkFn := cfg.ChunkFn
	if chunkFn == nil {
		chunkFn = defaultChunkFn
	}
	hashFn := cfg.HashFn
	if hashFn == nil {
		hashFn = embedding.ComputeFileHash
	}

	maxFileSize := cfg.MaxFileSize
	if maxFileSize <= 0 {
		maxFileSize = DefaultMaxIndexableFileSize
	}
	maxChunkSize := cfg.MaxChunkSize
	if maxChunkSize <= 0 {
		maxChunkSize = DefaultMaxChunkSize
	}
	maxChunksPerFile := cfg.MaxChunksPerFile
	if maxChunksPerFile <= 0 {
		maxChunksPerFile = DefaultMaxChunksPerFile
	}
	chunkOverlap := cfg.ChunkOverlap
	if chunkOverlap <= 0 {
		chunkOverlap = DefaultChunkOverlap
	}
	embeddingBatchSize := cfg.EmbeddingBatchSize
	if embeddingBatchSize <= 0 {
		embeddingBatchSize = DefaultEmbeddingBatchSize
	}
	prepWorkers := cfg.PrepWorkers
	if prepWorkers <= 0 {
		prepWorkers = DefaultPrepWorkers
	}
	// Debounce and SearchWaitTimeout are stored raw (no default here):
	// Debounce falls back at arm time (effectiveDebounce), SearchWaitTimeout
	// 0 is the explicit "fail fast" sentinel.

	// The chunker fingerprint derives from the RESOLVED chunking
	// configuration (maxChunkSize + chunkOverlap + resolved content-filter
	// policy) — the exact inputs the per-project Indexer chunks files with —
	// so a later config change (vector_index.chunk_overlap / max_chunk_size /
	// content_filter.*) invalidates sidecar entries and ValidateCollection
	// re-chunks the affected files.
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc:             cfg.EmbeddingFunc,
		BatchEmbedder:             cfg.BatchEmbedder,
		Logger:                    logger,
		Telemetry:                 cfg.Telemetry,
		HybridConfig:              cfg.HybridConfig,
		MaxFileSize:               cfg.MaxFileSize,
		MaxChunkSize:              maxChunkSize,
		MaxChunksPerFile:          maxChunksPerFile,
		EmbeddingBatchSize:        cfg.EmbeddingBatchSize,
		EmbeddingCacheFingerprint: cfg.EmbeddingCacheFingerprint,
		EmbeddingDimension:        cfg.EmbeddingDimension,
		EmbeddingCacheMaxBytes:    cfg.EmbeddingCacheMaxBytes,
		ChunkerFingerprint:        ChunkerFingerprint(maxChunkSize, chunkOverlap, resolveContentFilterConfig(cfg.ContentFilter).Fingerprint()),
		IgnoreFingerprint: IgnoreFingerprint(
			cfg.IgnoreFiles, cfg.ExcludePatterns, cfg.IncludeSubmodules,
			maxFileSize, maxChunksPerFile),
		Corpus:          cfg.Corpus,
		ContentFilter:   cfg.ContentFilter,
		ParkCapacity:    cfg.ParkCapacity,
		ParkBudgetBytes: cfg.ParkBudgetBytes,
	})
	if err != nil {
		return nil, err
	}

	m := &Manager{
		service:            svc,
		logger:             logger,
		telemetry:          cfg.Telemetry,
		chunkFn:            chunkFn,
		hashFn:             hashFn,
		maxFileSize:        maxFileSize,
		maxChunkSize:       maxChunkSize,
		maxChunksPerFile:   maxChunksPerFile,
		contentFilter:      resolveContentFilterConfig(cfg.ContentFilter),
		chunkOverlap:       chunkOverlap,
		embeddingBatchSize: embeddingBatchSize,
		prepWorkers:        prepWorkers,
		debounce:           cfg.Debounce,
		searchWaitTimeout:  cfg.SearchWaitTimeout,
		closeFn:            cfg.CloseFn,
		embedderWedged:     cfg.EmbedderWedged,
		ignoreFiles:        cfg.IgnoreFiles,
		excludePatterns:    cfg.ExcludePatterns,
		includeSubmodules:  cfg.IncludeSubmodules,
		shutdownGrace:      cfg.ShutdownGrace,
	}
	svc.onSearchRepair = m.onSearchRepair
	return m, nil
}

func (m *Manager) onSearchRepair(storage, workspace string, reattach bool) {
	m.mu.RLock()
	current := m.storageRoot == storage && m.workspacePath == workspace
	callback := m.projectCallbacks.OnSearchStatusChange
	m.mu.RUnlock()
	if !current {
		return
	}
	if callback != nil {
		callback()
	}
	if reattach {
		if err := m.reindex(context.Background(), storage, workspace); err != nil {
			m.logger.Debug("vector search repair reattach skipped", "error", err)
		}
	}
}

// Service returns the underlying Service for search operations.
func (m *Manager) Service() *Service {
	return m.service
}

// Searcher returns a narrow interface suitable for external consumers that only
// need search capabilities without access to Service internals (S-24).
func (m *Manager) Searcher() VectorSearcher {
	return m.service
}

// DeleteProjectData removes the on-disk vector data for a project.
func (m *Manager) DeleteProjectData(fullPath string) error {
	return m.service.DeleteProjectData(fullPath)
}

// IsAnyIndexablePath reports whether at least one of changedPaths is indexable
// in the active project's workspace, reusing the indexer's cached .gitignore
// patterns so the workspace watcher does not re-read .gitignore on every
// debounce flush. Returns false when no project/indexer is configured (e.g.
// No Project / CHAT mode).
func (m *Manager) IsAnyIndexablePath(changedPaths []string) bool {
	m.mu.RLock()
	idx := m.indexer
	ws := m.workspacePath
	m.mu.RUnlock()

	if idx == nil || ws == "" {
		return false
	}
	return idx.IsAnyIndexablePath(changedPaths, ws)
}

// SwitchProject sets up vector indexing for the given project and workspace.
// For a CODE project the heavy initialization — storage layout, branch
// detect, the branch-scoped chromem DB open (ADR-064), indexer creation,
// background indexing, the git monitor — runs in a background goroutine
// (initProject); SwitchProject returns once the previous project is torn down
// and readiness is dropped, and search gates on WaitReady. For No Project
// (CHAT mode) the teardown + reset stays fully synchronous.
// See specs/domains/workspace.md (vector index lifecycle).
func (m *Manager) SwitchProject(projectID, workspacePath, vectorIndexFullPath string, cbs ProjectCallbacks, embeddingCachePaths ...string) error {
	// Fail fast on a sealed manager; the init launch below re-checks the
	// seal atomically with its initWG.Add. This early check only keeps the
	// No Project path from resetting a closing service.
	if m.isSealed() {
		return ErrManagerShutdown
	}
	// No Project (CHAT mode): the subsystem is fully disabled — tear down any
	// previous project's in-flight indexing and reset the service to an empty
	// in-memory state so stale documents cannot leak into search results or
	// RAG hints. No embedder, no persistent DB, no branch detect, no indexing
	// goroutine or git monitor.
	if projectID == core.NoProjectID {
		// Cancel any in-flight async init before resetting, so it can't
		// (re)set a collection/db after we go in-memory. We do NOT wait for
		// it to drain: the orphaned init aborts at its next ctx check, and
		// the s.mu it may hold serializes naturally with SetProject below —
		// a fresh No-Project switch returns immediately. Only Shutdown waits
		// on initWG (bounded).
		m.mu.Lock()
		if m.initCancel != nil {
			m.initCancel()
			m.initCancel = nil
		}
		m.mu.Unlock()

		m.mu.Lock()
		if m.indexCancel != nil {
			m.indexCancel()
			m.indexCancel = nil
			m.indexCtx = nil
		}
		m.cancelStoreMigrationLocked()
		if m.gitMonitor != nil {
			_ = m.gitMonitor.Stop()
			m.gitMonitor = nil
		}
		m.indexer = nil
		m.projectCallbacks = ProjectCallbacks{}
		m.workspacePath = ""
		m.storageRoot = ""
		m.mu.Unlock()
		m.stopDebounce()
		// The switch tears the project's indexing lifecycle down: the
		// incremental-failure backoff/breaker state goes with it (a fresh
		// lifecycle must not inherit a suspension it never earned). This is
		// the manager-lifecycle boundary — in the per-root registry the
		// callers are SwitchProject's arms at a manager's creation, while a
		// Git-panel focus switch keeps live managers (and their
		// suspensions) by design.
		m.resetIncrementalFailureState()
		// Drop readiness before the (possibly deferred) reset below so a search
		// issued in the interim never serves the outgoing project's collection.
		m.service.SetReady(false)
		// Non-blocking: the reset needs the service write lock, which an
		// in-flight branch-scoped DB open (ADR-064) holds for its entire
		// gob-decode — waiting here used to hold the backend's switchMu and
		// kill every CHAT/CODE toggle on its bounded acquire. See
		// ResetForNoProject.
		m.service.ResetForNoProject(projectID)
		return nil
	}

	// Displace any previous project: cancel its async init's context first —
	// the cancelled init aborts at its next ctx check. We deliberately do NOT
	// wait for it: draining would put the previous project's gob-decode back
	// on the switch RPC path. initCancel + per-step ctx checks serialize, and
	// residual exclusion comes from s.mu; only Shutdown waits on initWG.
	m.mu.Lock()
	if m.initCancel != nil {
		m.initCancel()
		m.initCancel = nil
	}
	m.mu.Unlock()

	m.mu.Lock()
	if m.indexCancel != nil {
		m.indexCancel()
		m.indexCancel = nil
		m.indexCtx = nil
	}
	m.cancelStoreMigrationLocked()
	if m.gitMonitor != nil {
		_ = m.gitMonitor.Stop()
		m.gitMonitor = nil
	}
	m.indexer = nil
	m.mu.Unlock()

	m.stopDebounce()

	// Same breaker rule as the No-Project arm: an indexing-lifecycle
	// restart on the manager must not inherit the previous lifecycle's
	// failure streak (in the per-root registry this arm runs only at the
	// manager's creation; focus switches keep live managers).
	m.resetIncrementalFailureState()

	// Drop readiness synchronously so a search RPC issued right after
	// SwitchProject returns blocks on WaitReady instead of racing the async
	// init; initProject (or its failure fallback) restores readiness.
	m.service.SetReady(false)

	// Launch project initialization off the RPC path: initProject opens the
	// persistent chromem DB (the dominant cost — gob-decoding the active
	// branch's documents), detects the branch, switches the branch
	// collection, creates the indexer, and starts background indexing + the
	// git monitor; search gates on WaitReady until init + indexing settle.
	//
	// Error semantics: init failures are logged here, not returned —
	// SwitchProject has already returned, and a failed init leaves search
	// returning clean "no collection" errors (deliberate softening).
	initCtx, initCancel := context.WithCancel(context.Background())
	m.mu.Lock()
	m.initCancel = initCancel
	// The callbacks outlive initProject: the Reindex repair reuses them to
	// surface its own terminal failures (see Reindex's notifyRepairFailure).
	m.projectCallbacks = cbs
	m.mu.Unlock()
	var embeddingCachePath string
	if len(embeddingCachePaths) > 0 {
		embeddingCachePath = embeddingCachePaths[0]
	}
	if !m.addInitWork() {
		return ErrManagerShutdown
	}
	// The init counts as indexing work from THIS point — synchronously with
	// the launch, so a reader that meets the manager in the per-root
	// registry (the LRU's eviction, ADR-164) never observes an
	// about-to-index manager as idle. initProject owns the drop on every
	// exit that does not hand the count on to its background pass.
	m.beginIndexingPass()
	go m.initProject(initCtx, projectID, workspacePath, vectorIndexFullPath, embeddingCachePath, cbs)

	return nil
}

// initProject performs the asynchronous portion of SwitchProject for a CODE
// project: prepare the storage layout, detect the branch, open that branch's
// persistent chromem DB and collection, create the indexer, launch background
// indexing, start the git monitor — off the RPC path (ADR-064 decodes only
// the active branch). ctx is checked between steps so a follow-up
// SwitchProject / Shutdown aborts a stale init early. Failures are logged
// (not returned); readiness flips true so WaitReady callers unblock into a
// clear "no collection" error.
func (m *Manager) initProject(ctx context.Context, projectID, workspacePath, vectorIndexFullPath, embeddingCachePath string, cbs ProjectCallbacks) {
	defer m.initWG.Done()

	// SwitchProject counted this init as in-flight indexing work
	// (Indexing, ADR-164). Every exit below that does NOT hand the count
	// to the background pass goroutine — a cancellation, an init-fatal
	// failure, a monitor that never started — must drop it, or the manager
	// would read "indexing" for the rest of its life.
	passHandedOff := false
	defer func() {
		if !passHandedOff {
			m.endIndexingPass()
		}
	}()

	// INVARIANT: every mutating step below is preceded by a ctx check (or,
	// for a step that cannot be pre-empted once entered, immediately followed
	// by one), so an orphaned init bails out instead of clobbering the newer
	// project's state — this is what lets SwitchProject skip waiting on
	// initWG entirely. Publications additionally re-check ctx UNDER m.mu
	// (publishInitState, installGitMonitor): SwitchProject cancels
	// initCancel while holding m.mu, so check-then-publish is atomic with
	// the cancellation point.
	// See specs/domains/workspace.md (init publication protocol).
	if err := ctx.Err(); err != nil {
		m.logger.Info("vector index init cancelled before start", "project", projectID)
		return
	}

	// Announce the pre-open state BEFORE the open: until the first progress
	// callback the frontend has no status at all. ADR-064 made the open
	// branch-scoped (seconds, not minutes), but it is still not indexing —
	// the status is the distinct "loading/open" state, rendered as a plain
	// "Preparing index…", never a fake "Indexing" 0/0 bar; the manager's own
	// status agrees so GetVectorIndexStatus matches the event
	// (specs/domains/workspace.md, pre-open announcement).
	m.setStatus(map[string]any{"state": IndexStateLoading, "phase": PhaseOpen})
	if cbs.OnProgress != nil {
		cbs.OnProgress(PhaseOpen, IndexStateLoading, 0, 0, "")
	}

	// SetProject prepares the layout (and runs the one-time legacy
	// migration); SwitchBranch performs the branch-scoped open under the
	// write lock. Its outcome is checked against ctx immediately afterwards.
	if err := m.service.SetProject(projectID, vectorIndexFullPath, embeddingCachePath); err != nil {
		// A cancellation landing during SetProject belongs to an orphaned
		// init: a newer project owns readiness — do NOT flip it (that would
		// clear the new project's not-ready state and let a search race its
		// init).
		if cerr := ctx.Err(); cerr != nil {
			m.logger.Info("vector index init cancelled during open; ignoring open failure",
				"project", projectID, "error", err)
			return
		}
		m.logger.Warn("vector index init failed; search disabled",
			"project", projectID, "step", "open persistent DB", "error", err)
		// Surface the soft failure so the backend can emit a terminal
		// "unavailable" status instead of leaving the UI on a stale state.
		m.notifyInitFailure(cbs, err)
		// Unblock WaitReady; queries then fail fast with "no collection".
		m.service.SetReady(true)
		return
	}
	if err := ctx.Err(); err != nil {
		m.logger.Info("vector index init cancelled after open", "project", projectID)
		return
	}

	// Bind the workspace root (ADR-104 L4) BEFORE any branch open: the
	// branch-scoped open's generation gate, the sidecar's root scope and
	// every per-request hydration resolve against it. An orphaned init is
	// cancelled before a newer switch rebinds, so a stale binding never
	// outlives its project.
	m.service.SetWorkspaceRoot(workspacePath)

	// Detect branch. CurrentBranch returns DefaultBranch for non-git
	// directories; git-on-PATH is verified synchronously by the backend
	// before SwitchProject, so a failure here indicates a broken repo.
	if m.initTestHook != nil {
		m.initTestHook("pre-branch-detect")
	}
	branch, err := CurrentBranch(ctx, workspacePath)
	if err != nil {
		// A cancellation landing during the git subprocess belongs to an
		// orphaned init and must not flip the newer project's readiness.
		if cerr := ctx.Err(); cerr != nil {
			m.logger.Info("vector index init cancelled during branch detect; ignoring failure",
				"project", projectID, "error", err)
			return
		}
		m.logger.Warn("vector index init failed; search disabled",
			"project", projectID, "step", "detect branch", "error", err)
		m.notifyInitFailure(cbs, err)
		m.service.SetReady(true)
		return
	}
	if err := ctx.Err(); err != nil {
		m.logger.Info("vector index init cancelled after branch detect", "project", projectID)
		return
	}

	// Create the indexer with a wrapped progress callback that also updates
	// the Manager's status for GetVectorIndexStatus, and with the stall
	// recorder so the pass watchdog's transitions surface as the pass
	// liveness sub-status (recordStall re-reads the live callbacks below, so
	// a later cbs replacement — the Reindex repair path — still emits). It
	// stays local until SwitchBranch succeeds — only then is it published to
	// m.indexer — so NotifyFileChange / debounce / Reindex cannot arm a pass
	// against a nil collection. The goroutine and monitor below capture it
	// via closure.
	m.setStatus(map[string]any{"branch": branch})
	indexer := NewIndexer(IndexerConfig{
		Service:           m.service,
		ChunkFn:           m.chunkFn,
		HashFn:            m.hashFn,
		MaxFileSize:       m.maxFileSize,
		MaxChunkSize:      m.maxChunkSize,
		MaxChunksPerFile:  m.maxChunksPerFile,
		ContentFilter:     &m.contentFilter,
		Overlap:           m.chunkOverlap,
		PrepWorkers:       m.prepWorkers,
		IgnoreFiles:       m.ignoreFiles,
		ExcludePatterns:   m.excludePatterns,
		IncludeSubmodules: m.includeSubmodules,
		OnStallChange:     m.recordStall,
		OnProgress:        m.wrapProgress(cbs.OnProgress),
		Logger:            m.logger,
		Telemetry:         m.telemetry,
	})

	// Open the store. View model (ADR-104 stage 2): AttachSnapshot resolves
	// the snapshot identity, drives the shared corpus to a published state
	// (single-flight; honest preparation/migration-rebuild/indexing
	// statuses), and binds the root's overlay — fail-closed on any error
	// (nothing of another snapshot is ever served). Legacy model: the branch
	// collection open as before.
	if m.service.CorpusEnabled() {
		if attachErr := indexer.AttachSnapshot(ctx, workspacePath, branch); attachErr != nil {
			// A cancellation landing during the attach belongs to an
			// orphaned init and must not flip the newer project's readiness.
			if cerr := ctx.Err(); cerr != nil {
				m.logger.Info("vector index init cancelled during view attach; ignoring failure",
					"project", projectID, "error", attachErr)
				return
			}
			m.logger.Warn("vector index init failed; search disabled",
				"project", projectID, "step", "attach snapshot view", "error", attachErr)
			m.notifyInitFailure(cbs, attachErr)
			m.service.SetReady(true)
			return
		}
	} else if switchErr := m.service.SwitchBranch(ctx, branch); switchErr != nil {
		// A cancellation landing while the bleve index opened belongs to an
		// orphaned init and must not flip the newer project's readiness.
		if cerr := ctx.Err(); cerr != nil {
			m.logger.Info("vector index init cancelled during branch switch; ignoring failure",
				"project", projectID, "error", switchErr)
			return
		}
		m.logger.Warn("vector index init failed; search disabled",
			"project", projectID, "step", "switch branch", "error", switchErr)
		m.notifyInitFailure(cbs, switchErr)
		m.service.SetReady(true)
		return
	}
	if err := ctx.Err(); err != nil {
		m.logger.Info("vector index init cancelled after branch switch", "project", projectID)
		return
	}

	// SwitchBranch succeeded: publish the indexer + workspace now that the
	// collection is live. publishInitState re-checks ctx under m.mu, closing
	// the check-to-publish TOCTOU window; indexCancel stays owned by the
	// Manager (the next SwitchProject / Shutdown cancels through it).
	//
	// The store is live again, so any reason recorded by an earlier terminal
	// failure is superseded — the status is progress now, never
	// "unavailable" with a stale cause.
	if m.initTestHook != nil {
		m.initTestHook("pre-publish")
	}
	m.clearIndexError()
	indexCtx, _, published := m.publishInitState(ctx, projectID, workspacePath, vectorIndexFullPath, indexer)
	if !published {
		return
	}

	// View model: kick the unified legacy-layout migration sweep (ADR-104
	// §3, stage 3) in the background. The sweep holds no service/registry
	// lock across its run and never delays this root's readiness — the
	// attach above already waited only for THIS snapshot's own preparation;
	// every promotion the sweep makes takes the target key's single-flight
	// build lease, serializing with corpus builds on exactly the shared
	// data. Replay-safe: a cancelled or crashed sweep resumes on the next
	// attach from its persisted per-unit state.
	if m.service.CorpusEnabled() {
		m.kickStoreMigration(workspacePath)
	}

	// Start background indexing; tracked by indexingWG so Shutdown can join
	// it (bounded) before service.Close().
	m.indexingWG.Add(1)
	// The pass outlives initProject, so it takes over the init's indexing
	// count (Indexing): the hand-off below disables the init's deferred drop
	// and the goroutine's own defer releases the count when it returns.
	passHandedOff = true
	go func() {
		defer m.indexingWG.Done()
		defer m.endIndexingPass()
		col := m.service.GetCollection()
		viewMode := m.service.CorpusEnabled()
		var idxErr error
		// View model: the corpus carries the bulk content; the overlay is
		// reconciled incrementally ALWAYS (a first attach adopts the corpus
		// into the sidecar — walk + hash, no embed/chunk/commit), so the
		// full-index branch never runs.
		if !viewMode && (col == nil || col.Count() == 0) {
			m.logger.Info("empty collection, running full index", "project", projectID)
			idxErr = indexer.IndexFull(indexCtx, workspacePath)
			// Return the transient whole-corpus allocations here instead of
			// waiting for the scavenger — success-gated: a cancelled or
			// failed pass allocated little and must not burn a
			// stop-the-world GC cycle. No locks held.
			if idxErr == nil {
				m.freeOSMemoryAfterFullIndex()
			}
		} else {
			// Reconciliation: collection has data but the lexical index is
			// empty (pre-BM25 project, or a failed dual-write) — backfill
			// the lexical side first so hybrid search works immediately.
			// View-model services skip this: the corpus's own lexical index
			// serves the shared content and the overlay's lexical fills
			// incrementally — backfilling here would re-tokenize the whole
			// corpus into the overlay on every first attach.
			if !viewMode {
				lexCount, lexCountErr := m.service.LexicalCount()
				if lexCountErr != nil {
					m.logger.Warn("failed to read lexical count; skipping reconciliation",
						"project", projectID, "error", lexCountErr)
				} else if lexCount == 0 && m.service.GetLexical() != nil {
					m.logger.Info("lexical index empty, running BM25 backfill",
						"project", projectID, "chunks", col.Count())
					if rbErr := indexer.RebuildLexical(indexCtx); rbErr != nil {
						if context.Cause(indexCtx) != nil {
							m.logger.Info("lexical backfill cancelled", "project", projectID)
						} else {
							m.logger.Warn("lexical backfill failed", "error", rbErr)
						}
					}
				}
			}
			m.logger.Info("existing collection found, running incremental index", "project", projectID)
			idxErr = indexer.IndexIncremental(indexCtx, workspacePath)
		}
		if idxErr != nil {
			if context.Cause(indexCtx) != nil {
				m.logger.Info("vector indexing cancelled", "project", projectID)
			} else {
				m.logger.Warn("vector indexing failed", "error", idxErr)
			}
		}
	}()

	// Start the git branch monitor — the last mutating step, guarded by a ctx
	// check like the rest: an orphaned init must not install its monitor over
	// the new project's. NewGitMonitor allocates an fsnotify watcher + spawns
	// git after this check, so the publication re-checks under m.mu
	// (installGitMonitor).
	if err := ctx.Err(); err != nil {
		m.logger.Info("vector index init cancelled before git monitor", "project", projectID)
		return
	}
	gitMon, monErr := NewGitMonitor(
		workspacePath,
		func(newBranch string) {
			go m.handleBranchSwitch(indexCtx, indexer, workspacePath, newBranch)
		},
		m.logger,
	)
	if monErr != nil {
		m.logger.Warn("vector index init: failed to create git monitor",
			"project", projectID, "error", monErr)
		return
	}
	if !m.installGitMonitor(ctx, projectID, gitMon) {
		return
	}
	if startErr := gitMon.Start(); startErr != nil {
		m.logger.Warn("vector index init: failed to start git monitor",
			"project", projectID, "error", startErr)
		return
	}
}

// publishInitState installs the per-project indexer state (indexer, workspace
// path, background-indexing context), creating that context itself so the
// caller cannot leak it on the abort path. The publication re-checks ctx
// under m.mu, making it atomic with init cancellation — a cancel landing
// between initProject's unlocked check and this publication aborts without
// installing stale state. Returns the context, its cancel, and whether
// anything was installed.
func (m *Manager) publishInitState(ctx context.Context, projectID, workspacePath, vectorIndexFullPath string, indexer *Indexer) (context.Context, context.CancelFunc, bool) {
	indexCtx, indexCancel := context.WithCancel(context.Background())
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		indexCancel()
		m.logger.Info("vector index init cancelled before publish", "project", projectID)
		return nil, nil, false
	}
	m.indexer = indexer
	m.workspacePath = workspacePath
	m.storageRoot = vectorIndexFullPath
	m.indexCancel = indexCancel
	m.indexCtx = indexCtx
	return indexCtx, indexCancel, true
}

// StorageRoot returns the active project's vector-index storage root (""
// when unset) WITHOUT taking the service lock: status surfaces read it
// while an indexing pass may hold the service write lock (ADR-104 §4 —
// status reads never block behind indexing). The manager-level mutex is
// held only briefly by lifecycle transitions, never across a pass.
func (m *Manager) StorageRoot() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.storageRoot
}

// Indexing reports whether the manager has an indexing pass in flight: the
// project init (the snapshot attach / corpus build and its background full
// or incremental pass), a debounce-armed incremental pass, a git-monitor
// branch switch, or a Reindex (ADR-164). The per-root LRU registry spares
// an indexing manager from eviction while an idle one exists, because the
// eviction's Shutdown cancels the very context the pass runs under and
// would discard a corpus build or a pass in progress. The store-migration
// sweep is replay-safe hygiene and does not count. Lock-free and safe to
// call from any goroutine, including under the registry's lock.
func (m *Manager) Indexing() bool {
	return m != nil && m.indexingPasses.Load() > 0
}

// beginIndexingPass registers one indexing pass as in flight (Indexing):
// every launcher takes the count before its pass can run.
func (m *Manager) beginIndexingPass() {
	m.indexingPasses.Add(1)
}

// endIndexingPass drops one in-flight indexing pass and, when the count
// reaches zero AND no store-migration sweep is running, wakes every waiter
// parked in WaitIndexingIdle. With a sweep still in flight the wake is the
// sweep's to deliver (endMigrationSweep): the sweep's git spawns and source
// reads hold workspace handles a waiter may be waiting to see closed, so a
// pass count of zero alone is not quiescence.
func (m *Manager) endIndexingPass() {
	if m.indexingPasses.Add(-1) != 0 {
		return
	}
	if m.migrationInFlight.Load() {
		return
	}
	m.indexingIdleMu.Lock()
	if m.indexingIdleCh != nil {
		close(m.indexingIdleCh)
		m.indexingIdleCh = nil
	}
	m.indexingIdleMu.Unlock()
}

// backgroundIndexingIdle reports the manager's full background quiescence:
// no indexing pass in flight (Indexing() reads false) and no store-migration
// sweep running. Both members hold workspace handles — a pass's walks read
// workspace files, a sweep's git spawns use the workspace as their cwd — so
// "settled" for a caller that will touch the tree means BOTH are done.
// Lock-free (two atomic loads); safe to call from any goroutine, including
// under the per-root registry's lock.
func (m *Manager) backgroundIndexingIdle() bool {
	return m.indexingPasses.Load() == 0 && !m.migrationInFlight.Load()
}

// WaitIndexingIdle blocks until the manager's background indexing work set
// is fully quiescent — no indexing pass in flight (Indexing() reads false)
// and no store-migration sweep running — or ctx is done. It is the
// lifecycle barrier for callers that must observe a QUIESCENT manager — a
// diagnostics snapshot compared against Manager.Indexing, or a test fixture
// waiting for the init's background work to settle before it removes the
// workspace tree (the sweep's git spawns run with their cwd inside the
// tree, so a Windows removal that races one hits a sharing violation) —
// instead of polling for the transition: whichever member finishes last
// wakes the wait through its channel, no retry loop or wall-clock deadline
// involved. A member that finishes between the check and the park closes
// the channel (or leaves the idle state set), so the wait cannot miss it.
func (m *Manager) WaitIndexingIdle(ctx context.Context) error {
	if m == nil {
		return nil
	}
	for {
		if m.backgroundIndexingIdle() {
			return nil
		}
		m.indexingIdleMu.Lock()
		// Re-check under the mutex the wakers take: a member that
		// finished between the check above and taking the lock already
		// drove the state idle (and would never close a channel this
		// waiter has not created yet).
		if m.backgroundIndexingIdle() {
			m.indexingIdleMu.Unlock()
			return nil
		}
		ch := m.indexingIdleCh
		if ch == nil {
			ch = make(chan struct{})
			m.indexingIdleCh = ch
		}
		m.indexingIdleMu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// installGitMonitor publishes gitMon unless the init context was cancelled
// between the last unlocked check and this publication (same check-to-publish
// atomicity as publishInitState). An uninstalled monitor is stopped before
// returning — NewGitMonitor already allocated its fsnotify watcher, which
// would otherwise leak.
func (m *Manager) installGitMonitor(ctx context.Context, projectID string, gitMon *GitMonitor) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		_ = gitMon.Stop()
		m.logger.Info("vector index init cancelled before git monitor publish", "project", projectID)
		return false
	}
	m.gitMonitor = gitMon
	return true
}

// NotifyFileChange triggers debounced incremental indexing for the active
// project's workspace (stored during SwitchProject); no-op with no indexer
// configured (No Project / CHAT mode) or an empty workspace path. While the
// incremental circuit breaker is tripped (incSuspended) the arm is refused:
// file-change notifications stop scheduling passes until a successful pass,
// an explicit Reindex, or a manager-lifecycle restart (SwitchProject — in
// the per-root registry the manager's creation) resets the breaker. A
// Git-panel focus switch is not a reset: ApplyFocus keeps live managers
// running, so the suspension survives it and is re-surfaced by the focus
// snapshot.
func (m *Manager) NotifyFileChange() {
	m.mu.RLock()
	idx := m.indexer
	ws := m.workspacePath
	svc := m.service
	m.mu.RUnlock()

	// The query-time .aiignore gate caches its resolver per root
	// (vectorindex/aiignore.go); a file change may have edited or added an
	// .aiignore, so the next search rebuilds the gate against the current
	// files. This runs before the breaker check below: the gate's freshness
	// is a search-correctness concern, independent of whether indexing is
	// suspended.
	if svc != nil {
		svc.InvalidateAIIgnore()
	}

	if idx == nil || ws == "" {
		return
	}

	m.debounceMu.Lock()
	if m.incSuspended {
		m.debounceMu.Unlock()
		return
	}
	if m.debounceTimer != nil {
		m.debounceTimer.Stop()
	}
	m.scheduleIncrementalLocked()
	m.debounceMu.Unlock()
}

// scheduleIncrementalLocked arms the debounce that runs one incremental pass;
// the fired callback (runIncrementalGuarded) re-reads the active indexer /
// workspace / context under m.mu, so a project switch between arming and
// firing is honored. The caller must hold m.debounceMu.
func (m *Manager) scheduleIncrementalLocked() {
	m.debounceTimer = m.armIncremental()
}

// armIncremental arms the debounce that runs one incremental pass after the
// delay returned by incrementalArmDelayLocked — the configured window while
// the failure streak is zero, else the failure backoff. The production timer
// seam (afterFunc) keeps in-process timing tests in control of dispatch
// independently of filesystem indexing. The caller must hold m.debounceMu
// (both current call sites do), because the delay reads the failure streak.
func (m *Manager) armIncremental() *time.Timer {
	delay := m.incrementalArmDelayLocked()
	if m.afterFunc != nil {
		return m.afterFunc(delay, m.runIncrementalGuarded)
	}
	return time.AfterFunc(delay, m.runIncrementalGuarded)
}

// incrementalArmDelayLocked returns the delay before the next debounce arm.
// With no failed pass pending it is the configured watcher debounce window
// (effectiveDebounce). After failures it is the exponential backoff for the
// consecutive-failure streak: incrementalFailureBackoffStart doubled per
// additional consecutive failure, capped at incrementalFailureBackoffMax —
// so a persistently failing embedder retries at human-scale intervals
// instead of burning CPU on every file change. Caller holds m.debounceMu.
func (m *Manager) incrementalArmDelayLocked() time.Duration {
	if m.incFailStreak <= 0 {
		return m.effectiveDebounce()
	}
	d := incrementalFailureBackoffStart
	for range m.incFailStreak - 1 {
		d *= 2
		if d >= incrementalFailureBackoffMax {
			return incrementalFailureBackoffMax
		}
	}
	return d
}

// effectiveDebounce returns the configured watcher debounce window, falling
// back to DefaultDebounce at arm time so zero-value Manager literals keep the
// historical 1s behaviour.
func (m *Manager) effectiveDebounce() time.Duration {
	if m.debounce > 0 {
		return m.debounce
	}
	return DefaultDebounce
}

// incrementalPassIsVerdict reports whether one finished debounce-armed
// incremental pass is a verdict — evidence the embedder/runtime pipeline is
// failing — versus a lifecycle abort. A ctx-cancelled pass (superseded by a
// project switch or shutdown) and a pass displaced mid-window by a concurrent
// branch switch, No Project reset or close (ErrWorkingStoreDisplaced) are the
// displacer's lifecycle events, never evidence; only live-context errors feed
// the incremental-failure backoff and circuit breaker.
func incrementalPassIsVerdict(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	return !errors.Is(err, ErrWorkingStoreDisplaced)
}

// runIncrementalGuarded runs a single incremental pass unless one is already
// in flight (then it re-arms the debounce to coalesce trailing changes). On
// every fire it re-reads the active indexer, workspace, and index context
// under m.mu, so the pass is safe across SwitchProject/Reindex/CancelIndexing:
// cancelling the context aborts an in-flight pass instead of applying an old
// project's diff to a fresh collection, and a re-armed pass targets the
// current project. It does NOT serialize passes by itself — the service's
// pass lease does (ADR-125: a pass holds the lease for its duration and takes
// the service write lock only in short identity-checked windows, so a queued
// watcher pass waits for the lease, not for the lock); the guard's value is
// coalescing plus cancellation safety.
//
// The pass outcome drives the incremental-failure backoff/circuit breaker
// (specs/decisions/124-vector-incremental-failure-backoff.md): a failed pass
// backs subsequent arms off exponentially and, at the breaker threshold,
// suspends file-change arming with an honest suspended status; a success
// resets the streak; a cancelled pass is never a verdict and counts as
// neither.
func (m *Manager) runIncrementalGuarded() {
	m.debounceMu.Lock()
	suspended := m.incSuspended
	m.debounceMu.Unlock()
	if suspended {
		// A timer armed before the breaker tripped (or a fire racing the
		// trip): no pass may start while suspended. Arming is refused at the
		// source (NotifyFileChange), so this is a single late fire, not a
		// retry loop.
		m.logger.Info("incremental indexing skipped: suspended after repeated failures")
		return
	}
	if m.indexing.Load() {
		// A pass is in flight: re-arm instead of a redundant trailing pass.
		// The delay is read before the in-flight pass's verdict lands, so a
		// failing pass can leave this one arm at its pre-failure (shorter)
		// delay — at most one extra pass fires early; the next notification
		// (and every arm after it) reads the fresh streak, and the breaker's
		// trip is per-pass, so it is never weakened by this window.
		m.debounceMu.Lock()
		m.debounceTimer = m.armIncremental()
		m.debounceMu.Unlock()
		return
	}
	m.mu.Lock()
	idx := m.indexer
	ws := m.workspacePath
	ctx := m.indexCtx
	m.mu.Unlock()
	// No active project (e.g. switched to No Project / CHAT mode): nothing to
	// index. A nil indexCtx only happens before the first SwitchProject; fall
	// back to a non-cancellable context in that edge case.
	if idx == nil || ws == "" {
		return
	}
	// A failed branch open left no collection: the pass would only re-publish
	// the "unavailable" state the failed open already announced — skip the
	// doomed pass; the next successful SwitchBranch reinstates and resumes
	// (specs/domains/workspace.md, failed-open handling).
	if m.service.GetCollection() == nil {
		m.logger.Info("incremental indexing skipped: no collection (index unavailable)")
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.indexing.Store(true)
	// The debounce-fired pass IS background indexing work: register it
	// (refusal-guarded) so Shutdown's bounded drain covers it — a pass can
	// fire just before the user quits, and a timer re-armed before being
	// stopped can fire late into shutdown.
	if !m.addIndexingWork() {
		m.indexing.Store(false)
		m.logger.Info("incremental indexing skipped: manager shutting down")
		return
	}
	// The pass is in flight from here until the Done below (Indexing,
	// ADR-164): the per-root LRU must not evict this manager mid-pass while
	// an idle one can go.
	m.beginIndexingPass()
	if idxErr := idx.IndexIncremental(ctx, ws); idxErr != nil {
		if !incrementalPassIsVerdict(ctx, idxErr) {
			// Superseded or displaced: a project switch or shutdown cancelled
			// this pass, or a concurrent branch switch, No Project reset or
			// close displaced the working store mid-pass (ADR-125's staged
			// write windows). Neither is a verdict about the embedder or the
			// store — both count toward neither the backoff nor the breaker,
			// mirroring the Reindex repair's own superseded-pass silence; the
			// displacer's reconciliation pass (or the next file change)
			// re-drives the diff.
			m.logger.Info("incremental indexing aborted without a verdict (cancelled or displaced)", "error", idxErr)
		} else {
			m.logger.Warn("incremental indexing failed", "error", idxErr)
			m.recordIncrementalPassFailure(ctx, idxErr)
		}
	} else {
		m.recordIncrementalPassSuccess()
	}
	m.indexing.Store(false)
	m.endIndexingPass()
	m.indexingWG.Done()
}

// recordIncrementalPassFailure records one failed debounce-armed incremental
// pass: the streak grows, the next arm backs off exponentially, and at
// incrementalFailureBreakerThreshold the breaker trips — file-change arming
// suspends and the status reports the suspension honestly with the separate
// IndexErrorKindSuspended kind. The suspend is deliberately NOT routed
// through notifyInitFailure: it is a pipeline verdict about the embedder /
// runtime, not a store verdict — it must not invoke the repair ladder's
// failure callback (ADR-120 stays untouched) and it quarantines nothing.
//
// The trip is also pushed through the project's OnProgress callback so the
// focused root's vector_index:status stream carries it live: the failing
// pass itself has just emitted its terminal "ready" report (a live
// collection keeps search answering — indexer.go's ready-vs-unavailable
// by-collection-presence rule), and nothing runs after a suspension to
// supersede it, so the stored status write alone would leave that
// misleading event as the UI's freshest news until the next pull. The push
// carries the last-known progress values and obeys the repair path's
// superseded-pass silence (ctx is the pass's own index context; a lifecycle
// that replaced it owns the status now).
func (m *Manager) recordIncrementalPassFailure(ctx context.Context, lastErr error) {
	m.debounceMu.Lock()
	m.incFailStreak++
	streak := m.incFailStreak
	trip := streak >= incrementalFailureBreakerThreshold && !m.incSuspended
	if trip {
		m.incSuspended = true
	}
	m.debounceMu.Unlock()
	if !trip {
		return
	}
	reason := fmt.Sprintf(
		"automatic incremental indexing suspended after %d consecutive failed passes (embedder/runtime failures); the last failure: %s — a successful pass, Reindex, or toggling vector indexing off and on resumes it",
		streak, lastErr)
	var files, total int
	var file string
	m.statusMu.Lock()
	m.currentState = IndexStateUnavailable
	m.currentPhase = ""
	m.lastError = reason
	m.lastErrorKind = IndexErrorKindSuspended
	files, total, file = m.filesIndexed, m.totalFiles, m.currentFile
	m.statusMu.Unlock()
	m.logger.Warn("incremental indexing suspended: circuit breaker tripped",
		"consecutive_failures", streak, "last_error", lastErr)
	// Push the verdict through the project's status stream (nil-safe: bare
	// test managers and roots without callbacks just keep the pull path).
	// The currency check mirrors notifyRepairFailure's: m.indexCtx is
	// re-read under m.mu, and a mismatch means this pass was superseded —
	// the newer lifecycle owns the status from its own reports.
	m.mu.RLock()
	cbs := m.projectCallbacks
	current := m.indexCtx == ctx
	m.mu.RUnlock()
	if !current || cbs.OnProgress == nil {
		return
	}
	cbs.OnProgress("", IndexStateUnavailable, files, total, file)
}

// recordIncrementalPassSuccess records one successful debounce-armed pass
// (also fired for a successful branch-switch pass): the backoff streak and
// the breaker reset, so the next arm returns to the plain debounce window.
// A tripped suspend status is cleared here too — the pass's own ready report
// usually already replaced it, but clearing under statusMu keeps the status
// pair from outliving the failure it described in every interleaving.
func (m *Manager) recordIncrementalPassSuccess() {
	m.debounceMu.Lock()
	recovered := m.incFailStreak > 0
	wasSuspended := m.incSuspended
	m.incFailStreak = 0
	m.incSuspended = false
	m.debounceMu.Unlock()
	if wasSuspended {
		m.statusMu.Lock()
		if m.lastErrorKind == IndexErrorKindSuspended {
			m.clearIndexErrorLocked()
		}
		m.statusMu.Unlock()
		m.logger.Info("incremental indexing resumed: a pass succeeded after suspension")
	} else if recovered {
		m.logger.Info("incremental indexing healthy again: the failure backoff reset")
	}
}

// resetIncrementalFailureState is the explicit escape hatch behind the two
// reset call sites of the incremental backoff/circuit breaker: a manual
// Reindex and a manager-lifecycle restart (SwitchProject — the per-root
// registry's only call is the manager's creation) re-arm file-change
// indexing immediately instead of leaving the breaker's silence standing.
// The vector_index.enabled toggle resets structurally — Disable tears the
// manager down and an enable builds a fresh one, so a new manager always
// starts with a clean streak. The suspend status pair is dropped when it was
// this breaker's own; the pass this reset precedes owns the status from its
// first progress report onward.
func (m *Manager) resetIncrementalFailureState() {
	m.debounceMu.Lock()
	suspended := m.incSuspended
	m.incFailStreak = 0
	m.incSuspended = false
	m.debounceMu.Unlock()
	if suspended {
		m.statusMu.Lock()
		if m.lastErrorKind == IndexErrorKindSuspended {
			m.clearIndexErrorLocked()
		}
		m.statusMu.Unlock()
		m.logger.Info("incremental indexing breaker reset by an explicit reindex/project switch")
	}
}

// CancelIndexing cancels any in-flight indexing operation and stops pending debounces.
func (m *Manager) CancelIndexing() {
	m.mu.Lock()
	if m.indexCancel != nil {
		m.indexCancel()
		m.indexCancel = nil
		m.indexCtx = nil
	}
	m.mu.Unlock()

	m.stopDebounce()
}

// stopDebounce stops any pending debounced incremental indexing.
func (m *Manager) stopDebounce() {
	m.debounceMu.Lock()
	if m.debounceTimer != nil {
		m.debounceTimer.Stop()
		m.debounceTimer = nil
	}
	m.debounceMu.Unlock()
}

// wrapProgress returns a ProgressCallback that updates the Manager's
// internal status and then calls the user-provided callback (if not nil).
// Every progress callback is also the pass's liveness proof: a recorded
// stall window is cleared here, so "stalled" is visible only while the
// silence lasts.
func (m *Manager) wrapProgress(userFn ProgressCallback) ProgressCallback {
	return func(phase IndexPhase, state IndexState, filesIndexed, totalFiles int, currentFile string) {
		// A tripped breaker holds the failure pair hostage (ADR-124): a pass
		// that FAILED with a live collection still reports the terminal
		// "ready" (indexer.go's ready-vs-unavailable contract — search keeps
		// answering), so an ungated clear here would erase the suspended
		// verdict while incSuspended keeps refusing file-change arms — the
		// "silently stuck ready" surface ADR-124 exists to prevent. The
		// reachable producer is a failing branch-switch pass (debounce arms
		// are refused while suspended; a failed Reindex repair re-records its
		// own verdict right after). The pair is dropped by the breaker's own
		// reset paths (a successful pass, Reindex, a lifecycle restart), and
		// only those. Read BEFORE statusMu: sequential acquisition, never
		// nested — the breaker fields participate in no lock nesting.
		suspended := false
		if state == IndexStateReady {
			m.debounceMu.Lock()
			suspended = m.incSuspended
			m.debounceMu.Unlock()
		}
		m.statusMu.Lock()
		m.currentPhase = phase
		m.currentState = state
		m.filesIndexed = filesIndexed
		m.totalFiles = totalFiles
		m.currentFile = currentFile
		m.stall = StallSnapshot{}
		m.stallSince = time.Time{}
		switch {
		case state == IndexStateReady && !suspended:
			// The index answers again: the failure it recovered from is no
			// longer the explanation for anything.
			m.clearIndexErrorLocked()
		case state == IndexStateUnavailable && m.lastError == "":
			// A pass-level report carries a state and no error, so without
			// this the status would say "unavailable" and nothing else. The
			// real cause is in the session log; the surface names it honestly
			// instead of inventing a taxonomy.
			m.lastError = unavailableWithoutCauseReason
			m.lastErrorKind = IndexErrorKindUnknown
		}
		m.statusMu.Unlock()

		if userFn != nil {
			userFn(phase, state, filesIndexed, totalFiles, currentFile)
		}
	}
}

// notifyInitFailure surfaces an async terminal failure (an initProject
// init-fatal path, or a failed Reindex repair pass) to the caller
// (OnFailure) and records the terminal "unavailable" state so GetIndexStatus
// reflects that vector search is disabled for the active project, not a
// stale prior state. Init callers flip readiness to true afterwards so
// WaitReady unblocks; repair callers do not (readiness was never dropped).
func (m *Manager) notifyInitFailure(cbs ProjectCallbacks, err error) {
	m.statusMu.Lock()
	m.currentState = IndexStateUnavailable
	m.currentPhase = ""
	// Record WHY: a terminal "unavailable" without a cause is exactly the
	// "the index just broke" surface this pairing removes. The kind rides the
	// store taxonomy, so a repairable corpus defect is distinguishable from a
	// transient OS fault without parsing the message.
	m.lastError = InitFailureReason(err)
	m.lastErrorKind = ClassifyInitError(err)
	if m.lastErrorKind == "" {
		m.lastErrorKind = IndexErrorKindUnknown
	}
	m.statusMu.Unlock()
	if cbs.OnFailure != nil {
		cbs.OnFailure(err)
	}
}

// clearIndexErrorLocked drops a recorded failure reason. Caller holds
// statusMu. Called wherever the index proves healthy again — a fresh init
// attempt, a successful attach, a ready report — so a stale reason never
// outlives the failure it described.
func (m *Manager) clearIndexErrorLocked() {
	m.lastError = ""
	m.lastErrorKind = ""
}

// clearIndexError drops the recorded failure reason under statusMu.
func (m *Manager) clearIndexError() {
	m.statusMu.Lock()
	m.clearIndexErrorLocked()
	m.statusMu.Unlock()
}

// setStatus updates the Manager's internal index status from a map.
// Used for initial/reset values. A reset also drops a recorded stall: the
// status being reset belongs to a fresh attempt, and a stale "stalled"
// evidence line must never outlive the pass it described.
func (m *Manager) setStatus(vals map[string]any) {
	m.statusMu.Lock()
	defer m.statusMu.Unlock()

	m.stall = StallSnapshot{}
	m.stallSince = time.Time{}
	if s, ok := vals["state"].(IndexState); ok {
		m.currentState = s
		// A fresh attempt (loading) or a ready report supersedes any reason
		// recorded by an earlier terminal failure: the status now describes
		// the new attempt, not the failure it replaced.
		if s == IndexStateLoading || s == IndexStateReady {
			m.clearIndexErrorLocked()
		}
	}
	if p, ok := vals["phase"].(IndexPhase); ok {
		m.currentPhase = p
	}
	if n, ok := vals["filesIndexed"].(int); ok {
		m.filesIndexed = n
	}
	if n, ok := vals["totalFiles"].(int); ok {
		m.totalFiles = n
	}
	if f, ok := vals["currentFile"].(string); ok {
		m.currentFile = f
	}
	if b, ok := vals["branch"].(string); ok {
		m.branch = b
	}
}

// IndexStatus is a snapshot of the current indexing status.
type IndexStatus struct {
	State        IndexState
	Phase        IndexPhase
	FilesIndexed int
	TotalFiles   int
	CurrentFile  string
	Branch       string
	// LastError is the human-readable cause of a non-ready status — the
	// terminal init failure that made the index unavailable, or the reason
	// a pass reported unavailable. Empty while the index is healthy.
	LastError string
	// ErrorKind classifies LastError (see IndexErrorKind) so a caller can
	// decide whether a repair is meaningful without parsing the message.
	ErrorKind IndexErrorKind
	// Stall is the pass-liveness sub-status (zero value = live pass or no
	// pass): a running indexing pass whose watchdog fired — no progress for
	// the 5-minute stall threshold. It is diagnostic evidence, never a
	// state: State keeps reporting what the pass reports, and any progress
	// event clears the stall. SilentFor is computed live, so repeated reads
	// show the silence growing until the window resolves.
	Stall StallSnapshot
}

// IndexErrorKind classifies WHY an index status is not ready, using the same
// taxonomy the store's repair path uses (Repairable / Transient in corpus.go):
// a proven store defect is REPAIRABLE, an OS-level fault is TRANSIENT, and
// anything else is FATAL — so a status surface can tell the user whether the
// repair action is the remedy, a retry is, or neither.
type IndexErrorKind string

const (
	// IndexErrorKindRepairable is a PROVEN store defect (Repairable true):
	// rebuilding the corpus (or its leg) heals it, so the repair action is
	// meaningful.
	IndexErrorKindRepairable IndexErrorKind = "repairable"
	// IndexErrorKindTransient is an OS-level transient fault (Transient
	// true): nothing is proven about the store — retry later.
	IndexErrorKindTransient IndexErrorKind = "transient"
	// IndexErrorKindFatal is any other settled failure (git branch detection,
	// an internal wiring failure, a dead embedder): neither a retry nor a
	// rebuild is promised.
	IndexErrorKindFatal IndexErrorKind = "fatal"
	// IndexErrorKindUnknown is the defensive classification for a status that
	// turned unavailable WITHOUT an error of its own (a pass-level report
	// carries only a state, never the failure): the reason says so instead of
	// leaving the surface bare.
	IndexErrorKindUnknown IndexErrorKind = "unknown"
	// IndexErrorKindSuspended classifies the incremental-failure circuit
	// breaker (specs/decisions/124-vector-incremental-failure-backoff.md):
	// debounce-armed passes failed repeatedly (an embedder/runtime fault), so
	// automatic file-change indexing suspended itself instead of retrying
	// forever. It is deliberately NOT the store taxonomy's verdict — no
	// quarantine runs and the repair ladder (ADR-120) is untouched — and it
	// is cleared by the breaker's reset paths (a successful pass, Reindex, a
	// project switch, the vector_index.enabled toggle's manager rebuild).
	IndexErrorKindSuspended IndexErrorKind = "suspended"
)

// ClassifyInitError maps an init/pass failure onto IndexErrorKind through the
// store's own taxonomy: Repairable first (a proven defect outranks a fault
// that merely interrupted it), then Transient, else Fatal. A nil error
// carries no kind.
func ClassifyInitError(err error) IndexErrorKind {
	if err == nil {
		return ""
	}
	if Repairable(err) {
		return IndexErrorKindRepairable
	}
	if Transient(err) {
		return IndexErrorKindTransient
	}
	return IndexErrorKindFatal
}

// InitFailureReason renders the non-empty human-readable cause of a terminal
// init failure. A nil error (a bug in the caller) still yields a reason: the
// "unavailable always says why" invariant is structural, not a convention.
func InitFailureReason(err error) string {
	if err == nil {
		return "vector index initialization failed without a reported cause; see the session log"
	}
	return err.Error()
}

// unavailableWithoutCauseReason names a status transition into "unavailable"
// that carried no error at all (indexer pass reports carry a state only).
const unavailableWithoutCauseReason = "the indexing pass reported the index unavailable without a cause; see the session log"

// GetIndexStatus returns the current indexing status for the frontend.
func (m *Manager) GetIndexStatus() IndexStatus {
	m.statusMu.RLock()
	defer m.statusMu.RUnlock()
	stall := StallSnapshot{}
	if m.stall.Stalled {
		stall = m.stall
		// The silence is still ongoing — recompute so repeated reads show
		// it growing instead of freezing at the fire-time value.
		stall.SilentFor = time.Since(m.stallSince)
	}
	return IndexStatus{
		State:        m.currentState,
		Phase:        m.currentPhase,
		FilesIndexed: m.filesIndexed,
		TotalFiles:   m.totalFiles,
		CurrentFile:  m.currentFile,
		Branch:       m.branch,
		LastError:    m.lastError,
		ErrorKind:    m.lastErrorKind,
		Stall:        stall,
	}
}

// recordStall applies one pass-watchdog stall transition (the
// IndexerConfig.OnStallChange consumer): a fired watchdog records its
// evidence into the status, a resolve clears it. The watchdog serializes its
// own open/close pair under its lock, and a watchdog may only clear a stall
// it opened itself (the Watch identity) — two overlapping passes on one
// indexer cannot let one watchdog's resolve erase the other's live stall.
// A resolved transition also reaches the OnStallChange status callback, so
// the event stream mirrors the poll path; callbacks run outside every
// manager lock.
func (m *Manager) recordStall(snap StallSnapshot) {
	m.mu.RLock()
	cbs := m.projectCallbacks
	m.mu.RUnlock()

	m.statusMu.Lock()
	if !snap.Stalled && m.stall.Stalled && m.stall.Watch != snap.Watch {
		m.statusMu.Unlock()
		return
	}
	m.stall = snap
	if snap.Stalled {
		m.stallSince = time.Now().Add(-snap.SilentFor)
	} else {
		m.stallSince = time.Time{}
	}
	m.statusMu.Unlock()

	if cbs.OnStallChange != nil {
		cbs.OnStallChange(snap)
	}
}

// SearchWaitTimeout returns the configured readiness-wait bound raw: 0 is the
// explicit "fail fast" sentinel, so callers must special-case it rather than
// pass it to context.WithTimeout.
func (m *Manager) SearchWaitTimeout() time.Duration {
	return m.searchWaitTimeout
}

// NotReadyMessage renders an actionable message from an index-status snapshot
// for callers whose bounded readiness wait expired — current state, progress,
// current file — so the model can retry semantic_search later or fall back
// to ripgrep/glob.
func NotReadyMessage(st IndexStatus) string {
	state := string(st.State)
	if state == "" {
		state = "initializing"
	}
	var sb strings.Builder
	sb.WriteString("index not yet ready (")
	sb.WriteString(state)
	if st.TotalFiles > 0 {
		pct := st.FilesIndexed * 100 / st.TotalFiles
		sb.WriteString(", ")
		sb.WriteString(strconv.Itoa(pct))
		sb.WriteString("%")
	}
	if st.CurrentFile != "" {
		sb.WriteString(", file ")
		sb.WriteString(st.CurrentFile)
	}
	sb.WriteString("); retry semantic_search later or use ripgrep/glob")
	return sb.String()
}

// NotReadyError returns an error carrying the actionable not-ready message
// from the current index status, for search call sites whose bounded wait
// expired — the caller learns how far indexing got, not a bare deadline error.
func (m *Manager) NotReadyError() error {
	return errors.New(NotReadyMessage(m.GetIndexStatus()))
}

// freeOSMemoryAfterFullIndex returns the transient allocations of a completed
// FULL pass to the OS via the service's immutable instance-local freeOSMemory
// dependency (runtime/debug.FreeOSMemory; tests inject it per service).
// Incremental passes deliberately do NOT call it: no spike to return, and a
// forced GC per debounce flush would burn CPU. Never under s.mu or m.mu —
// FreeOSMemory blocks for a full GC cycle.
func (m *Manager) freeOSMemoryAfterFullIndex() {
	m.service.freeOSMemory()
}

// handleBranchSwitch reacts to a branch change reported by the git monitor
// and returns the transient allocation spike of a completed FULL pass to the
// OS. The scavenge is gated on the switch actually running a full pass,
// matching the sibling call sites: the common switch (already-indexed target,
// or the same-branch no-op) allocates almost nothing, and an unconditional
// stop-the-world GC per branch hop would freeze the whole app (in-flight LLM
// streaming included) for no memory win.
func (m *Manager) handleBranchSwitch(ctx context.Context, indexer *Indexer, workspacePath, newBranch string) {
	// A stale monitor callback — a HEAD change debounced across a project
	// switch or shutdown — must not mutate the new project's index or touch
	// a closed service: ctx is the originating project's index context,
	// cancelled by the next SwitchProject/Shutdown.
	if err := ctx.Err(); err != nil {
		m.logger.Info("branch switch dropped: index context no longer live",
			"branch", newBranch, "cause", context.Cause(ctx))
		return
	}
	// Join the indexing work set (refused once Shutdown sealed it) so the
	// switch is covered by Shutdown's bounded drain.
	if !m.addIndexingWork() {
		m.logger.Info("branch switch dropped: manager shutting down", "branch", newBranch)
		return
	}
	defer m.indexingWG.Done()
	// In flight until the switch's pass returns (Indexing, ADR-164).
	m.beginIndexingPass()
	defer m.endIndexingPass()

	fullPass, bsErr := indexer.HandleBranchSwitch(ctx, workspacePath, newBranch)
	if bsErr != nil {
		m.logger.Warn("branch switch indexing failed", "error", bsErr)
		return
	}
	if fullPass {
		m.freeOSMemoryAfterFullIndex()
	}
	// A successful branch-switch pass resets the incremental-failure
	// backoff/breaker like any other successful pass ("success of any pass"
	// is a reset path — ADR-124 D4). The reset is accepted on the switch's
	// own terms, not as embedder proof: the (false, nil) return always ran
	// IndexIncremental, but that pass can be a work no-op (zero inference),
	// so a branch hop to an unchanged target may clear the breaker without
	// the embedder having served a call — the next failing passes simply
	// re-accrue the streak under the backoff. Its failures stay the branch
	// switch's own logged outcome — they do not feed the breaker's streak.
	m.recordIncrementalPassSuccess()
}

// errLegacyRepairNoop is the terminal cause recorded when the reindex repair
// is requested in legacy (corpus-disabled) mode: there is no shared corpus to
// rebuild, so the repair action genuinely cannot help — the open is retried
// by a branch switch or a project reopen. Fatal by the store taxonomy (a
// rebuild promises nothing here), with the remedy named in the reason.
var errLegacyRepairNoop = errors.New("legacy mode has no corpus to rebuild; switch branches or reopen the project to retry the open")

// errRepairNoCollection is the terminal cause recorded when a snapshot-view
// repair reported success yet left the service without a collection — a
// contract breach between the attach and the service binding, not a store
// defect a rebuild is proven to heal.
var errRepairNoCollection = errors.New("the snapshot view repair finished without a collection; see the session log")

// Reindex reconciles the active project's index against the workspace
// (only changed/new/deleted files; empty collection → full build). The
// workspace path is the one stored during SwitchProject and is read together
// with the indexer, so a pass always targets the project the indexer belongs
// to. Errors when no indexer is configured yet.
func (m *Manager) Reindex(ctx context.Context) error {
	return m.reindex(ctx, "", "")
}

func (m *Manager) reindex(ctx context.Context, repairStorage, repairWorkspace string) error {
	m.mu.Lock()
	idx, workspacePath := m.indexer, m.workspacePath
	if idx == nil || workspacePath == "" {
		m.mu.Unlock()
		return errors.New("no active workspace indexer; open a project first")
	}
	if repairStorage != "" && (m.storageRoot != repairStorage || workspacePath != repairWorkspace) {
		m.mu.Unlock()
		return errors.New("vector search repair was superseded")
	}
	if m.indexCancel != nil {
		m.indexCancel()
	}
	indexCtx, indexCancel := context.WithCancel(ctx)
	m.indexCancel = indexCancel
	m.indexCtx = indexCtx
	m.mu.Unlock()

	m.stopDebounce()
	m.resetIncrementalFailureState()

	// Refusal-guarded against a concurrent Shutdown's Wait (fatal WaitGroup
	// misuse); refusal means the manager is closing and no pass may start.
	if !m.addIndexingWork() {
		indexCancel()
		return errors.New("vector index manager is shutting down; reindex refused")
	}
	// The repair pass counts as indexing work from the launch until its
	// goroutine returns (Indexing, ADR-164) — the count is registered before
	// the goroutine can run, so there is no idle window in between.
	m.beginIndexingPass()
	go func() {
		defer m.indexingWG.Done()
		defer m.endIndexingPass()
		// notifyRepairFailure publishes the terminal outcome of a FAILED
		// repair exactly like initProject's init-fatal paths: by the time a
		// repair fails, its own progress callbacks have already reported a
		// busy window (preparing / migration-rebuild / loading), and without
		// a terminal status the UI would spin on that state forever with the
		// reindex action disabled — the dead end this ladder exists to
		// remove. Superseded passes (a newer reindex, a project switch or a
		// shutdown cancelled this one) stay silent: the newer pass owns the
		// status now, and a cancelled operation is never a verdict.
		//
		// The currency check reads m.indexCtx under m.mu but the status is
		// written under statusMu inside notifyInitFailure, so a newer pass
		// CAN install its context in that gap and briefly have this pass's
		// terminal unavailable land after the newer pass's first busy
		// report. The blip is bounded and self-healing: the newer pass's
		// next progress event overwrites it, and the worst case is the
		// action flashing enabled mid-repair (a duplicate click merely
		// restarts the cancel-and-restart pass). Re-checking currency
		// inside the status write would couple m.mu with the callback
		// emission for no observable gain.
		notifyRepairFailure := func(err error) {
			if context.Cause(indexCtx) != nil {
				return
			}
			m.mu.RLock()
			cbs := m.projectCallbacks
			current := m.indexCtx == indexCtx
			m.mu.RUnlock()
			if !current {
				m.logger.Info("vector index repair outcome dropped: pass superseded", "error", err)
				return
			}
			m.notifyInitFailure(cbs, err)
		}
		if indexCtx.Err() != nil {
			return
		}
		col := m.service.GetCollection()
		if col == nil || (m.service.CorpusEnabled() && !m.service.CorpusAttached()) {
			// Nothing to reconcile into: a failed open/attach left the
			// service without a collection. Treating that as a successful
			// no-op is the dead end the UI cannot escape (the index reads
			// "unavailable" and the reindex action used to be disabled), so
			// drive a REPAIR instead — re-attach the snapshot view. The
			// corpus publication predicate treats a corpus that cannot be
			// opened (an absent lexical leg, a foreign era, a torn §3
			// publication) as unpublished, so EnsureCorpus resets exactly
			// that store's legs and rebuilds the corpus from source,
			// cache-spared; a healthy corpus re-attaches by a bounded
			// reconciliation. Legacy (corpus-disabled) mode has no shared
			// store to rebuild — its branch collection IS the open, retried
			// by the next SwitchBranch — so only that mode stays a no-op.
			if !m.service.CorpusEnabled() {
				m.logger.Info("reindex skipped: no collection (legacy mode has no corpus to rebuild)")
				notifyRepairFailure(errLegacyRepairNoop)
				return
			}
			branch, brErr := CurrentBranch(indexCtx, workspacePath)
			if brErr != nil {
				m.logger.Warn("vector index repair skipped: branch detection failed", "error", brErr)
				notifyRepairFailure(fmt.Errorf("detecting the branch for the repair: %w", brErr))
				return
			}
			m.logger.Info("vector index repair: incomplete view, re-attaching the snapshot view",
				"root", workspacePath, "branch", branch)
			if attachErr := idx.AttachSnapshot(indexCtx, workspacePath, branch); attachErr != nil {
				if context.Cause(indexCtx) != nil {
					m.logger.Info("vector index repair cancelled")
				} else {
					m.logger.Warn("vector index repair failed", "error", attachErr)
					notifyRepairFailure(attachErr)
				}
				return
			}
			col = m.service.GetCollection()
			if col == nil {
				m.logger.Warn("vector index repair finished without a collection")
				notifyRepairFailure(errRepairNoCollection)
				return
			}
		}
		var idxErr error
		// View-model services always reconcile incrementally (the corpus
		// carries the bulk; an empty overlay is the normal first-attach
		// state, filled by adoption, not by a full pass).
		if col.Count() == 0 && !m.service.CorpusEnabled() {
			m.logger.Info("empty collection, running full index")
			idxErr = idx.IndexFull(indexCtx, workspacePath)
			// Same rationale and success gate as the initProject pass.
			if idxErr == nil {
				m.freeOSMemoryAfterFullIndex()
			}
		} else {
			m.logger.Info("existing collection found, running incremental index")
			idxErr = idx.IndexIncremental(indexCtx, workspacePath)
		}
		if idxErr != nil {
			if context.Cause(indexCtx) != nil {
				m.logger.Info("vector indexing cancelled")
			} else {
				m.logger.Warn("vector indexing failed", "error", idxErr)
			}
		}
	}()

	return nil
}

// Shutdown performs orderly cleanup: cancel indexing and async init, stop the
// monitor, close the service, close the embedder via CloseFn. Both goroutine
// groups are waited for with a bounded grace (shutdownIndexGracePeriod); a
// goroutine stuck in non-interruptible work (chromem gob-decode, os.ReadFile,
// synchronous ONNX inference) holds a lock Close needs, so on timeout the
// blocking Close()/closeFn() are skipped — one WARN records the evidence
// (capped goroutine dump + the skipped closes) and the zombie closer performs
// the skipped close once the stuck goroutine eventually returns. Shutdown
// itself always returns within the grace.
// See specs/domains/workspace.md (bounded shutdown drain).
func (m *Manager) Shutdown() {
	// Cancel the async init first so it cannot touch a closed service;
	// initProject aborts after its current (non-interruptible) step.
	m.mu.Lock()
	if m.initCancel != nil {
		m.initCancel()
		m.initCancel = nil
	}
	if m.indexCancel != nil {
		m.indexCancel()
		m.indexCancel = nil
	}
	m.cancelStoreMigrationLocked()
	if m.gitMonitor != nil {
		if err := m.gitMonitor.Stop(); err != nil {
			m.logger.Error("failed to stop git monitor", "error", err)
		}
		m.gitMonitor = nil
	}
	m.mu.Unlock()

	m.stopDebounce()

	// Seal the indexing work registry BEFORE any Wait: a positive Add
	// concurrent with Wait is fatal, so every late registration (a Reindex
	// RPC, a debounce-fired pass, a mid-shutdown branch switch) is refused
	// from here on. The initProject pass's own Add needs no guard: the init
	// goroutine is joined via initWG first, so its Add happens-before this.
	m.sealIndexingWork()

	grace := m.initDrainGrace()

	// The init goroutine must exit first: initProject launches the background
	// indexing goroutine, so Shutdown must know whether indexing even started.
	// Its heavy step (the branch-scoped gob-decode, ADR-064) is not
	// ctx-interruptible; an unbounded Wait would hang app shutdown.
	initClean := m.waitBounded(&m.initWG, grace, "init")

	// Only wait for indexing if init exited cleanly — otherwise indexing may
	// never have been launched, and a stuck init goroutine already holds the
	// service write lock that Close() needs.
	indexClean := initClean && m.waitBounded(&m.indexingWG, grace, "indexing")

	// Close only when both groups drained cleanly — a stuck goroutine may
	// still hold the locks Close()/closeFn() need. On a grace expiry the
	// manager is already sealed, so nothing new can register behind the
	// zombie closer that inherits the skipped close.
	if indexClean {
		m.closeResources()
		return
	}

	skipped := make([]string, 0, 2)
	if m.service != nil {
		skipped = append(skipped, "service.Close")
	}
	if m.closeFn != nil {
		skipped = append(skipped, "closeFn")
	}
	dump, truncated := goroutineDump()
	m.logger.Warn("vector shutdown grace expired; clean close skipped and deferred to the zombie closer",
		"grace", grace,
		"skipped_close", skipped,
		"dump_truncated", truncated,
		"stacks", dump)
	m.spawnZombieCloser()
}

// closeResources performs the blocking clean close — the service's store
// handles first, then the embedder via closeFn. The clean Shutdown path and
// the zombie closer share this one helper so the two can never drift.
func (m *Manager) closeResources() {
	if m.service != nil {
		if err := m.service.Close(); err != nil {
			m.logger.Error("failed to close vector service", "error", err)
		}
	}
	if m.closeFn != nil {
		if err := m.closeFn(); err != nil {
			m.logger.Error("failed to close embedder", "error", err)
		}
	}
}

// spawnZombieCloser launches the grace-expiry reaper: a goroutine that waits
// for the stuck init/indexing goroutines to return, then performs the clean
// close Shutdown skipped, so the handles are released even when the shutdown
// was an eviction or a Disable rather than a process exit. Add-safety: the
// manager is sealed, and initProject's internal indexing Add is ordered
// before the indexing Wait by this goroutine's own initWG.Wait. Reopening
// while the zombie lives is legal — a fresh manager opens the persisted
// storage from disk.
func (m *Manager) spawnZombieCloser() {
	if m.service == nil && m.closeFn == nil {
		return
	}
	go func() {
		m.initWG.Wait()
		m.indexingWG.Wait()
		m.logger.Info("zombie closer: hung goroutine returned; performing the clean close Shutdown skipped")
		m.closeResources()
	}()
}

// initDrainGrace resolves the drain grace: the test-overridable
// shutdownGrace when set, else shutdownIndexGracePeriod. SwitchProject never
// drains initWG, so a stuck init cannot hang a project switch either way.
func (m *Manager) initDrainGrace() time.Duration {
	if m.shutdownGrace != 0 {
		return m.shutdownGrace
	}
	return shutdownIndexGracePeriod
}

// addIndexingWork registers one background indexing goroutine for a late
// launcher (Reindex, a debounce-fired pass, a git-monitor branch switch). A
// false return means Shutdown already sealed the manager and the caller must
// NOT launch — that is what keeps every Add strictly ordered against
// Shutdown's Wait instead of racing it (a fatal sync.WaitGroup misuse).
func (m *Manager) addIndexingWork() bool {
	m.wgMu.Lock()
	defer m.wgMu.Unlock()
	if m.wgClosed {
		return false
	}
	m.indexingWG.Add(1)
	return true
}

// addInitWork registers SwitchProject's async init goroutine under the same
// seal as addIndexingWork: a late init must never Add to initWG while
// Shutdown's drain (or the zombie closer waiting behind it) Wait()s on it.
// A false return seals the switch — the caller reports ErrManagerShutdown.
func (m *Manager) addInitWork() bool {
	m.wgMu.Lock()
	defer m.wgMu.Unlock()
	if m.wgClosed {
		return false
	}
	m.initWG.Add(1)
	return true
}

// isSealed reports whether Shutdown has sealed the manager.
func (m *Manager) isSealed() bool {
	m.wgMu.Lock()
	defer m.wgMu.Unlock()
	return m.wgClosed
}

// kickStoreMigration launches (at most once per manager) the unified
// legacy-layout migration sweep of the active store (ADR-104 §3, stage 3;
// the implementation and its lock/replay discipline live in layout.go).
// The sweep is background hygiene: it delays no readiness, holds no global
// lock, and joins Shutdown through indexingWG; SwitchProject / Shutdown
// cancel it and the next attach of any root of the store replays it from
// the persisted per-unit state. The sweep never counts toward Indexing()
// (evictions stay pass-only, ADR-164) but is tracked by migrationInFlight
// so WaitIndexingIdle parks until it settles: its git spawns run with
// their cwd inside the workspace, and a caller removing the tree must not
// race them (a sharing violation on Windows).
func (m *Manager) kickStoreMigration(workspacePath string) {
	m.mu.Lock()
	if m.migrationCancel != nil { // already kicked by this manager
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.migrationCancel = cancel
	m.mu.Unlock()

	if !m.addIndexingWork() {
		// addIndexingWork is called past m.mu.Unlock; take the lock back so
		// the cancel honors cancelStoreMigrationLocked's must-hold-m.mu
		// contract like the SwitchProject/Shutdown callers do.
		m.mu.Lock()
		m.cancelStoreMigrationLocked()
		m.mu.Unlock()
		cancel()
		return
	}
	// The flag goes up before the spawn and while the init's indexing count
	// is still live (kickStoreMigration only runs from initProject, before
	// the pass hand-off): a waiter that later observes the count at zero
	// has therefore already observed the flag, so the barrier cannot miss
	// an in-flight sweep.
	m.migrationInFlight.Store(true)
	go func() {
		// Declared first, so it runs last: the wake fires only after
		// RunStoreMigration returned and the Done/cancel defers wound
		// down — by then the sweep's git spawns and source reads are
		// finished, and a woken waiter may touch the workspace tree.
		defer m.endMigrationSweep()
		defer m.indexingWG.Done()
		defer cancel()
		m.service.RunStoreMigration(ctx, m.service.StorageRoot(), StoreMigrationFacts{
			ListBranches: func(ctx context.Context) ([]string, error) {
				return ListLocalBranches(ctx, workspacePath)
			},
			BranchCommit: func(ctx context.Context, branch string) (string, error) {
				return CommitOfBranch(ctx, workspacePath, branch)
			},
			// The v1→v2 chunk-record completion's facts: the focused
			// root's source access (RAW bytes by occurrence path, contained
			// under the workspace) and the live chunker identity.
			ReadSource: func(ctx context.Context, relPath string) ([]byte, error) {
				return readWorkspaceSource(ctx, workspacePath, relPath)
			},
			ChunkFn:      m.chunkFn,
			HashFn:       m.hashFn,
			ChunkerFP:    m.service.chunkerFingerprint,
			MaxChunkSize: m.maxChunkSize,
			Overlap:      m.chunkOverlap,
		})
	}()
}

// endMigrationSweep clears the sweep's in-flight flag and, when no indexing
// pass is running either, wakes every waiter parked in WaitIndexingIdle —
// the sweep's half of the quiescence broadcast (the pass half is
// endIndexingPass). Whichever member finishes while the other still runs
// leaves the wake to that member; the shared mutex makes a double close
// impossible.
func (m *Manager) endMigrationSweep() {
	m.migrationInFlight.Store(false)
	if m.indexingPasses.Load() != 0 {
		return
	}
	m.indexingIdleMu.Lock()
	if m.indexingIdleCh != nil {
		close(m.indexingIdleCh)
		m.indexingIdleCh = nil
	}
	m.indexingIdleMu.Unlock()
}

// readWorkspaceSource reads one occurrence path's RAW bytes from the
// workspace tree (the v1→v2 chunk-record migration's source access). The
// path is root-relative by contract (it came from a corpus manifest this
// project's stores produced); joining is guarded by containment anyway —
// a malformed manifest row reads as a missing source, never as an escape
// outside the tree.
func readWorkspaceSource(ctx context.Context, workspacePath, relPath string) ([]byte, error) {
	if workspacePath == "" || relPath == "" {
		return nil, os.ErrNotExist
	}
	if strings.Contains(relPath, "..") || strings.ContainsRune(relPath, 0) {
		return nil, os.ErrNotExist
	}
	abs := filepath.Join(workspacePath, filepath.FromSlash(relPath))
	if within, err := pathutil.IsWithinPath(workspacePath, abs); err != nil || !within {
		return nil, os.ErrNotExist
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return nil, os.ErrNotExist
	}
	return safeio.ReadFile(abs)
}

// cancelStoreMigrationLocked cancels the in-flight store-migration sweep, if
// any (SwitchProject / Shutdown paths). The caller must hold m.mu.
func (m *Manager) cancelStoreMigrationLocked() {
	if m.migrationCancel != nil {
		m.migrationCancel()
		m.migrationCancel = nil
	}
}

// sealIndexingWork marks the manager closed for new indexing work; Shutdown
// must call it before draining indexingWG.
func (m *Manager) sealIndexingWork() {
	m.wgMu.Lock()
	m.wgClosed = true
	m.wgMu.Unlock()
}

// waitBounded waits for wg to drain or grace to elapse; false means the
// caller must skip blocking cleanup that depends on those goroutines having
// exited. This bounds the drain for goroutines stuck in non-interruptible
// work so a single stuck goroutine can never hang app shutdown.
//
// On expiry the drain grace stays the backstop it always was — the wait is
// bounded either way — but the DIAGNOSIS no longer has to be inferred from
// how many waits have timed out in a row: the authoritative ONNX-thread
// probe (ManagerConfig.EmbedderWedged) decides whether the inference worker
// is wedged, and when it says yes the log names that culprit explicitly,
// because a wedged job cannot be interrupted from Go and its thread dies
// only with the process. The grace is deliberately NOT the probe's bound:
// the probe owns the healthy-inference envelope (see the EmbedderWedged
// contract on ManagerConfig), and healthy inference can legitimately run
// tens of seconds past this short grace — a job that merely outlived the
// grace must not be diagnosed as a wedge, or the verdict this probe exists
// to make authoritative would be fabricated by every shutdown that races a
// normal slow batch. A nil probe (CPU-provider embedders) keeps the generic
// warning alone.
func (m *Manager) waitBounded(wg *sync.WaitGroup, grace time.Duration, what string) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(grace):
		m.logger.Warn("vector goroutine did not exit within grace period; skipping clean close of vector resources",
			"what", what, "grace", grace)
		if m.embedderWedged != nil && m.embedderWedged() {
			m.logger.Warn("vector shutdown diagnosis: the ONNX inference thread is wedged — the authoritative liveness probe reports one job running past the healthy-inference envelope; it cannot be interrupted from Go and its thread dies with the process",
				"what", what, "grace", grace)
		}
		return false
	}
}

// maxShutdownDumpBytes caps the grace-expiry goroutine dump against the
// pathological thousands-of-goroutines case flooding the log.
const maxShutdownDumpBytes = 512 * 1024

// GoroutineDump returns the same bounded all-goroutine stack dump the stall
// watchdog and the shutdown evidence path take (512 KiB cap, truncated flag):
// the RPC-level "collect diagnostics" action reuses it on demand so a user
// can capture the blocking-call evidence without waiting for a stall Warn.
func GoroutineDump() (dump string, truncated bool) {
	return goroutineDump()
}

// goroutineDump returns a bounded all-goroutine stack dump (mirroring the
// backend switch-holder dump) for the shutdown evidence line: the stack of
// the goroutine that outlived the drain grace is the only artifact that
// names the exact blocking call on an unreachable user machine.
func goroutineDump() (dump string, truncated bool) {
	buf := make([]byte, maxShutdownDumpBytes)
	n := runtime.Stack(buf, true)
	return string(buf[:n]), n == len(buf)
}

// defaultChunkFn adapts embedding.ChunkFile to the ChunkFunc signature.
func defaultChunkFn(filePath string, content []byte, maxChunkSize, overlap int) ([]ChunkResult, error) {
	chunks, err := embedding.ChunkFile(filePath, content, embedding.ChunkerConfig{
		MaxChunkSize: maxChunkSize,
		Overlap:      overlap,
	})
	if err != nil {
		return nil, err
	}
	results := make([]ChunkResult, len(chunks))
	for i, c := range chunks {
		results[i] = ChunkResult{
			Content:   c.Content,
			StartLine: c.StartLine,
			EndLine:   c.EndLine,
			Language:  c.Language,
		}
	}
	return results, nil
}
