// Chat / task API wrappers

import { getApp } from './runtime'
import { logger } from '@/lib/logger'
import { isChatMessage, isTokenInfo, isArrayOf, isObj } from '@/types/guards'
import { isCompactionAvailability } from '@/types/events'
import type { ChatMessage, TokenInfo, CompactionAvailability } from '@/types/models'
import type { WorkspaceChoiceWire } from '@/stores/sessionWorkspaceStore'

/**
 * Send a user message to the session's agent.
 *
 * `activeSkills` (arg 3), `activeAgents` (arg 4) and `activeMCPServers`
 * (arg 5) are the partitioned `/`-refs of the message text (issue #110,
 * extended by the MCP mention flow): skill names → activeSkills (`## Active
 * Skills`), agent names → activeAgents (`## Requested Subagents`), MCP
 * server names → activeMCPServers (`## Requested MCP Servers` soft
 * directive + manual-mode gating); collision-qualified `/skill: x` /
 * `/agent: x` / `/mcp: x` spellings carry their explicit kind. `#` has no
 * ref meaning anymore.
 *
 * @param goal       Enable goal mode for the first message of a task (OR-ed
 *                   with any /goal prefix the message text carries).
 * @param goalBudget Optional JSON budget override ({"max_turns":N});
 *                   empty = unlimited.
 * @param e2s        Enable the explicit-execution-state (E2S) loop for the
 *                   first message of a task. Mutually exclusive with goal.
 * @param reviewMode Marks the message as code review feedback the agent must
 *                   address (the system prompt gains a Code Review section).
 * @param clientSendId Optional id of the optimistic user card this surface
 *                     rendered before the RPC; the message_received echo
 *                     carries it back so the sending surface dedups the echo
 *                     by identity (two surfaces sending identical text inside
 *                     the echo window stay two cards). Empty when no
 *                     optimistic card was rendered.
 * @param workspace  The fresh window's workspace choice (ADR-091): a pending
 *                   branch pick makes THIS send provision the managed
 *                   worktree and bind the session before the task starts.
 *                   Null (every ordinary send, continuation, nudge) is a
 *                   no-op; a choice on a non-fresh session is refused by the
 *                   backend with a typed not-fresh error.
 */
export async function sendMessage(
  sessionId: string,
  text: string,
  activeSkills: string[] = [],
  activeAgents: string[] = [],
  activeMCPServers: string[] = [],
  modelOverride: string = '',
  reasoningOverride: string = '',
  goal: boolean = false,
  goalBudget: string = '',
  e2s: boolean = false,
  reviewMode: boolean = false,
  clientSendId: string = '',
  workspace: WorkspaceChoiceWire | null = null,
): Promise<void> {
  try {
    const app = getApp()
    // Positional args must match the Go SendMessage binding EXACTLY
    // (id, text, skills, agents, mcpServers, modelOverride, reasoning, goal,
    // goalBudget, e2s, reviewMode, clientSendId, workspace) — a drift
    // silently drops mode flags before they reach HandleOptions.
    await app.SendMessage(sessionId, text, activeSkills, activeAgents, activeMCPServers, modelOverride, reasoningOverride, goal, goalBudget, e2s, reviewMode, clientSendId, workspace)
  } catch (err) {
    logger.error('Failed to send message:', err)
    throw err
  }
}

export async function cancelTask(sessionId: string): Promise<void> {
  try {
    const app = getApp()
    await app.CancelTask(sessionId)
  } catch (err) {
    logger.error('Failed to cancel task:', err)
    throw err
  }
}

/**
 * Fetch a session's full content history, oldest-first, in a single call.
 * Go marshals a nil slice to JSON null, so a session with no history
 * legitimately arrives as null — normalize it to [] for consumers.
 */
export async function getSessionHistory(sessionId: string): Promise<ChatMessage[]> {
  try {
    const app = getApp()
    const result = await app.GetSessionHistory(sessionId)
    // Go marshals a nil slice to JSON null — treat it as an empty history.
    if (result === undefined || result === null) return []
    if (!isArrayOf(result, isChatMessage)) {
      logger.error('getSessionHistory: unexpected response shape, returning empty history', result)
      return []
    }
    return result
  } catch (err) {
    logger.error('Failed to get session history:', err)
    throw err
  }
}

export async function getSessionTokens(sessionId: string): Promise<TokenInfo> {
  try {
    const app = getApp()
    const result = await app.GetSessionTokens(sessionId)
    if (!isTokenInfo(result)) {
      throw new Error('getSessionTokens: backend returned invalid data')
    }
    return result
  } catch (err) {
    logger.error('Failed to get session tokens:', err)
    throw err
  }
}

export async function resumeTask(sessionId: string, modelOverride: string = '', reasoningOverride: string = ''): Promise<void> {
  try {
    const app = getApp()
    await app.ResumeTask(sessionId, modelOverride, reasoningOverride)
  } catch (err) {
    logger.error('Failed to resume task:', err)
    throw err
  }
}

/**
 * Cooperatively pause the running task in a session. The executor checks the
 * pause signal at every step boundary, stops at a checkpoint, and the task is
 * persisted as paused so a later resume (or nudge-resume) can re-enter.
 * No-op when no request is in flight.
 */
export async function pauseSession(sessionId: string): Promise<void> {
  try {
    const app = getApp()
    await app.PauseSession(sessionId)
  } catch (err) {
    logger.error('Failed to pause session:', err)
    throw err
  }
}

/**
 * Interrupt the session's parked wait tool (wait / wait_for_one / wait_for_all)
 * so it returns immediately and the task continues. Resolves true when a parked
 * wait was found and interrupted; false is a NORMAL outcome (no parked wait —
 * the session is idle/paused or the wait already settled), NOT an error, so
 * callers treat it as a silent no-op. Transport failures are logged here and
 * resolve false for the same reason: an interrupt that did not happen must
 * never surface as a rejection into a card-header click handler.
 */
export async function interruptWait(sessionId: string): Promise<boolean> {
  try {
    const app = getApp()
    return (await app.InterruptWait(sessionId)) === true
  } catch (err) {
    logger.error('Failed to interrupt wait:', err)
    return false
  }
}

/**
 * Resume a paused task. The optional modelOverride/reasoningOverride apply the
 * user's current selection to the resumed task. The optional nudge seeds the
 * resumed turn with a trailing user message (used by the UI's nudge input on a
 * paused session). Returns nil if there is nothing to resume.
 */
export async function resumeSession(sessionId: string, modelOverride: string = '', reasoningOverride: string = '', nudge: string = ''): Promise<void> {
  try {
    const app = getApp()
    await app.ResumeSession(sessionId, modelOverride, reasoningOverride, nudge)
  } catch (err) {
    logger.error('Failed to resume session:', err)
    throw err
  }
}

/**
 * Start a manual context compaction of the session's conversation history
 * with the named strategy ("sliding_window" | "summarization" |
 * "hierarchical"). Asynchronous: a running task is paused first (exactly like
 * pauseSession, waiting for its checkpoint), then compacted, then auto-resumed.
 * Progress arrives via the compaction_started / compaction_finished session
 * events. Rejects immediately for an unknown strategy or when a compaction is
 * already in flight.
 */
export async function compactSessionContext(sessionId: string, strategy: string): Promise<void> {
  try {
    const app = getApp()
    await app.CompactSessionContext(sessionId, strategy)
  } catch (err) {
    logger.error('Failed to start context compaction:', err)
    throw err
  }
}

/**
 * Cancel an in-flight manual context compaction. When the flow is still
 * waiting for the running task's pause checkpoint it skips the compaction
 * (the history stays untouched); when the compaction is running it aborts the
 * summarize calls. No-op when nothing is compacting.
 */
export async function cancelSessionCompaction(sessionId: string): Promise<void> {
  try {
    const app = getApp()
    await app.CancelSessionCompaction(sessionId)
  } catch (err) {
    logger.error('Failed to cancel context compaction:', err)
    throw err
  }
}

export async function cancelUnfinishedTask(sessionId: string): Promise<void> {
  try {
    const app = getApp()
    await app.CancelUnfinishedTask(sessionId)
  } catch (err) {
    logger.error('Failed to cancel unfinished task:', err)
    throw err
  }
}

/** One durable execution unit's lifecycle, as reported by
 *  GetSessionRuntimeStatus.work_units (see backend workUnitSnapshot). StepID is
 *  the same id the subagent_launch/plan_step_start chat events carry. */
export interface WorkUnitSnapshot {
  step_id: string
  /** Unit classification: 'subagent' | 'plan_step' | 'goal_verification' | ... */
  kind?: string
  /** 'pending' | 'running' | 'paused' | 'completed' | 'failed' | 'interrupted' */
  status: string
  parent_id?: string
}

/** Live/persisted execution state of a session (see backend GetSessionRuntimeStatus). */
export interface SessionRuntimeStatus {
  active: boolean
  has_unfinished_task: boolean
  unfinished_task_id?: string
  /** Raw persisted status of the resumable task ("in_progress" | "paused" |
   *  "failed"), or absent when there is none. Lets the reconcile seed the live
   *  overlay with the exact value instead of collapsing to "failed". */
  unfinished_task_status?: string
  /** True when the resumable unfinished task is cooperatively paused. */
  paused: boolean
  /** True while a manual context compaction is in flight. */
  compacting?: boolean
  /**
   * Per-strategy manual-compaction prediction for the session's current
   * conversation history (see backend GetSessionRuntimeStatus): whether each
   * strategy would actually shrink the dialogue right now, plus its predicted
   * reclaim. Absent/undefined/null (older backend, unknown session, or a
   * session without an in-memory orchestrator) fails OPEN: the
   * compact menu shows every strategy clickable, and a pointless click reports
   * the existing nothing_compacted outcome.
   */
  compaction_availability?: CompactionAvailability[]
  /**
   * Live activity label tracked by the backend emitter ("Thinking...",
   * "Routing request...", "Generating response...", ...). Authoritative only
   * while `active`; replaces the frozen activityStatus left over from before
   * a session/project switch. Empty when no tracked event has fired yet.
   */
  activity?: string
  /** True while an assistant stream is open (chunk without the closing done). */
  streaming?: boolean
  /**
   * Durable work-unit snapshot for the session's resumable task (see backend
   * GetSessionRuntimeStatus). The session-load reconciliation aligns
   * paused/interrupted delegate & plan-step chat blocks against it so they do
   * not render a stale "running" after a restart. Absent (older backend / no
   * resumable task) leaves the blocks driven by the replayed messages alone.
   */
  work_units?: WorkUnitSnapshot[]
}

// isWorkUnitSnapshot validates one work-unit entry: a step id and a status are
// required; kind/parent_id are optional metadata.
function isWorkUnitSnapshot(u: unknown): u is WorkUnitSnapshot {
  return typeof u === 'object' && u !== null
    && typeof (u as Record<string, unknown>).step_id === 'string'
    && typeof (u as Record<string, unknown>).status === 'string'
}

function isSessionRuntimeStatus(d: unknown): d is SessionRuntimeStatus {
  return typeof d === 'object' && d !== null
    && typeof (d as Record<string, unknown>).active === 'boolean'
    && typeof (d as Record<string, unknown>).has_unfinished_task === 'boolean'
    // `paused` is declared-required (the reconcile overlay reads it: an
    // undefined would collapse paused detection) — validate it like its
    // boolean siblings (CS #51).
    && typeof (d as Record<string, unknown>).paused === 'boolean'
    && (!('unfinished_task_status' in d)
      || (d as Record<string, unknown>).unfinished_task_status === undefined
      || typeof (d as Record<string, unknown>).unfinished_task_status === 'string')
    && (!('compaction_availability' in d)
      || (d as Record<string, unknown>).compaction_availability === undefined
      || (d as Record<string, unknown>).compaction_availability === null
      || isArrayOf((d as Record<string, unknown>).compaction_availability, isCompactionAvailability))
    && (!('compacting' in d)
      || (d as Record<string, unknown>).compacting === undefined
      || typeof (d as Record<string, unknown>).compacting === 'boolean')
    && (!('streaming' in d)
      || (d as Record<string, unknown>).streaming === undefined
      || typeof (d as Record<string, unknown>).streaming === 'boolean')
    && (!('activity' in d)
      || (d as Record<string, unknown>).activity === undefined
      || typeof (d as Record<string, unknown>).activity === 'string')
    && (!('work_units' in d)
      || (d as Record<string, unknown>).work_units === undefined
      || (d as Record<string, unknown>).work_units === null
      || isArrayOf((d as Record<string, unknown>).work_units, isWorkUnitSnapshot))
}

/**
 * Query whether a task is running in the session and whether an unfinished
 * (resumable) task is persisted. Returns null on failure — callers must treat
 * null as "unknown", not as "idle".
 */
export async function getSessionRuntimeStatus(sessionId: string): Promise<SessionRuntimeStatus | null> {
  try {
    const app = getApp()
    const result = await app.GetSessionRuntimeStatus(sessionId)
    if (!isSessionRuntimeStatus(result)) {
      logger.error('getSessionRuntimeStatus: unexpected response shape', result)
      return null
    }
    return result
  } catch (err) {
    logger.error('Failed to get session runtime status:', err)
    return null
  }
}

// --- Pending HITL actions ---

export interface PendingToolConfirm {
  confirm_id: string
  tool: string
  args: string
  reasoning?: string
  tool_call_id?: string
  disable_judge?: boolean
}

export interface PendingStepLimit {
  request_id: string
  current_step: number
  max_steps: number
  reason?: string
}

export interface PendingPlanApproval {
  request_id: string
  plan_path: string
  plan_content: string
}

export interface PendingAskUser {
  request_id: string
  questions: Array<{ id: string; question: string; options: Array<{ label: string; value: string }>; multi_select?: boolean; recommended?: string[] }>
}

/**
 * One pending MRTR elicitation question from an MCP server (ADR-151) — the
 * card the frontend renders from `schema` and answers via the
 * mcp_input_response event. `message` and `schema` are UNTRUSTED
 * server-authored content (rendered as plain text); `schema` is the JSON
 * Schema of the expected answer as raw JSON text.
 */
export interface PendingMCPInput {
  request_id: string
  server: string
  message: string
  schema: string
}

export interface PendingGoalProposal {
  request_id: string
  condition: string
  verify: string
  /** Per-goal verification mode ('executable' | 're_derivation'); absent means
   *  the default ('executable'). */
  verification_mode?: string
}

export interface PendingGoalSuggestion {
  request_id: string
  reason: string
}

export interface PendingActionsResponse {
  tool_confirms: PendingToolConfirm[]
  step_limits: PendingStepLimit[]
  plan_approvals: PendingPlanApproval[]
  ask_user: PendingAskUser[]
  mcp_input: PendingMCPInput[]
  goal_proposals: PendingGoalProposal[]
  goal_suggestions: PendingGoalSuggestion[]
}

// isPendingActionsResponse validates the GetPendingActions response shape.
// Each kind must be an array OR null/absent: Go's encoding/json marshals a nil
// slice to JSON `null` (not `[]`), so a session without a given kind of
// pending action legitimately produces null for that field. null/absent is
// treated as "no pending actions of this kind" and normalized to [] by the
// caller — rejecting it here would silently disable HITL reconciliation.
// ELEMENT shapes are validated separately (guards below) and enforced by
// per-element filtering in getPendingActions, so one malformed entry is
// dropped without discarding the session's remaining pending prompts.
function isPendingActionsResponse(d: unknown): boolean {
  if (typeof d !== 'object' || d === null) return false
  const o = d as Record<string, unknown>
  const kinds = [o.tool_confirms, o.step_limits, o.plan_approvals, o.ask_user, o.mcp_input, o.goal_proposals, o.goal_suggestions]
  return kinds.every(k => k === undefined || k === null || Array.isArray(k))
}

// --- Per-kind element guards (fields the reconciliation and the pending bar
// read/render: ids, rendered strings, question options) ---

function isPendingToolConfirm(v: unknown): v is PendingToolConfirm {
  return isObj(v)
    && typeof v.confirm_id === 'string'
    && typeof v.tool === 'string'
    && typeof v.args === 'string'
}

function isPendingStepLimit(v: unknown): v is PendingStepLimit {
  return isObj(v)
    && typeof v.request_id === 'string'
    && typeof v.current_step === 'number'
    && typeof v.max_steps === 'number'
}

function isPendingPlanApproval(v: unknown): v is PendingPlanApproval {
  return isObj(v)
    && typeof v.request_id === 'string'
    && typeof v.plan_path === 'string'
    && typeof v.plan_content === 'string'
}

function isPendingAskUser(v: unknown): v is PendingAskUser {
  if (!isObj(v) || typeof v.request_id !== 'string' || !Array.isArray(v.questions)) return false
  // The answer form renders every question + option; the Go producer rejects
  // a question with zero options, so requiring >=1 well-formed option cannot
  // reject a conforming payload.
  return v.questions.every((q) =>
    isObj(q)
    && typeof q.id === 'string'
    && typeof q.question === 'string'
    && Array.isArray(q.options)
    && q.options.every((opt) => isObj(opt) && typeof opt.label === 'string' && typeof opt.value === 'string'))
}

function isPendingMCPInput(v: unknown): v is PendingMCPInput {
  // All four fields are rendered by the card (server in the header, message
  // as text, schema as the form source) and are required strings on the Go
  // struct — a wrong-typed value must be dropped per-element, not rendered.
  return isObj(v)
    && typeof v.request_id === 'string'
    && typeof v.server === 'string'
    && typeof v.message === 'string'
    && typeof v.schema === 'string'
}

function isPendingGoalProposal(v: unknown): v is PendingGoalProposal {
  return isObj(v)
    && typeof v.request_id === 'string'
    && typeof v.condition === 'string'
    && typeof v.verify === 'string'
}

function isPendingGoalSuggestion(v: unknown): v is PendingGoalSuggestion {
  return isObj(v)
    && typeof v.request_id === 'string'
    && typeof v.reason === 'string'
}

/** Filter one kind's array down to well-formed elements (null/absent → []),
 *  so a single malformed entry is skipped instead of poisoning reconciliation. */
function filterKind<T>(raw: unknown, guard: (v: unknown) => v is T): T[] {
  if (!Array.isArray(raw)) return []
  return raw.filter((el): el is T => guard(el))
}

/**
 * Fetch all pending HITL prompts (tool_confirm, step_limit, plan_review,
 * ask_user, mcp_input, goal_proposal, goal_suggestion) currently blocking a
 * session's agent goroutine. Called on
 * session switch to resurface prompts whose events were missed while the
 * session was in the background, and to reconcile stale persisted prompts
 * (a persisted HITL message NOT in this response has already been resolved).
 */
export async function getPendingActions(sessionId: string): Promise<PendingActionsResponse | null> {
  try {
    const app = getApp()
    const result = await app.GetPendingActions(sessionId)
    if (!isPendingActionsResponse(result)) {
      logger.error('getPendingActions: unexpected response shape', result)
      return null
    }
    // Normalize null/absent kinds to empty arrays (Go nil-slice → JSON null)
    // and drop malformed ELEMENTS per kind (per-element fail-closed): the
    // reconciliation maps confirm_id/request_id off every entry, so one
    // malformed element must be skipped rather than breaking the whole
    // session-load reconciliation (which would leave stale HITL prompts
    // unresolved and the session appearing hung).
    const o = result as Record<string, unknown>
    return {
      tool_confirms: filterKind<PendingToolConfirm>(o.tool_confirms, isPendingToolConfirm),
      step_limits: filterKind<PendingStepLimit>(o.step_limits, isPendingStepLimit),
      plan_approvals: filterKind<PendingPlanApproval>(o.plan_approvals, isPendingPlanApproval),
      ask_user: filterKind<PendingAskUser>(o.ask_user, isPendingAskUser),
      mcp_input: filterKind<PendingMCPInput>(o.mcp_input, isPendingMCPInput),
      goal_proposals: filterKind<PendingGoalProposal>(o.goal_proposals, isPendingGoalProposal),
      goal_suggestions: filterKind<PendingGoalSuggestion>(o.goal_suggestions, isPendingGoalSuggestion),
    }
  } catch (err) {
    logger.error('Failed to get pending actions:', err)
    return null
  }
}

/**
 * Persist the resolution of a stale HITL prompt so it does not reappear as
 * pending on the next session reload. This is a best-effort write — the
 * in-memory store is already updated optimistically; this call makes the
 * resolution durable. The backend ResolvePendingMessage matches the persisted
 * message by (role, matchField, matchValue) and merges `extra` into its
 * metadata.
 */
export async function resolveStalePrompt(
  sessionId: string,
  role: string,
  matchField: string,
  matchValue: string,
  extra: Record<string, unknown>,
): Promise<void> {
  try {
    const app = getApp()
    await app.ResolvePendingMessage(sessionId, role, matchField, matchValue, extra)
  } catch (err) {
    // Best-effort: a missed persist is self-healing via stale reconciliation
    // on the next reload (the prompt resolves in-memory again).
    logger.error('Failed to persist stale prompt resolution:', err)
  }
}
