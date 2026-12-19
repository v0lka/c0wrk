import type { ProjectInfo, VectorIndexStatus, PasteKind, CompactionAvailability } from '@/types/models'
import { isObj, has, isArrayOf } from '@/types/guards'
// Tab id + runtime guard come from the settings store — the single runtime
// source of the tab set (no cycle: that store imports zustand only).
import { isSettingsTab, type SettingsTab } from '@/stores/settingsStore'
// Type-only + guard import from the answer-present API module (no import
// cycle: that module reads types/guards and lib/logger only). The row type
// and its boundary guard are shared by the RPC envelope and the session
// event payload (ADR-154), so a single definition stays authoritative.
import { isAnswerPresentationRow, type AnswerPresentationRow } from '@/api/answerPresent'

// Re-export isObj/has from guards for backward compatibility
export { isObj, has }

// Typed event system — session-scoped and global event payloads and maps

// --- Session event payload interfaces ---

export interface RoutingData { domain: string; complexity: string; mode: string }

export interface ToolCallData {
  tool_call_id?: string; step: number; tool: string; args: string
  parsed_args?: Record<string, unknown>; plan_step_id?: string
  source?: string; call_idx?: number; retry_attempt?: number
  /** Original file name for read_attachment (resolved by the backend so cards
   *  render the name after restart, when the frontend cache is empty). */
  attachment_name?: string
}

export interface ToolResultData {
  tool_call_id?: string; step: number; result_len: number; result: string
  result_preview?: string; plan_step_id?: string
  call_idx?: number; retry_attempt?: number
  /** True when the tool call finished with an error (backend emitter flag). */
  error?: boolean
  /** Typed error class of an error result (ADR-137), present only when
   *  `error` is true: `invalid_call` = rejected before the tool ran (fix the
   *  arguments — the card renders the exclamation glyph), `execution` = the
   *  tool ran and failed (the red X). Absent on success; on an error result an
   *  unknown wire value is dropped by `toolResultErrorKind` (the single
   *  sanctioned read — the guard below stays a pure predicate) rather than
   *  trusted. */
  error_kind?: ToolErrorKind
  /** Per-image UI payloads when the tool returned image blocks (an image
   *  read_file on a vision-capable model, an MCP image content): one entry per
   *  block — media type, decoded dimensions and a 64px JPEG data-URI
   *  thumbnail, NEVER the full image bytes. Absent on every text-only result
   *  (sessions recorded before the field existed keep rendering their textual
   *  body). An unknown-shaped array is dropped by `toolResultImages` (the
   *  single sanctioned read — the guard above stays a pure predicate). */
  images?: ToolResultImage[]
}

/** One per-image UI payload on a `tool_result` event (the backend emitter's
 *  StoredImageMetadata pattern — `backend/session/emitter.go`
 *  `toolResultImageInfo`). `width`/`height` are absent when the emitter could
 *  not decode the dimensions; `thumbnail` is always a `data:image/jpeg`
 *  data-URI on a surviving entry (an undecodable block is dropped by the
 *  sanitizer, never rendered as a broken image). */
export interface ToolResultImage {
  media_type: string
  width?: number
  height?: number
  thumbnail: string
}

/** The two documented tool-result error classes (backend emitter, ADR-137). */
export type ToolErrorKind = 'invalid_call' | 'execution'

/** The one class the tool card renders differently (`!` instead of the red
 *  X) — derived from ToolErrorKind so the two can never drift apart. */
export type InvalidCallErrorKind = Extract<ToolErrorKind, 'invalid_call'>

export interface ThoughtData { step_num: number; content: string; reasoning?: string; plan_step_id?: string }
export interface StepData { step_num: number }
/** Payload of the session-scoped `error` event (backend ErrorData,
 *  backend/session/events.go): `error` is always present on the wire (no
 *  omitempty); `session_id` is declared optional because its guard stays
 *  tolerant of absence (Wails serialization edge cases) — a consumer reading
 *  it does so behind a presence check (CS #31: the type must not promise
 *  more than the guard enforces). */
export interface ErrorData { error: string; session_id?: string }

export interface PlanStepData { id?: string; description: string; summary?: string; status: string; depends_on?: string[] }

export interface PlanData {
  step_count: number; steps?: PlanStepData[]; progress?: number
  current_step_index?: number; completed_count?: number; total_count?: number
}

export interface PlanStepStartData {
  step_id: string; description: string; summary?: string
  /** The delegated step's honored profile model pin (ADR-122) — additive,
   *  absent for inline steps / synthesized starts (badge stays hidden). */
  model?: string
}
export interface PlanStepCompleteData { step_id: string; success: boolean; duration: number; error?: string; progress?: number; current_step_index?: number; completed_count?: number; total_count?: number }
/** Cooperative pause checkpoint: mirrors plan_step_complete's shape minus the
 *  `success` field — a pause is a recoverable state, NOT a completion
 *  (completed_count is untouched; a Resume re-enters the step). */
export interface PlanStepPausedData { step_id: string; duration: number; error?: string; progress?: number; current_step_index?: number; completed_count?: number; total_count?: number }

/** Which kind of HITL prompt a hitl_resolved event settles. Values mirror the
 *  frontend message types so the handler can locate the exact card. */
export type HitlResolvedKind =
  | 'tool_confirm'
  | 'ask_user'
  | 'step_limit'
  | 'plan_review'
  | 'goal_proposal'
  | 'goal_suggestion'
  | 'mcp_input'

/** Payload of the `hitl_resolved` session event: broadcast to EVERY surface
 *  (desktop webview plus all web-access tabs) when a pending HITL prompt is
 *  consumed by the first responder. A surface that did not perform the
 *  resolution retires its card on this event instead of waiting for the next
 *  session-switch / focus-resync reconcile, and a surface that raced the
 *  resolution converges on the EFFECTIVE decision (the first responder's
 *  answer) rather than its own local guess. `id` is the confirm_id
 *  (tool_confirm) or request_id (every other kind). `decision` is the wire
 *  decision string; empty/absent when the prompt was consumed without a user
 *  answer. Transient (not persisted). */
export interface HitlResolvedData {
  kind: HitlResolvedKind
  id: string
  decision?: string
}

export interface ToolConfirmData {
  confirm_id: string
  tool: string
  args: string
  reasoning?: string
  /** tool_call_id of the triggering tool_call, for precise correlation. */
  tool_call_id?: string
  /** True when the strict automatic judge (Smart Approve) already evaluated
   *  this call; the advisory "Ask Agent" button should be hidden. */
  disable_judge?: boolean
}

export interface AskUserOption {
  label: string; value: string
  /** Optional one-line hint rendered under the option label in the form. */
  description?: string
}
export interface AskUserQuestion {
  id: string; question: string
  options: AskUserOption[]
  multi_select?: boolean; recommended?: string[]
}
export interface AskUserData { request_id: string; questions: AskUserQuestion[] }
export interface StepLimitData { request_id: string; current_step: number; max_steps: number; reason?: string }

/**
 * Payload of the session-scoped `mcp_input` event (backend MCPInputPayload,
 * backend/session/events.go; ADR-151): an MCP server's form-mode elicitation
 * question — one event per question (the fl1nt seam calls the host once per
 * elicitation request, in the server's deterministic id order), blocking the
 * tool call until the user answers on the `mcp_input_response` event.
 * Transient (not persisted — the resurfacing path is the GetPendingActions
 * sweep, like tool_confirm).
 *
 * UNTRUSTED CHANNEL: `message` and `schema` are server-authored content (an
 * MCP server can ask anything); the engine caps them (message ≤8KiB, schema
 * ≤64KiB) before this payload is built, and the frontend renders them as
 * plain inert text — never markdown. `schema` is the JSON Schema of the
 * expected answer as RAW JSON TEXT (not a parsed object).
 */
export interface MCPInputData {
  request_id: string
  /** The asking MCP server's name, so one handler can attribute and render questions from many servers. */
  server: string
  /** The server's human-readable explanation of what is being asked and why (engine-capped at 8KiB). */
  message: string
  /** The JSON Schema of the expected answer, as raw JSON text (engine-capped at 64KiB). */
  schema: string
}

/** The network data-flow a shell-exec (bash_exec/posh_exec) autonomy decision
 *  adjudicated — WHICH flow the deterministic analysis proved, the resolved
 *  egress host(s), and the affected local operands. It makes a silent-mode
 *  network read diagnosable: the card can name the flow ("Download cradle" vs
 *  "External-content ingest") and the host instead of leaving the operator to
 *  decode a bare effect signature. Mirrors Go `coretools.NetworkDecision`.
 *  Present only on a network-touching shell decision; absent for non-network
 *  calls and non-tool gates. */
export interface NetworkDecisionData {
  /** The flow the analysis established: "cradle" (network→code-execution — a
   *  canonical control), "ingest" (network→filesystem — hard but
   *  non-canonical, judge-clearable), or "fetch" (a clean network read that
   *  persisted/executed nothing). */
  readonly flow: string
  /** True only for a cradle — a proven control a host must never
   *  auto-override. False for an ingest and a clean fetch. */
  readonly canonical?: boolean
  /** Resolved egress hosts (scheme/path/port stripped). Empty when the
   *  analyzer could not resolve a literal host. */
  readonly hosts?: string[]
  /** Affected local operands of the flow — the files the network flow wrote
   *  (an ingest's persisted target, or the dropped payload a cradle runs).
   *  Empty for a clean fetch. */
  readonly operands?: string[]
}

/** One automatic (no-human) security decision taken under an automatic
 *  autonomy posture — silent (security.silent_mode) or assisted (a strict-judge
 *  DENY terminating a call before any card opened). `kind` is the gate
 *  resolved without a human: `tool_confirm` (a confirmation-gated call the
 *  registry decided in silent mode), `assisted_deny` (a strict-judge DENY that
 *  terminated a call in assisted mode), or `step_limit` (a step-limit boundary
 *  the backend decided). Non-blocking and persisted — the auditable trace of a
 *  gate a human would otherwise have answered (OWASP ASI10). Mirrors the Go
 *  `coretools.AutonomyDecision` payload. */
export interface AutonomyDecisionData {
  readonly kind: 'tool_confirm' | 'assisted_deny' | 'step_limit'
  /** The autonomy posture that decided: "assisted" | "silent". */
  readonly mode?: string
  /** The posture's sub-policy that decided (tool_confirm: judge|allow|deny —
   *  and user_confirm when the silent user_confirm refinement auto-approved a
   *  fail-closed CONFIRM; assisted_deny: judge — the strict judge IS the
   *  decider there; step_limit: auto or a pinned response). Guaranteed
   *  non-empty on every emitted decision: the host funnel
   *  (Manager.EmitAutonomyDecision) defaults an empty policy from the decision
   *  kind, so the audit trail always names the deciding mechanism. */
  readonly policy?: string
  /** The decision: allow|deny (tool_confirm) or allow_once|allow_more|allow_always|deny (step_limit). */
  readonly verdict: string
  /** Tool name for a tool_confirm decision; absent for step_limit. */
  readonly tool?: string
  /** Tool source ("core" or an MCP server name) for a tool_confirm decision. */
  readonly source?: string
  /** The deterministic effect signature of the analyzed shell call (mirrors Go
   *  coretools.AutonomyDecision.Signature): resolved driver binaries, canonical
   *  effects, fired criteria and the workspace-scoping marker. It rides
   *  shell-exec decisions and doubles as the silent-mode strict-judge
   *  memoization key, so an audit reader can tell which decisions adjudicated
   *  the same effect. Absent/empty for non-shell tools, failed analyses and
   *  non-tool gates (step_limit). */
  readonly signature?: string
  /** WHY the call/boundary was escalated (confirmation reason or circuit-breaker reason). */
  readonly reason?: string
  /** The deciding rationale (strict-judge reasoning, fail-closed cause, or the policy). */
  readonly justification?: string
  /** Step-limit boundary category: "budget" | "circuit_breaker". */
  readonly category?: string
  readonly current_step?: number
  readonly max_steps?: number
  /** The delegation or plan-step block whose executor took the decision
   *  (host-filled from the executor context). When present the card nests
   *  under that subagent/plan-step block in the chat instead of the main
   *  stream; absent for root-level decisions. */
  readonly plan_step_id?: string
  /** The network data-flow this shell-exec decision adjudicated (flow + host +
   *  operands); absent for non-network calls and step-limit gates. */
  readonly network?: NetworkDecisionData
}

export interface ContextFillData {
  fill_percent: number; used_tokens: number; max_tokens: number; status: string
  plan_step_id?: string
  /** Step-scoped event from the root conductor emitter (dynamic inline-step
   *  scope): the fill may be mirrored to the session-level status bar — the
   *  session_tokens re-broadcast lags one executor iteration. Never set for
   *  delegated subagent events. */
  session_root_mirror?: boolean
  session_input_tokens: number; session_output_tokens: number
  model: string; family: string
}

export interface ContextCompactionData { before_percent: number; after_percent: number; plan_step_id?: string }
/** Manual context compaction flow started (CompactSessionContext accepted). */
export interface CompactionStartedData { strategy: string }
/**
 * Manual context compaction flow reached a terminal state. Exactly one of
 * success / cancelled / error applies (success covers the nothing-to-compact
 * no-op too; cancelled when the user aborted — history untouched).
 * nothing_compacted is set when the strategy left the history unchanged (it
 * already fits within the compaction limits): the flow still succeeds, but no
 * marker row is persisted, the percentages are zero, and no context_compaction
 * card follows — the client must not wait for one; when the flow also did not
 * resume a task (idle session, no deferral), the client surfaces the
 * "Context already compacted" activity label instead. deferred_to_resume is
 * set when such a no-op hit a paused unfinished task: the flow armed the
 * orchestrator's one-shot resume compaction before auto-resuming, so the
 * card with the real numbers arrives from the resumed run (treat like
 * resumed). resumed reports whether the flow auto-resumed a task it had
 * paused; paused_without_resume is set when the task was left paused without
 * the flow's auto-resume — the auto-resume FAILED, or the flow honoured a
 * user-owned pause (never stolen; see the backend's session.pauseOwner) — a
 * paused checkpoint remains that the UI never saw (session_paused is
 * suppressed while compacting), so the client must re-apply the paused state.
 * compaction_availability is the post-flow per-strategy prediction recomputed
 * by the backend on the CURRENT history: whether each strategy would actually
 * shrink the dialogue now, plus its predicted reclaim. After a successful
 * compaction or a no-op outcome every strategy reports available=false; a
 * cancelled/failed flow carries the untouched history's own verdict. The
 * client refreshes the compact menu from it without a status refetch.
 */
export interface CompactionFinishedData {
  strategy: string; success: boolean; cancelled?: boolean; error?: string
  before_percent: number; after_percent: number; resumed?: boolean; paused_without_resume?: boolean
  nothing_compacted?: boolean; deferred_to_resume?: boolean; compaction_availability?: CompactionAvailability[]
}
export interface SessionTokensData {
  session_input_tokens: number; session_output_tokens: number; model: string; family: string
  fill_percent?: number; used_tokens?: number; max_tokens?: number
  /** Median end-to-end output-token throughput (tok/s) over the recent
   *  per-call window (last 64 calls; the backend omits the field below three
   *  samples). Absent on payloads that predate the metric. */
  median_output_tok_s?: number
  /** Per-call sample count behind median_output_tok_s. Absent on payloads that
   *  predate the metric. */
  tok_s_samples?: number
  /** Median per-call wall-clock duration (ms) over the recent per-call window
   *  (omitted below three samples). Absent on payloads that predate the metric. */
  median_call_ms?: number
  /** Session-cumulative mean per-call wall-clock duration (ms). Absent until a
   *  timed call has been observed. */
  mean_call_ms?: number
  /** Session-cumulative maximum per-call wall-clock duration (ms). Absent
   *  until a timed call has been observed. */
  max_call_ms?: number
  /** Session-cumulative count of timed LLM calls observed. Absent until a
   *  call has been observed. */
  call_count?: number
  /** Session-cumulative prompt-cache hit totals (input tokens served from the
   *  provider's prompt cache). Absent until a provider reports cache detail. */
  cached_input_tokens_total?: number
  /** Session-cumulative prompt-cache write totals (Anthropic-family only).
   *  Absent until a provider reports the counter. */
  cache_write_tokens_total?: number
  /** Session cache-hit rate: cached over observed per-call input tokens, in
   *  percent. Absent until input usage has been observed. */
  cache_hit_percent?: number
}
export interface AssistantChunkData { content: string; accumulated_content?: string; plan_step_id?: string }
/** Final assistant response for one executor step. `plan_step_id` is set when
 *  the answer belongs to a plan-step/subagent block (scoped emitter) rather
 *  than the Conductor's own turn — the frontend must nest it in that block,
 *  never in the root Conductor chat. */
export interface AssistantDoneData { content: string; input_tokens: number; output_tokens: number; plan_step_id?: string }
/** Payload of the terminal `task_cancelled` event (backend TaskCancelledData).
 *  The backend serializes `session_id` without omitempty, but no boundary
 *  guard validates the payload (the transport even permits payload-less
 *  delivery), so the type stays optional to match the unchecked reality —
 *  do not read it without a presence check (CS #21). */
export interface TaskCancelledData { session_id?: string }
export interface TaskCompleteData {
  session_id?: string; output?: string; routing_decision?: Record<string, unknown>
  /** Typed success contract: false for partial/failed/aborted executions delivered as task_complete. */
  success?: boolean
  /** Refines the outcome: 'full' | 'partial' | 'failed' | 'aborted'. */
  completion?: string
  /** The completion's durable final-answer identity (ADR-156) — the key the
   *  presentation controls on the final assistant message use. */
  answer_id?: string
  /** The task row the completion settled (continuations reuse one). */
  task_id?: string
}
/** `model` carries the profile's honored "provider/model" pin for the subagent
 *  badge; empty/absent = the session's active model (no badge). */
export interface SubAgentLaunchData { step_id: string; description: string; model?: string; plan_step_id?: string }
export interface SubAgentCompleteData { step_id: string; success: boolean; duration: number; error?: string; plan_step_id?: string }
/** Cooperative pause checkpoint for pure delegate runs (recoverable, not a
 *  failure — no success field; Resume restores the trajectory). For plan-step
 *  subagents the backend translator re-emits plan_step_paused instead. */
export interface SubAgentPausedData { step_id: string; duration: number }
/** Explicit settlement of a durable work unit the resume funnel will not
 *  relaunch (an abandoned in-flight unit → interrupted). Transient: the durable
 *  source is GetSessionRuntimeStatus.work_units. */
export interface WorkUnitSettledData { step_id: string; status: string; reason?: string }
export interface RetryData { attempt: number; max_attempts: number }
export interface StepRetryData { step_id: string; attempt: number; max_attempts: number }
export interface ServiceData { content: string; phase?: string }
export interface SessionRenamedData { new_name: string; old_name?: string; id?: string }
export interface TaskFailedResumableData {
  message?: string
  /** ID of the persisted resumable task (backend TaskFailedResumableData,
   *  omitempty — absent for failures with no persisted task row). Lets the
   *  banner be matched and resolved on resume/cancel
   *  (stalePromptMatchField('task_failed_resumable') → 'task_id'). */
  task_id?: string
  /** Concise contextual cause (execution error or completion outcome) so the
   *  banner explains WHY the task is resumable instead of a generic message. */
  reason?: string
  /** Unix timestamp (seconds) at which the UI auto-resend countdown reaches
   *  zero. Present only when the backend classified the terminal failure as
   *  a rate-limit/overload error from a provider with a configured retry
   *  interval; absent/0 means no countdown. There is no backend timer: the
   *  live event handler copies the deadline into the banner metadata with
   *  `auto_retry_live: true`, and ONLY a live-marked banner may count down
   *  (a restored row renders the plain manual banner). */
  auto_retry_at?: number
}
export interface ReflectionData {
  summary: string
  insights?: string[]
  suggested_action?: string
  root_cause?: string
  failure_analysis?: string
  action_plan?: string
  reasoning?: string
  attempt: number
  max_attempts: number
}

export interface ToolJudgeResponseData { confirm_id: string; reasoning?: string; error?: string }
/**
 * Strict-judge (Smart Approve) evaluation phase. Emitted around the automatic
 * judge LLM call that runs BEFORE a confirmation card exists — `started` marks
 * the evaluation in flight, `finished` its completion (the tool then executes
 * or a tool_confirm card appears).
 */
export interface ToolJudgePhaseData { tool: string }
export interface TerminalOutputData { data: string }
export interface SkillsActivatedData { skills: string[] }
/** Explicitly-mentioned MCP servers for the task — the "Explicit used MCP"
 *  chat row. Mirrors the Go `MCPServersActivatedData` struct. */
export interface MCPServersActivatedData { servers: string[] }

/** Per-run agent quality counters, as emitted in the `agent_metrics` event
 *  payload on task finish/abort. Mirrors the Go `AgentMetricsData` struct. */
export interface AgentMetricsCounters {
  readonly repeat: number
  readonly same_tool: number
  readonly fruitless: number
  readonly parse: number
  readonly truncation: number
  /** Schema-validation rejections (fl1nt `input for "…` renders and c0wrk's
   *  batch pre-flight aggregate); serialized by Go even when zero. */
  readonly validation: number
}

export interface AgentMetricsModelProfiles {
  readonly enabled: boolean
  /** Id (slug) of the active ModelProfiles profile; optional — absent in payloads from
   *  sessions that never recorded a profile (and in legacy persisted rows). */
  readonly profile?: string
  /** Kind of the active profile; present iff `profile` is present. */
  readonly profile_kind?: 'predefined' | 'custom'
  readonly variants: readonly string[]
}

export interface AgentMetricsData {
  readonly finish: string
  readonly parse_errors: number
  readonly nudges: AgentMetricsCounters
  readonly aborts: AgentMetricsCounters
  readonly steps: number
  readonly output_tokens: number
  readonly invalid_tool_calls: number
  readonly model_profiles: AgentMetricsModelProfiles
  /** Session-scoped token/latency/cache observability mirrored from the
   *  session_tokens stream at emission time (llm_call_count and friends).
   *  Optional: persisted rows saved before the fields existed lack them. */
  readonly llm_call_count?: number
  readonly cached_input_tokens_total?: number
  readonly cache_write_tokens_total?: number
  readonly cache_hit_percent?: number
  readonly median_call_ms?: number
  readonly mean_call_ms?: number
  readonly max_call_ms?: number
}
export interface BlackboardUpdatedData { change_type: string }

/** Backend AttachmentInfo record (snake_case), as emitted in the
 *  `attachments:changed` event payload and returned by the attachment RPCs.
 *  `is_image`/`thumbnail` are present for image attachments (png/jpg/gif/webp);
 *  `thumbnail` is a JPEG data URI. Both are optional for backward compatibility
 *  with older payloads that predate image support. */
export interface AttachmentInfoRaw {
  readonly id: string
  readonly original_name: string
  readonly format: string
  readonly size_bytes: number
  /** True for image attachments (png/jpg/jpeg/gif/webp). */
  readonly is_image?: boolean
  /** JPEG data URI (64px) for image attachments; omitted for non-images. */
  readonly thumbnail?: string
  /** On-disk location of the staged image; omitted for non-images. Mirrored
   *  into the optimistic user-message metadata so image thumbnails render
   *  immediately instead of after a session reload. */
  readonly path?: string
  /** MIME type of the staged image (e.g. "image/png"); omitted for non-images. */
  readonly media_type?: string
}

/** Backend PasteResult record (snake_case), as returned by the
 *  PasteFromClipboard RPC. `kind` discriminates which fields are populated:
 *  image/files → `files`; text → `text`; image-rejected → `rejected`.
 *  `skipped_images` counts image-ext files dropped because the model lacks
 *  vision (kind=files). `files` uses the same snake_case AttachmentInfoRaw
 *  shape as the attachment RPCs. */
export interface PasteResultRaw {
  readonly kind: PasteKind
  readonly text?: string
  readonly files?: readonly AttachmentInfoRaw[]
  readonly rejected?: string
  readonly skipped_images?: number
}

/** A single file that could not be converted/staged (snake_case backend record). */
export interface AttachmentFailureRaw {
  readonly path: string
  readonly error: string
}

/** Payload of the `attachments:changed` event. `attachments` is the full current
 *  pending list — replace the store. `failed` carries per-file failures from the
 *  most recent attach operation (absent on remove/send-clear). */
export interface AttachmentsChangedData {
  readonly attachments: readonly AttachmentInfoRaw[]
  readonly failed?: readonly AttachmentFailureRaw[]
}

export interface TodoItemData { text: string; checked: boolean }
export interface StepTodoUpdateData {
  step_id: string
  items: TodoItemData[]
  completed_count: number
  total_count: number
}

// --- Plan review event payloads ---

export interface PlanReviewReadyData { request_id: string; plan_path: string; plan_content: string }

// --- Goal event payloads ---

/**
 * Pending goal proposal awaiting user sign-off. Emitted as a DISTINCT
 * `goal_proposal` session event by the desktop goal proposer when the
 * derivation agent calls propose_goal. Surfaces as a pending action that
 * blocks the agent until the user confirms/cancels.
 */
export interface GoalProposalData {
  readonly request_id: string
  readonly session_id: string
  readonly condition: string
  readonly verify: string
  /** Per-goal verification mode chosen by the derivation agent
   *  ('executable' | 're_derivation'); absent/empty means the default
   *  ('executable'). Surfaced so the panel can show/edit how the goal will be
   *  verified and round-trip a user edit back through confirmGoal. */
  readonly verification_mode?: string
}

/** Payload of the `goal_suggestion` session event, emitted when the
 *  post-routing goal-mode suggestion gate judged a fresh task's message
 *  obviously goal-suited and is offering to activate goal mode before the task
 *  starts. Mirrors backend/session/events.go GoalSuggestionPayload. */
export interface GoalSuggestionData {
  readonly request_id: string
  readonly session_id: string
  /** The classifier's short user-facing explanation (in the user's language)
   *  of WHY the request fits goal mode. */
  readonly reason: string
}

/**
 * A single piece of evidence supporting a verdict. Mirrors the backend
 * `goal.GoalEvidence` struct. Evidence is what makes a verdict trustworthy
 * rather than a bare assertion: each entry points at something concrete the
 * agent (or user) can inspect.
 *
 * `type` categorizes the evidence:
 *  - test_output — output of a test run (Ref = test name/id or command).
 *  - file        — a file on disk (Ref = path). Rendered as a clickable link.
 *  - command     — a shell command and its output (Ref = command string).
 *  - qualitative — a human judgment (Ref is free text).
 */
export interface GoalEvidence {
  readonly type: string    // test_output | file | command | qualitative
  readonly ref: string     // artifact reference (path, command, id, or note)
  readonly summary: string // human-readable description of what this shows
}

/** One entry of the goal's rejection journal (goal.GoalRejection): the
 *  independent verifier's rejection of a "met" claim. The journal is
 *  cumulative (entries are appended, never removed) and persisted with the
 *  goal state — its length is the "rejected K" count of the executor's goal
 *  progress line. */
export interface GoalRejectionData {
  /** The iteration (turn) whose finish report was rejected. */
  readonly attempt: number
  /** The verifier's rejection reason. */
  readonly reason: string
  /** The verifier's supporting artifacts, when it reported any. */
  readonly evidence?: readonly GoalEvidence[]
  /** When the rejection was recorded (Unix milliseconds). */
  readonly at: number
}

/**
 * Goal status snapshot. The backend emits this as its OWN dedicated
 * `goal_status` session event (not the phase-discriminated `service` channel),
 * carrying the full goal state. The payload is the goal meta fields directly —
 * no `content`/`phase` wrapper.
 */
export interface GoalStatusData {
  readonly status: string
  readonly turn: number
  readonly condition: string
  readonly max_turns: number
  readonly verdict?: string
  readonly reason?: string
  /** The agent's supporting artifacts backing the verdict (goal.LastVerdict.
   *  Evidence). Present whenever a verdict is declared; absent otherwise. */
  readonly evidence?: readonly GoalEvidence[]
  /** Outcome of the independent verifier on the most recent "met" attempt:
   *  "confirmed", "rejected", "blocked", "off", or "no_verifier" (blocked =
   *  the verifier judged the goal unachievable as formulated; the loop halts
   *  resumable-blocked. "off" = `goal_loop.verification: off`; "no_verifier" =
   *  the defensive nil-seam path — met on the report's word like "off", never
   *  a confirmation that did not happen. Neither verifier-less marker has a
   *  verdict card, so the "Goal met" status notice stays for them, ADR-161
   *  D5). Absent when no verification ran. */
  readonly verification?: string
  /** The independent verifier's reason for confirming the goal (present only
   *  when verification === 'confirmed'). */
  readonly verification_reason?: string
  /** The independent verifier's supporting artifacts (present only when
   *  verification === 'confirmed'). */
  readonly verification_evidence?: readonly GoalEvidence[]
  /** Per-goal verification mode echoed from GoalState ('executable' |
   *  're_derivation'). Absent on older backend snapshots; consumers fall back
   *  to a previously-seen value or the default ('executable'). */
  readonly verification_mode?: string
  /** Per-run identity stamped from GoalState.CreatedAt (Unix milliseconds).
   *  Turn counts reset per goal run, so this discriminates consecutive runs in
   *  the same session. Absent on older backend snapshots. */
  readonly created_at?: number
  /** The adjudication counter — the number of rejected "met"-claim attempts so
   *  far (the rejection journal's length, carried as a scalar for progress
   *  displays; the "rejected K" count). 0 for a fresh goal; absent on older
   *  backend snapshots. */
  readonly attempt?: number
  /** The verifier's rejection journal (goal.Rejections), oldest first: one
   *  entry per rejected "met" claim with its per-attempt findings. Absent when
   *  no claim was rejected yet (and on older backend snapshots). Blocked
   *  verdicts are never journaled — the journal counts rejected claims only. */
  readonly rejections?: readonly GoalRejectionData[]
}

/** The independent verifier's verdict on a "met" claim — a PERSISTENT verdict
 *  message (its own dedicated session event; the persister stores it as a
 *  chat row with role goal_verdict so it survives a restart). The `text`
 *  field carries the same message the goal loop injects into the next
 *  iteration's conversation context (for `met`, the confirmation message,
 *  which is not injected — the loop ends on met). verdict "met" = confirmed
 *  (the loop terminates as met); "not_met" = a rejection (the loop retries);
 *  "blocked" = the verifier judged the goal unachievable as formulated (the
 *  loop halts resumable-blocked). */
export interface GoalVerdictData {
  readonly kind: 'goal_verdict'
  readonly verdict: 'met' | 'not_met' | 'blocked'
  /** The iteration whose finish report the verdict adjudicates. */
  readonly attempt: number
  /** The goal's turn count at the verdict. */
  readonly turn: number
  /** The goal run's Unix-millisecond identity stamp (GoalState.CreatedAt, the
   *  same stamp goal_status carries). Attempt numbers reset per goal run, so
   *  the deterministic verdict-card id keys on BOTH the stamp and the attempt
   *  — without it a second goal run in the same session would collide with
   *  (and overwrite) the first run's same-attempt verdict card. Absent on
   *  older payloads (the id falls back to attempt-only). */
  readonly created_at?: number
  readonly condition: string
  /** The verifier's reason (rejection finding or unachievability). */
  readonly reason: string
  /** The verifier's supporting artifacts, when it reported any. */
  readonly evidence?: readonly GoalEvidence[]
  /** The full verdict message (reason + evidence references) — chat content. */
  readonly text: string
}

/** The `phase` values of the `goal_phase` event — one marker per phase ENTRY
 *  of the goal loop, emitted by the backend at the loop's own transition
 *  points (ADR-161 D6) and never synthesized by the frontend. */
export type GoalPhaseName =
  | 'derivation_started'
  | 'turn_started'
  | 'turn_continued'
  | 'claim_submitted'
  | 'verification_started'
  | 'goal_paused'
  | 'goal_resumed'

/** Payload of the `goal_phase` session event — a dedicated event type (NOT a
 *  `service` phase) marking ONE phase entry of the goal loop: exactly one
 *  event per entry. Mirrors core/orchestrator_goal.go emitGoalPhase. The
 *  identity keys (`kind`/`phase`/`turn`/`created_at`/`condition`) are written
 *  last by the backend and are never overridden by the phase-specific fields.
 *  Persisted as a chat row with role `goal_phase` (content = this JSON, like
 *  `goal_status`) so the timeline survives a restart. */
export interface GoalPhaseData {
  readonly kind: 'goal_phase'
  readonly phase: GoalPhaseName
  /** The loop's turn counter at the entry (0 for derivation, before any turn). */
  readonly turn: number
  /** The goal run's Unix-millisecond identity stamp (GoalState.CreatedAt —
   *  minted WITH the derivation marker, so every marker of the run shares it
   *  and the approved goal state carries the same one). */
  readonly created_at?: number
  /** Ties the marker to its run; empty on the derivation marker (no goal
   *  state exists yet). */
  readonly condition?: string
  /** `turn_started` only: the iteration is the remediation iteration after a
   *  rejection (it threads the fix directive). */
  readonly remediation?: boolean
  /** 1-based ordinal of the entry within its adjudication: `claim_submitted`
   *  = the claim's number in the run; `verification_started` = the pass's
   *  attempt within THIS adjudication (fresh = 1, +1 per retry and resume).
   *  Together with `phase`/`turn`/`created_at` it is a deterministic marker-id
   *  input (goalPhaseMarkerId), so a live marker merges with its persisted
   *  twin on reload instead of duplicating. */
  readonly attempt?: number
  /** `verification_started` only: the pass's resolved verification mode. */
  readonly mode?: string
  /** `verification_started` only: the pass's resolved shape. */
  readonly pass_mode?: string
  /** `verification_started` only: whether the pass continues an earlier
   *  attempt (a retry from its checkpoint or a resumed pass). */
  readonly resumed?: boolean
}

/**
 * Agent read from its persistent memory — facts restored from the blackboard
 * at task start. Emitted as a dedicated `memory_read` session event; persisted
 * as role `memory_read` so the compact card survives session switches.
 */
export interface MemoryReadData {
  readonly step_num: number
  readonly content: string
}

/**
 * A user message was persisted for this session (normal send, nudge-resume,
 * live interjection). Emitted as a dedicated `message_received` session
 * event. `text` is the RAW user input (pre-preprocessing) — byte-identical to
 * the sending surface's optimistic card and to the persisted DB row, both of
 * which hold the unprocessed form; the orchestrator-facing dispatch text may
 * be the processed form (mention refs stripped, @file refs resolved). The
 * surface that sent the message already rendered its optimistic card and
 * dedupes this echo (useChatEvents); every other surface watching the session
 * has no optimistic copy and renders the card from this event.
 */
export interface MessageReceivedData {
  readonly session_id: string
  readonly text: string
  /**
   * Id of the sending surface's optimistic card, echoed back when the send
   * rendered one. The sending surface dedups this echo by it (exact
   * identity); every other surface has no matching card and renders its own.
   * Absent on sends that rendered no optimistic card.
   */
  readonly client_send_id?: string
  /**
   * Mirrors the persisted row's is_nudge metadata stamp: true when the send
   * was classified as a live interjection or a nudge-resume, absent on fresh
   * tasks. Surfaces without an optimistic copy render their card from this
   * event, so the flag lets them show the Nudge badge immediately instead of
   * waiting for a history reload. The event flag and the DB stamp agree —
   * both derive from the same session-locked send classification.
   */
  readonly is_nudge?: boolean
}

/**
 * Mid-loop goal progress telemetry. Emitted as its OWN dedicated
 * `goal_progress` session event after a non-terminal turn.
 */
export interface GoalProgressData {
  readonly turn: number
  readonly max_turns: number
  readonly condition: string
}

// --- E2S (execution-state stream) event payloads ---

/** One checklist entry of the execution state Σ: a task line plus whether it
 *  is done. Mirrors the backend's checklist item record (snake_case). */
export interface E2SChecklistItem {
  readonly text: string
  readonly checked: boolean
}

/**
 * The accumulated execution state Σ for an E2S session — the running summary
 * the agent maintains instead of a plan DAG. Every field is optional: the
 * backend seeds the core keys (objective, checklist, files_touched, findings,
 * decisions, next_steps, done_criteria, status) but the shape is
 * model-patched, and unknown extension keys pass through untouched.
 */
export interface E2SSigma {
  readonly objective?: string
  readonly status?: string
  readonly files_touched?: readonly string[]
  readonly findings?: readonly string[]
  readonly decisions?: readonly string[]
  readonly next_steps?: readonly string[]
  readonly done_criteria?: readonly string[]
  readonly checklist?: readonly E2SChecklistItem[]
  /** Extension keys: arbitrary JSON values the model added (add-only). */
  readonly [key: string]: unknown
}

/**
 * Payload of the dedicated `e2s_state` session event — the execution-state
 * snapshot for an E2S session, emitted after every applied state patch.
 * `state` is the FULL Σ snapshot by default (the current backend emitter
 * always sends the merged Σ; the store keeps only the latest). `turn` is the
 * current turn number.
 *
 * `total_turns` (cumulative applied patches), `max_turns` (the run's turn
 * budget; 0 = unbudgeted) and `status` (the domain lifecycle status) are
 * validated when present but OPTIONAL for backward compatibility with
 * older emitters: the store falls back to Σ.status for the badge and
 * treats a missing max_turns as an unbudgeted run (panel shows "turn N"
 * without a cap). `patch` is a tolerated reserved flag — the current
 * backend emitter never sets it and always sends the full Σ; if a future
 * partial emitter appears it must also ship the merge (the store replaces
 * the Σ outright and does not merge).
 */
export interface E2SStateData {
  readonly state: E2SSigma
  readonly turn: number
  /** Cumulative applied patches across all runs of the task (present on
   *  current emitters; a resumed run's `turn` restarts at 1 against its
   *  fresh budget while `total_turns` continues the count). */
  readonly total_turns?: number
  readonly max_turns?: number
  readonly status?: string
  /** Reserved: true would mark `state` as a partial slice. No current
   *  emitter sets it; the store keeps only the latest full snapshot. */
  readonly patch?: boolean
}

// --- Prompt suggestions payloads (ADR-088) ---

/** One proactive prompt-suggestion row. Mirrors the backend
 *  core.PromptSuggestion struct (snake_case JSON keys) — both the
 *  `prompt_suggestions` session event and the GetPromptSuggestions RPC
 *  carry it. `kind` is `next_task` (follow-up prompts after a completed
 *  task) or `goal_advance` (prompts for advancing an active goal); `status`
 *  is a backend SuggestionStatus value (`active` rows are the offered set).
 *  In a `new_session`-sourced set `session_id` names the ORIGINATING
 *  session, not the addressed one — consumers key nothing off it. */
export interface PromptSuggestionRow {
  readonly id: string
  readonly session_id: string
  /** Triggering task id ('' for session-level rows). */
  readonly task_id: string
  readonly kind: string
  readonly text: string
  readonly status: string
  /** RFC 3339 timestamp of the generation. */
  readonly created_at: string
}

/** Payload of the `prompt_suggestions` session event: the session's FULL
 *  active set as persisted (BOTH kinds) — replacement semantics, the
 *  frontend replaces its displayed set outright. Emitted after a generation
 *  pass persists a non-empty set. Transient (not persisted): the durable
 *  source is the store's active set, restored via GetPromptSuggestions. */
export interface PromptSuggestionsData {
  readonly session_id: string
  readonly suggestions: readonly PromptSuggestionRow[]
}

// --- Answer presentation payload (ADR-154) ---

/** Payload of the `answer_presentation` session event: the emitting session
 *  id plus the persisted row of the addressed final answer (`null` only for
 *  a malformed emission — every real emission follows a successful save).
 *  The row type is shared with the GetAnswerPresentations RPC and lives in
 *  @/api/answerPresent. The payload is the NOTIFICATION: the consumer
 *  refetches through GetAnswerPresentations instead of applying it (the
 *  store is the render source, never the event). Transient (not persisted):
 *  the durable source is the store's per-answer row map, restored on session
 *  open/switch via GetAnswerPresentations. */
export interface AnswerPresentationData {
  readonly session_id: string
  readonly presentation: AnswerPresentationRow | null
}

// --- Tool manager event payloads ---

export interface ToolManagerToolInfo { readonly name: string; readonly version: string }

export interface ToolManagerStartData { readonly tools: readonly ToolManagerToolInfo[] }

/** Tool install stage; `done`/`failed` are terminal for the tool. */
export type ToolManagerStage =
  | 'download' // archive transfer — bytes reported
  | 'extract' // archive extraction — no bytes
  | 'verify' // post-install version probe — no bytes
  | 'python_bootstrap' // uv bootstrap — `detail` names the sub-step
  | 'done' // terminal: installed; probe-verified (static) or bootstrap-complete (Python — no probe)
  | 'failed' // terminal for the pass — `error` carries the cause

export interface ToolManagerProgressData {
  readonly tool: string
  readonly stage: ToolManagerStage
  readonly bytes_done: number
  readonly bytes_total: number
  readonly detail?: string // python_bootstrap sub-step
  readonly error?: string // failed: truncated install cause
  readonly tools_total?: number // splash denominator, stamped on every event
}

export interface ToolManagerDoneData {
  readonly installed_count: number
  readonly skipped_count: number
}

// --- Session event map ---

export interface SessionEventMap {
  readonly routing: RoutingData
  readonly step_start: StepData
  readonly step_complete: StepData
  readonly thought: ThoughtData
  readonly tool_call: ToolCallData
  readonly tool_result: ToolResultData
  readonly tool_confirm: ToolConfirmData
  readonly ask_user: AskUserData
  /** An MCP server's form-mode elicitation question (MRTR, ADR-151) — one
   *  event per question; see MCPInputData. */
  readonly mcp_input: MCPInputData
  readonly step_limit: StepLimitData
  /** Settlement of a pending HITL prompt (any kind), broadcast to every
   *  surface — multi-surface convergence; see HitlResolvedData. */
  readonly hitl_resolved: HitlResolvedData
  /** Automatic (no-human) security decision taken under an automatic autonomy
   *  posture (assisted or silent) — recorded so the run's trajectory stays
   *  auditable (OWASP ASI10). Non-blocking: the UI renders it as a dedicated
   *  standard-format card (`AutonomyDecisionBlock`), never a pending-action card. */
  readonly autonomy_decision: AutonomyDecisionData
  readonly plan_generated: PlanData
  readonly plan_step_start: PlanStepStartData
  readonly plan_step_complete: PlanStepCompleteData
  /** Cooperative pause checkpoint for a plan step (recoverable, not a
   *  completion — no success field, completed_count untouched). */
  readonly plan_step_paused: PlanStepPausedData
  readonly assistant_chunk: AssistantChunkData
  readonly assistant_done: AssistantDoneData
  readonly error: ErrorData
  readonly task_complete: TaskCompleteData
  readonly task_cancelled: TaskCancelledData
  readonly retry: RetryData
  readonly step_retry: StepRetryData
  readonly service: ServiceData
  readonly subagent_launch: SubAgentLaunchData
  readonly subagent_complete: SubAgentCompleteData
  /** Cooperative pause checkpoint for a pure delegate run (plan-step
   *  subagents surface as plan_step_paused via the backend translator). */
  readonly subagent_paused: SubAgentPausedData
  /** Explicit settlement of a durable work unit the resume funnel will not
   *  relaunch (abandoned in-flight → interrupted). Transient. */
  readonly work_unit_settled: WorkUnitSettledData
  readonly context_fill: ContextFillData
  readonly context_compaction: ContextCompactionData
  readonly compaction_started: CompactionStartedData
  readonly compaction_finished: CompactionFinishedData
  readonly session_tokens: SessionTokensData
  readonly task_failed_resumable: TaskFailedResumableData
  readonly task_resumed: void
  /** Emitted when a running task cooperatively pauses at a step-boundary
   *  checkpoint (PauseSession / mid-turn pause signal). The UI enters a paused
   *  state: input unlocked, Resume/Stop controls. Complementary to
   *  session_resumed. */
  readonly session_paused: void
  /** Emitted when a paused task resumes (ResumeSession / nudge-resume). Clears
   *  the UI's paused state: input re-locks, Pause/Stop controls return. */
  readonly session_resumed: void
  readonly tool_judge_response: ToolJudgeResponseData
  readonly tool_judge_started: ToolJudgePhaseData
  readonly tool_judge_finished: ToolJudgePhaseData
  readonly finishing: void
  readonly reflection: ReflectionData
  readonly session_renamed: SessionRenamedData
  readonly terminal_output: TerminalOutputData
  /** Fired when a session's shell process exits on its own (user typed
   *  `exit`, shell crash). No payload — the event itself is the signal. The
   *  UI keeps the terminal instance mounted and resurrects the shell lazily
   *  on next activation. Not fired for explicit stop (session deletion, app
   *  shutdown, StartTerminalInDir restarts). */
  readonly terminal_exited: void
  readonly skills_activated: SkillsActivatedData
  /** Explicitly-mentioned MCP servers allowed for the task — the durable
   *  mention union minus disabled-in-context; rendered as the "Explicit used
   *  MCP: …" status row next to "Skills activated" (specs/contracts/event-catalog.md). */
  readonly mcp_servers_activated: MCPServersActivatedData
  readonly agent_metrics: AgentMetricsData
  readonly blackboard_updated: BlackboardUpdatedData
  readonly step_todo_update: StepTodoUpdateData
  readonly plan_review_ready: PlanReviewReadyData
  readonly memory_read: MemoryReadData
  /** A user message was persisted for this session (normal send,
   *  nudge-resume, live interjection). The sending surface dedupes this echo
   *  against its optimistic card; other surfaces watching the session render
   *  the card from this event (see useChatEvents). */
  readonly message_received: MessageReceivedData
  /** Goal lifecycle events, each its OWN dedicated session event:
   *  goal_proposal (a pending proposal awaiting approval), goal_status (the
   *  full goal state snapshot, emitted on every turn transition), and
   *  goal_progress (mid-loop turn/budget telemetry). */
  readonly goal_proposal: GoalProposalData
  readonly goal_status: GoalStatusData
  readonly goal_progress: GoalProgressData
  /** The independent verifier's verdict on a "met" claim: a persistent
   *  verdict message (persisted as role goal_verdict) — `met` (confirmed),
   *  `not_met` (rejected, the loop retries) or `blocked` — carrying the full
   *  feedback the next goal iteration also receives as conversation context. */
  readonly goal_verdict: GoalVerdictData
  /** Goal-loop phase entry marker (derivation / turn / claim / verification /
   *  pause / resume): a persistent timeline row (role goal_phase) rendered as
   *  a compact pinned marker outside the collapsible work blocks. */
  readonly goal_phase: GoalPhaseData
  /** Goal-mode suggestion offer: the post-routing gate judged the fresh task
   *  obviously goal-suited and blocks until the user answers. */
  readonly goal_suggestion: GoalSuggestionData
  /** E2S execution-state snapshot (Σₜ): emitted per step/turn transition; the
   *  Execution State panel replaces the plan view for E2S sessions. */
  readonly e2s_state: E2SStateData
  /** Proactive follow-up prompt suggestions (ADR-088): the session's FULL
   *  active set (both kinds) after a generation pass — the consumer replaces
   *  its set outright. Consumed by the prompt-suggestions sync hook, which
   *  refetches via GetPromptSuggestions so the backend re-routes by content. */
  readonly prompt_suggestions: PromptSuggestionsData
  /** Answer presentation (ADR-154, amended by ADR-156): the FULL persisted
   *  presentation row after a MANUAL Format/Reformat pass atomically
   *  replaced the (session, answer_id) row. The payload is the NOTIFICATION,
   *  never the render source: useAnswerPresentationsSync refetches via
   *  GetAnswerPresentations (see
   *  specs/domains/answer-presentation.md). */
  readonly answer_presentation: AnswerPresentationData
  /** Attachment list + optional per-file failures. Replace the store, toast failures. */
  readonly 'attachments:changed': AttachmentsChangedData
}

export type SessionEventKey = keyof SessionEventMap

// --- Global event map ---

/** Payload of the global `files:dropped` event (native OS drag-and-drop, fired
 *  by the Wails `OnFileDrop` callback). `paths` are absolute file paths; `x`
 *  and `y` are the drop coordinates in webview pixels. */
export interface FilesDroppedData {
  readonly paths: readonly string[]
  readonly x: number
  readonly y: number
}

// --- App exit-guard payloads ---
//
// Mirror the backend DTOs in desktop/exit_guard.go (snake_case JSON keys).
// Emitted when a quit attempt is intercepted because sessions have live work.

/** One session with live background work (running task or in-flight manual
 *  compaction) whose work would be interrupted by quitting. */
export interface ExitRequestedSession {
  readonly id: string
  readonly name: string
  /** True when the live work is a manual compaction, not a running task. */
  readonly compacting: boolean
  /** True when a STOP (CancelTask) was requested for this session's live work
   *  but the task goroutine has not answered within the backend's threshold —
   *  the work is not responding to cancellation. A cooperative pause never sets
   *  it (a pause is only answered at a step boundary, which a long LLM call can
   *  delay). The modal flags it so "quit anyway" is an informed choice.
   *  Optional — an absent flag means "responding". */
  readonly hung?: boolean
}

/** Payload of the global `app:exit_requested` event. The user answers through
 *  the ConfirmExit RPC (never a response event — the decision must reach the
 *  process that owns the exit-confirmed flag). */
export interface ExitRequestedData {
  readonly sessions: readonly ExitRequestedSession[]
  /** True when the intercepted quit belongs to a pending self-update
   *  (ApplyUpdate already launched the staged updater): the confirmation
   *  modal presents restart context. Optional — an absent flag means a
   *  plain quit. The backend arms it only while the staged updater is
   *  still waiting, so a cancelled-then-retried quit after its window
   *  degrades to a plain quit context. */
  readonly update_pending?: boolean
}

/** Payload of the global `app:open_settings` event. Emitted by the native
 *  app menu's Settings item (desktop/appmenu.go openSettingsPayload — the
 *  menu bar lives outside the webview, so this event is the only path it
 *  has to the dialog): `tab` names the Settings tab to open (the About
 *  entry targets the version/version-check card). Mirrors the Go payload
 *  field-for-field. */
export interface OpenSettingsData {
  readonly tab: SettingsTab
}

/** Payload of the global `notification_clicked` event (system-notification
 *  activation). Mirrors desktop/notifications.go notificationClickedPayload.
 *  `session_id`/`project_id` are the routing context the sender attached to
 *  the banner and are empty strings for unattributed notifications — the
 *  consumer treats an empty/unknown session as a logged no-op. */
export interface NotificationClickedData {
  readonly notification_id: string
  readonly session_id: string
  readonly project_id: string
}

// --- Self-update event payloads ---
//
// Mirror the backend DTOs in backend/frontend_api_updater.go (snake_case JSON
// keys). Emitted by the FrontendAPI updater methods as global events so the UI
// can react to check/download/apply progress without polling.

/** Outcome of an update check. `available` is false for "up to date" or when
 *  the latest release was skipped by the user. Mirrors backend UpdateInfo. */
export interface UpdateInfoData {
  readonly available: boolean
  readonly current_version: string
  readonly latest_version: string
  readonly release_notes: string
  readonly published_at: string
  readonly html_url: string
  readonly asset_name: string
}

/** Progress telemetry for the in-flight update download (bytes done / total). */
export interface UpdateProgressData {
  readonly done: number
  readonly total: number
}

/** Structured error emitted when any update step fails. Carries a single
 *  human-readable `message`. */
export interface UpdateErrorData {
  readonly message: string
}

// --- Git-config risk warning payloads ---
//
// Mirror the backend DTOs in backend/frontend_api_gitconfig_risk.go
// (snake_case JSON keys). Emitted when a project switch or an added work
// directory opens a repository whose .git/config carries dangerous keys;
// a clean repository emits nothing.

/** One detected dangerous git-config key (or a synthetic marker such as
 *  "(config unreadable)" for dangers that are not a single key). */
export interface GitConfigRiskFinding {
  readonly key: string
  readonly description: string
}

/** Payload of the global `project:git_config_risk` event. `notice` is the
 *  standing backend statement that repository-defined hooks never run inside
 *  c0wrk — the detected keys are blocked or neutralized on every git call.
 *  `reason` and `diff` are present only when the warning fired for a
 *  repository that was previously trusted but whose command-bearing
 *  configuration changed since the trust decision (the trust was evicted and
 *  the repository returned to the hardened default; inert branch/alias
 *  bookkeeping never evicts the trust and never fires this event); they are
 *  absent for ordinary first-time intake warnings. */
export interface GitConfigRiskData {
  readonly path: string
  /** Where the warning came from: a project switch, an added working
   *  directory, or a git operation whose raw-spawn gate caught a previously
   *  trusted repository's config drifted from the recorded trust decision. */
  readonly source: 'project' | 'workdir' | 'spawn'
  readonly notice: string
  readonly findings: readonly GitConfigRiskFinding[]
  /** Set when the warning fired because a previously-trusted repository's
   *  command-bearing configuration drifted (trust revoked). Empty/absent for
   *  first-time intake warnings. */
  readonly reason?: string
  /** Human-readable unified diff between the trusted snapshot and the current
   *  configuration — the semantic, filtered one: only the security-relevant
   *  changes appear (inert branch/alias churn is excluded by construction);
   *  absent for first-time intake warnings. */
  readonly diff?: string
}

// --- Embedded local-model event payloads ---
//
// Mirror the backend DTOs in backend/frontend_api_embedded.go (snake_case JSON
// keys). Both events are GLOBAL (bare names, not session-scoped): the embedded
// model belongs to the machine, not to a conversation. See
// specs/contracts/event-catalog.md and specs/domains/embedded-llm.md.

/** The artifact one `embedded_llm:install_progress` update belongs to. `cudart`
 *  is the paired Windows CUDA DLL archive; `mmproj` is the vision projector.
 *  The mtplx engine reports its own vocabulary instead: `python` (managed
 *  CPython), `wheels` (the closed wheel set) and `pack` (the MLX weight pack,
 *  vision tower and MTP head included). */
export type EmbeddedLLMComponent =
  | 'runtime'
  | 'cudart'
  | 'model'
  | 'mmproj'
  | 'python'
  | 'wheels'
  | 'pack'

/** The stage of one component during an install. A component walks
 *  downloading → verifying → (extracting → signing for runtime archives) →
 *  done, with exactly one `done`. */
export type EmbeddedLLMStage = 'downloading' | 'verifying' | 'extracting' | 'signing' | 'done'

/** Payload of the global `embedded_llm:install_progress` event: one component's
 *  one stage. `bytes_done`/`bytes_total` describe that component's own transfer
 *  and are both 0 for the non-transfer stages (verifying, extracting, signing,
 *  done), where a byte count would be a lie. Mirrors backend
 *  EmbeddedLLMProgressData. */
export interface EmbeddedLLMInstallProgressData {
  readonly component: EmbeddedLLMComponent
  readonly stage: EmbeddedLLMStage
  readonly bytes_done: number
  readonly bytes_total: number
}

/** Payload of the global `embedded_llm:state` event: the supervision state of
 *  the local model plus the install record a status indicator shows. Fires on
 *  every observable transition, once at startup after the manifest restore, and
 *  after an install, a removal or an auto-unload policy change.
 *
 *  `installed` means "the runtime and the weights are on disk and verified" —
 *  it does NOT imply resident; `loaded` does. `packing` is the ternary
 *  quantization on disk ("PQ2_0" | "PTQ1_0"), `backend` the accelerator the
 *  runtime was provisioned for ("metal", "cuda-12.4", "cuda-12.8", "cuda-13.3",
 *  "rocm", "vulkan", "cpu"); both are empty when nothing is installed.
 *  `context_size` is the RAM-tiered context frozen in the manifest. The two
 *  error fields are split by surface: `error` is the supervisor's own message
 *  and only while the state is `error` — the status-bar indicator renders it,
 *  so install failures never land there; `install_error` is the operator-
 *  friendly cause of the last failed install run, a Settings-only surface (a
 *  resumable transfer failure never reaches it — the backend retries those
 *  silently). Mirrors backend EmbeddedLLMStateData. */
export interface EmbeddedLLMStateData {
  readonly installed: boolean
  readonly loading: boolean
  readonly loaded: boolean
  readonly packing: string
  readonly backend: string
  readonly port: number
  readonly context_size: number
  readonly auto_unload_minutes: number
  readonly error: string
  readonly install_error: string
}

/** Payload of the global `embedded_llm:notice` event: one non-terminal
 *  supervisor finding — a warning about the launch the embedded LLM is
 *  making, NOT a state transition (the state machine's own verdict still
 *  travels through `embedded_llm:state`). Current producer: the load-time
 *  pre-flight that compares freshly measured free accelerator memory with the
 *  launch's projected device footprint — a shortfall is reported, the plan is
 *  unchanged (budgets price total capacity). Mirrors backend
 *  EmbeddedLLMNoticeData. */
export interface EmbeddedLLMNoticeData {
  /** The closed finding vocabulary from core ("low_free_device_memory"), so
   *  rendering keys on it instead of parsing Message. */
  readonly kind: string
  /** The complete, renderable human sentence — the same text the supervisor
   *  logged at Warn. */
  readonly message: string
  /** The free accelerator memory measured over exactly the pool the plan
   *  prices (MiB). */
  readonly free_device_mib: number
  /** The plan's projected device footprint (MiB). */
  readonly expected_device_mib: number
}

/** One secret-free subscription-auth flow transition. */
export interface SubscriptionAuthEventData {
  readonly state:
    | 'pending' // The authorization URL is ready for the system browser.
    | 'success' // The provider accepted and persisted fresh credentials.
    | 'error' // The sign-in failed with an actionable error.
    | 'cancelled' // Cancellation, sign-out or region change invalidated the flow.
  readonly auth_url?: string
  readonly email?: string
  /** ChatGPT account identity; absent for providers without one. */
  readonly account_id?: string
  readonly expires_at?: string
  readonly error?: string
}

export type ChatGPTAuthEventData = SubscriptionAuthEventData
export type KimiAuthEventData = SubscriptionAuthEventData

export interface GlobalEventMap {
  readonly 'startup_error': { readonly message: string; readonly error: string; readonly error_code?: string }
  readonly 'runtime_error': { readonly id: string; readonly message: string; readonly error_code?: string }
  readonly 'backend:ready': void
  readonly 'projects:loaded': void
  readonly 'sessions:loaded': void
  /** A list-affecting session mutation landed anywhere in the app (create,
   *  fork, delete, archive, pin, CHAT→project promotion, project delete
   *  cascade, managed-worktree commit). No payload — consumers re-read via
   *  ListSessions / ListAllSessions (backend/frontend_api_session.go
   *  `emitSessionsChanged`). */
  readonly 'sessions:changed': void
  /** A config mutation was persisted via an Update* RPC (trusted git repos,
   *  the experimental toggle, LLM/search/proxy settings, …). No payload —
   *  consumers re-read via GetConfig (backend/frontend_api_config.go
   *  `persistConfig`; event-catalog.md row 16). */
  readonly 'config:updated': void
  /** File tree modified (workspace watcher callback). `research_scoped` is
   *  optional — present only on the RESEARCH-scoped emitter (at least one
   *  changed path was inside the research directory; the backend's
   *  emitResearchFileChanged returns true on a partial overlap, because the
   *  research-only files in the batch are covered by the incremental
   *  research:file_changed path); consumers use it to defer to that path.
   *  `paths` lists the watcher batch's changed absolute paths when the
   *  emitter knows them (the fs watcher callbacks); the agent-write
   *  PostExecuteHook emitter carries no path metadata in tool results and
   *  emits the event WITHOUT paths — absent or empty paths mean "cannot
   *  scope" and consumers refresh everything (fail-open). Validated with
   *  isTreeChangedPayload. */
  readonly 'workspace:tree_changed': {
    readonly research_scoped?: boolean
    readonly paths?: readonly string[]
  }
  /** A workspace root's ignore resolver build landed after a listing shipped
   *  without .aiignore flags (the bounded resolver join gave up on a
   *  still-running walk). Payload: the workspace root the flags are ready
   *  for — consumers reload only when it matches their active root. */
  readonly 'workspace:ignore_ready': string
  /** RESEARCH mutation for a project: the active R-NNN switched
   *  (`SetActiveResearch`), a research project was deleted (`DeleteResearch`),
   *  or a pre-rename `<workspace>/.research` root was migrated to the
   *  canonical `<workspace>/research` (`MigrateResearchRoots` — a rename,
   *  not a content change, so watchers re-register and the UI refetches).
   *  RESEARCH is always on for real projects, so there is no enable/disable
   *  action. Mirrors specs/contracts/event-catalog.md. */
  readonly 'research:changed': {
    readonly project_id: string
    readonly action: 'active_changed' | 'project_deleted' | 'root_migrated'
  }
  /** A file inside the research directory changed (hypothesis cards, brief,
   *  prior-art, graph, log). `paths` is a comma-separated list. */
  readonly 'research:file_changed': { readonly project_id: string; readonly paths: string }
  /** A file inside the paper library (`<research-root>/papers/`) changed — a
   *  paper card, note, or appraisal written or edited. `paths` is a
   *  comma-separated list of changed absolute paths. Fires INDEPENDENTLY of
   *  any active R-NNN, unlike `research:file_changed`: the library is a global
   *  subdirectory of the canonical research root for every real project. */
  readonly 'papers:changed': { readonly project_id: string; readonly paths: string }
  /** A non-workspace Agent Profile directory changed (user `~/.agents/agents`,
   *  c0wrk global `~/.c0wrk/.agents/agents` — the seeded research packs).
   *  Workspace-local agent changes surface via `workspace:tree_changed`
   *  instead. Mirrors `skills:changed` for AGENT.md discovery. No payload —
   *  consumers re-read the catalog (backend/events.go `EventAgentsChanged`). */
  readonly 'agents:changed': void
  readonly 'skills:changed': void
  readonly 'git:status_changed': string
  readonly 'vector_index:status': VectorIndexStatus | { focus_generation: number } | { available: false; reason: string; requested_execution_provider?: string }
  readonly 'project:created': ProjectInfo
  readonly 'project:deleted': string
  readonly 'project:renamed': { readonly id: string; readonly name: string }
  readonly 'session:renamed': { readonly id: string; readonly name: string }
  readonly 'project:switched': ProjectInfo
  /** Dangerous git config detected in a newly opened project or added work
   *  directory (see backend/frontend_api_gitconfig_risk.go). A clean repo
   *  emits nothing. */
  readonly 'project:git_config_risk': GitConfigRiskData
  readonly 'tool_manager:start': ToolManagerStartData
  readonly 'tool_manager:progress': ToolManagerProgressData
  readonly 'tool_manager:done': ToolManagerDoneData
  /** MCP gateway finished starting: per-server tool lists are queryable.
   *  Emitted once by the desktop layer (startMCPReadyNotifier, waiting on the
   *  builder's WaitMCPStartup) so the settings dialog can refresh its
   *  transient "Starting…" placeholder without polling. No payload. */
  readonly 'mcp:ready': void
  /** Embedded local-model install progress: one component's one stage
   *  (runtime, cudart, model, mmproj × downloading, verifying, extracting,
   *  signing, done). Emitted by the background install run started by
   *  InstallEmbeddedLLM (backend/frontend_api_embedded.go). */
  readonly 'embedded_llm:install_progress': EmbeddedLLMInstallProgressData
  /** Embedded local-model supervision state. Emitted on every observable
   *  transition, once at startup after the manifest restore, and after an
   *  install, a removal or an auto-unload policy change. */
  readonly 'embedded_llm:state': EmbeddedLLMStateData
  /** Embedded local-model non-terminal supervisor finding (a launch warning,
   *  not a transition). Emitted by the load-time free-memory pre-flight. */
  readonly 'embedded_llm:notice': EmbeddedLLMNoticeData
  /** ChatGPT subscription sign-in flow transition (pending → success |
   *  error | cancelled). Emitted by the background flow started with
   *  StartChatGPTSignIn; sign-out emits nothing. */
  readonly 'chatgpt_auth:state': ChatGPTAuthEventData
  /** Kimi for Coding browser sign-in flow; sign-out and region rebinding emit cancelled. */
  readonly 'kimi_auth:state': KimiAuthEventData
  readonly 'workdirs:changed': void
  readonly 'files:dropped': FilesDroppedData
  /** Quit attempt intercepted because sessions have live work; the user
   *  confirms through the ConfirmExit RPC. Emitted by the close guard
   *  (desktop/exit_guard.go, Wails OnBeforeClose). */
  readonly 'app:exit_requested': ExitRequestedData
  /** Settings dialog requested from the native app menu (desktop/
   *  appmenu.go openSettingsPayload). `tab` names the tab to open. */
  readonly 'app:open_settings': OpenSettingsData
  /** Self-update lifecycle: a newer release is available. Payload is the
   *  check result (UpdateInfo). Emitted by CheckForUpdates. */
  readonly 'update:available': UpdateInfoData
  /** Self-update download progress (bytes done / total). Emitted by
   *  DownloadUpdate at ~100ms intervals. */
  readonly 'update:progress': UpdateProgressData
  /** Self-update archive downloaded and integrity-verified, ready to apply. */
  readonly 'update:downloaded': { readonly archive: string }
  /** Self-update step failed. Payload carries a human-readable message. */
  readonly 'update:error': UpdateErrorData
  /** Self-update check found no newer release (up to date or skipped). */
  readonly 'update:none': UpdateInfoData
  /** The user activated (clicked the default action of) a delivered system
   *  notification. Emitted by the Go notification callback
   *  (desktop/notifications.go) AFTER it focuses the main window, so the
   *  frontend only navigates. `session_id`/`project_id` come from the
   *  notification's own data map and are empty for unattributed banners
   *  (e.g. the Settings preview) — an unknown/empty session id is a logged
   *  no-op, never a navigation. */
  readonly 'notification_clicked': NotificationClickedData
}

export type GlobalEventKey = keyof GlobalEventMap

// --- Type guard helpers ---

function isObjLocal(v: unknown): v is Record<string, unknown> {
  return isObj(v)
}

export function isRoutingData(d: unknown): d is RoutingData {
  // `domain` is rendered in the execution-panel stats strip (a React child)
  // and both fields flow through reconstructContent on reload — a present
  // non-string must fail the guard instead of throwing during render.
  return isObj(d) && typeof d.domain === 'string' && typeof d.complexity === 'string'
}
export function isStepData(d: unknown): d is StepData { return isObj(d) && typeof d.step_num === 'number' }
export function isThoughtData(d: unknown): d is ThoughtData {
  // `content` reaches normalizeThoughtContent (content.trim()) on live AND
  // reloaded rows, `reasoning` reaches ThoughtBlock's reasoning.trim() —
  // both are declared strings the guard must pin. `step_num` is read as a
  // number by the rebuild path.
  if (!isObj(d)) return false
  if (typeof d.content !== 'string' || typeof d.step_num !== 'number') return false
  if (d.reasoning !== undefined && typeof d.reasoning !== 'string') return false
  if (d.plan_step_id !== undefined && typeof d.plan_step_id !== 'string') return false
  return true
}
export function isToolCallData(d: unknown): d is ToolCallData {
  // `tool` feeds toolName.endsWith(...) in every tool card, `args` reaches
  // GenericBody's .includes/.slice, `source` reaches ToolCard's mcpBadge
  // .startsWith/.slice — all three are declared strings (source optional) a
  // key-presence check would let through as a truthy non-string.
  if (!isObj(d)) return false
  if (typeof d.tool !== 'string' || typeof d.step !== 'number' || typeof d.args !== 'string') return false
  if (d.tool_call_id !== undefined && typeof d.tool_call_id !== 'string') return false
  if (d.parsed_args !== undefined && d.parsed_args !== null && !isObj(d.parsed_args)) return false
  if (d.plan_step_id !== undefined && typeof d.plan_step_id !== 'string') return false
  if (d.source !== undefined && typeof d.source !== 'string') return false
  if (d.call_idx !== undefined && typeof d.call_idx !== 'number') return false
  if (d.retry_attempt !== undefined && typeof d.retry_attempt !== 'number') return false
  if (d.attachment_name !== undefined && typeof d.attachment_name !== 'string') return false
  return true
}
export function isToolResultData(d: unknown): d is ToolResultData {
  // `result`/`result_preview` are declared strings the tool-card bodies call
  // .match/.split on; `step`/`result_len` are read as numbers by the grouping
  // handlers. `result` is always present (the Go emitter carries the preview
  // verbatim); `result_preview` is optional on the wire.
  if (!isObj(d)) return false
  if (typeof d.step !== 'number' || typeof d.result_len !== 'number' || typeof d.result !== 'string') return false
  if (d.result_preview !== undefined && typeof d.result_preview !== 'string') return false
  if (d.tool_call_id !== undefined && typeof d.tool_call_id !== 'string') return false
  if (d.plan_step_id !== undefined && typeof d.plan_step_id !== 'string') return false
  if (d.call_idx !== undefined && typeof d.call_idx !== 'number') return false
  if (d.retry_attempt !== undefined && typeof d.retry_attempt !== 'number') return false
  if (d.error !== undefined && typeof d.error !== 'boolean') return false
  // error_kind is a PURE predicate here — the guard never mutates the payload
  // (it is a fresh JSON.parse object today, but a diagnostics path may share
  // it tomorrow) and does not reject an unknown value: a stray class, a typo
  // from an older backend or a non-string must not discard an otherwise valid
  // result. The declared type still says ToolErrorKind; the one sanctioned
  // read is toolResultErrorKind below, which drops anything but the two
  // documented values on an error result — consumers must go through it.
  return true
}

// toolResultErrorKind is the single read of the optional error_kind
// discriminant (ADR-137): a documented value on an error result, undefined
// otherwise — the wire contract says the key rides only with `error: true`,
// and the write site (useToolEvents) persists exactly this, so no unknown
// value is ever trusted or stored.
export function toolResultErrorKind(d: ToolResultData): ToolErrorKind | undefined {
  if (d.error !== true) return undefined
  if (d.error_kind === 'invalid_call' || d.error_kind === 'execution') return d.error_kind
  return undefined
}

// normalizeToolResultImages is the pure sanitizer for the optional `images`
// array on a tool_result payload (a live event OR a persisted metadata row —
// history rows are re-read raw, so the same function must tolerate both):
// a missing/malformed array degrades to undefined, malformed entries are
// dropped, and only renderable entries survive (non-empty string media_type +
// non-empty string thumbnail; finite numeric width/height are kept, anything
// else is omitted). Never mutates its input. An entry whose thumbnail failed
// to decode on the backend arrives as an empty string — dropped here rather
// than rendered as a broken image.
export function normalizeToolResultImages(raw: unknown): ToolResultImage[] | undefined {
  if (!Array.isArray(raw)) return undefined
  const out: ToolResultImage[] = []
  for (const entry of raw) {
    if (!isObj(entry)) continue
    if (typeof entry.media_type !== 'string' || entry.media_type === '') continue
    if (typeof entry.thumbnail !== 'string' || entry.thumbnail === '') continue
    const image: ToolResultImage = { media_type: entry.media_type, thumbnail: entry.thumbnail }
    if (typeof entry.width === 'number' && Number.isFinite(entry.width)) image.width = entry.width
    if (typeof entry.height === 'number' && Number.isFinite(entry.height)) image.height = entry.height
    out.push(image)
  }
  return out.length > 0 ? out : undefined
}

// toolResultImages is the single sanctioned read of the optional images array
// on a typed ToolResultData — mirrors toolResultErrorKind: the wire contract
// says the key rides only when the tool returned image blocks, and the write
// site (useToolEvents) persists exactly the sanitized array, so no malformed
// entry is ever stored or rendered.
export function toolResultImages(d: ToolResultData): ToolResultImage[] | undefined {
  return normalizeToolResultImages(d.images)
}

export function isToolConfirmData(d: unknown): d is ToolConfirmData {
  return isObj(d) && typeof d.confirm_id === 'string' && typeof d.tool === 'string' && typeof d.args === 'string'
}
const HITL_RESOLVED_KINDS: readonly string[] = ['tool_confirm', 'ask_user', 'step_limit', 'plan_review', 'goal_proposal', 'goal_suggestion', 'mcp_input']
export function isHitlResolvedData(d: unknown): d is HitlResolvedData {
  if (!isObj(d)) return false
  if (typeof d.id !== 'string' || d.id === '') return false
  if (typeof d.kind !== 'string' || !HITL_RESOLVED_KINDS.includes(d.kind)) return false
  if (d.decision !== undefined && typeof d.decision !== 'string') return false
  return true
}
/** Element guard for one ask_user question: id/question are rendered, options
 *  are mapped into the answer form (label/value as keys + children). */
export function isAskUserQuestion(v: unknown): v is AskUserQuestion {
  if (!isObj(v)) return false
  if (typeof v.id !== 'string' || typeof v.question !== 'string') return false
  if (!isArrayOf(v.options, isAskUserOption)) return false
  if (v.multi_select !== undefined && typeof v.multi_select !== 'boolean') return false
  if (v.recommended !== undefined
      && !(Array.isArray(v.recommended) && v.recommended.every((s) => typeof s === 'string'))) return false
  return true
}
function isAskUserOption(v: unknown): v is AskUserQuestion['options'][number] {
  return isObj(v) && typeof v.label === 'string' && typeof v.value === 'string'
    && (v.description === undefined || typeof v.description === 'string')
}
export function isAskUserData(d: unknown): d is AskUserData {
  // `questions` is a required array of well-formed questions: the answer form
  // maps over it and renders every question/option directly. (The Go producer
  // rejects a question with zero options, so `options` is never null.)
  return isObj(d) && typeof d.request_id === 'string' && isArrayOf(d.questions, isAskUserQuestion)
}
/**
 * Guard for the `mcp_input` event payload. All four fields are required
 * strings on the wire (the Go struct has no omitempty), and every one of them
 * is rendered — `server` in the card header, `message` as text, `schema` as
 * the form source. The payload is UNTRUSTED server-authored content, so a
 * value of the wrong type must fail the guard before any render path sees it
 * (a non-string `message` reaching the panel would render a React child
 * error instead of a dropped event).
 */
export function isMCPInputData(d: unknown): d is MCPInputData {
  return isObj(d)
    && typeof d.request_id === 'string'
    && typeof d.server === 'string'
    && typeof d.message === 'string'
    && typeof d.schema === 'string'
}
export function isStepLimitData(d: unknown): d is StepLimitData { return isObj(d) && has(d, 'request_id', 'current_step', 'max_steps') }
export function isAutonomyDecisionData(d: unknown): d is AutonomyDecisionData {
  // Type-validate at the boundary, not just key presence: `kind`/`verdict` are
  // consumed with string operations (e.g. `isAutonomyAllowVerdict` →
  // `verdict.startsWith` in lib/autonomyDecision.ts, used by
  // AutonomyDecisionBlock), and `has()` only checks that the keys exist. A
  // corrupted or foreign payload carrying non-string values must fail the guard
  // instead of reaching a render path that would throw a TypeError.
  if (!isObj(d)) return false
  // `kind` must be one of the three gates the card knows how to render — an
  // unknown kind is mislabelled "Tool Call (auto)" by autonomyDecisionTitle
  // (it treats any non-step_limit kind as a tool gate).
  const kind = d.kind
  if (kind !== 'tool_confirm' && kind !== 'assisted_deny' && kind !== 'step_limit') return false
  if (typeof d.verdict !== 'string') return false
  // Every optional string field that is actually rendered must be a string when
  // present. The Go payload tags them `omitempty`, so absence is valid; only a
  // present non-string value (e.g. an object reaching a React child) fails.
  for (const key of ['mode', 'policy', 'tool', 'source', 'reason', 'justification', 'category', 'plan_step_id', 'signature'] as const) {
    if (key in d && d[key] !== undefined && typeof d[key] !== 'string') return false
  }
  // The optional nested network summary is validated structurally: its `flow`
  // is rendered through string operations (networkFlowLabel/networkSummary),
  // its `canonical` drives a tone, and its `hosts`/`operands` are iterated — a
  // malformed value must fail the guard, not reach a render path.
  if ('network' in d && d.network !== undefined && !isNetworkDecisionData(d.network)) return false
  return true
}

/** Structural guard for the nested network summary on a shell-exec autonomy
 *  decision (see NetworkDecisionData). */
export function isNetworkDecisionData(v: unknown): v is NetworkDecisionData {
  if (!isObj(v) || typeof v.flow !== 'string') return false
  if ('canonical' in v && v.canonical !== undefined && typeof v.canonical !== 'boolean') return false
  for (const key of ['hosts', 'operands'] as const) {
    const arr = v[key]
    if (arr !== undefined && !(Array.isArray(arr) && arr.every(x => typeof x === 'string'))) return false
  }
  return true
}
/** Element guard for one plan step (PlanData.steps / persisted plan metadata).
 *  `description` is required (both plan paths render title = summary ||
 *  description); `depends_on` may be null (Go nil slice) or absent. */
export function isPlanStepData(v: unknown): v is PlanStepData {
  if (!isObj(v)) return false
  if (v.id !== undefined && typeof v.id !== 'string') return false
  if (typeof v.description !== 'string' || typeof v.status !== 'string') return false
  if (v.summary !== undefined && typeof v.summary !== 'string') return false
  if (v.depends_on !== undefined && v.depends_on !== null
      && !(Array.isArray(v.depends_on) && v.depends_on.every((s) => typeof s === 'string'))) return false
  return true
}
export function isPlanData(d: unknown): d is PlanData {
  // `steps` is the array the plan panel maps over; Go marshals a nil slice as
  // null and the handler treats null/absent as "no steps", so only a present
  // non-array (or a malformed element) fails the guard.
  if (!isObj(d) || typeof d.step_count !== 'number') return false
  if (d.steps !== undefined && d.steps !== null && !isArrayOf(d.steps, isPlanStepData)) return false
  if (d.progress !== undefined && typeof d.progress !== 'number') return false
  if (d.current_step_index !== undefined && typeof d.current_step_index !== 'number') return false
  if (d.completed_count !== undefined && typeof d.completed_count !== 'number') return false
  if (d.total_count !== undefined && typeof d.total_count !== 'number') return false
  return true
}
export function isPlanStepStartData(d: unknown): d is PlanStepStartData {
  // `description` is stored as the row content and `summary` reaches
  // handlePlanStepStart's .trim() (live and persisted metadata) — both are
  // declared strings the guard must pin.
  if (!isObj(d) || typeof d.step_id !== 'string' || typeof d.description !== 'string') return false
  if (d.summary !== undefined && typeof d.summary !== 'string') return false
  // Additive badge key (ADR-122): optional; a present non-string must fail
  // the guard instead of leaking into the render — mirrors
  // isSubAgentLaunchData.
  if (d.model !== undefined && typeof d.model !== 'string') return false
  return true
}
export function isPlanStepCompleteData(d: unknown): d is PlanStepCompleteData {
  if (!isObj(d) || !has(d, 'step_id', 'success')) return false
  // Validate the required `duration` (a non-number would reach formatDuration)
  // and the optional failure reason symmetrically with isSubAgentCompleteData /
  // isPlanStepPausedData — fail-closed for both fields.
  if (typeof d.duration !== 'number') return false
  if ('error' in d && d.error !== undefined && typeof d.error !== 'string') return false
  // Validate optional progress fields when present.
  if ('progress' in d && d.progress !== undefined && typeof d.progress !== 'number') return false
  if ('current_step_index' in d && d.current_step_index !== undefined && typeof d.current_step_index !== 'number') return false
  if ('completed_count' in d && d.completed_count !== undefined && typeof d.completed_count !== 'number') return false
  if ('total_count' in d && d.total_count !== undefined && typeof d.total_count !== 'number') return false
  return true
}
export function isPlanStepPausedData(d: unknown): d is PlanStepPausedData {
  if (!isObj(d) || !has(d, 'step_id', 'duration')) return false
  // Same optional-field validation as plan_step_complete, minus `success` —
  // the payload never carries it (a pause is not a completion).
  if ('progress' in d && d.progress !== undefined && typeof d.progress !== 'number') return false
  if ('current_step_index' in d && d.current_step_index !== undefined && typeof d.current_step_index !== 'number') return false
  if ('completed_count' in d && d.completed_count !== undefined && typeof d.completed_count !== 'number') return false
  if ('total_count' in d && d.total_count !== undefined && typeof d.total_count !== 'number') return false
  if ('error' in d && d.error !== undefined && typeof d.error !== 'string') return false
  return true
}
export function isAssistantChunkData(d: unknown): d is AssistantChunkData {
  if (!isObjLocal(d)) return false
  const hasContent = 'content' in d && typeof d.content === 'string'
  const hasAccumulated = 'accumulated_content' in d && typeof d.accumulated_content === 'string'
  return hasContent || hasAccumulated
}
export function isAssistantDoneData(d: unknown): d is AssistantDoneData {
  return isObjLocal(d) && 'content' in d && typeof d.content === 'string'
}
export function isErrorData(d: unknown): d is ErrorData {
  // `error` becomes the rendered error-message content — a truthy non-string
  // would reach a React child slot.
  if (!isObj(d) || typeof d.error !== 'string') return false
  // session_id is always on the wire (ErrorData, no omitempty), but the guard
  // stays tolerant of its absence (Wails serialization edge cases) while
  // rejecting a present non-string, mirroring isTaskCompleteData.
  if ('session_id' in d && d.session_id !== undefined && typeof d.session_id !== 'string') return false
  return true
}
export function isTaskCompleteData(d: unknown): d is TaskCompleteData {
  if (!isObjLocal(d)) return false
  const hasValidOutput = typeof d.output === 'string'
  const hasValidRouting = isObj(d.routing_decision)
  const hasValidSuccess = typeof d.success === 'boolean'
  // Accept any valid field as sufficient evidence of a task_complete event;
  // a missing output field (e.g. Wails serialization edge case) is tolerable
  // as long as another field validates.
  if (!(hasValidOutput || hasValidRouting || hasValidSuccess)) return false
  if ('completion' in d && d.completion !== undefined && typeof d.completion !== 'string') return false
  if ('session_id' in d && d.session_id !== undefined && typeof d.session_id !== 'string') return false
  if ('answer_id' in d && d.answer_id !== undefined && typeof d.answer_id !== 'string') return false
  if ('task_id' in d && d.task_id !== undefined && typeof d.task_id !== 'string') return false
  // Allow missing output when other validators pass (defensive fallback).
  if ('output' in d && d.output !== undefined && typeof d.output !== 'string') return false
  return true
}
export function isRetryData(d: unknown): d is RetryData { return isObj(d) && has(d, 'attempt', 'max_attempts') }
export function isStepRetryData(d: unknown): d is StepRetryData { return isObj(d) && has(d, 'step_id', 'attempt', 'max_attempts') }
export function isServiceData(d: unknown): d is ServiceData {
  // `content` drives the activity label and is stored as the status row's
  // rendered content — a present non-string must fail the guard.
  return isObj(d) && typeof d.content === 'string'
    && (d.phase === undefined || typeof d.phase === 'string')
}
export function isSubAgentLaunchData(d: unknown): d is SubAgentLaunchData {
  // `description` is rendered by the subagent block (and its ErrorBoundary
  // fallback) — a truthy non-string would throw inside the fallback render.
  if (!isObj(d) || typeof d.step_id !== 'string' || typeof d.description !== 'string') return false
  if (d.plan_step_id !== undefined && typeof d.plan_step_id !== 'string') return false
  // Additive badge key (ADR-122): optional; a present non-string must fail
  // the guard instead of leaking into the render.
  if (d.model !== undefined && typeof d.model !== 'string') return false
  return true
}
export function isSubAgentCompleteData(d: unknown): d is SubAgentCompleteData {
  if (!isObj(d) || !has(d, 'step_id', 'success')) return false
  // Validate the REQUIRED fields symmetrically with isSubAgentPausedData — a
  // non-numeric duration would otherwise reach formatDuration and render a
  // broken time. Keeping this fail-closed alongside the optional `error` check
  // below avoids the asymmetry where a present-day-valid payload passes but a
  // malformed required field slips through.
  if (typeof d.duration !== 'number') return false
  // Optional failure reason — the backend attaches it only when the subagent
  // failed; reject a malformed (non-string) value rather than letting it reach
  // the block.
  const err = d.error
  if (err !== undefined && typeof err !== 'string') return false
  return true
}
export function isSubAgentPausedData(d: unknown): d is SubAgentPausedData {
  if (!isObj(d) || !has(d, 'step_id', 'duration')) return false
  if (typeof d.duration !== 'number') return false
  return true
}
export function isWorkUnitSettledData(d: unknown): d is WorkUnitSettledData {
  if (!isObj(d) || !has(d, 'step_id', 'status')) return false
  if (typeof (d as Record<string, unknown>).step_id !== 'string') return false
  if (typeof (d as Record<string, unknown>).status !== 'string') return false
  // The declared-optional `reason` is pinned like every neighboring new
  // guard: a present non-string must not slip through typed (CS #49).
  if ((d as Record<string, unknown>).reason !== undefined
      && typeof (d as Record<string, unknown>).reason !== 'string') return false
  return true
}
export function isContextFillData(d: unknown): d is ContextFillData { return isObj(d) && has(d, 'fill_percent', 'status') }
export function isContextCompactionData(d: unknown): d is ContextCompactionData { return isObj(d) && has(d, 'before_percent', 'after_percent') }
export function isCompactionStartedData(d: unknown): d is CompactionStartedData { return isObj(d) && has(d, 'strategy') }
export function isCompactionFinishedData(d: unknown): d is CompactionFinishedData {
  if (!isObj(d) || !has(d, 'strategy', 'success', 'before_percent', 'after_percent')) return false
  // Validate the optional no-op outcome flags when present (additive fields —
  // older payloads and non-no-op flows simply omit them).
  if ('nothing_compacted' in d && d.nothing_compacted !== undefined && typeof d.nothing_compacted !== 'boolean') return false
  if ('deferred_to_resume' in d && d.deferred_to_resume !== undefined && typeof d.deferred_to_resume !== 'boolean') return false
  if ('compaction_availability' in d && d.compaction_availability !== undefined && !isArrayOf(d.compaction_availability, isCompactionAvailability)) return false
  return true
}
export function isCompactionAvailability(d: unknown): d is CompactionAvailability {
  if (!isObj(d) || !has(d, 'strategy', 'available', 'reclaim_tokens', 'exact')) return false
  if (typeof (d as Record<string, unknown>).strategy !== 'string') return false
  if (typeof (d as Record<string, unknown>).available !== 'boolean') return false
  if (typeof (d as Record<string, unknown>).reclaim_tokens !== 'number') return false
  if (typeof (d as Record<string, unknown>).exact !== 'boolean') return false
  return true
}
export function isSessionTokensData(d: unknown): d is SessionTokensData {
  if (!isObj(d) || typeof d.session_input_tokens !== 'number' || typeof d.session_output_tokens !== 'number') return false
  // `model`/`family` are declared strings the always-mounted status bar
  // renders as React children — pin them like the numeric counts.
  if (typeof d.model !== 'string' || typeof d.family !== 'string') return false
  // Validate the optional throughput fields when present (additive fields —
  // older payloads simply omit them, mirroring the compaction flags above).
  if ('median_output_tok_s' in d && d.median_output_tok_s !== undefined && typeof d.median_output_tok_s !== 'number') return false
  if ('tok_s_samples' in d && d.tok_s_samples !== undefined && typeof d.tok_s_samples !== 'number') return false
  // Latency + cache observability (additive — same omission contract).
  if ('median_call_ms' in d && d.median_call_ms !== undefined && typeof d.median_call_ms !== 'number') return false
  if ('mean_call_ms' in d && d.mean_call_ms !== undefined && typeof d.mean_call_ms !== 'number') return false
  if ('max_call_ms' in d && d.max_call_ms !== undefined && typeof d.max_call_ms !== 'number') return false
  if ('call_count' in d && d.call_count !== undefined && typeof d.call_count !== 'number') return false
  if ('cached_input_tokens_total' in d && d.cached_input_tokens_total !== undefined && typeof d.cached_input_tokens_total !== 'number') return false
  if ('cache_write_tokens_total' in d && d.cache_write_tokens_total !== undefined && typeof d.cache_write_tokens_total !== 'number') return false
  if ('cache_hit_percent' in d && d.cache_hit_percent !== undefined && typeof d.cache_hit_percent !== 'number') return false
  return true
}
export function isSessionRenamedData(d: unknown): d is SessionRenamedData { return isObj(d) && has(d, 'new_name') }
export function isTaskFailedResumableData(d: unknown): d is TaskFailedResumableData {
  if (!isObjLocal(d)) return false
  if ('message' in d && typeof d.message !== 'string') return false
  // auto_retry_at is optional. A malformed value (non-number — e.g. a
  // backend-schema drift) does NOT invalidate the payload: the banner stays
  // actionable with the backend's real message, and the live handler
  // independently gates on `typeof === 'number' && > 0` before copying it
  // into the banner metadata — so a malformed deadline degrades to
  // treat-as-absent (plain manual banner) instead of discarding the event's
  // message. Dropping the whole payload over an optional field was
  // disproportionate (review fix, ADR-065 follow-up).
  return true
}
export function isTerminalOutputData(d: unknown): d is TerminalOutputData { return isObj(d) && typeof d.data === 'string' }
export function isSkillsActivatedData(d: unknown): d is SkillsActivatedData { return isObj(d) && Array.isArray(d.skills) }
export function isMCPServersActivatedData(d: unknown): d is MCPServersActivatedData { return isObj(d) && Array.isArray(d.servers) }

function isAgentMetricsCounters(v: unknown): v is AgentMetricsCounters {
  if (!isObj(v)) return false
  return (
    typeof v.repeat === 'number' &&
    typeof v.same_tool === 'number' &&
    typeof v.fruitless === 'number' &&
    typeof v.parse === 'number' &&
    typeof v.truncation === 'number' &&
    typeof v.validation === 'number'
  )
}

/** Guard for the `agent_metrics` payload; validates shape, not semantics.
 *  The profile identity fields are optional (omitempty on the Go side): payloads
 *  without them — legacy persisted rows, sessions without a recorded
 *  profile — stay valid, but a present field must be well-formed.
 *
 *  The block's container key is `model_profiles`; the pre-rename keys `slm`
 *  and `small_llm` are still accepted, so rows persisted before either rename
 *  keep validating. */
export function isAgentMetricsData(d: unknown): d is AgentMetricsData {
  if (!isObj(d)) return false
  const modelProfilesBlock = d.model_profiles ?? d.slm ?? d.small_llm
  if (
    typeof d.finish !== 'string' ||
    typeof d.parse_errors !== 'number' ||
    typeof d.steps !== 'number' ||
    typeof d.output_tokens !== 'number' ||
    typeof d.invalid_tool_calls !== 'number' ||
    !isAgentMetricsCounters(d.nudges) ||
    !isAgentMetricsCounters(d.aborts) ||
    !isObj(modelProfilesBlock) ||
    typeof (modelProfilesBlock as { enabled?: unknown }).enabled !== 'boolean' ||
    !Array.isArray((modelProfilesBlock as { variants?: unknown }).variants)
  ) {
    return false
  }
  const identity = modelProfilesBlock as { profile?: unknown; profile_kind?: unknown }
  return (
    (identity.profile === undefined || typeof identity.profile === 'string') &&
    (identity.profile_kind === undefined || identity.profile_kind === 'predefined' || identity.profile_kind === 'custom')
  )
}

/**
 * Normalize a persisted `agent_metrics` payload for history-load, tolerating
 * fields added after the row was saved. Older rows predate
 * `invalid_tool_calls`, the `truncation` and `validation` counters, and the
 * model_profiles
 * `profile`/`profile_kind` identity fields; the counters are defaulted to 0
 * and the profile fields are omitted when absent or malformed. They may also
 * predate the `small_llm` → `slm` → `model_profiles` container-key renames, so
 * any of the three keys is accepted. The live `agent_metrics` event handler keeps using the strict
 * `isAgentMetricsData` guard (Go always serializes the full shape for fresh
 * events). Returns undefined when the payload is not an agent_metrics row.
 */
export function normalizeAgentMetricsData(d: unknown): AgentMetricsData | undefined {
  if (!isObj(d)) return undefined
  if (
    typeof d.finish !== 'string' ||
    typeof d.parse_errors !== 'number' ||
    typeof d.steps !== 'number' ||
    typeof d.output_tokens !== 'number'
  ) {
    return undefined
  }
  const counters = (v: unknown): AgentMetricsCounters | undefined => {
    if (!isObj(v)) return undefined
    if (
      typeof v.repeat !== 'number' ||
      typeof v.same_tool !== 'number' ||
      typeof v.fruitless !== 'number' ||
      typeof v.parse !== 'number'
    ) {
      return undefined
    }
    return {
      repeat: v.repeat,
      same_tool: v.same_tool,
      fruitless: v.fruitless,
      parse: v.parse,
      truncation: typeof v.truncation === 'number' ? v.truncation : 0,
      validation: typeof v.validation === 'number' ? v.validation : 0,
    }
  }
  const nudges = counters(d.nudges)
  const aborts = counters(d.aborts)
  if (!nudges || !aborts) return undefined
  // Accept the current `model_profiles` key plus the pre-rename `slm` and
  // `small_llm` keys, so persisted rows from older builds still normalize.
  const small = d.model_profiles ?? d.slm ?? d.small_llm
  if (!isObj(small) || typeof small.enabled !== 'boolean' || !Array.isArray(small.variants)) {
    return undefined
  }
  // Profile identity fields are optional (omitempty on the Go side): carried
  // through when well-formed, dropped when absent or malformed — legacy rows
  // normalize to the pre-profile shape unchanged.
  const profile = typeof small.profile === 'string' ? small.profile : undefined
  const profileKind =
    small.profile_kind === 'predefined' || small.profile_kind === 'custom' ? small.profile_kind : undefined
  return {
    finish: d.finish,
    parse_errors: d.parse_errors,
    steps: d.steps,
    output_tokens: d.output_tokens,
    invalid_tool_calls: typeof d.invalid_tool_calls === 'number' ? d.invalid_tool_calls : 0,
    nudges,
    aborts,
    model_profiles: {
      enabled: small.enabled,
      variants: small.variants,
      ...(profile !== undefined ? { profile } : {}),
      ...(profileKind !== undefined ? { profile_kind: profileKind } : {}),
    },
  }
}
export function isReflectionData(d: unknown): d is ReflectionData {
  // `summary` is rendered as the reflection card body and every optional
  // string field is rendered as a React child by ReflectionBlock;
  // `insights` feeds hypotheses.map(...). Go marshals a nil Hypotheses slice
  // as null — null/absent means "none" and stays valid; only a present
  // non-array (or non-string element) fails.
  if (!isObj(d)) return false
  if (typeof d.summary !== 'string' || typeof d.attempt !== 'number') return false
  if (d.max_attempts !== undefined && typeof d.max_attempts !== 'number') return false
  if (d.insights !== undefined && d.insights !== null
      && !(Array.isArray(d.insights) && d.insights.every((s) => typeof s === 'string'))) return false
  for (const key of ['suggested_action', 'root_cause', 'failure_analysis', 'action_plan', 'reasoning'] as const) {
    if (d[key] !== undefined && typeof d[key] !== 'string') return false
  }
  return true
}
export function isToolJudgeResponseData(d: unknown): d is ToolJudgeResponseData {
  // `reasoning`/`error` land in ToolConfirmation's useState<string|null> and
  // render as React children — optional strings must be pinned when present.
  return isObj(d) && typeof d.confirm_id === 'string'
    && (d.reasoning === undefined || typeof d.reasoning === 'string')
    && (d.error === undefined || typeof d.error === 'string')
}
export function isToolJudgePhaseData(d: unknown): d is ToolJudgePhaseData { return isObj(d) && has(d, 'tool') }
export function isBlackboardUpdatedData(d: unknown): d is BlackboardUpdatedData { return isObj(d) && has(d, 'change_type') }

/** Guard for a single backend AttachmentInfo (snake_case). */
export function isAttachmentInfoRaw(v: unknown): v is AttachmentInfoRaw {
  return (
    typeof v === 'object' &&
    v !== null &&
    typeof (v as AttachmentInfoRaw).id === 'string' &&
    typeof (v as AttachmentInfoRaw).original_name === 'string' &&
    typeof (v as AttachmentInfoRaw).format === 'string' &&
    typeof (v as AttachmentInfoRaw).size_bytes === 'number'
  )
}

/** Known PasteKind discriminators (mirrors the backend PasteKind enum). */
const PASTE_KINDS: ReadonlySet<string> = new Set(['image', 'files', 'text', 'empty'])

/** Guard for a backend PasteResult (snake_case). `kind` is required and must be
 *  a known PasteKind; `files`, when present, must be an array of valid
 *  AttachmentInfoRaw records. Used by the pasteFromClipboard wrapper to reject
 *  malformed/unexpected backend responses without throwing. */
export function isPasteResultRaw(v: unknown): v is PasteResultRaw {
  if (!isObj(v)) return false
  const raw = v as unknown as PasteResultRaw
  const kind = raw.kind
  if (typeof kind !== 'string' || !PASTE_KINDS.has(kind)) return false
  const files = raw.files
  if (files !== undefined && !isArrayOf(files, isAttachmentInfoRaw)) return false
  if (raw.skipped_images !== undefined && typeof raw.skipped_images !== 'number') return false
  return true
}

/** Guard for a single backend AttachmentFailure (snake_case): both `path`
 *  and `error` are plain strings (the backend always serializes both — no
 *  omitempty on the struct fields). */
export function isAttachmentFailureRaw(v: unknown): v is AttachmentFailureRaw {
  return (
    typeof v === 'object' &&
    v !== null &&
    typeof (v as AttachmentFailureRaw).path === 'string' &&
    typeof (v as AttachmentFailureRaw).error === 'string'
  )
}

/** The `attachments:changed` payload is an object with an `attachments` array
 *  and an OPTIONAL `failed` array of per-file failures. Both arrays must fully
 *  validate: the handler consumes `failed[].path` to build the user-facing
 *  error toast, so a malformed entry must drop the event at the boundary
 *  instead of throwing inside the session event handler. */
export function isAttachmentsChangedData(d: unknown): d is AttachmentsChangedData {
  if (!isObj(d)) return false
  const atts = d.attachments
  if (!Array.isArray(atts) || !atts.every(isAttachmentInfoRaw)) return false
  const failed = d.failed
  if (failed !== undefined && (!Array.isArray(failed) || !failed.every(isAttachmentFailureRaw))) {
    return false
  }
  return true
}
/** Element guard for one checklist item (step_todo_update items): both fields
 *  are copied into the rendered ChecklistItem list. */
export function isTodoItemData(v: unknown): v is TodoItemData {
  return isObj(v) && typeof v.text === 'string' && typeof v.checked === 'boolean'
}
export function isStepTodoUpdateData(d: unknown): d is StepTodoUpdateData {
  // `items` is mapped element-wise into the checklist card — every element
  // must be a well-formed {text, checked} pair (the Go emitter builds them
  // from typed TodoItem structs, so this cannot reject a conforming payload).
  return isObj(d) && typeof d.step_id === 'string' && isArrayOf(d.items, isTodoItemData)
}

export function isPlanReviewReadyData(d: unknown): d is PlanReviewReadyData {
  return isObj(d) && typeof d.request_id === 'string' && typeof d.plan_path === 'string' && typeof d.plan_content === 'string'
}

// --- Goal event type guards ---

/** Guard for a goal_proposal payload (distinct session event). */
export function isGoalProposalData(d: unknown): d is GoalProposalData {
  return isObj(d)
    && typeof d.request_id === 'string'
    && typeof d.session_id === 'string'
    && typeof d.condition === 'string'
    && typeof d.verify === 'string'
}

/** Guard for a goal_suggestion payload (distinct session event). */
export function isGoalSuggestionData(d: unknown): d is GoalSuggestionData {
  return isObj(d)
    && typeof d.request_id === 'string'
    && typeof d.session_id === 'string'
    && typeof d.reason === 'string'
}

/** Element guard for one goal-evidence entry ({type, ref, summary}): all
 *  three fields are rendered directly in the verdict panel. */
export function isGoalEvidence(v: unknown): v is GoalEvidence {
  return isObj(v) && typeof v.type === 'string' && typeof v.ref === 'string' && typeof v.summary === 'string'
}

/** Element guard for one rejection-journal entry: attempt/reason/at are
 *  required scalars, evidence (when present) must be a valid goal-evidence
 *  array (null = the Go empty case, treated as absent). */
export function isGoalRejectionData(v: unknown): v is GoalRejectionData {
  if (!isObj(v)) return false
  if (typeof v.attempt !== 'number' || typeof v.reason !== 'string' || typeof v.at !== 'number') return false
  const arr: unknown = v.evidence
  return arr === undefined || arr === null || isArrayOf(arr, isGoalEvidence)
}

/**
 * Guard for a goal_status payload. The backend emits goal_status as a dedicated
 * session event; the required numeric/string goal fields must validate before
 * consumption, and so must the optional verdict fields — `reason` is trimmed
 * by goalTransition and `verdict`/`evidence` render as React children /
 * evidence rows (goalStatusToActiveGoal stores them verbatim for
 * GoalProposalPanel). The rejection-journal fields (`attempt`, `rejections`)
 * follow the same rule: absent (older backend snapshots) is fine, present but
 * malformed rejects the payload.
 */
export function isGoalStatusData(d: unknown): d is GoalStatusData {
  if (!isObj(d)) return false
  if (typeof d.status !== 'string'
      || typeof d.turn !== 'number'
      || typeof d.condition !== 'string'
      || typeof d.max_turns !== 'number') return false
  for (const key of ['verdict', 'reason', 'verification', 'verification_reason', 'verification_mode'] as const) {
    if (d[key] !== undefined && typeof d[key] !== 'string') return false
  }
  for (const key of ['evidence', 'verification_evidence'] as const) {
    const arr: unknown = d[key]
    // null (Go nil slice) behaves like absent — "no evidence".
    if (arr !== undefined && arr !== null && !isArrayOf(arr, isGoalEvidence)) return false
  }
  if (d.created_at !== undefined && typeof d.created_at !== 'number') return false
  if (d.attempt !== undefined && typeof d.attempt !== 'number') return false
  const journal: unknown = d.rejections
  // null (Go nil slice) behaves like absent — "no rejections yet".
  if (journal !== undefined && journal !== null && !isArrayOf(journal, isGoalRejectionData)) return false
  return true
}

/**
 * Guard for a goal_progress payload. Emitted as a dedicated session event.
 */
export function isGoalProgressData(d: unknown): d is GoalProgressData {
  if (!isObj(d)) return false
  return typeof d.turn === 'number'
    && typeof d.max_turns === 'number'
    && typeof d.condition === 'string'
}

/**
 * Guard for a goal_verdict payload — the independent verifier's rejection of
 * a "met" claim, emitted as its own dedicated session event and persisted as
 * a chat row (role goal_verdict) so the verdict survives a restart. The
 * message text (`text`) is rendered verbatim in the chat stream.
 */
export function isGoalVerdictData(d: unknown): d is GoalVerdictData {
  if (!isObj(d)) return false
  if (typeof d.verdict !== 'string'
      || typeof d.attempt !== 'number'
      || typeof d.turn !== 'number'
      || typeof d.condition !== 'string'
      || typeof d.reason !== 'string'
      || typeof d.text !== 'string') return false
  for (const key of ['kind'] as const) {
    if (d[key] !== undefined && typeof d[key] !== 'string') return false
  }
  // The goal-run identity stamp: absent on older payloads, a number when
  // present (a non-number stamp must reject the payload, not silently
  // degrade the deterministic id).
  if (d.created_at !== undefined && typeof d.created_at !== 'number') return false
  const arr: unknown = d.evidence
  // null (Go nil slice) behaves like absent — "no evidence".
  if (arr !== undefined && arr !== null && !isArrayOf(arr, isGoalEvidence)) return false
  return true
}

/**
 * Guard for a goal_phase payload — one goal-loop phase-entry marker, emitted
 * as its own dedicated session event and persisted as a chat row (role
 * goal_phase). `phase` and `turn` are the required identity inputs of the
 * deterministic marker id (goalPhaseMarkerId); the optional phase-specific
 * fields validate when present (a malformed one rejects the payload rather
 * than degrading the marker id), and an unknown `phase` string is accepted —
 * the marker renders a readable fallback label, never a dropped timeline
 * entry, when a newer backend adds a phase this build predates.
 */
export function isGoalPhaseData(d: unknown): d is GoalPhaseData {
  if (!isObj(d)) return false
  if (typeof d.phase !== 'string' || d.phase.length === 0) return false
  if (typeof d.turn !== 'number') return false
  if (d.kind !== undefined && d.kind !== 'goal_phase') return false
  if (d.created_at !== undefined && typeof d.created_at !== 'number') return false
  if (d.condition !== undefined && typeof d.condition !== 'string') return false
  if (d.remediation !== undefined && typeof d.remediation !== 'boolean') return false
  if (d.attempt !== undefined && typeof d.attempt !== 'number') return false
  for (const key of ['mode', 'pass_mode'] as const) {
    if (d[key] !== undefined && typeof d[key] !== 'string') return false
  }
  if (d.resumed !== undefined && typeof d.resumed !== 'boolean') return false
  return true
}

/**
 * Guard for a memory_read payload — facts restored from the agent's
 * persistent memory (blackboard) at task start.
 */
export function isMemoryReadData(d: unknown): d is MemoryReadData {
  if (!isObj(d)) return false
  return typeof d.step_num === 'number' && typeof d.content === 'string'
}

/**
 * Guard for a message_received payload — a user message persisted for the
 * session (normal send, nudge-resume, live interjection).
 */
export function isMessageReceivedData(d: unknown): d is MessageReceivedData {
  if (!isObj(d)) return false
  return typeof d.session_id === 'string' && typeof d.text === 'string' &&
    (d.client_send_id === undefined || typeof d.client_send_id === 'string') &&
    (d.is_nudge === undefined || typeof d.is_nudge === 'boolean')
}

// --- E2S event type guards ---

/** Guard for a single Σ checklist item: text + checked flag. */
function isE2SChecklistItem(v: unknown): v is E2SChecklistItem {
  return isObj(v) && typeof v.text === 'string' && typeof v.checked === 'boolean'
}

function isStringArray(v: unknown): v is readonly string[] {
  return isArrayOf(v, (s): s is string => typeof s === 'string')
}

/** Guard for the `workspace:tree_changed` payload: an optional
 *  `research_scoped` flag plus an optional absolute-path list (`paths`).
 *  Both fields are optional — the agent-write emitter sends no payload at
 *  all, and a payload without a usable `paths` array means "cannot scope". */
export function isTreeChangedPayload(d: unknown): d is GlobalEventMap['workspace:tree_changed'] {
  if (!isObj(d)) return false
  if (d.paths === undefined) return true
  return isStringArray(d.paths)
}

/**
 * Guard for a Σ slice (full snapshot or patch): every PRESENT field must be
 * correctly typed. Absent fields are fine — the backend seeds core keys but
 * the shape is model-patched, and unknown extension keys pass through
 * untouched (they are not rejected).
 *
 * The element shapes mirror the backend merge operator (core/e2s/merge.go),
 * which rejects a wrong-shaped element before it can be persisted — checklist
 * items are `{text, checked}` and the other list keys hold strings — so a
 * conforming snapshot always passes this guard.
 */
export function isE2SSigma(v: unknown): v is E2SSigma {
  if (!isObj(v) || Array.isArray(v)) return false
  if (v.objective !== undefined && typeof v.objective !== 'string') return false
  if (v.status !== undefined && typeof v.status !== 'string') return false
  if (v.files_touched !== undefined && !isStringArray(v.files_touched)) return false
  if (v.findings !== undefined && !isStringArray(v.findings)) return false
  if (v.decisions !== undefined && !isStringArray(v.decisions)) return false
  if (v.next_steps !== undefined && !isStringArray(v.next_steps)) return false
  if (v.done_criteria !== undefined && !isStringArray(v.done_criteria)) return false
  if (v.checklist !== undefined && !isArrayOf(v.checklist, isE2SChecklistItem)) return false
  return true
}

/**
 * Guard for an `e2s_state` payload. `state` must be a valid Σ (the current
 * backend always sends the full Σ; a partial patch slice is a reserved
 * forward form) and `turn` a number — both are always present. The forward
 * fields (`total_turns`, `max_turns`, `status`, `patch`) are OPTIONAL:
 * validated when present, tolerated when absent. An invalid payload is
 * dropped at the boundary (reportDroppedEvent) — it must never reach the e2s
 * store's snapshot application logic.
 */
export function isE2SStateData(d: unknown): d is E2SStateData {
  if (!isObj(d)) return false
  if (!isE2SSigma(d.state)) return false
  if (typeof d.turn !== 'number') return false
  if (d.total_turns !== undefined && typeof d.total_turns !== 'number') return false
  if (d.max_turns !== undefined && typeof d.max_turns !== 'number') return false
  if (d.status !== undefined && typeof d.status !== 'string') return false
  if (d.patch !== undefined && typeof d.patch !== 'boolean') return false
  return true
}

/** Element guard for one prompt-suggestion row ({id, session_id, task_id,
 *  kind, text, status, created_at}) — every field is consumed directly by the
 *  suggestions popup. */
export function isPromptSuggestionRow(v: unknown): v is PromptSuggestionRow {
  return isObj(v)
    && typeof v.id === 'string'
    && typeof v.session_id === 'string'
    && typeof v.task_id === 'string'
    && typeof v.kind === 'string'
    && typeof v.text === 'string'
    && typeof v.status === 'string'
    && typeof v.created_at === 'string'
}

/** Guard for a `prompt_suggestions` payload: the emitting session id plus its
 *  full active set (both kinds). An invalid payload is dropped at the
 *  boundary (reportDroppedEvent) — it must never reach the suggestions store. */
export function isPromptSuggestionsData(d: unknown): d is PromptSuggestionsData {
  if (!isObj(d)) return false
  if (typeof d.session_id !== 'string') return false
  if (!Array.isArray(d.suggestions)) return false
  return d.suggestions.every((row) => isPromptSuggestionRow(row))
}

/** Guard for an `answer_presentation` payload (ADR-154): the emitting session
 *  id plus the FULL persisted row (null only for a malformed emission). The
 *  consumer refetches rather than applying the payload, so the guard's job is
 *  only to keep a malformed event from reaching the refetch path's identity
 *  check — every FIELD of the row is still untrusted data downstream (the
 *  store re-validates the refetched row through the same row guard). An
 *  invalid payload is dropped at the boundary (reportDroppedEvent). */
export function isAnswerPresentationData(d: unknown): d is AnswerPresentationData {
  if (!isObj(d)) return false
  if (typeof d.session_id !== 'string') return false
  if (d.presentation === null || d.presentation === undefined) return false
  return isAnswerPresentationRow(d.presentation)
}

// --- Global event type guards ---

export type StartupError = GlobalEventMap['startup_error']

export function isStartupError(d: unknown): d is StartupError {
  return isObj(d) && typeof d.message === 'string' && typeof d.error === 'string'
}

export type RuntimeError = GlobalEventMap['runtime_error']

export function isRuntimeError(d: unknown): d is RuntimeError {
  return isObj(d) && typeof d.id === 'string' && typeof d.message === 'string'
}

/** Guard for a `project:git_config_risk` payload (dangerous git config in a
 *  newly opened project, an added work directory, or a git operation that
 *  caught a trusted repository's config drifted). `findings` must be non-empty
 *  and fully typed — the toast renders each key/description pair directly. */
export function isGitConfigRiskData(d: unknown): d is GitConfigRiskData {
  if (!isObj(d)) return false
  if (typeof d.path !== 'string' || typeof d.notice !== 'string') return false
  if (d.source !== 'project' && d.source !== 'workdir' && d.source !== 'spawn') return false
  if (!Array.isArray(d.findings) || d.findings.length === 0) return false
  if (d.reason !== undefined && typeof d.reason !== 'string') return false
  if (d.diff !== undefined && typeof d.diff !== 'string') return false
  return d.findings.every(
    (f) => isObj(f) && typeof f.key === 'string' && typeof f.description === 'string',
  )
}

/** Guard for a `files:dropped` payload (native OS drag-and-drop). */
export function isFilesDroppedData(d: unknown): d is FilesDroppedData {
  if (!isObj(d)) return false
  if (!Array.isArray(d.paths)) return false
  if (!d.paths.every((p) => typeof p === 'string')) return false
  return typeof d.x === 'number' && typeof d.y === 'number'
}

/** Guard for an `app:exit_requested` payload (intercepted quit). Strict:
 *  each session entry needs `id` and `name` strings, and `update_pending`,
 *  when present, must be a boolean. A payload that fails this guard never
 *  reaches the modal's session list — the consumer (useExitGuard) reports
 *  the drop and opens the generic list-less modal instead, because the
 *  backend has already prevented the quit and an unanswered one would
 *  leave the app unclosable. */
export function isExitRequestedData(d: unknown): d is ExitRequestedData {
  if (!isObj(d)) return false
  if (!Array.isArray(d.sessions)) return false
  if (d.update_pending !== undefined && typeof d.update_pending !== 'boolean') return false
  return d.sessions.every(
    (s) =>
      isObj(s) &&
      typeof s.id === 'string' &&
      typeof s.name === 'string' &&
      (s.hung === undefined || typeof s.hung === 'boolean'),
  )
}

/** Guard for an `app:open_settings` payload (native app menu → Settings
 *  dialog). Strict: `tab` must be a known tab id — the dialog has no
 *  fallback view for an unknown one, so an unrecognized id (e.g. an older
 *  backend naming a tab this frontend removed) is reported and dropped at
 *  the boundary (useOpenSettings) instead of opening a blank tab. */
export function isOpenSettingsData(d: unknown): d is OpenSettingsData {
  return isObj(d) && isSettingsTab(d.tab)
}

/** Guard for a `notification_clicked` payload (system-notification
 *  activation). All three fields are required strings — the backend emits
 *  empty routing ids for unattributed banners, and the consumer's
 *  unknown-session no-op needs that distinction to be reliable. A payload
 *  that fails this guard is dropped at the boundary (reportDroppedEvent). */
export function isNotificationClickedData(d: unknown): d is NotificationClickedData {
  return isObj(d) &&
    typeof d.notification_id === 'string' &&
    typeof d.session_id === 'string' &&
    typeof d.project_id === 'string'
}

// Must stay in sync with the backend's status literals and the
// VectorIndexStatus['state'] union (models.ts): "disabled" (ADR-103) is the
// master-switch off state — dropping it here would silently discard the
// payload at every ingestion point and strand a stale pre-disable state.
// "preparing" and "migration-rebuild" (ADR-104 stage 2) are the view-model
// attach window and the legacy store promotion — dropping them would strand
// a stale pre-attach state and the search auto-gate would never see the
// transition out of it (literals pinned in events.boundary.test.ts).
const VALID_VECTOR_STATES: ReadonlySet<string> = new Set(['idle', 'indexing', 'ready', 'reindexing', 'unavailable', 'loading', 'disabled', 'preparing', 'migration-rebuild'])

export function isVectorStatusInvalidation(d: unknown): d is { focus_generation: number } {
  return isObjLocal(d) && Object.keys(d).length === 1 &&
    typeof d.focus_generation === 'number' && Number.isSafeInteger(d.focus_generation) && d.focus_generation >= 0
}

export function isVectorIndexPayload(d: unknown): d is VectorIndexStatus {
  if (!isObjLocal(d)) return false
  if (typeof d.state !== 'string' || !VALID_VECTOR_STATES.has(d.state)) return false
  if (typeof d.progress !== 'number') return false
  if (typeof d.files_indexed !== 'number') return false
  if (typeof d.total_files !== 'number') return false
  if (d.focus_generation !== undefined &&
    (typeof d.focus_generation !== 'number' || !Number.isSafeInteger(d.focus_generation) || d.focus_generation < 0)) return false
  if (d.legs !== undefined) {
    const legs = d.legs
    if (!isObjLocal(legs) || typeof legs.OverlayDisabled !== 'boolean' ||
      typeof legs.CorpusDisabled !== 'boolean' || typeof legs.OverlayReason !== 'string' ||
      typeof legs.CorpusReason !== 'string') return false
  }
  // `provider_fallback_reason` is optional (omitempty) but reaches
  // .trim() in VectorIndexDiagnostics — pin the string type when present.
  if (d.provider_fallback_reason !== undefined && typeof d.provider_fallback_reason !== 'string') return false
  // `ov_device` ("gpu"|"cpu"|absent = unverified) is matched against
  // literals in VectorIndexDiagnostics — pin the string type when present.
  if (d.ov_device !== undefined && typeof d.ov_device !== 'string') return false
  // `last_error` / `error_kind` are optional (omitempty) and reach `.trim()`
  // and literal comparisons in the status pill and the search panel — pin both
  // string types when present so a malformed payload is dropped at the
  // boundary instead of crashing (or mis-typing) a render.
  if (d.last_error !== undefined && typeof d.last_error !== 'string') return false
  if (d.error_kind !== undefined && typeof d.error_kind !== 'string') return false
  // `stalled` / `stalled_stage` / `stalled_seconds` are the pass-stall
  // watchdog's live overlay (omitempty, present only while the stall window
  // is open): `stalled` gates the StalledOverlay render in IndexingStatus,
  // `stalled_stage` reaches .trim() there, and `stalled_seconds` feeds the
  // silence-duration formatter — pin all three types when present so a
  // malformed payload is dropped instead of mis-rendering the overlay.
  if (d.stalled !== undefined && typeof d.stalled !== 'boolean') return false
  if (d.stalled_stage !== undefined && typeof d.stalled_stage !== 'string') return false
  if (d.stalled_seconds !== undefined && typeof d.stalled_seconds !== 'number') return false
  return true
}

// --- Tool manager event type guards ---

function isToolManagerToolInfo(d: unknown): d is ToolManagerToolInfo {
  return isObj(d) && typeof d.name === 'string' && typeof d.version === 'string'
}

export function isToolManagerStartData(d: unknown): d is ToolManagerStartData {
  return isObj(d) && Array.isArray(d.tools) && d.tools.every(isToolManagerToolInfo)
}

const VALID_TOOL_STAGES = new Set(['download', 'extract', 'verify', 'python_bootstrap', 'done', 'failed'])

export function isToolManagerProgressData(d: unknown): d is ToolManagerProgressData {
  return isObj(d) && typeof d.tool === 'string' && typeof d.stage === 'string' &&
    VALID_TOOL_STAGES.has(d.stage) &&
    typeof d.bytes_done === 'number' && typeof d.bytes_total === 'number' &&
    (d.detail === undefined || typeof d.detail === 'string') &&
    (d.error === undefined || typeof d.error === 'string') &&
    (d.tools_total === undefined || typeof d.tools_total === 'number')
}


// --- Embedded local-model event type guards ---

const VALID_EMBEDDED_LLM_COMPONENTS: ReadonlySet<string> = new Set([
  'runtime', 'cudart', 'model', 'mmproj', 'python', 'wheels', 'pack',
])
const VALID_EMBEDDED_LLM_STAGES: ReadonlySet<string> = new Set([
  'downloading', 'verifying', 'extracting', 'signing', 'done',
])

/** Guard for an `embedded_llm:install_progress` payload. The component and the
 *  stage are closed vocabularies owned by core/embeddedllm — an unknown value
 *  is dropped rather than rendered as a mystery row. `packing`/`backend` of the
 *  state payload are deliberately NOT enumerated here: they are informational
 *  display strings, and a newly pinned backend must not make the state event
 *  fail validation. */
export function isEmbeddedLLMInstallProgressData(d: unknown): d is EmbeddedLLMInstallProgressData {
  if (!isObj(d)) return false
  if (typeof d.component !== 'string' || !VALID_EMBEDDED_LLM_COMPONENTS.has(d.component)) return false
  if (typeof d.stage !== 'string' || !VALID_EMBEDDED_LLM_STAGES.has(d.stage)) return false
  return typeof d.bytes_done === 'number' && typeof d.bytes_total === 'number'
}

/** Guard for an `embedded_llm:state` payload. Every field is always present in
 *  the backend DTO (no omitempty), so a payload missing one of them is not a
 *  state event this UI knows how to render. */
export function isEmbeddedLLMStateData(d: unknown): d is EmbeddedLLMStateData {
  if (!isObj(d)) return false
  if (typeof d.installed !== 'boolean') return false
  if (typeof d.loading !== 'boolean') return false
  if (typeof d.loaded !== 'boolean') return false
  if (typeof d.packing !== 'string') return false
  if (typeof d.backend !== 'string') return false
  if (typeof d.port !== 'number') return false
  if (typeof d.context_size !== 'number') return false
  if (typeof d.auto_unload_minutes !== 'number') return false
  if (typeof d.error !== 'string') return false
  return typeof d.install_error === 'string'
}

/** Guard for an `embedded_llm:notice` payload. `kind` is deliberately NOT
 *  enumerated: it is core's closed finding vocabulary, but a new finding kind
 *  must not make the event fail validation before the vocabulary reaches this
 *  file — the message renders fine on its own. */
export function isEmbeddedLLMNoticeData(d: unknown): d is EmbeddedLLMNoticeData {
  if (!isObj(d)) return false
  if (typeof d.kind !== 'string') return false
  if (typeof d.message !== 'string') return false
  if (typeof d.free_device_mib !== 'number') return false
  return typeof d.expected_device_mib === 'number'
}

/** The four shared subscription-auth payload states. */
const SUBSCRIPTION_AUTH_EVENT_STATES: ReadonlySet<string> = new Set([
  'pending',
  'success',
  'error',
  'cancelled',
])

/** Validate the shared secret-free subscription-auth event shape. */
export function isSubscriptionAuthEventData(d: unknown): d is SubscriptionAuthEventData {
  if (!isObj(d)) return false
  if (typeof d.state !== 'string' || !SUBSCRIPTION_AUTH_EVENT_STATES.has(d.state)) return false
  for (const key of ['auth_url', 'email', 'account_id', 'expires_at', 'error'] as const) {
    if (key in d && d[key] !== undefined && typeof d[key] !== 'string') return false
  }
  return true
}

export function isChatGPTAuthEventData(d: unknown): d is ChatGPTAuthEventData {
  return isSubscriptionAuthEventData(d)
}

export function isKimiAuthEventData(d: unknown): d is KimiAuthEventData {
  return isSubscriptionAuthEventData(d)
}
