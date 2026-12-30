// Backend model types — mirrors Go structs exposed via Wails

export interface ProjectInfo {
  readonly id: string
  readonly name: string
  readonly workspace_path: string
  readonly is_external: boolean
  readonly is_no_project: boolean
  /** ADR-169 D1: an archived project is read-only (its sessions refuse
   *  sends and switches) while every database row survives verbatim — the
   *  flag flip is the whole unarchive. */
  readonly archived: boolean
  readonly created_at: string
  readonly last_active_at: string
}

export interface ProjectSwitchState {
  project_id: string
  saved_session_id: string
  open_tabs: string[]
  active_file: string
  updated_at: string
}

export interface ProjectSwitchStatePayload {
  project_id: string
  saved_session_id?: string
  open_tabs: string[]
  active_file?: string
}

/**
 * Mirrors the backend `session.WorkspaceBinding` — the execution workspace a
 * CODE session is pinned to at creation (ADR-080). Absent on CHAT sessions
 * (nil pointer, omitted by `omitempty`). Immutable for an existing session.
 */
export interface WorkspaceBinding {
  /** "local" = the project checkout; "managed_worktree" = a session-owned tree. */
  readonly kind: 'local' | 'managed_worktree'
  /** Derived at validation; the stored copy is advisory (re-derived on load). */
  readonly workspace_path: string
  /** Managed only: the single portable tree-name component. */
  readonly worktree_name?: string
  /** Managed only: the pinned branch (chosen at creation, not live HEAD). */
  readonly branch?: string
}

export interface SessionInfo {
  readonly id: string
  readonly project_id: string
  readonly name: string
  readonly created_at: string
  readonly last_active_at: string
  readonly archived: boolean
  readonly pinned: boolean
  readonly active: boolean
  readonly total_input_tokens: number
  readonly total_output_tokens: number
  readonly model: string
  readonly family: string
  /** True when the session has an in-progress, paused, or failed task (cannot
   *  be forked). Mirrors the backend's GetUnfinishedTask status list. */
  readonly has_unfinished_task: boolean
  /** Machine status of the unfinished task: "failed" | "in_progress" |
   *  "paused", or "" when there is none. Only session list queries populate
   *  it; payloads from older backends may omit the field entirely (the field
   *  is therefore optional — isSessionInfo admits its absence). */
  readonly unfinished_task_status?: string
  /** The immutable execution-workspace binding (ADR-080). Absent for CHAT
   *  sessions and payloads from older backends — isSessionInfo admits the
   *  field's absence. */
  readonly workspace_binding?: WorkspaceBinding
  /** Historical origin, independent of the current scheduled task list. */
  readonly scheduled_task_id?: string
  readonly scheduled_task_recurring?: boolean
}


/** Per-strategy manual-compaction prediction (mirrors the backend's
 *  core.CompactionAvailability): is this strategy currently available (would
 *  it actually shrink the conversation history right now), how many tokens it
 *  would reclaim, and whether that reclaim is exact (sliding_window — a dry
 *  run) or a forecast (LLM-backed strategies). */
export interface CompactionAvailability {
  readonly strategy: string
  readonly available: boolean
  readonly reclaim_tokens: number
  readonly exact: boolean
}

export interface ChatMessage {
  readonly id: number
  readonly session_id: string
  readonly role: string
  readonly content: string
  readonly metadata: number[]
  /** Durable final-answer identity (ADR-156) stamped on a task's final
   *  assistant row; absent on every other row. */
  readonly answer_id?: string
  readonly created_at: string
}

/** A user bookmark pinning a chat event within a session (mirrors the backend
 *  session.SessionBookmark). `event_key` is the stable DisplayItem key produced
 *  by groupMessages and consumed for navigation and preview. */
export interface SessionBookmark {
  readonly id: string
  readonly session_id: string
  readonly event_key: string
  readonly title: string
  readonly created_at: string
}

export interface FileEntry {
  readonly name: string
  readonly path: string
  readonly is_dir: boolean
  readonly icon?: string
  readonly icon_color?: string
  readonly hidden?: boolean
  readonly gitignored?: boolean
}

/** UI-facing attachment record (camelCase). Mirrors the backend's
 *  snake_case AttachmentInfo, mapped at the @/api/attachments boundary.
 *  `isImage`/`thumbnail` are present for image attachments (png/jpg/gif/webp);
 *  `thumbnail` is a JPEG data URI suitable for inline UI display. */
export interface AttachmentInfoUI {
  readonly id: string
  readonly originalName: string
  readonly format: string
  readonly sizeBytes: number
  /** True for image attachments (png/jpg/jpeg/gif/webp). Absent on older payloads. */
  readonly isImage?: boolean
  /** JPEG data URI (64px) for image attachments; absent for non-images. */
  readonly thumbnail?: string
  /** On-disk location of the staged image; absent for non-images. Mirrored
   *  into the optimistic user-message metadata (StoredImageMeta) at send time
   *  so image thumbnails render immediately. */
  readonly path?: string
  /** MIME type of the staged image (e.g. "image/png"); absent for non-images. */
  readonly mediaType?: string
}

/** Optimistic in-flight attachment upload rendered as a spinner chip. Created
 *  locally the moment a file/image staging starts (picker, drag-and-drop,
 *  paste) — before the backend RPC resolves — so the user sees immediate
 *  feedback and can cancel it. Replaced by the real AttachmentInfoUI when the
 *  backend's incremental `attachments:changed` events land. The join between
 *  a placeholder and its landed record is made by the lib's ID-window claim
 *  pass — never by string identity (image records carry a processed path and
 *  pasted images are renamed server-side). */
export interface AttachmentUploadUI {
  /** Client-generated stable id; doubles as the cancel key. */
  readonly id: string
  /** Display label: the staged path's basename for picker/drop, or a generic
   *  "pasted-image" label for clipboard images. Used only as an attribution
   *  hint inside the upload's ID window. */
  readonly fileName: string
  /** Absolute staged path ('' when unknown — clipboard image pastes). Kept
   *  as an exact-path attribution hint; it is NOT the landed record's path
   *  (images are re-encoded to a server-side copy). */
  readonly path: string
  /** True for image files (drives the placeholder chip icon). */
  readonly isImage: boolean
}

/** Discriminator for the kind of content found on the clipboard by the
 *  backend PasteFromClipboard, in priority order image → files → text → empty.
 *  Shared by the raw (events.ts PasteResultRaw) and UI (PasteResultUI) shapes. */
export type PasteKind = 'image' | 'files' | 'text' | 'empty'

/** CamelCase paste result — the api/attachments.ts `pasteFromClipboard` wrapper
 *  maps the backend's snake_case PasteResult to this at the boundary. `kind`
 *  determines which fields are populated:
 *  - image: `files` holds the staged image attachment when accepted; `rejected`
 *    holds the reason when the image was not staged (vision sentinel or error).
 *  - files: `files` holds the staged attachments from AttachFiles;
 *    `skippedImages` counts image-ext files dropped because the model lacks vision.
 *  - text:  `text` holds the clipboard string.
 *  - empty: nothing is populated. */
export interface PasteResultUI {
  readonly kind: PasteKind
  readonly text?: string
  readonly files: AttachmentInfoUI[]
  readonly rejected?: string
  readonly skippedImages?: number
}

export interface GitStatusEntry {
  status: string
  staged: boolean
  index_status: string
  worktree_status: string
}

export interface DiffStat {
  added: number
  deleted: number
}

export interface Branch {
  name: string
  is_current: boolean
  kind: 'local' | 'remote'
  upstream: string
}

/** A ref usable as a start-point for CreateBranch (local/remote/tag/commit). */
export interface BranchBase {
  ref: string
  label: string
  type: 'local' | 'remote' | 'tag' | 'commit'
  detail: string
}

/** Current branch with upstream tracking + ahead/behind counts (Phase 5). */
export interface BranchInfo {
  name: string
  upstream: string
  ahead: number
  behind: number
}

/** A file changed by a given commit (Phase 5). Status is a single letter A/M/D/R/C. */
export interface CommitFile {
  path: string
  status: string
}

/**
 * Per-commit change-count summary carried by every `GitHistoryCommit`
 * (`GetGitHistory` buckets each commit's `--name-status` entries into
 * added/modified/deleted; merge commits report zeros).
 */
export interface CommitStats {
  added: number
  modified: number
  deleted: number
}

/** A stash entry (Phase 5). */
export interface StashEntry {
  index: number
  message: string
}

/**
 * A commit in the unified history+graph view. Carries both the
 * human-readable log fields (author/email/date) and the graph topology
 * fields (parents/refs) so the frontend can render lane topology and
 * expandable commit details from one paginated source.
 */
export interface GitHistoryCommit {
  sha: string
  /** Parent commit SHAs (empty for the root commit). */
  parents: string[]
  author: string
  email: string
  date: string
  message: string
  /** Git decorations: branch names, tags, HEAD pointer (e.g. `HEAD -> main`). */
  refs: string[]
  /**
   * Change counts bucketed from the commit's file statuses (merge commits:
   * zeros). Optional — a backend predating the field (stale generated
   * bindings) simply omits it.
   */
  stats?: CommitStats
}

/**
 * One page of the unified commit history. `GetGitHistory` is paginated
 * (git log -n <limit> --skip <skip>): the hook accumulates pages and
 * requests the next one with `skip = next_skip` while `has_more` is true.
 */
export interface GitHistoryPage {
  commits: GitHistoryCommit[]
  /** Offset to pass as `skip` when requesting the following page. */
  next_skip: number
  /** True when the backend filled the page (more commits may exist). */
  has_more: boolean
}

/** Structured per-hunk diff info with staging status (for the hunk panel). */
export interface HunkDiffInfo {
  old_start: number
  old_count: number
  new_start: number
  new_count: number
  /** First actually-changed line in old-file coordinates (excludes context). */
  old_change_start: number
  /** First actually-changed line in new-file coordinates (excludes context). */
  new_change_start: number
  staged: boolean
  /** Raw unified-diff block (header + body) for tooltip display. */
  diff: string
}

/** Active merge/rebase state for the current repository (Phase 6). */
export interface MergeRebaseState {
  is_merging: boolean
  is_rebasing: boolean
}

export type SearchMode = 'hybrid' | 'vector' | 'lexical'

/**
 * Which side(s) of the dual index a status event describes. "preparation"
 * and "migration-rebuild" pair with the `preparing` / `migration-rebuild`
 * STATES (ADR-104 stage 2: the view-model attach window and the legacy
 * store promotion) — they describe no embedding/lexical pass, so they never
 * reach the dot derivation's build branches. Literals must stay in sync
 * with core/vectorindex IndexPhase.
 */
export type IndexPhase = 'both' | 'embedding' | 'lexical' | 'open' | 'preparation' | 'migration-rebuild'

/**
 * ONNX Runtime execution provider for the vector-index embedder
 * (vector_index.execution_provider config knob). "auto" walks this OS's
 * hardware ladder and falls back to CPU when no rung is usable; "cpu" forces
 * CPU; "cuda" targets an NVIDIA
 * GPU; "openvino" targets Intel hardware via the OpenVINO execution
 * provider (device 0 only — the plugin picks the concrete Intel device);
 * "coreml" targets Apple Silicon via the CoreML execution provider
 * (darwin only — the EP ships in the stock ONNX Runtime build; device 0
 * only — CoreML picks its compute unit); "directml" targets any DirectX 12
 * GPU via the DirectML execution provider (windows only — the DXGI adapter
 * ordinal is the device id).
 */
export type ExecutionProvider = 'auto' | 'cpu' | 'cuda' | 'openvino' | 'coreml' | 'directml'

/**
 * §5 disk-ledger snapshot of one physical store (ADR-104; backend
 * core/vectorindex StoreLedger, emitted as VectorIndexStatus.store). Real
 * bytes walked from the store tree by the hygiene sweep, charged once per
 * identity level; absent until the first pass has snapshotted a store.
 */
export interface StoreLedger {
  generation: number
  chunk_records: number
  chunk_bytes: number
  chunk_orphans: number
  snapshot_bytes: Record<string, number>
  overlay_bytes: Record<string, number>
  snapshots: number
  overlays: number
  /** Every whole generation older than CURRENT — removable wholesale. */
  superseded_bytes: number
  total_bytes: number
  evicted_last_pass: number
  updated_at: string
}

/**
 * Classification of a vector-index `last_error` (backend
 * core/vectorindex IndexErrorKind plus the registry's routing states), so a
 * surface can pick the remedy without parsing the message:
 *
 * - `repairable` — a proven store defect; a rebuild heals it;
 * - `transient` — an OS-level fault; retry later;
 * - `fatal` — nothing the user can retry (missing model, unwired embedder);
 * - `unknown` — a failure the classifier could not place;
 * - `suspended` — the incremental-failure circuit breaker tripped: repeated
 *   embedder/runtime failures stopped automatic file-change indexing; a
 *   successful pass, Reindex, or the master switch resumes it;
 * - `no_target` — no indexable target at all (No Project / disabled);
 * - `shutting_down` — the registry is going away;
 * - `loading` / `restarting` — NOT failures: the embedder init has not
 *   settled / the root's manager is being replaced.
 *
 * Literals must stay in sync with backend/api_types.go (VectorIndexStatus
 * ErrorKind) and core/vectorindex/manager.go (IndexErrorKind).
 */
export type VectorIndexErrorKind =
  | 'repairable'
  | 'transient'
  | 'fatal'
  | 'unknown'
  | 'suspended'
  | 'no_target'
  | 'shutting_down'
  | 'loading'
  | 'restarting'

export interface VectorIndexStatus {
  /**
   * "disabled" (ADR-103): indexing is off via the master switch — the
   * registry is parked, no collection exists, and the gated search surfaces
   * stay hidden until a re-enable finishes the background embedder init.
   * "preparing" / "migration-rebuild" (ADR-104 stage 2): the view-model
   * attach window (snapshot identity resolution, corpus lease acquisition)
   * and the one-time legacy store promotion — honest pre-work states, never
   * rendered with a fake progress bar. Literals must stay in sync with
   * core/vectorindex IndexState.
   */
  state: 'idle' | 'indexing' | 'ready' | 'reindexing' | 'unavailable' | 'loading' | 'disabled' | 'preparing' | 'migration-rebuild'
  progress: number
  files_indexed: number
  total_files: number
  focus_generation?: number
  current_file?: string
  branch?: string
  /**
   * The pass phase the status describes. Also `''`: the ADR-124 circuit
   * breaker's trip push (and every pull until a reset) carries the EMPTY
   * phase — a suspension is a pipeline verdict, not a pass report, so no
   * phase applies (specs/contracts/event-catalog.md, `vector_index:status`).
   */
  phase?: IndexPhase | ''
  indices?: string[]
  legs?: {
    OverlayDisabled: boolean
    OverlayReason: string
    CorpusDisabled: boolean
    CorpusReason: string
  }
  /**
   * §5 disk ledger (ADR-104): the store-tree byte accounting snapshot for
   * the manager's physical store — populated by the hygiene pass, omitted
   * until then.
   */
  store?: StoreLedger
  /**
   * ONNX Runtime execution provider the embedder effectively runs on:
   * a concrete provider — "cpu", "cuda", "openvino", "coreml" or
   * "directml" — never "auto" ("auto" is resolved once,
   * at embedder creation; the winner is reported here). Absent when no
   * embedder exists (model files missing or creation failed). Also updated
   * by a runtime degradation in c0wrk's embedder: an "auto" embedder that came
   * up on a hardware rung and started failing mid-flight slides to "cpu"
   * for the rest of the embedder's life, and this field follows. Comparing
   * it with requested_execution_provider classifies the outcome: an
   * explicit hardware provider landing on "cpu" is a fallback; "auto"
   * always diverges (it is resolved to the winner), so auto→cuda and
   * auto→openvino are successes and auto→cpu is Auto's expected
   * degradation (at init, or after a mid-flight runtime slide).
   */
  execution_provider?: string
  /**
   * Config value the embedder was created
   * with ("auto", "cpu" or a hardware provider). Diverges from
   * execution_provider for every "auto" request (auto
   * is resolved to the winner), for an explicit hardware provider
   * degrading to CPU after init failure (WARN + toast), and after a
   * runtime degradation of an "auto" embedder's hardware winner. Only
   * the explicit-provider cases are fallbacks.
   */
  requested_execution_provider?: string
  /**
   * External nvidia-smi verdict, present only when the effective provider
   * is "cuda" and the startup verification probe ran: true = the driver
   * lists this process among CUDA compute apps; false = absent (possible
   * silent CPU fallback inside the CUDA-capable build). Absent when no
   * probe ran (CPU embedder, embedder unavailable, never initialized) and
   * dropped when a runtime slide moves the effective provider off "cuda"
   * (the verdict described the hardware path that is no longer serving
   * inference).
   */
  cuda_verified?: boolean
  /**
   * xpu-smi device-class verdict for the OpenVINO embedder, present only
   * when the effective provider is "openvino" and the startup verification
   * probe ran: "gpu" = the probe saw compute activity on an Intel GPU (the
   * plugin chose a GPU device); "cpu" = the probe ran and saw no GPU
   * activity (the plugin is running on a CPU device). Absent = unverified —
   * no probe ran (non-openvino embedder, embedder unavailable) or xpu-smi
   * could not answer (absent, failed, timed out); a missing verdict is
   * never reported as "cpu".
   */
  ov_device?: string
  /**
   * Why the effective provider deviates from the requested one: the
   * init-failure text of an explicit-provider fallback, or the runtime
   * inference-failure cause after a mid-flight hardware→CPU degradation.
   * On the auto→cpu pair a non-empty reason marks a runtime slide. An
   * "auto" init-time degradation is WARN-logged by the c0wrk embedder and
   * carries no reason here. Also absent/empty when the provider was honored.
   */
  provider_fallback_reason?: string
  /**
   * ONNX device index the running embedder was created with
   * (vector_index.device_id at embedder-creation time), for
   * restart-pending detection: a live config device_id diverging from
   * this value means the running embedder predates the config change.
   * Omitted when 0 (the default "first GPU") — read absence as 0.
   */
  device_id?: number
  /**
   * Human-readable cause of a non-ready status: an init failure, a failed
   * pass, or a disabled/absent target. The backend guarantees one for every
   * `unavailable` status (the "unavailable always explains itself"
   * invariant), so a surface may render it directly instead of a bare broken
   * state. Absent for a healthy index and for the deliberately switched-off
   * one (`disabled` is a user choice, not a failure) — absence means
   * "nothing to explain", never "unknown failure".
   *
   * Transience: the cause describes the CURRENT attempt, so it lives in the
   * whole replaced status object and is never persisted — a healthy status
   * (which omits both fields) drops it, and a project/session reset clears it.
   */
  last_error?: string
  /**
   * Classification of `last_error` — see VectorIndexErrorKind. Omitted when
   * there is nothing to explain; the `loading` / `restarting` kinds mark
   * windows that are explicitly NOT failures.
   */
  error_kind?: VectorIndexErrorKind
  /**
   * Pass-liveness sub-status (backend passStallTimeout, 5 minutes): the
   * indexing pass has made NO progress for that long and the watchdog has
   * fired. Diagnostic evidence, never a state — `state` keeps reporting
   * what the pass reports, and this is rendered as a loading-class overlay
   * (never as `unavailable`, a failure). Present (true) only while the
   * stall window is open: the pass's next progress point or its end
   * resolves it and the next full status snapshot omits the field.
   */
  stalled?: boolean
  /**
   * Bounded pipeline stage where progress stopped (backend TelemetryStage,
   * e.g. "read_hash_chunk" / "embedding"). Present only while stalled.
   */
  stalled_stage?: string
  /**
   * How long the pass has been without progress, in whole seconds (live on
   * every status read/event, so the silence visibly grows). Present only
   * while stalled; 0 is possible in the fire instant.
   */
  stalled_seconds?: number
}

/**
 * Result of the "Collect diagnostics" action (DumpVectorIndexDiagnostics):
 * one on-demand diagnostics bundle the backend wrote to disk — the live
 * status snapshot plus the capped all-goroutine stack dump the pass-stall
 * watchdog would log as evidence.
 */
export interface VectorIndexDiagnosticsDump {
  /** The bundle file the backend wrote (~/.c0wrk/diagnostics/). */
  path: string
  /** The bundle size in bytes. */
  bytes: number
  /** The goroutine dump hit its 512 KiB cap. */
  truncated: boolean
}

/**
 * Result of the app-level "Collect diagnostics" action (DumpDiagnostics):
 * one on-demand diagnostics bundle the backend wrote to disk — the
 * all-goroutine stack dump plus a JSON snapshot of the running app (process
 * and build facts, sessions, projects, MCP servers, the skill/agent catalog,
 * the per-root vector registry). Available in No Project too.
 */
export interface DiagnosticsDump {
  /** The bundle file the backend wrote (~/.c0wrk/diagnostics/). */
  path: string
  /** The bundle size in bytes. */
  bytes: number
  /** The goroutine dump hit its 512 KiB cap. */
  truncated: boolean
  /** Which writer produced the bundle: "rpc" (this action) or "signal"
   *  (the SIGUSR1 handler). Typed loosely so a future trigger stays a valid
   *  response instead of failing the shape guard. */
  trigger: string
}

/**
 * One GPU visible to a driver stack, for the vector-index settings UI
 * (populating the execution-provider device picker). Mirrors the backend's
 * GPUDeviceResponse (from c0wrk's embedding.GPUDevice): `index`
 * is the driver-assigned ordinal ("0" is the primary GPU — the ONNX device
 * index used by vector_index.device_id); `name` is the informational
 * product name ("NVIDIA GeForce RTX 5060 Ti", "Intel(R) Graphics (ARL)").
 * `provider` names the execution provider the device belongs to ("cuda"
 * for nvidia-smi-enumerated devices, "openvino" for Intel devices
 * enumerated through vulkaninfo, "directml" for adapters enumerated
 * through the Windows Win32_VideoController probe) — the index is scoped
 * to the provider,
 * so the same index 0 under "cuda" and "openvino" names different
 * hardware.
 */
export interface GPUDeviceResponse {
  index: number
  name: string
  provider?: string
}

/**
 * The device-picker payload of ListVectorIndexGPUs: the merged
 * multi-vendor device enumeration plus `supported_providers` — the per-OS
 * selectable-provider list ("auto", "cpu", then the hardware rungs the OS
 * ladder carries) the settings UI renders its provider options from.
 * Data instead of a frontend host check: the macOS host sees CoreML offered
 * and a hardware-less host keeps the provider/device controls muted, all
 * from this payload.
 */
export interface VectorGPUListResponse {
  devices: GPUDeviceResponse[]
  supported_providers: ExecutionProvider[]
}

export interface VectorStoreEntry {
  file_path: string
  file_name: string
  content: string
  score: number
  start_line: number
  end_line: number
  language: string
  vector_score?: number
  lexical_score?: number
  vector_rank?: number
  lexical_rank?: number
}

export interface SearchRequest {
  query: string
  top_k: number
  file_pattern: string
  must_match: string[]
  mode: SearchMode | ''
}

export interface TokenInfo {
  total_input_tokens: number
  total_output_tokens: number
  model: string
  family: string
  fill_percent?: number
  /** Conductor's context-window used token count (session-root only, from session_tokens events). */
  used_tokens?: number
  /** Conductor's context-window total capacity (session-root only, from session_tokens events). */
  max_tokens?: number
  /** Median end-to-end output-token throughput (tok/s) over the session's
   *  recent LLM calls, from session_tokens events (median_output_tok_s).
   *  Absent on older payloads and until the backend's window has enough
   *  samples (it emits no median below three). */
  median_output_tok_s?: number
  /** Per-call sample count behind median_output_tok_s (tok_s_samples) —
   *  the metric is only displayed at >= 3 samples. Absent on older payloads. */
  tok_s_samples?: number
  /** Median per-call wall-clock duration (ms) over the recent per-call window,
   *  from session_tokens events (median_call_ms). Absent on older payloads and
   *  below the backend's minimum sample count. */
  median_call_ms?: number
  /** Session-cumulative mean per-call wall-clock duration (ms), from
   *  session_tokens events (mean_call_ms). Absent on older payloads. */
  mean_call_ms?: number
  /** Session-cumulative maximum per-call wall-clock duration (ms), from
   *  session_tokens events (max_call_ms). Absent on older payloads. */
  max_call_ms?: number
  /** Session-cumulative count of timed LLM calls observed, from session_tokens
   *  events (call_count). Absent on older payloads. */
  call_count?: number
  /** Session-cumulative prompt-cache hit totals (input tokens), from
   *  session_tokens events (cached_input_tokens_total). Absent on older
   *  payloads and until a provider reports cache detail. */
  cached_input_tokens_total?: number
  /** Session-cumulative prompt-cache write totals, from session_tokens events
   *  (cache_write_tokens_total; Anthropic-family only). Absent on older
   *  payloads. */
  cache_write_tokens_total?: number
  /** Session cache-hit rate in percent (cached over observed per-call input
   *  tokens), from session_tokens events (cache_hit_percent). Absent on older
   *  payloads. */
  cache_hit_percent?: number
}

export interface TodoItem {
  text: string
  checked: boolean
}

export interface PlanItem {
  id: string
  title: string
  description?: string
  summary?: string
  /** 'paused': cooperative pause checkpoint — started but unfinished;
   *  untouched steps keep 'pending'. 'interrupted': the durable unit ledger
   *  settled the step as abandoned by a crash/app exit (a restart left it in
   *  flight with no terminal event) — NOT a completion, so it renders as a
   *  distinct stopped state rather than a permanent running spinner. */
  status: 'pending' | 'running' | 'completed' | 'failed' | 'paused' | 'interrupted'
  duration?: number
  dependsOn: string[]
}

export interface PlanGroup {
  id: string
  items: PlanItem[]
  progress?: number
  /** Steps that finished successfully (status === 'completed'). */
  completedCount?: number
  /** Steps that finished with an error (status === 'failed'). */
  failedCount?: number
  totalCount?: number
}

export interface SkillDescriptor {
  name: string
  description: string
}

export interface AgentDescriptor {
  name: string
  description: string
  /** The profile's `model:` frontmatter override (fl1nt AgentDescriptor.Model).
   *  Absent/empty when the profile pins none — the roster and the SubAgentBlock
   *  badge render it only when present. */
  model?: string
}

/**
 * A custom command descriptor (ADR-096): a markdown prompt template invoked
 * with a leading /name token. The full template ships in the descriptor —
 * expansion happens in the chat-input send path. agent/model are the optional
 * frontmatter bindings (a requested subagent and a model override).
 */
export interface CommandDescriptor {
  name: string
  description: string
  agent: string
  model: string
  template: string
}

// --- Config types ---

export interface ConfigProviderFull {
  api_key: string
  base_url?: string
  models: string[]  // enabled models for THIS provider
  /** Per-provider TLS pin (ADR-054). Display round-trip from config.
   *  Empty/absent = standard CA verification (no override). */
  tls_fingerprint?: string
  /** Per-provider HTTP proxy override (ADR-179). Served MASKED
   *  (proxy.MaskURL): credentials never leave the backend, the same
   *  discipline as the global proxy URL. Display-only on the frontend —
   *  a save that did not touch the field keeps the persisted value via the
   *  null sentinel, never by echoing the mask back. */
  proxy_url?: string
  /** Session-layer resend interval. Absent/0 = disabled. */
  auto_retry_seconds?: number
  /** How a subscription-capable ChatGPT or Kimi provider authenticates.
   *  Other providers leave it absent; the backend normalizes the empty stored
   *  value to 'api_key' before serializing. */
  auth_mode?: ChatGPTAuthMode
  auth_region?: KimiAuthRegion
}

export interface ModelInfo {
  name: string
  /**
   * Config key of the provider INSTANCE that exposes this model — a typed
   * instance name (an llm.anthropic / llm.chatgpt / llm.kimi map key, e.g.
   * "chatgpt" or a second account "work") or a named compatible provider.
   * Instance names are unique across all five provider sections, so the
   * composite value "provider/name" stays unambiguous; the bare `name` is
   * what is displayed to the user.
   */
  provider: string
  family: string
  /** Whether the model accepts image attachments (vision capability). */
  vision: boolean
  reasoning?: {
    options: string[]
    default: string
  } | null
}

export interface ConfigLLMResponse {
  default_model: string  // single, global, cross-provider
  /** Every provider section is a name→instance map: the typed families
   *  (anthropic / chatgpt / kimi) carry named instances under their
   *  section, the compatible sections are the operator-defined maps.
   *  Instance names are unique across all five sections. The maps are
   *  always non-nil on the wire (an empty section serializes {}). */
  anthropic: Record<string, ConfigProviderFull>
  openai_compatible: Record<string, ConfigProviderFull>
  anthropic_compatible: Record<string, ConfigProviderFull>
  chatgpt: Record<string, ConfigProviderFull>
  kimi: Record<string, ConfigProviderFull>
  all_models: ModelInfo[]
  models_ready: boolean
  /** The persisted llm.service_models section (ADR-131): composite
   *  "provider/model" pins per fixed one-shot service call key. Optional:
   *  the backend omits it when no pins are configured (empty section) —
   *  read absence as {}. Exposed regardless of the experimental gate; the
   *  UI only renders its editor while the gate is on. */
  service_models?: Record<string, string>
  /** Inclusive upper bound for per-provider auto_retry_seconds — the SAME
   *  bound the backend's validate()/UpdateLLMConfig enforce (ADR-065). The
   *  Settings form clamps its interval input against this server-provided
   *  limit instead of a duplicated frontend constant. REQUIRED: the field
   *  always serializes (no omitempty on the Go side) and frontend/backend
   *  ship in one binary — a missing or non-positive value fails the
   *  loadConfig contract loudly instead of silently clamping against a
   *  stale compiled-in constant. */
  auto_retry_max_seconds: number
}

export interface ConfigSearchResp {
  provider: string
  api_key: string
  base_url: string
}

/**
 * vector_index settings block in ConfigResponse. The embedding half
 * (execution provider "auto" | "cpu" | "cuda" | "openvino" and the GPU
 * device index) requires an app restart to take effect (the embedder is
 * created once per process); its update path only validates and persists.
 *
 * The indexing-policy half (enabled / exclude_patterns / index_submodules /
 * respect_gitignore / respect_aiignore) is served RESOLVED (pointer-bool
 * defaults applied) and is live-applied by UpdateIndexingSettings. Its
 * fields are optional so older payloads/typed mocks that predate the knobs
 * stay compatible — read absence as the resolved default (enabled/git/ai
 * true, submodules false, no patterns).
 */
export interface VectorIndexSettingsResponse {
  execution_provider: ExecutionProvider
  device_id: number
  enabled?: boolean
  exclude_patterns?: string[]
  index_submodules?: boolean
  respect_gitignore?: boolean
  respect_aiignore?: boolean
}

/**
 * Full-replacement payload of the UpdateIndexingSettings RPC: the
 * vector-index indexing policy (vector_index.enabled / exclude_patterns /
 * index_submodules / respect_gitignore / respect_aiignore). The backend
 * validates the pattern list, persists the change, and applies it live —
 * a request carries ALL five fields, so a client keeps the values it is
 * not changing (e.g. flipping the master toggle must not drop the stored
 * exclude patterns).
 */
export interface IndexingSettingsRequest {
  enabled: boolean
  exclude_patterns: string[]
  index_submodules: boolean
  respect_gitignore: boolean
  respect_aiignore: boolean
}

export interface ConfigResponse {
  loaded: boolean
  log_level: string
  config_errors: string[]
  llm: ConfigLLMResponse
  search: ConfigSearchResp
  /** Optional so older payloads/mocks without the block stay compatible. */
  vector_index?: VectorIndexSettingsResponse
  proxy: ProxySettingsResponse
  /** Optional to keep existing typed mocks/test fixtures compatible. */
  experimental?: ConfigExperimentalResponse
  /**
   * Effective (resolved) Model Profiles profile gate. Optional so existing typed
   * mocks/test fixtures — which predate the field — stay compatible; a payload
   * without it is treated as "ModelProfiles off".
   */
  model_profiles?: ConfigModelProfilesResponse
  /**
   * Effective prompt-suggestions master gate (config `prompt_suggestions.enabled`,
   * ADR-088). Optional so existing typed mocks/test fixtures — which predate the
   * field — stay compatible; a payload without it is treated as "on" (the
   * backend's nil default = on). The backend reports false only for an explicit
   * `enabled: false` (or an unloaded config).
   */
  prompt_suggestions?: ConfigPromptSuggestionsResponse
  /**
   * Effective sidebar surface gates (config `research.enabled` / `specs.enabled`).
   * Optional so existing typed mocks/test fixtures — which predate the fields —
   * stay compatible; a payload without a block is treated as "on" (the backend's
   * nil default = on). The backend reports false only for an explicit
   * `enabled: false` (or an unloaded config).
   */
  research?: ConfigSidebarPackResponse
  specs?: ConfigSidebarPackResponse
  /**
   * The answer-presentation OWN gate (`answer_presentation.enabled`,
   * ADR-154) — NOT the effective gate: the conjunction with
   * `experimental.enabled` is composed by consumers. Optional so existing
   * typed mocks/test fixtures — which predate the field — stay compatible;
   * a payload without the block is treated as OFF (the backend's plain-bool
   * default = off — the conservative default for a new
   * executable-content surface).
   */
  answer_presentation?: ConfigAnswerPresentationResponse
}

/** Effective prompt-suggestions gate exposed by GetConfig — mirrors the
 *  backend's PromptSuggestionsSettingsResponse (ADR-088). */
export interface ConfigPromptSuggestionsResponse {
  enabled: boolean
}

/** The answer-presentation OWN gate exposed by GetConfig — mirrors the
 *  backend's AnswerPresentationSettingsResponse (ADR-154; the effective
 *  gate is the conjunction with the experimental master switch). */
export interface ConfigAnswerPresentationResponse {
  enabled: boolean
}

/** Effective sidebar surface gate (research / specs) exposed by GetConfig —
 *  mirrors the backend's SidebarPackSettingsResponse. */
export interface ConfigSidebarPackResponse {
  enabled: boolean
}

/** Experimental-features switch (all-or-nothing). Its gated surfaces are the
 *  E2S execution mode and the Session Statistics block in Settings; Model
 *  Profiles is NOT gated by this switch. */
export interface ConfigExperimentalResponse {
  enabled: boolean
}

/** Effective (resolved) Model Profiles profile state exposed by GetConfig — mirrors
 *  the backend's ModelProfilesSettingsResponse, NOT the raw persisted `model_profiles:` section.
 *  `enabled` is the resolved master toggle (config `model_profiles.enabled`);
 *  `essential_tools_enabled` is the resolved essential-tools
 *  variant sub-toggle. Both are false when the config is not yet loaded.
 *
 *  `active_profile` / `suggested_profile_id` are the advisory identity half,
 *  served by GetConfig as pure reads so background consumers never need
 *  GetModelProfiles (a CONSUMING read that drains the one-shot profile
 *  notices meant for Settings). Optional on the wire (older payloads); a
 *  missing value reads as "unknown". */
export interface ConfigModelProfilesResponse {
  enabled: boolean
  essential_tools_enabled: boolean
  /** Stored active profile id, verbatim; '' / absent means unknown or not loaded. */
  active_profile?: string
  /** Id the resolver resolved the stored id to (retired-predefined alias /
   *  soft fallback applied); '' / absent means unknown or not loaded.
   *  Value-wise decisions ("is the effective profile already X?") compare
   *  against this, never the verbatim `active_profile`. Served from the
   *  backend's cached gate, unlike the two fresh fields above. */
  resolved_profile_id?: string
  /** Predefined profile the DEFAULT model suggests; null/absent when nothing matches. Advisory only. */
  suggested_profile_id?: string | null
}

export interface ProviderConfigRequest {
  api_key?: string
  base_url?: string
  /** Per-provider enabled-models list. The full-form save always transmits
   *  the draft's list; the backend sentinel keeps the persisted list when
   *  the field is absent (debounced partial saves must not silently drop
   *  it), and an explicit [] clears it. */
  models?: string[]
  /** Per-provider TLS pin (ADR-054). Omitted = keep the persisted value
   *  (debounce-safe); a present value is applied verbatim, so '' clears the
   *  pin and disables the override. */
  tls_fingerprint?: string
  /** Per-provider HTTP proxy override (ADR-179). An explicit null (the
   *  untouched field) keeps the persisted value via the Go *string nil
   *  sentinel; '' clears the override (back to the global proxy posture);
   *  any other value applies verbatim and routes ALL of the provider's
   *  traffic strictly through it (the global posture and its bypass list
   *  no longer apply to this provider). */
  proxy_url?: string | null
  /** Session-layer resend interval. Omitted = keep persisted; 0 disables. */
  auto_retry_seconds?: number
  /** How a ChatGPT or Kimi provider authenticates. Omitted = keep the
   *  persisted mode (debounce-safe); a present value must be
   *  'api_key' | 'oauth' — the backend rejects anything else unchanged.
   *  Other providers ignore it. */
  auth_mode?: ChatGPTAuthMode
  auth_region?: KimiAuthRegion
}

/** Authentication mode shared by subscription-capable fixed providers. */
export type SubscriptionAuthMode =
  | 'api_key' // The provider's static key.
  | 'oauth' // Browser-issued credentials in the OS keychain.
export type ChatGPTAuthMode = SubscriptionAuthMode
export type KimiAuthMode = SubscriptionAuthMode

/** Kimi subscription issuer and coding-API region. */
export type KimiAuthRegion =
  | 'global' // Global auth.kimi.ai and api.kimi.ai endpoints.
  | 'mainland_cn' // Mainland China auth.kimi.com and api.kimi.com endpoints.

/** Authorization URL returned to the frontend for the system browser. */
export interface SubscriptionSignInResponse {
  auth_url: string
}

/** Secret-free account and browser-flow snapshot. */
export interface SubscriptionAuthStatusResponse {
  signed_in: boolean
  email?: string
  /** ChatGPT account identity; absent for providers without one. */
  account_id?: string
  expires_at?: string
  mode: SubscriptionAuthMode
  in_flight: boolean
  last_error?: string
}

/** One subscription model with fail-soft registry metadata. */
export interface SubscriptionModelPresetEntry {
  name: string
  context_window?: number
  output_limit?: number
  reasoning?: boolean
}

export interface SubscriptionModelPresetResponse {
  models: SubscriptionModelPresetEntry[]
}

// Provider aliases preserve the existing public TypeScript contract.
export type ChatGPTSignInResponse = SubscriptionSignInResponse
export type ChatGPTAuthStatusResponse = SubscriptionAuthStatusResponse
export type ChatGPTModelPresetEntry = SubscriptionModelPresetEntry
export type ChatGPTModelPresetResponse = SubscriptionModelPresetResponse
export type KimiSignInResponse = SubscriptionSignInResponse
export type KimiAuthStatusResponse = SubscriptionAuthStatusResponse
export type KimiModelPresetEntry = SubscriptionModelPresetEntry
export type KimiModelPresetResponse = SubscriptionModelPresetResponse

/** Draft credentials for ListProviderModels — lets Fetch Models work for a
 *  compatible provider that has not been persisted yet. */
export interface ListProviderModelsRequest {
  provider: string
  api_key?: string
  base_url?: string
  /** Transport: "openai" | "anthropic". Empty → derive / default openai. */
  type?: string
  /** Draft TLS pin (ADR-054) so Fetch Models reaches self-signed endpoints
   *  before the provider is persisted. Omitted = keep the persisted value;
   *  '' = standard verification. */
  tls_fingerprint?: string
  /** Draft proxy override (ADR-179) so Fetch Models dials the path the
   *  form shows before persistence. Omitted = the persisted value
   *  (possibly empty = the global posture); '' = an explicit draft clear. */
  proxy_url?: string
}

/** One listing entry's detector-chain view returned by ListProviderModels
 *  (specs/domains/llm-providers.md, "Detector chain"): what the endpoint
 *  declared about the model, parsed by the same chain the lazy session probe
 *  uses. Zero/absent fields mean "not declared by the listing" — the UI falls
 *  back to catalog/factory defaults. Display data: accordion badges and the
 *  Configure dialog's prefill of override-free fields; a value reaches
 *  config.yaml only through an explicit Save in the dialog. */
export interface ModelMetadataInfo {
  context_window: number
  output_limit: number
  protocol?: 'chat_completions' | 'responses'
  /** Present only when the listing declared a complete modality set; the
   *  detector emits nil on partial declarations (inherit instead). */
  capabilities?: ModelCapabilities
}

/** ListProviderModels reply: deduplicated names plus per-model metadata keyed
 *  by the exact name in models. Entries without a detector match are absent
 *  from the map. */
export interface ProviderModelsResponse {
  models: string[]
  metadata?: Record<string, ModelMetadataInfo>
}

/** Ask the backend for the fingerprint the provider's endpoint currently
 *  presents (TLS handshake only, no verification, no API key).
 *
 *  Deliberately carries NO fingerprint field: the "Get" button is
 *  unconditional with respect to any configured pin (ADR-054) — it always
 *  reports what the endpoint serves right now. */
export interface GetProviderTLSCertificateRequest {
  provider: string
  /** Draft base URL from the settings form; empty → persisted base_url. */
  base_url?: string
  /** Draft per-provider proxy override (ADR-179) as a pointer sentinel:
   *  absent (null/undefined) → the persisted provider proxy_url, itself
   *  falling back to the global proxy posture (bypass-aware); an explicit
   *  '' → the override is CLEARED for the probe (it dials the global
   *  posture). The probe dials the same path a working request would, so
   *  the fingerprint is what the endpoint presents through the effective
   *  proxy. */
  proxy_url?: string
}

export interface TLSCertificateResponse {
  /** base64(SHA-256(SPKI DER)) of the server's leaf certificate. */
  fingerprint: string
}

/** Full-replacement payload of UpdateLLMConfig: every provider section is a
 *  name→instance map mirroring ConfigLLMResponse. A section ABSENT from the
 *  payload (undefined — dropped by JSON serialization) keeps the persisted
 *  instances; a present map REPLACES the section wholesale — an instance
 *  left out of the map is deleted, an empty map deletes the whole section. */
export interface LLMFullConfigRequest {
  default_model?: string
  anthropic?: Record<string, ProviderConfigRequest>
  openai_compatible?: Record<string, ProviderConfigRequest>
  anthropic_compatible?: Record<string, ProviderConfigRequest>
  chatgpt?: Record<string, ProviderConfigRequest>
  kimi?: Record<string, ProviderConfigRequest>
  /** The llm.service_models section (ADR-131). Backend sentinel: a field
   *  ABSENT from the payload (undefined — dropped by JSON serialization)
   *  preserves the persisted pins; a present map REPLACES the section
   *  wholesale ({} clears it). The full-form save always transmits it. */
  service_models?: Record<string, string>
}

/** A model's capability flags: which features it supports. */
export interface ModelCapabilities {
  attachment: boolean
  reasoning: boolean
  temperature: boolean
  tool_call: boolean
}

/** A single model's configurable parameters returned by GetModelConfig.
 *  Effective values reflect an override when set, otherwise the built-in
 *  default; the Default* fields expose the factory defaults so the UI can show
 *  what would change. */
export interface ModelConfigResponse {
  model: string
  context_window: number
  output_limit: number
  tokenizer_type: string
  family: string
  protocol: string
  capabilities: ModelCapabilities
  default_context_window: number
  default_output_limit: number
  default_tokenizer_type: string
  default_family: string
  default_protocol: string
  default_capabilities: ModelCapabilities
  has_override: boolean
  has_protocol_override?: boolean
}

/** Per-model parameter overrides submitted from the Configure dialog.
 *  TokenizerType/Family/Protocol use '' as "inherit"; capabilities uses
 *  null/undefined as "inherit" (the backend stores the full set atomically). */
export interface ModelConfigRequest {
  context_window: number
  output_limit: number
  tokenizer_type: string
  family: string
  protocol: string
  capabilities?: ModelCapabilities | null
}

export interface SearchSettingsRequest {
  provider: string
  api_key: string
  base_url: string
}

export interface ProxySettingsResponse {
  enabled: boolean
  url: string
  bypass_list: string[]
  tls_cert_dir: string
}

export interface ProxySettingsRequest {
  enabled: boolean
  url: string
  bypass_list: string[]
  tls_cert_dir: string
}

export type GroupPolicy = 'allow' | 'user_confirm' | 'deny'

/** One security tool group's policy (mirrors backend GroupPolicyResponse). */
export interface SecurityGroupPolicy {
  policy: GroupPolicy
  /**
   * Regex patterns of shell commands forced to confirmation; execute group
   * only. Present-but-null for the other groups (the backend serializes the
   * key unconditionally so the execute group's explicit-empty choice
   * survives the round trip). Null and an empty list both mean "no
   * patterns" — the blocklist is user-authored and empty by default.
   */
  blocklist?: string[] | null
}

/** The closed set of shells the launch-shape override accepts (mirrors backend config). */
export type ShellExecShellKind = 'bash' | 'sh' | 'zsh' | 'ksh' | 'dash' | 'powershell' | 'pwsh'

/** One shell-exec tool's launch-shape override (mirrors backend ShellExecToolSettings). */
export interface ShellExecToolSettings {
  /**
   * argv template launching the agent's command; exactly one element equals
   * "{command}". Empty = built-in default launch shape.
   */
  command: string[]
  /** The shell the command text is written in; empty when there is no override. */
  shell: string
}

/** The shell_exec config section (mirrors backend ShellExecSettingsResponse). */
export interface ShellExecSettingsResponse {
  /** Consumed on Unix (bash_exec); inert elsewhere. */
  bash_exec: ShellExecToolSettings
  /** Consumed on Windows (posh_exec); inert elsewhere. */
  posh_exec: ShellExecToolSettings
}

/**
 * security.autonomy_mode — the unified autonomy posture replacing the former
 * Smart Approve flag + silent-mode master switch. Mirrors the backend enum
 * (config.AutonomyMode*): "standard" (every prompt reaches a human),
 * "assisted" (the strict judge resolves escalated calls), "silent"
 * (unattended operation via the silent_mode sub-policies).
 */
export type AutonomyMode = 'standard' | 'assisted' | 'silent'

/** One silent-mode sub-policy: a Mode drawn from that sub-policy's enum. */
export interface SilentSubPolicy {
  mode: string
}

/**
 * security.silent_mode — the silent-mode sub-policy container. It has no
 * master switch: the sub-policies are live only while the autonomy mode is
 * "silent" (see AutonomyMode) and inert otherwise. Mirrors the backend
 * SilentModeResponse.
 */
export interface SilentModeSettings {
  tool_confirm: SilentSubPolicy
  user_confirm: SilentSubPolicy
  step_limit: SilentSubPolicy
  ask_user: SilentSubPolicy
}

export interface SecuritySettingsResponse {
  /** The seven configurable tool groups (the reserved "system" group is never sent). */
  groups: Record<string, SecurityGroupPolicy>
  auto_approve_workspace_writes: boolean
  /**
   * The unified autonomy posture (security.autonomy_mode). Replaces the
   * former smart_approve flag and the silent_mode.enabled master switch.
   */
  autonomy_mode: AutonomyMode
  /** Read-only: whether the strict judge is operational. Sent by the backend. */
  judge_available?: boolean
  /**
   * Silent-mode posture. The backend always sends it; it is optional here so a
   * payload without it still type-checks (consumers fall back to the documented
   * defaults). It must be echoed back on every save or the update would reset it.
   */
  silent_mode?: SilentModeSettings
}

// --- Model Profiles profiles ---
// Wire types for the profile CRUD API (GetModelProfiles / CreateModelProfile /
// UpdateModelProfile / DeleteModelProfile / SelectModelProfile). The ModelProfilesEssentialTools /
// ModelProfilesSystemPrompt / ModelProfilesSampling / ModelProfilesLoopHardening / ModelProfilesContext interfaces below
// double as the form views used by the settings sections.

/** One pin-able built-in tool with its registry description (tooltip text). */
export interface ModelProfilesBuiltinTool {
  name: string
  description: string
}

/** A workflow cluster of built-in tools pinned together as one atomic entry. */
export interface ModelProfilesToolGroup {
  id: string
  title: string
  description: string
  tools: string[]
}

export interface ModelProfilesEssentialTools {
  enabled: boolean
  always_present: string[]
  /** Replace builtin tool descriptions with one-line compact variants. */
  compact_descriptions: boolean
  /**
   * Keep the waiting tools (`wait`, `wait_for_one`, `wait_for_all`) in the advertised
   * tool set while the Model Profiles master toggle is on — with or without narrowing:
   * true keeps them through the narrowing even unpinned, false strips them (overriding
   * an always_present pin); the knob alone governs them. Resolved value (an absent YAML
   * key means true). The picker never offers the three tools (a pin would be inert in
   * either state).
   */
  wait_tools: boolean
  /**
   * Read-only: protected orchestration tools the backend always keeps
   * regardless of any selection. The UI unions them into the displayed
   * always-present list and renders them as locked chips; ignored on write.
   */
  protected_tools: string[]
  /**
   * Read-only picker universe: every registered built-in tool that is neither
   * MCP-sourced, goal-mode-only nor one of the three knob-governed wait tools
   * (`wait_tools` alone decides whether they are advertised, so a pin would be
   * inert in every state). Like the first two they are "pin-free": MCP tools
   * are always kept, goal-mode tools are stripped before any selection runs,
   * the wait tools follow the knob. Sorted by
   * name, each with its registry description. It still contains the
   * always-protected tools (protected_tools), which the selection always keeps,
   * so the picker must subtract the already-allowed set (always_present, into
   * which the backend unions the protected set) before offering an entry.
   * Ignored on write.
   */
  builtin_tools: ModelProfilesBuiltinTool[]
  /**
   * Read-only: workflow clusters (plan, subagents) whose members are pinned
   * together. The picker offers each as one atomic entry and renders the
   * cluster description + member list in its hover tooltip; ignored on write.
   */
  tool_groups: ModelProfilesToolGroup[]
}

export interface ModelProfilesSystemPrompt {
  lite: boolean
  few_shot: boolean
  reasoning_scaffold: boolean
}

export interface ModelProfilesSampling {
  enabled: boolean
  temperature: number
  top_p: number
  top_k: number
  repetition_penalty: number
  /** 0 = inherit the vendor preset (field not sent). Qwen card: 0–2. */
  presence_penalty: number
  reasoning_effort: string
}

export interface ModelProfilesLoopHardening {
  enabled: boolean
  repeat_nudge_threshold: number
  parse_error_abort_threshold: number
  fruitless_nudge_threshold: number
  fruitless_abort_threshold: number
  same_tool_repeat_nudge_threshold: number
}

/** Context-management variant: aggressive compaction/pruning/reserve tuning. */
export interface ModelProfilesContext {
  enabled: boolean
  compaction: {
    keep_last: number
    block_size: number
    trigger_percent: number
  }
  tool_output_keep_last_n: number
  output_token_reserve: number
}

/** Profile origin: shipped catalog entries are read-only, custom ones are user-created. */
export type ModelProfileKind = 'predefined' | 'custom'

/** One catalog profile: stable id, display name, kind, and the 26 knob values. */
export interface ModelProfile {
  id: string
  name: string
  kind: ModelProfileKind
  values: ModelProfileValues
}

/** The 26 knob values of one profile (the master enabled toggle is config.yaml's model_profiles.enabled, not a profile value). */
export interface ModelProfileValues {
  essential_tools: ModelProfilesEssentialToolsValues
  system_prompt: ModelProfilesSystemPrompt
  sampling: ModelProfilesSampling
  loop_hardening: ModelProfilesLoopHardening
  context: ModelProfilesContext
}

/** Value part of the always-present variant (the picker universe lives on ModelProfilesResponse). */
export interface ModelProfilesEssentialToolsValues {
  enabled: boolean
  always_present: string[]
  compact_descriptions: boolean
  /** Keep `wait` / `wait_for_one` / `wait_for_all` advertised while the master toggle is on (narrowing-independent). */
  wait_tools: boolean
}

/** Partial update for updateModelProfile: absent fields keep their stored value. */
export interface ModelProfileUpdateRequest {
  name?: string
  config?: ModelProfileValues
}

/** The profile catalog view returned by GetModelProfiles. */
export interface ModelProfilesResponse {
  /** Master Model Profiles toggle (config.yaml model_profiles.enabled) reported verbatim — it
   *  is NOT a value of any profile. False when config is not yet initialized. */
  enabled: boolean
  profiles: ModelProfile[]
  /** Stored active profile id (verbatim, may dangle; warnings explain the fallback). */
  active_id: string
  /** Normalized default-model match against the predefined slugs; null when nothing matches. */
  suggested_profile_id: string | null
  /** Read-only picker universe (every registered built-in that is neither MCP-sourced, goal-mode-only nor one of the three knob-governed wait tools — `wait_tools` alone governs them), sorted by name. */
  builtin_tools: ModelProfilesBuiltinTool[]
  /** Workflow clusters offered as atomic picker entries. */
  tool_groups: ModelProfilesToolGroup[]
  /** Orchestration tools the backend always keeps (rendered as locked chips). */
  protected_tools: string[]
  /** Store/resolver warnings plus one-shot notices. */
  warnings: string[]
}

export interface ToolInfo {
  name: string
  description: string
  source: string
  /** Capability group (e.g. "execute", "local_read") — system tools are never listed. */
  group: string
  /** Effective group policy ("allow"|"user_confirm"|"deny"); display-only, not editable per tool. */
  policy: string
}

// --- MCP types ---

/** Per-context activation mode of a capability (MCP server, skill or subagent
 *  profile): "auto" (always on in that context), "manual" (only after a
 *  /server-name mention) or "disabled" (never advertised there). The same
 *  enum backs config.ValidMCPServerMode on the backend — the capabilities
 *  section deliberately has no enum of its own. */
export type MCPServerMode = 'auto' | 'manual' | 'disabled'

export interface MCPServerConfig {
  transport: string
  command: string
  args: string[]
  env: Record<string, string>
  url: string
  headers: Record<string, string>
  /** Initialization handshake timeout (initialize + tools/list) as a Go
   *  duration string (e.g. "30s"), applied to both transports. Empty selects
   *  the backend default (60s); when set it must parse and be positive. */
  timeout: string
  /** Single tools/call invocation timeout as a Go duration string (e.g. "2m"),
   *  applied to both transports. Empty inherits `timeout`; when set it must
   *  parse and be positive. */
  call_timeout: string
}

export interface MCPServerStatus {
  name: string
  transport: string
  connected: boolean
  /** Degraded-but-reachable state: the server answered but is misbehaving
   *  (e.g. it has been timing out back-to-back). Distinct from `connected`
   *  (down) and `starting` (initializing). Optional so older payloads that
   *  predate the flag stay valid. */
  unhealthy?: boolean
  starting: boolean
  tool_count: number
  tools: string[]
  error?: string
  /** The MCP protocol revision negotiated for the live connection
   *  ("2026-07-28" and later = stateless era; earlier dates = initialize
   *  era). Mirrors the backend's embedded mcp.ServerStatus.ProtocolVersion:
   *  filled while connected, reset on every close, omitted for a server
   *  that never completed its handshake (never-connected entries and the
   *  config-only entries the status merge synthesizes). Informational only —
   *  rendered as a small secondary badge beside the transport badge on the
   *  MCP settings server card (ADR-150 Layer 2 render of the Layer 1 wire
   *  field); an omitted field renders no badge. */
  protocol_version?: string
  /** Configured per-context activation modes ("auto" | "manual" | "disabled";
   *  capabilities.mcp.<name>). Always set by GetMCPStatus, including on the
   *  synthetic `_gateway` startup placeholder (auto/auto). A server disabled
   *  in BOTH contexts is inert, not broken: the backend neutralizes its live
   *  status (no error/flags) and the card renders it neutrally. A single
   *  disabled context keeps the server live for the other one. */
  chat_mode: MCPServerMode
  code_mode: MCPServerMode
}

/** Secret-free identity of one configured MCP server for the chat input's
 *  `/`-completion and the send path (GetMCPMentionableServers): name plus the
 *  per-context activation modes, nothing else — command args, env and headers
 *  can embed secrets and are excluded by construction. */
export interface MCPMentionableServer {
  name: string
  chat_mode: MCPServerMode
  code_mode: MCPServerMode
}

// --- Capabilities types ---

/** The per-context activation modes of one capability entry (skill, subagent
 *  profile or MCP server) — the wire shape of CapabilitiesInfo entries. Both
 *  fields are always populated with canonical enum values ("auto" resolves a
 *  missing config entry), never undefined. */
export interface CapabilityModes {
  chat_mode: MCPServerMode
  code_mode: MCPServerMode
}

/** The three capability sections GetCapabilityModes returns, keyed by
 *  capability name (skills: Agent Skill names, agents: Subagent Profile
 *  names, mcp: configured MCP server names). Hidden agents never appear —
 *  the backend lists only visible profiles, mirroring ListAgents. */
export interface CapabilitiesInfo {
  skills: Record<string, CapabilityModes>
  agents: Record<string, CapabilityModes>
  mcp: Record<string, CapabilityModes>
}

/** Section identifier accepted by updateCapabilityModes — mirrors the
 *  backend's CapabilitySection* constants. */
export type CapabilitySection = 'skills' | 'agents' | 'mcp'

// --- Blackboard Viewer types ---

export interface BlackboardState {
  task_id: string
  session_id: string
  status: string
  original_request: string
  plan?: BlackboardPlan
  step_results: Record<string, BlackboardStepResult>
  reflections: BlackboardReflection[]
  facts: BlackboardFact[]
  attachments: BlackboardAttachment[]
  final_output?: string
}

/** Committed attachment (flushed from pending on SendMessage). */
export interface BlackboardAttachment {
  id: string
  original_name: string
  format: string
  size_bytes: number
  attached_at: string
}

export interface BlackboardPlan {
  steps: BlackboardPlanStep[]
}

export interface BlackboardPlanStep {
  id: string
  summary: string
  description: string
  depends_on: string[]
}

export interface BlackboardStepResult {
  step_id: string
  summary: string
  error?: string
}

export interface BlackboardReflection {
  summary: string
  hypotheses?: string[]
  suggested_action?: string
  reasoning?: string
  failure_analysis?: string
  root_cause?: string
  action_plan?: string
  timestamp: string
}

export interface BlackboardFact {
  keywords: string[]
  content: string
  author: string
}

// ---------------------------------------------------------------------------
// RESEARCH mode (mirrors core/research model + backend DTOs)
// ---------------------------------------------------------------------------

/** Lifecycle status of a hypothesis (see core/research HypothesisStatus). */
export type HypothesisStatus =
  | 'open'
  | 'in-progress'
  | 'confirmed'
  | 'refuted'
  | 'cancelled'

/** Category of a research-log entry (see core/research LogKind). */
export type LogKind = 'experiment' | 'decision' | 'status_change' | 'note'

/**
 * Iteration decision vocabulary from the research methodology
 * (research-decision skill): after each experiment the researcher chooses
 * continue / pivot / kill / fork. Unlike the status, the backend stores the
 * card's Decision field verbatim (no validation), so a card may carry a
 * legacy free-text value — node/draft/update fields stay `string` and only
 * the editor's option list is fixed (see hypothesisDecision.ts).
 */
export type HypothesisDecision = 'continue' | 'pivot' | 'kill' | 'fork'

export interface HypothesisNode {
  id: string
  title: string
  status: HypothesisStatus | string
  parents?: string[]
  timebox?: string
  result?: string
  /** Long-form card sections (verbatim Markdown bodies, core/research). */
  statement?: string
  verification_criterion?: string
  experiment_notes?: string
  /** Iteration decision (continue / pivot / kill / fork); '' while undecided. */
  decision?: string
}

export interface HypothesisEdge {
  from: string
  to: string
}

export interface HypothesisGraph {
  nodes: HypothesisNode[]
  edges: HypothesisEdge[]
}

export interface ResearchBrief {
  id: string
  title: string
  status?: string
  problem_domain?: string
  quarter?: string
  researchers?: string
  related_researches?: string
  research_question?: string
  success_criteria?: string
}

export interface ResearchIndexEntry {
  id: string
  title?: string
  path?: string
}

export interface ResearchMetrics {
  total: number
  by_status: Record<string, number>
  confirmation_rate: number
  depth: number
  breadth: number
  active_front?: string[]
}

/** A single timestamped entry in a project's log.md (see core/research
 *  ResearchLogEntry). Mirrors the backend DTO field-for-field. */
export interface ResearchLogEntry {
  id: string
  kind: LogKind
  hypothesis_id?: string
  message: string
  created_at: string
}

export interface ResearchProject {
  id: string
  brief: ResearchBrief
  graph: HypothesisGraph
  metrics: ResearchMetrics
  prior_art_count: number
  has_report: boolean
  log: ResearchLogEntry[]
}

export interface ResearchRoot {
  path: string
  index: ResearchIndexEntry[]
  projects: ResearchProject[]
  /** The active R-NNN (latest index entry, else highest-numbered project).
   *  Single source of truth shared with the orchestrator's research context.
   *  Empty when no project exists yet. */
  active_project_id?: string
}

/** View model for GetResearchStatus: enabled flag + parsed research root. */
export interface ResearchStatus {
  enabled: boolean
  project_id: string
  research_root: string
  root?: ResearchRoot
  /** Pinned research projects — brief paths, research-root-relative with
   *  forward slashes (`R-NNN-<slug>/brief.md`), mirrored from the persisted
   *  project pins. Optional on the wire (older payloads omit it); the RPC
   *  boundary normalizes it to `[]`. */
  pinned_research?: string[]
  /** Pinned hypothesis cards keyed by hypothesis id (H-NNN): each entry
   *  lists the pinned card paths (`R-NNN-<slug>/hypotheses/H-NNN.md`) —
   *  the same H-NNN exists across R-NNN projects, so one key can carry
   *  cards from several research projects. Optional on the wire; the RPC
   *  boundary normalizes it to `{}`. */
  pinned_hypotheses?: Record<string, string[]>
  /** Pre-rename research roots detected on disk (`<workspace>/.research`,
   *  written by older builds) — the checkout's and the active-session
   *  workspace's, deduplicated, checkout first. Non-empty while a rename
   *  to the canonical `<workspace>/research` is pending; the Research
   *  panel then shows a migration notice instead of its content. Optional
   *  on the wire (older payloads omit it); the RPC boundary normalizes it
   *  to `[]`. */
  legacy_research_roots?: string[]
}

/** Lightweight response for GetResearchGraph: only the hypothesis graph,
 *  metrics, and report flag for a single project — no brief, index, or root
 *  metadata. Used by the incremental file-change update path. */
export interface ResearchGraphResponse {
  project_id: string
  graph: {
    nodes: HypothesisNode[]
    edges: HypothesisEdge[]
  }
  metrics: {
    total: number
    by_status: Record<string, number>
    confirmation_rate: number
    depth: number
    breadth: number
    active_front?: string[]
  }
  has_report: boolean
  log: ResearchLogEntry[]
}

/** Recommended next research action kinds (mirrors core/research ActionKind). */
export type ResearchActionKind =
  | 'research-init'
  | 'research-hypothesis'
  | 'research-experiment'
  | 'research-decision'
  | 'research-synthesis'

/** Recommended next research action for the active project's current phase
 *  (mirrors backend ResearchNextStepDTO). `target` is the hypothesis ID the
 *  action operates on, or empty when the action is not hypothesis-scoped. */
export interface ResearchNextStep {
  project_id: string
  action: ResearchActionKind
  target?: string
  reason: string
  skill: string
}

/** Editable draft of a hypothesis card's mutable fields (title / parents /
 *  status / decision / statement / verification criterion / experiment
 *  notes / timebox / result), held between user edits and an explicit Save.
 *  `parents` is the raw comma-separated input from the card's field — the
 *  change-set derivation parses it into ids before sending. UI-level view
 *  model: lives here (not in a component file) because it is persisted in the
 *  research store so an unsaved draft survives workspace remounts (floating
 *  viewer auto-collapse, tab switches). */
export interface HypothesisDraft {
  title: string
  parents: string
  status: string
  decision: string
  statement: string
  verification_criterion: string
  experiment_notes: string
  timebox: string
  result: string
}

/** Structured field update for an existing hypothesis card (mirrors backend
 *  HypothesisUpdateFields). Omit a field (leave it undefined) to leave it
 *  unchanged; set it to an empty string to clear it. */
export interface HypothesisUpdateFields {
  title?: string
  status?: HypothesisStatus
  result?: string
  timebox?: string
  decision?: string
  statement?: string
  verification_criterion?: string
  experiment_notes?: string
  /** Replaces the card's parent set; validated server-side (existence, no
   *  self-reference, no cycle) before any write. An empty array clears it. */
  parents?: string[]
}

/** Structured input for creating a new hypothesis card (mirrors backend
 *  NewHypothesisCard). The card's identifier is assigned by the backend. */
export interface NewHypothesisCard {
  title: string
  statement?: string
  verification_criterion?: string
  timebox?: string
  parents?: string[]
}

// --- Specs panel: the framework-aware SDD model ---
//
// The backend no longer knows a specification layout: it detects WHICH SDD
// frameworks are installed in the workspace, resolves the operator's active
// one, and parses that framework's DECLARED tree. Everything the panel
// renders — sections, node labels, finding labels/messages, lifecycle
// actions — arrives in this payload, so adding a framework is a YAML
// document and never a frontend change. These types mirror backend
// SpecsStatusDTO and its siblings (backend/frontend_api_sdd.go).

/** One installed skill that recognised a framework. */
export interface SDDMatchedSkill {
  name: string
  dir: string
  /** Discovery tier the skill was found in: project | global | user. */
  scope: string
}

/** One detected SDD framework: the definition's identity plus the evidence
 *  that recognised it. `id` is the stable selection key the operator's
 *  persisted choice stores. */
export interface SDDFramework {
  id: string
  label: string
  description?: string
  docs_url?: string
  /** Where the definition came from: builtin | global | project. */
  origin: string
  /** Strongest skill-discovery tier among the matched skills. */
  scope: string
  /** A declared root or marker exists in the parsed workspace. */
  tree_present: boolean
  root_present: boolean
  marker_present: boolean
  skills: SDDMatchedSkill[]
}

/** One declared framework root and its presence. */
export interface SDDRoot {
  id: string
  /** Workspace-relative, slash separated. */
  path: string
  label?: string
  required: boolean
  present: boolean
}

/** One checkbox item of a task-list document. */
export interface SDDTaskItem {
  text: string
  done: boolean
}

/** One navigation-table row of an index document. */
export interface SDDIndexTask {
  task: string
  specs: string[]
}

/** One parsed concept instance that is a file. `path` is WORKSPACE-relative
 *  (the path a file viewer opens). Only the extractions the framework's
 *  concept declares are populated, so an unextracted field stays empty. */
export interface SDDDocument {
  path: string
  root: string
  concept: string
  label?: string
  section?: string
  name: string
  /** Leading numeric token of the name ("106" for 106-specs-panel.md). */
  number?: string
  slug: string
  title?: string
  /** Title with the document's own identity prefix removed. */
  display_title?: string
  /** Git-derived add date (YYYY-MM-DD) of a decision document; absent when
   *  the file is uncommitted or the workspace has no git history. */
  date?: string
  headings: string[]
  key_files: string[]
  cross_refs: string[]
  frontmatter?: Record<string, string>
  status?: string
  superseded_by?: string
  purpose?: string
  requirements: string[]
  scenarios: string[]
  deltas: string[]
  principles: string[]
  user_stories: string[]
  task_items: SDDTaskItem[]
  tasks: SDDIndexTask[]
  /** Declared `required` tokens this document does not satisfy. */
  missing: string[]
}

/** One rendered tree node: an intermediate folder, a document, or a
 *  DIRECTORY concept instance (a change folder, a feature folder). */
export interface SDDNode {
  /** Node identity — the workspace-relative path. */
  id: string
  /** folder | document | directory. */
  kind: string
  /** Workspace-relative, slash separated. */
  path: string
  label: string
  /** Concept kind for an instance; "" (or absent) for a folder. */
  concept?: string
  name: string
  parent?: string
  children: string[]
  /** Companion files the directory's concept declares but lacks. */
  missing?: string[]
}

/** One declared view section: `tree`, `findings` or `checks`. */
export interface SDDView {
  id: string
  label: string
  kind: string
  /** Top-level node ids of a tree section; empty for the model sections. */
  nodes: string[]
  /** Every node id the section owns (its concepts' instances plus their
   *  ancestor folders) — a tree section renders its OWN subtree through it
   *  instead of the shared forest. Absent for the model sections. */
  paths?: string[]
}

/** One failed DECLARED check. `kind` is the framework's own finding token —
 *  an open vocabulary, so no union: a framework the frontend has never heard
 *  of still renders its findings. */
export interface SDDFinding {
  kind: string
  /** Workspace-relative path the finding is about. */
  file: string
  /** The concrete observation, computed from the tree. */
  detail: string
  /** The check's declared operator-facing explanation; absent when the
   *  framework declares none. */
  message?: string
  severity: string
}

/** One declared lifecycle gesture. An action carrying a `concept` targets a
 *  NODE of that concept (node scope — Apply on a change, Plan on a feature);
 *  every other action is a panel-level gesture (the quick-actions row). */
export interface SDDAction {
  kind: string
  label: string
  skill?: string
  prompt?: string
  concept?: string
  /** Declared requirement tokens: `root`, `findings`, `concept:<kind>`,
   *  `companion:<kind>`, `absent:<kind>` — the five the loader accepts
   *  (`validActionRequirement`), matching the Go `Action.Requires` comment,
   *  ADR-126 and the DSL guide. The last two are what `unavailable_at` below
   *  reports per node. */
  requires: string[]
  /** Every declared requirement holds for the parsed tree. */
  available: boolean
  /** The declared `skill` resolves to an installed, callable skill — a SEPARATE
   *  fact from `available`, because a framework whose declared skill set is only
   *  partially installed (detection matches `all_of` plus one `any_of`) leaves a
   *  gesture inert on a perfectly built tree. Absent on an older payload reads
   *  as available. */
  skill_available?: boolean
  /** Node paths where a per-node gate (`companion:`/`absent:`) does NOT hold:
   *  `available` answers "could this gesture apply anywhere?", this answers
   *  "does it apply HERE?" — a node listed here renders the action disabled. */
  unavailable_at?: string[]
}

/** Aggregated model sizes for badges and filters. */
export interface SDDCounts {
  documents: number
  findings: number
  by_concept: Record<string, number>
  findings_by_kind: Record<string, number>
}

/** View model for GetSpecsStatus: which SDD frameworks are installed, which
 *  one is active, and that framework's parsed tree plus its declared
 *  actions. `present` is the VISIBILITY answer (sidebar gate on AND at least
 *  one framework detected) — not the tree state, which is `tree_present`.
 *  Every collection is non-nil on the wire; the RPC boundary re-normalizes
 *  defensively and recomputes the counts from the normalized model. */
export interface SpecsStatus {
  present: boolean
  tree_present: boolean
  /** Absolute path of the active framework's first PRESENT root ("" when
   *  nothing is active). */
  root: string
  /** Absolute workspace the tree was parsed in. */
  workspace: string
  /** Every recognised framework, in detection default order. */
  detected: SDDFramework[]
  /** The detected framework IDs accepted by SetActiveSDD in this workspace. */
  selectable_ids: string[]
  /** The active framework's id; "" when none is active. */
  active_id?: string
  /** The active framework's detection record (the matching `detected`
   *  element); absent when none is active. */
  active?: SDDFramework
  /** More than one selectable framework and no valid persisted choice. */
  selector_needed: boolean
  roots: SDDRoot[]
  documents: SDDDocument[]
  nodes: SDDNode[]
  views: SDDView[]
  findings: SDDFinding[]
  actions: SDDAction[]
  counts: SDDCounts
  /** Non-fatal diagnostics: operator DSL faults and parser read warnings. */
  warnings: string[]
}

/** One worktree of the active project's repository, enriched with the
 *  ownership metadata the Git panel's focus switcher renders: managed trees
 *  carry their owning session, and every entry knows whether it is the
 *  current focus target. */
export interface GitWorktree {
  path: string
  name: string
  /** "main" = the local checkout; "managed" = an app-managed session tree
   *  under <repo>/.worktrees; "external" = a user/tooling-created linked
   *  worktree outside the container. */
  kind: 'main' | 'managed' | 'external'
  branch?: string
  head: string
  detached?: boolean
  bare?: boolean
  locked?: boolean
  prunable?: boolean
  /** True for app-managed session trees. */
  managed: boolean
  /** True when branch checkout is refused (managed trees pin their branch
   *  to their owning session, ADR-080). */
  pinned: boolean
  /** Owning session of a managed tree (absent when no live session claims it). */
  session_id?: string
  session_name?: string
  /** True for the worktree the Git panel is currently focused on. */
  is_focus: boolean
}

/** The resolved Git-panel focus target — the worktree every git RPC
 *  currently operates on. */
export interface GitPanelFocus {
  path: string
  name: string
  kind: 'main' | 'managed' | 'external'
  branch?: string
  managed: boolean
  pinned: boolean
  session_id?: string
}

/** Well-known id of the "No Project" pseudo-project (CHAT mode). */
export const NO_PROJECT_ID = '__no_project__'

// ---------------------------------------------------------------------------
// Scheduled tasks (mirrors backend ScheduledTask* DTOs —
// backend/frontend_api_scheduled.go; see specs/contracts/desktop-frontend.md)
// ---------------------------------------------------------------------------

/** Recurrence cadence kind of a scheduled task. An empty kind (a nil/absent
 *  recurrence on the wire) is a ONE-SHOT: the task fires once at
 *  next_run_at and is then removed. */
export type ScheduledTaskRecurrenceKind = 'daily' | 'weekly' | 'monthly'

/** The schedule wire form — the mirror of the engine's recurrence blob.
 *  Field usage is kind-dependent: `time` carries the wall-clock, `weekdays`
 *  is weekly-only (0=Sunday..6=Saturday), `day_of_month` is monthly-only
 *  (1..31, clamped to the month by the backend). */
export interface ScheduledTaskRecurrence {
  readonly kind: ScheduledTaskRecurrenceKind
  /** Calendar step; absent on legacy schedules (every unit). */
  readonly interval?: number
  /** "HH:MM", 24-hour local wall-clock. */
  readonly time?: string
  /** weekly: 0=Sunday..6=Saturday. */
  readonly weekdays?: readonly number[]
  /** monthly: 1..31 (clamped to the month). */
  readonly day_of_month?: number
}

/** The frozen send-time workspace choice (ADR-091) — applied only to
 *  sessions a firing creates. */
export interface ScheduledTaskWorkspace {
  readonly branch: string
  readonly create_branch: boolean
  readonly start_point: string
}

/** One frozen session-scoped auxiliary working directory, inserted into the
 *  firing's target session best-effort. */
export interface ScheduledTaskWorkDir {
  readonly path: string
  readonly description?: string
}

/** One frozen attachment chip — metadata only: the converted markdown and
 *  the image base64 never cross the RPC boundary (they live in the params
 *  blob the engine replays; the update keeps chips by `id`). */
export interface ScheduledTaskAttachment {
  readonly id: string
  readonly original_name: string
  /** Document extension or image media subtype. */
  readonly format: string
  readonly is_image: boolean
  readonly size_bytes: number
  /** JPEG data URI for image chips. */
  readonly thumbnail?: string
}

/** Sanitized view of a task's frozen send bundle — everything the edit
 *  dialog needs to round-trip the task except the frozen content. */
export interface ScheduledTaskParams {
  readonly active_skills: readonly string[]
  readonly active_agents: readonly string[]
  readonly active_mcp_servers: readonly string[]
  readonly model_override: string
  readonly reasoning_effort: string
  readonly workspace?: ScheduledTaskWorkspace
  readonly workdirs: readonly ScheduledTaskWorkDir[]
  readonly attachments: readonly ScheduledTaskAttachment[]
}

/** Terminal status of one dispatch attempt (the run ledger's CHECK values). */
export type ScheduledRunStatus = 'dispatched' | 'failed' | 'skipped'

/** One dispatch-attempt ledger row (ListScheduledTaskRuns element). */
export interface ScheduledRunInfo {
  readonly id: string
  readonly task_id: string
  /** The session the send landed in (empty when none was created). */
  readonly session_id: string
  /** RFC3339 timestamp of the attempt. */
  readonly started_at: string
  readonly status: ScheduledRunStatus
  /** Failure reason, present only on failed attempts. */
  readonly error?: string
}

/** Aggregated run ledger of one task (the list card's summary view):
 *  attempt counts by terminal status plus the newest attempt. */
export interface ScheduledRunSummary {
  readonly total: number
  readonly dispatched: number
  readonly failed: number
  readonly skipped: number
  readonly last?: ScheduledRunInfo
}

/** One task of GetScheduledTasks (the list-card view). A nil `next_run_at`
 *  (absent on the wire) means "parked" — not currently scheduled. */
export interface ScheduledTaskInfo {
  readonly id: string
  readonly project_id: string
  readonly name: string
  readonly message_text: string
  /** First/next firing, RFC3339. Absent when the task is parked. */
  readonly next_run_at?: string
  /** Absent for a one-shot task. */
  readonly recurrence?: ScheduledTaskRecurrence
  readonly single_session: boolean
  readonly pinned: boolean
  readonly created_at: string
  /** Newest previous firing, RFC3339. Absent before the first firing. */
  readonly last_run_at?: string
  readonly runs: ScheduledRunSummary
  readonly params: ScheduledTaskParams
}

/** One file that could not be frozen at create/update time. Partial success
 *  is by design (the AttachFiles contract): a failed pick never blocks the
 *  others; the UI surfaces the failures and the task stands with the
 *  successfully frozen set. */
export interface ScheduledAttachmentFailure {
  readonly path: string
  readonly error: string
}

/** The create/update return: the persisted task plus the per-file
 *  attachment-freeze failures. */
export interface ScheduledTaskSaveResult {
  readonly task: ScheduledTaskInfo
  readonly failed_attachments?: readonly ScheduledAttachmentFailure[]
}

/** The create/update payload: the task's schedule and frozen send.
 *  `next_run_at` is RFC3339 and names the FIRST firing (the UI derives it
 *  from the schedule); a nil/empty-kind `recurrence` is a one-shot. An empty
 *  `name` is derived from the message by the backend. Attachments freeze
 *  from three sources, merged ID-deduped: the retained set (update:
 *  `keep_attachment_ids` of the existing frozen attachments), the origin
 *  session's pending snapshot (`origin_session_id`), and
 *  `new_attachment_paths` converted at save time. */
export interface ScheduledTaskInput {
  project_id: string
  name: string
  message_text: string
  next_run_at: string
  recurrence?: ScheduledTaskRecurrence
  single_session: boolean
  active_skills: string[]
  active_agents: string[]
  active_mcp_servers: string[]
  model_override: string
  reasoning_effort: string
  workspace?: ScheduledTaskWorkspace
  workdirs: ScheduledTaskWorkDir[]
  keep_attachment_ids?: string[]
  origin_session_id?: string
  new_attachment_paths?: string[]
}
