import type { ChatMessageUI, MessageType, DisplayItem, GroupedMessages, WorkUnitBlockStatus } from '@/types/messages'
import type { ChatMessage, PlanGroup, PlanItem } from '@/types/models'
import type { AgentMetricsData, GoalPhaseName } from '@/types/events'
import { normalizeAgentMetricsData, isGoalStatusData } from '@/types/events'
import type { ActiveGoal, GoalProgress } from '@/stores/goalStore'
import { reconstructContent, buildHistoryId, collapseThoughts, dedupThoughtVsAnswer, extractMeta, normalizeThoughtContent, parsePlanSteps, parseGoalEvidenceList } from './chatUtilsHelpers'
import { buildGoalTransitionNotice, goalStatusToActiveGoal, type GoalCarryOver } from './goalTransition'
import {
  handlePlanStepStart, handlePlanStepComplete, handlePlanStepPaused,
  handleSubAgentLaunch, handleSubAgentComplete, handleSubAgentPaused,
  handleReflection, handleStepTodoUpdate, resumePausedStep,
  handleToolCall, handleToolResult, handleActionMessage,
  type ToolLike, type StepLikeItem, type ActionDisplayItem, type PendingToolResult,
} from './chatGroupingHandlers'

export { collapseThoughts } from './chatUtilsHelpers'

// Structural identity + reuse for the re-grouped item tree (see the module doc
// in displayItemStability.ts). Re-exported here so chat consumers keep a single
// import surface for grouping helpers.
export { areDisplayItemsEqual, stabilizeDisplayItems } from './displayItemStability'

// Role-to-type mapping for history conversion.
// The key type is narrowed to known backend roles for compile-time safety (S-35).
type ChatRole = 'user' | 'assistant' | 'tool_call' | 'tool_result'
  | 'routing' | 'reflection' | 'plan' | 'error'
  | 'thought' | 'thinking' | 'step_done'
  | 'plan_step_start' | 'plan_step_complete'
  | 'plan_step_paused'
  | 'retry' | 'step_retry'
  | 'subagent_launch' | 'subagent_complete'
  | 'subagent_paused'
  | 'tool_confirm' | 'ask_user' | 'task_cancelled'
  | 'status' | 'task_resumed'
  | 'task_failed_resumable' | 'step_limit' | 'context_compaction'
  | 'step_todo_update' | 'memory_read' | 'plan_review'
  | 'review_prompt'
  | 'autonomy_decision'
  | 'goal_proposal'
  | 'goal_status'
  | 'goal_suggestion'
  | 'goal_verdict'
  | 'goal_phase'

export const roleToType: Record<ChatRole, MessageType> = {
  user: 'user', assistant: 'assistant', tool_call: 'tool_call', tool_result: 'tool_result',
  routing: 'routing', reflection: 'reflection', plan: 'plan', error: 'error',
  thought: 'thought', thinking: 'thinking', step_done: 'step_done',
  plan_step_start: 'plan_step_start', plan_step_complete: 'plan_step_complete',
  plan_step_paused: 'plan_step_paused',
  retry: 'retry', step_retry: 'step_retry',
  subagent_launch: 'subagent_launch', subagent_complete: 'subagent_complete',
  subagent_paused: 'subagent_paused',
  tool_confirm: 'tool_confirm', ask_user: 'ask_user', task_cancelled: 'error',
  status: 'status', task_resumed: 'task_resumed',
  // task_failed_resumable and step_limit keep their own types on reload so
  // groupMessages can render the Resume / decision affordances in the chat
  // stream (their staleness is reconciled against GetSessionRuntimeStatus
  // and GetPendingActions after load).
  task_failed_resumable: 'task_failed_resumable', step_limit: 'step_limit', context_compaction: 'context_compaction',
  step_todo_update: 'step_todo_update',
  memory_read: 'memory_read',
  plan_review: 'plan_review',
  // Legacy review_prompt rows (the removed post-task code-review prompt card)
  // render through the same non-blocking `status` service notice as other
  // status rows. The role stays in ChatRole so persisted rows keep converting
  // (and dedupe by their stable review-prompt-{prompt_id} history id) instead
  // of falling back to assistant.
  review_prompt: 'status',
  // autonomy_decision rows are persisted audit records of automatic
  // (no-human) decisions; they keep their own message type so groupMessages
  // renders a dedicated non-blocking card (AutonomyDecisionBlock; content
  // rebuilt by reconstructContent) instead of reusing the generic `status`
  // service row.
  autonomy_decision: 'autonomy_decision',
  goal_proposal: 'goal_proposal',
  goal_status: 'goal_status',
  goal_suggestion: 'goal_suggestion',
  // The independent verifier's verdict on a "met" claim — a persistent
  // verdict message (persisted row + live event share the goal_verdict type).
  goal_verdict: 'goal_verdict',
  // A goal-loop phase-entry marker (ADR-161 D6) — a persistent timeline row
  // rendered as a compact pinned marker.
  goal_phase: 'goal_phase',
}

/** Convert a persisted ChatMessage to ChatMessageUI, matching live event shape. */
export function chatMessageToUI(msg: ChatMessage): ChatMessageUI {
  let metadata: Record<string, unknown> | undefined
  // metadata field comes from the backend as number[] (Go json.RawMessage → Wails byte array).
  // Deserialize to a structured object; also handles string metadata for test compatibility.
  if (msg.metadata) {
    try {
      if (Array.isArray(msg.metadata) && msg.metadata.length > 0) {
        const str = String.fromCharCode(...msg.metadata)
        metadata = JSON.parse(str)
      } else if (typeof msg.metadata === 'string') {
        metadata = JSON.parse(msg.metadata)
      } else {
        // Already a plain object (test-only path)
        metadata = msg.metadata as unknown as Record<string, unknown>
      }
    } catch { metadata = undefined }
  }
  // The durable answer id rides the message metadata so the presentation
  // card can key on it after a reload (the live path stamps it from the
  // task_complete event).
  if (typeof msg.answer_id === 'string' && msg.answer_id !== '') {
    metadata = { ...(metadata ?? {}), answer_id: msg.answer_id }
  }
  const msgType = roleToType[msg.role as ChatRole] || 'assistant'
  const timestamp = msg.created_at ? new Date(msg.created_at).getTime() : 0
  const content = reconstructContent(msg.role, msg.content, metadata)
  const id = buildHistoryId(msg.id, msg.role, metadata, timestamp)
  return { id, sessionId: msg.session_id, type: msgType, content, metadata, timestamp }
}

/**
 * Predicate for filtering persisted history rows before conversion to UI.
 *
 * "event_unknown" rows are transient UI events (attachments:changed,
 * session_pinned/unpinned/archived) that leaked into the DB before they were
 * added to the persister's transient list (backend/session/event_persister.go).
 * Their content is the raw JSON metadata payload, which would render as garbage
 * text. Drop them at history-load time so existing DBs are cleaned up
 * transparently without a migration.
 */
export function isPersistableHistoryMessage(msg: ChatMessage): boolean {
  return msg.role !== 'event_unknown'
}

/**
 * Predicate for the legacy `review_prompt` history rows — the post-task
 * code-review prompt card removed by ADR-060. Existing databases still carry
 * these rows (the backend owned their body: "Uncommitted changes detected in
 * this repository."), and each one would otherwise surface as a stale muted
 * `status` line at the tail of a session's chat via the legacy role map. The
 * feature is gone and the row carries no actionable content, so it is dropped
 * at history-load time (alongside the event_unknown filtering) instead of
 * being rendered.
 */
export function isLegacyReviewPromptRow(msg: ChatMessage): boolean {
  return msg.role === 'review_prompt'
}

/**
 * Extract the newest per-run agent quality report from persisted history
 * rows. The Go persister stores `agent_metrics` events as role-`status`
 * messages (payload in metadata); the live handler routes the same payload
 * to `planStore.sessionStats.lastAgentMetrics` — this restores that store
 * state on reload. Returns undefined when the session has no metrics row.
 */
export function lastAgentMetricsFromHistory(messages: ChatMessageUI[]): AgentMetricsData | undefined {
  for (let i = messages.length - 1; i >= 0; i--) {
    const meta = messages[i]!.metadata
    if (meta !== undefined) {
      const normalized = normalizeAgentMetricsData(meta)
      if (normalized !== undefined) return normalized
    }
  }
  return undefined
}

/**
 * Predicate for persisted `agent_metrics` rows (role `status`, payload in
 * metadata). These rows are session store-state, not chat content — the
 * live `agent_metrics` handler never adds a chat message — so history-load
 * filters them out of the chat while `lastAgentMetricsFromHistory` turns
 * the newest one back into the ExecutionPanels stats row.
 */
export function isAgentMetricsRow(msg: ChatMessageUI): boolean {
  return msg.type === 'status' && msg.metadata !== undefined && normalizeAgentMetricsData(msg.metadata) !== undefined
}

/**
 * The "Routing request..." boilerplate the orchestrator emits once at the
 * start of every task. It is an activity-only notice (it drives the live
 * activity label) and is deliberately NOT a chat message: the backend tags it
 * with a non-"orchestration" service phase so it is neither persisted nor
 * rendered live (see core/orchestrator_handle.go and
 * backend/session/event_persister.go). Sessions persisted before that change
 * still carry the row, so history-load drops it to clean up existing DBs
 * transparently without a migration. The routing decision itself is a separate
 * `routing` row and is unaffected.
 */
const ROUTING_REQUEST_CONTENT = 'Routing request...'

export function isRoutingRequestRow(msg: ChatMessageUI): boolean {
  // Require the persisted "orchestration" phase too, not the human-readable text
  // alone: matching on content only would silently drop a future
  // orchestration-phase service row that happens to carry this exact text.
  // Legacy boilerplate rows were persisted with phase "orchestration" (the
  // pre-change production value); the current notice uses phase "routing" and is
  // deliberately never persisted, so nothing new matches.
  return msg.type === 'status'
    && msg.content === ROUTING_REQUEST_CONTENT
    && msg.metadata?.phase === 'orchestration'
}

/** Transform a flat list of ChatMessageUI into a display-ready tree.
 *
 * `workUnitStatus` is the durable work-unit overlay from the session-load
 * reconciliation (chatStore.workUnitStatus, keyed by step id). It is applied
 * LAST so a paused/interrupted unit whose replayed messages carry no terminal
 * event renders its true state instead of a stale "running". A message-derived
 * terminal status (completed/failed) is authoritative and never downgraded;
 * only a non-terminal block (running/paused) can be corrected by the snapshot.
 */
export function groupMessages(messages: ChatMessageUI[], workUnitStatus?: Record<string, WorkUnitBlockStatus>): GroupedMessages {
  const items: DisplayItem[] = []
  const openSteps = new Map<string, StepLikeItem>()
  const stepIdCounts = new Map<string, number>()
  const stepIndexMap = new Map<string, { num: number; title: string; description: string }>()
  const toolItemsByKey = new Map<string, ToolLike>()
  // Index of tool cards by their message id, each with the container array
  // (root items or a step/subagent's children) they were pushed into. Used to
  // anchor a resolved tool_confirm directly beneath the tool call that
  // triggered it (linked via tool_msg_id).
  const toolItemById = new Map<string, { item: ToolLike; container: DisplayItem[] }>()
  const pendingResults = new Map<string, PendingToolResult>()
  // Track the latest checklist per key (stepId || '' for standalone) so
  // earlier superseded updates can be removed from their container, and
  // active (incomplete) checklists can be sunk to the end of their container.
  const checklistsByKey = new Map<string, { item: DisplayItem & { kind: 'checklist' }; container: DisplayItem[] }>()
  // Unresolved pending actions (tool_confirm, ask_user, step_limit,
  // plan_review, resume_action) tracked in stream order so the sinking
  // post-pass can move them to the very bottom of the chat. Resolved actions
  // are pushed into items but NOT tracked here — they stay at their stream
  // position, like settled checklists.
  const activeActions: ActionDisplayItem[] = []

  const pushItem = (item: DisplayItem, planStepId?: string): DisplayItem[] => {
    const container = planStepId ? openSteps.get(planStepId) : null
    if (container) {
      resumePausedStep(container)
      container.children.push(item); return container.children
    }
    items.push(item)
    return items
  }

  for (const msg of messages) {
    const meta = extractMeta(msg)
    const planStepId = meta?.plan_step_id as string | undefined

    if (msg.type === 'plan') {
      const steps = parsePlanSteps(meta)
      steps.forEach((s, i) => {
        if (s.id) stepIndexMap.set(s.id, { num: i + 1, title: s.summary?.trim() || s.description, description: s.description })
      })
      continue
    }
    if (msg.type === 'plan_step_start') { handlePlanStepStart(msg, meta, stepIndexMap, stepIdCounts, openSteps, items); continue }
    if (msg.type === 'plan_step_complete') { handlePlanStepComplete(meta, openSteps); continue }
    if (msg.type === 'plan_step_paused') { handlePlanStepPaused(meta, openSteps); continue }
    if (msg.type === 'subagent_launch') { handleSubAgentLaunch(msg, meta, openSteps, items); continue }
    if (msg.type === 'subagent_complete') { handleSubAgentComplete(meta, openSteps); continue }
    if (msg.type === 'subagent_paused') { handleSubAgentPaused(meta, openSteps); continue }
    if (msg.type === 'reflection') { handleReflection(msg, meta, openSteps, items); continue }
    if (msg.type === 'step_todo_update') { handleStepTodoUpdate(msg, meta, openSteps, items, checklistsByKey); continue }

    switch (msg.type) {
      case 'user': pushItem({ kind: 'user', message: msg }, planStepId); break
      case 'assistant': pushItem({ kind: 'assistant', message: msg }, planStepId); break
      case 'thought': {
        // reasoning is re-read raw from persisted metadata (the live guard
        // isThoughtData only runs on fresh events) — narrow it here so a
        // truthy non-string cannot reach ThoughtBlock's reasoning.trim().
        const reasoning = typeof meta?.reasoning === 'string' ? meta.reasoning : undefined
        pushItem({ kind: 'thought', id: msg.id, stepNum: (meta?.step_num as number) ?? 0, content: normalizeThoughtContent(msg.content), reasoning }, planStepId)
        break
      }
      case 'tool_call': handleToolCall(msg, meta, planStepId, stepIndexMap, toolItemsByKey, pendingResults, pushItem, toolItemById); break
      case 'tool_result': handleToolResult(meta, toolItemsByKey, pendingResults); break
      case 'tool_confirm': case 'ask_user': case 'mcp_input': case 'task_failed_resumable': case 'step_limit': case 'plan_review': case 'goal_proposal': case 'goal_suggestion':
        handleActionMessage(msg, meta, items, activeActions, toolItemById); break
      case 'context_compaction': {
        const bp = (meta?.before_percent as number) ?? 0
        const ap = (meta?.after_percent as number) ?? 0
        pushItem({ kind: 'context_compaction', id: msg.id, beforePercent: Math.round(bp), afterPercent: Math.round(ap) }, planStepId)
        break
      }
      case 'memory_read':
        pushItem({ kind: 'memory_read', id: msg.id, content: msg.content, stepNum: meta?.step_num as number | undefined }, planStepId)
        break
      case 'error': pushItem({ kind: 'error', message: msg }, planStepId); break
      case 'routing': case 'retry': case 'step_retry':
        pushItem({ kind: 'service', id: msg.id, variant: msg.type as 'routing' | 'retry' | 'step_retry', content: msg.content, metadata: meta }, planStepId); break
      case 'goal_status': {
        // Persisted goal_status snapshots render as the same compact transition
        // notice the live handler produces (a service message). A bare
        // mid-loop active snapshot produces no notice and is skipped — it is
        // store state, not chat content.
        if (meta && isGoalStatusData(meta)) {
          const notice = buildGoalTransitionNotice(meta)
          if (notice) {
            pushItem({ kind: 'service', id: msg.id, variant: 'status', content: notice, metadata: meta }, planStepId)
          }
        }
        break
      }
      case 'goal_verdict': {
        // The verifier's verdict on a "met" claim — a persistent verdict
        // message rendered as a DEDICATED card (verdict badge + attempt
        // number + reason + evidence links). The live handler and the
        // persisted row share this rendering path (the same metadata shape:
        // kind/verdict/attempt/turn/condition/reason/evidence/text) so a
        // reload shows the identical card after a restart. The verdict
        // narrows from the metadata: `met` (confirmed) and `blocked` are
        // recognized explicitly; anything else — including the rows that
        // predate the met verdict — is a rejection.
        const verdict: 'met' | 'not_met' | 'blocked' =
          meta?.verdict === 'blocked' ? 'blocked' : meta?.verdict === 'met' ? 'met' : 'not_met'
        const attempt = typeof meta?.attempt === 'number' ? meta.attempt : 0
        const reason = typeof meta?.reason === 'string' ? meta.reason : ''
        pushItem({
          kind: 'goal_verdict',
          message: msg,
          verdict,
          attempt,
          reason,
          evidence: parseGoalEvidenceList(meta?.evidence),
        }, planStepId)
        break
      }
      case 'goal_phase': {
        // A goal-loop phase-entry marker (ADR-161 D6): a compact one-line
        // timeline row. The live handler and the persisted row share the
        // same metadata shape (the event payload verbatim), and both derive
        // the marker id from the identity fields (buildHistoryId mirrors
        // handleGoalPhaseEvent's goalPhaseMarkerId), so a reload keeps the
        // timeline's ids stable. A row without the identity fields cannot
        // be a marker — skip it rather than render an empty label.
        const phase = meta?.phase
        const turn = meta?.turn
        if (typeof phase !== 'string' || phase.length === 0 || typeof turn !== 'number') break
        pushItem({
          kind: 'goal_phase',
          message: msg,
          phase: phase as GoalPhaseName,
          turn,
          attempt: typeof meta?.attempt === 'number' ? meta.attempt : undefined,
          remediation: meta?.remediation === true ? true : undefined,
          mode: typeof meta?.mode === 'string' ? meta.mode : undefined,
          pass_mode: typeof meta?.pass_mode === 'string' ? meta.pass_mode : undefined,
          resumed: meta?.resumed === true ? true : undefined,
        }, planStepId)
        break
      }
      case 'status':
        pushItem({ kind: 'service', id: msg.id, variant: 'status', content: msg.content, metadata: meta }, planStepId); break
      case 'autonomy_decision':
        pushItem({ kind: 'autonomy_decision', message: msg }, planStepId); break
      case 'step_done': case 'thinking': case 'task_resumed': break
      default: break
    }
  }

  // Sinking: move active (incomplete) checklists to the end of their container
  // so they stay visible at the bottom while new content streams in above them.
  // Settled (all-checked) checklists remain at their stream position.
  for (const { item, container } of checklistsByKey.values()) {
    if (!item.active) continue
    const idx = container.indexOf(item)
    if (idx !== -1) {
      container.splice(idx, 1)
      container.push(item)
    }
  }

  for (const item of items) {
    if (item.kind === 'plan_step' || item.kind === 'subagent') {
      item.children = collapseThoughts(dedupThoughtVsAnswer(item.children))
    }
  }
  // Apply the durable work-unit overlay after the replay and BEFORE the
  // bottom-sinking pass below (see the doc comment above): a crash-recovered
  // block whose snapshot settled it must take its true status first, so only
  // genuinely open blocks get sunk to the bottom.
  // Subagent / plan-step blocks are always root-level items, so a single pass
  // over `items` covers them.
  if (workUnitStatus) {
    for (const item of items) {
      if (item.kind !== 'plan_step' && item.kind !== 'subagent') continue
      const snapshotStatus = workUnitStatus[item.stepId]
      if (!snapshotStatus) continue
      // A message-derived terminal status (completed/failed) AND a live
      // cooperative pause are authoritative: the overlay only FILLS IN what the
      // replayed history lacks, so it must never move a block back out of a
      // state the actual run put it in. Without the 'paused' guard a paused
      // (fully resumable) block whose snapshot entry reads running/interrupted
      // would keep a spinner / show a wrong status for the rest of the view.
      if (item.status === 'completed' || item.status === 'failed' || item.status === 'paused') continue
      if (item.status !== snapshotStatus) item.status = snapshotStatus
    }
  }

  // Active-step sinking: OPEN (running/paused) root-level plan_step/subagent
  // blocks move to the END of the root list, so an active step always renders
  // at the bottom of the chat — below the nudge that resumed the run, below
  // its checklist — while its delegated work streams INTO it (its own events
  // carry its step id as plan_step_id, so children still nest inside). When
  // the step settles (complete/pause->resume), the sink stops holding it: it
  // returns to its stream position and subsequent items render below it
  // again. An open step launched after the last user message already sits at
  // the bottom; the sink is a no-op for it. Settled blocks are never moved —
  // settled history renders in stream order. (Delegated hierarchies move WITH
  // their block: children live inside it.) Runs after the overlay so only
  // blocks that are open AFTER reconciliation sink, and before the action
  // sinking so unresolved panels keep their "very bottom" spot below it.
  const sunkSteps: DisplayItem[] = []
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i]!
    if (item.kind !== 'plan_step' && item.kind !== 'subagent') continue
    if (item.status !== 'running' && item.status !== 'paused') continue
    sunkSteps.unshift(items.splice(i, 1)[0]!)
  }
  items.push(...sunkSteps)

  // Keep only the last unresolved plan_review — earlier unresolved ones are
  // superseded by a replan cycle (plan → reject → replan → new plan). Showing
  // all of them would stack stale approval panels at the bottom of the chat.
  // Resolved plan_reviews remain at their stream position.
  const unresolvedPlanReviews = activeActions.filter(a => a.kind === 'plan_review')
  if (unresolvedPlanReviews.length > 1) {
    const keep = unresolvedPlanReviews[unresolvedPlanReviews.length - 1]!
    for (const pr of unresolvedPlanReviews) {
      if (pr === keep) continue
      const idx = items.indexOf(pr)
      if (idx !== -1) items.splice(idx, 1)
    }
    for (let i = activeActions.length - 1; i >= 0; i--) {
      if (activeActions[i]!.kind === 'plan_review' && activeActions[i] !== keep) {
        activeActions.splice(i, 1)
      }
    }
  }

  // Action sinking: move unresolved pending actions to the very end of the
  // root items so they stay visible at the bottom of the chat (below any sunk
  // checklists and active steps) while new content streams in above them.
  // Resolved actions are not tracked here and remain at their stream position.
  for (const action of activeActions) {
    const idx = items.indexOf(action)
    if (idx !== -1) {
      items.splice(idx, 1)
      items.push(action)
    }
  }
  return { items: collapseThoughts(dedupThoughtVsAnswer(items)) }
}

/** Actions interface for plan store dependency injection. */
export interface PlanStoreActions {
  clearPlan: () => void
  setPlan: (plan: PlanGroup) => void
}

/** Rebuild planStore from persisted history messages (called after history load). */
export function rebuildPlanFromHistory(messages: ChatMessageUI[], store: PlanStoreActions): void {
  store.clearPlan()

  // Find the last plan message to build the PlanGroup
  let planMsg: ChatMessageUI | undefined
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i]!.type === 'plan') { planMsg = messages[i]; break }
  }
  if (!planMsg) return

  const meta = planMsg.metadata as Record<string, unknown> | undefined
  const steps = parsePlanSteps(meta)
  if (steps.length === 0) return

  const items: PlanItem[] = steps.map((step, i) => ({
    id: step.id ?? `step-${i}`,
    title: step.summary?.trim() || step.description,
    description: step.description,
    summary: step.summary,
    status: 'pending' as const,
    dependsOn: step.depends_on ?? [],
  }))

  const group: PlanGroup = {
    id: planMsg.id,
    items,
    progress: meta?.progress as number | undefined,
    completedCount: 0,
    failedCount: 0,
    totalCount: items.length,
  }

  // Replay plan_step_start / plan_step_complete events after the plan message
  const planIdx = messages.indexOf(planMsg)
  for (let i = planIdx + 1; i < messages.length; i++) {
    const msg = messages[i]!
    const msgMeta = msg.metadata as Record<string, unknown> | undefined
    if (msg.type === 'plan_step_start') {
      const stepId = msgMeta?.step_id as string | undefined
      const item = stepId ? group.items.find(it => it.id === stepId) : undefined
      if (item) item.status = 'running'
    } else if (msg.type === 'plan_step_paused') {
      const stepId = msgMeta?.step_id as string | undefined
      const duration = msgMeta?.duration as number | undefined
      const item = stepId ? group.items.find(it => it.id === stepId) : undefined
      if (item) {
        // Recoverable checkpoint, not a completion: only the paused step
        // flips to 'paused' — untouched steps keep 'pending', and a later
        // plan_step_complete (post-Resume) settles it.
        item.status = 'paused'
        if (duration != null) item.duration = duration
      }
    } else if (msg.type === 'plan_step_complete') {
      const stepId = msgMeta?.step_id as string | undefined
      const success = msgMeta?.success as boolean | undefined
      const duration = msgMeta?.duration as number | undefined
      const item = stepId ? group.items.find(it => it.id === stepId) : undefined
      if (item) {
        item.status = success ? 'completed' : 'failed'
        if (duration != null) item.duration = duration
      }
    }
  }

  group.completedCount = group.items.filter(it => it.status === 'completed').length
  group.failedCount = group.items.filter(it => it.status === 'failed').length

  store.setPlan(group)
}

/** Actions interface for goal store dependency injection. */
export interface GoalStoreActions {
  setActiveGoal: (sessionId: string, goal: ActiveGoal) => void
  setGoalProgress: (sessionId: string, progress: GoalProgress) => void
}

/** Rebuild goalStore from persisted history messages (called after history
 *  load). The live goal_status events populate the store in real time; on
 *  reload the persisted goal_status rows are the only source, so the status-bar
 *  badge and the settled goal proposal card's verdict survive a restart. The
 *  latest snapshot wins (it carries the final status, turn, verdict, evidence
 *  and verification outcome).
 *
 *  The mid-loop `goal_progress` entry is seeded from the same snapshot:
 *  goal_progress events stay transient (one row per turn would be chat noise),
 *  but each is emitted in the same beat as a goal_status snapshot carrying
 *  identical turn/budget telemetry, so rebuilding the progress entry from the
 *  last persisted snapshot keeps it consistent with activeGoal after a reload.
 */
export function rebuildGoalFromHistory(
  messages: ChatMessageUI[],
  store: GoalStoreActions,
  current: ActiveGoal | undefined,
): void {
  let last: { sessionId: string; goal: ActiveGoal } | undefined
  let carry: GoalCarryOver | undefined
  for (const msg of messages) {
    // The persisted goal_proposal row carries the approved verify clause and
    // verification mode. The goal_status snapshots that follow it do NOT echo
    // the verify clause at all and omit verification_mode on older backend
    // snapshots, so recover those fields here and thread them through the same
    // goalStatusToActiveGoal preservation path the live handler uses.
    if (msg.type === 'goal_proposal') {
      const meta = extractMeta(msg)
      if (meta && typeof meta.verify === 'string') {
        carry = {
          verify: meta.verify || undefined,
          verificationMode:
            typeof meta.verification_mode === 'string' && meta.verification_mode
              ? meta.verification_mode
              : undefined,
        }
      }
      continue
    }
    if (msg.type !== 'goal_status') continue
    const meta = extractMeta(msg)
    if (!meta || !isGoalStatusData(meta)) continue
    last = { sessionId: msg.sessionId, goal: goalStatusToActiveGoal(meta, carry) }
  }
  if (!last) return
  // A freshly-approved goal seeds activeGoal as {status:'active', turn:0} with
  // no createdAt (see GoalProposalPanel.onApprove); the first goal_status for
  // the new run has not landed yet. Persisted goal_status rows always start at
  // turn 1, so a turn-0 in-memory entry is unambiguously that seed — never let
  // a stale prior-run snapshot from history clobber it in the reload race.
  if (current && current.turn === 0 && current.createdAt === undefined) return
  // A live goal_status event can land while the history RPC is in flight and
  // already advance the store beyond the snapshot's latest row. Turn count is
  // monotonic only WITHIN a goal run (it resets to 1 on a new run), so a turn
  // comparison alone cannot order snapshots across runs. Order by run identity
  // first: created_at is the backend's per-run stamp (a new run gets a new
  // CreatedAt, a resume keeps it), so a newer-run in-memory snapshot must win
  // even when its turn number is lower, and a stale prior-run in-memory
  // snapshot must lose to a newer-run history row even when its turn is higher.
  const currentRun = current?.createdAt
  const lastRun = last.goal.createdAt
  if (current && currentRun !== undefined && lastRun !== undefined) {
    if (currentRun > lastRun) return // live event is from a newer run — keep it
    if (currentRun === lastRun && current.turn > last.goal.turn) return // same run: newer turn wins
    // currentRun < lastRun (history has a newer run) or same run with a
    // non-newer turn: rebuild from history below.
  } else if (current && current.turn > last.goal.turn) {
    // created_at missing on either side (older snapshots): fall back to the
    // turn heuristic.
    return
  }
  store.setActiveGoal(last.sessionId, last.goal)
  // Seed the mid-loop progress entry from the same snapshot (see the doc
  // comment): setGoalProgress mirrors turn/maxTurns/condition back onto the
  // freshly-set activeGoal entry — identical values, so this is a no-op for
  // the badge and only fills the progress map after a reload.
  store.setGoalProgress(last.sessionId, {
    turn: last.goal.turn,
    maxTurns: last.goal.maxTurns,
    condition: last.goal.condition,
  })
}
