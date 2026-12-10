/**
 * Sub-functions used by groupMessages in chatUtils.ts.
 * Extracted to keep the main module under 200 lines.
 */
import type { ChatMessageUI, DisplayItem } from '@/types/messages'
import type { TodoItem } from '@/types/models'
import { isTodoItemData, normalizeToolResultImages, type InvalidCallErrorKind, type ToolResultImage } from '@/types/events'
import { resolveToolKey } from './chatUtilsHelpers'

export type ToolLike = DisplayItem & { kind: 'tool' }
export type PlanStep = DisplayItem & { kind: 'plan_step' }
export type SubAgentItem = DisplayItem & { kind: 'subagent' }
export type StepLikeItem = PlanStep | SubAgentItem
export type ActionDisplayItem = Extract<DisplayItem, { kind: 'tool_confirm' | 'ask_user' | 'mcp_input' | 'step_limit' | 'plan_review' | 'resume_action' | 'goal_proposal' | 'goal_suggestion' }>

/**
 * Narrow one persisted-metadata field to a string.
 *
 * History-rebuild metadata rows are re-read RAW (the live event guards —
 * isToolCallData, isReflectionData, … — only run on fresh events), so a
 * malformed persisted row must degrade to the same fallback the live guard's
 * absence would produce instead of throwing a TypeError inside groupMessages
 * (which runs on every message-list render).
 */
function metaString(meta: Record<string, unknown> | undefined, key: string): string | undefined {
  const v = meta?.[key]
  return typeof v === 'string' ? v : undefined
}

/**
 * handleStepTodoUpdate processes a step_todo_update message into a
 * DisplayItem.kind='checklist'. Each update supersedes the previous one for
 * the same LEVEL: a checklist nested in an open plan_step/subagent is keyed by
 * its stepId, while every root-level checklist (standalone step_id="" or any
 * ad-hoc step_id whose block is suppressed/closed) shares a single root key.
 * The old checklist is removed from its container and replaced by the new one
 * at the current stream position. The sinking post-pass in groupMessages moves
 * active (incomplete) checklists to the end of their container.
 */
export function handleStepTodoUpdate(
  msg: ChatMessageUI, meta: Record<string, unknown> | undefined,
  openSteps: Map<string, StepLikeItem>, items: DisplayItem[],
  checklistsByKey: Map<string, { item: DisplayItem & { kind: 'checklist' }; container: DisplayItem[] }>,
) {
  const stepId = typeof meta?.step_id === 'string' ? meta.step_id : ''
  // `items` is re-read raw from persisted metadata on history rebuild: the
  // blind cast kept a truthy non-array (its .map then threw) and a null/
  // primitive element (it.text then threw). Require a real array and keep
  // only well-formed {text, checked} elements — a malformed row degrades to
  // "no checklist" instead of breaking the chat render.
  const rawItems = Array.isArray(meta?.items) ? meta.items.filter(isTodoItemData) : []
  if (rawItems.length === 0) return

  const todoItems: TodoItem[] = rawItems.map((it) => ({ text: it.text, checked: it.checked }))
  const active = todoItems.some((it) => !it.checked)

  // Resolve the checklist's container first: a checklist nests inside an open
  // plan_step/subagent block only when its step_id matches one; otherwise it
  // belongs to the root (main-chat) level.
  const container = stepId ? openSteps.get(stepId) : null
  resumePausedStep(container)

  // Key by LEVEL, not by step_id. A nested checklist is scoped to its step
  // block (key = stepId — one per open step); every root-level checklist must
  // share a single key so they supersede each other. This enforces the
  // invariant "one chat level = one active checklist": a standalone (step_id
  // "") checklist and any ad-hoc step_id whose block is suppressed/closed both
  // render at root and must collapse to a single card, not stack.
  const key = container ? stepId : ''

  // Supersede the previous checklist for this key — remove it from its container.
  const prev = checklistsByKey.get(key)
  if (prev) {
    const idx = prev.container.indexOf(prev.item)
    if (idx !== -1) prev.container.splice(idx, 1)
  }

  const checklistItem: DisplayItem & { kind: 'checklist' } = {
    kind: 'checklist', id: msg.id, stepId: stepId || null, items: todoItems, active,
  }

  if (container) {
    container.children.push(checklistItem)
  } else {
    items.push(checklistItem)
  }

  checklistsByKey.set(key, { item: checklistItem, container: container ? container.children : items })
}

export function handlePlanStepStart(
  msg: ChatMessageUI, meta: Record<string, unknown> | undefined,
  stepIndexMap: Map<string, { num: number; title: string; description: string }>,
  stepIdCounts: Map<string, number>, openSteps: Map<string, StepLikeItem>, items: DisplayItem[],
) {
  const stepId = metaString(meta, 'step_id') ?? ''
  const description = metaString(meta, 'description') ?? ''
  const summary = metaString(meta, 'summary')?.trim() ?? ''
  // The delegated step's honored profile model pin, when the start event
  // carries one (additive `model` key — absent for inline steps / synthesized
  // starts, so the badge stays hidden and the render is unchanged).
  const model = metaString(meta, 'model') ?? ''
  const info = stepIndexMap.get(stepId)
  // Skip plan_step blocks for ad-hoc step_ids not in a declared plan
  // (e.g. the Conductor's own update_checklist with step_id "main").
  // Their checklist updates still flow to the chat as DisplayItem.kind='checklist';
  // only the plan_step block is suppressed.
  if (!info && !description && !summary) return
  // Re-entry of an already-open step: a resume re-emits plan_step_start for a
  // step whose block is still open and unfinished — either cooperatively
  // PAUSED (the pause handler keeps it in openSteps) or left RUNNING by an
  // abrupt interruption (a crash/restart: the step started but no terminal
  // event was ever persisted, and the restarted process re-emits the start
  // because the emitter's dedupe is per-process). Continue the SAME block
  // instead of opening an isRetry duplicate — a pause or an interruption is a
  // recoverable checkpoint, not a retry. The re-emitted start keeps/flips the
  // block to 'running'; the eventual plan_step_complete settles it.
  //
  // A genuinely FAILED step is unaffected: plan_step_complete removed it from
  // openSteps, so its re-run still opens a fresh isRetry block.
  const open = openSteps.get(stepId)
  if (open && open.kind === 'plan_step' && (open.status === 'paused' || open.status === 'running')) {
    open.status = 'running'
    return
  }
  const resolvedInfo = info || { num: 0, title: summary || description || stepId, description: description || stepId }
  const count = (stepIdCounts.get(stepId) ?? 0) + 1
  stepIdCounts.set(stepId, count)
  const stepItem: PlanStep = {
    kind: 'plan_step', id: msg.id, stepId, stepNum: resolvedInfo.num, title: resolvedInfo.title,
    description: resolvedInfo.description, status: 'running', children: [],
    ...(model ? { model } : {}), ...(count > 1 ? { isRetry: true } : {}),
  }
  openSteps.set(stepId, stepItem)
  // A delegated subagent's OWN plan steps carry the DELEGATION id as
  // plan_step_id (the delegate's emitter is a WithPlanStepID copy of the
  // Conductor's root emitter, scoped to the delegation step id), so they
  // nest under the delegation's subagent block — "Executing plan" + its
  // steps form ONE hierarchy inside the block. Root-plan steps carry no
  // plan_step_id and keep the root placement. Guards: the parent must be an
  // OPEN block (openSteps), and never the block itself (a re-launch on
  // resume re-emits subagent_launch/plan_step_start with the block's OWN id
  // as plan_step_id — nesting a block under itself would drop it entirely).
  const parent = meta?.plan_step_id ? openSteps.get(meta.plan_step_id as string) : undefined
  if (parent && parent !== stepItem) {
    resumePausedStep(parent)
    parent.children.push(stepItem)
    return
  }
  items.push(stepItem)
}

export function handlePlanStepComplete(meta: Record<string, unknown> | undefined, openSteps: Map<string, StepLikeItem>) {
  const stepId = (meta?.step_id as string) || ''
  const step = openSteps.get(stepId)
  if (!step) return
  step.status = (meta?.success as boolean) ? 'completed' : 'failed'
  // Inline plan steps get their duration from plan_step_complete. Subagent
  // blocks (kind 'subagent') already received their duration from
  // subagent_complete, so don't overwrite it here.
  if (step.kind === 'plan_step' && meta?.duration !== undefined) step.duration = meta.duration as number
  if (!meta?.success && meta?.error) step.error = meta.error as string
  openSteps.delete(stepId)
}

/**
 * Block-parent registry: maps a block's step id to the block itself so a
 * DELEGATED step/subagent launch (whose events carry the delegation id as
 * plan_step_id) can nest under its parent block's children. groupMessages
 * registers every plan_step/subagent block created at ANY level; the parent
 * maps are dropped as soon as the parent settles (complete/paused removes it
 * from openSteps — and a closed block's stale parent entry must not capture
 * a later launch), so `parents` mirrors openSteps: keyed by step id, holding
 * only OPEN (running/paused) blocks. Read-only for the handlers.
 */
export type BlockParents = ReadonlyMap<string, StepLikeItem>

/**
 * plan_step_paused: the step stopped at a cooperative pause checkpoint — a
 * recoverable started-but-unfinished state, NOT terminal. Unlike the complete
 * handlers the step STAYS in openSteps: a Resume re-enters it without a new
 * plan_step_start (children keep nesting under the same block) and the
 * eventual plan_step_complete settles it. Untouched steps are not looked up
 * here at all, so they keep 'pending'.
 */
export function handlePlanStepPaused(meta: Record<string, unknown> | undefined, openSteps: Map<string, StepLikeItem>) {
  const stepId = (meta?.step_id as string) || ''
  const step = openSteps.get(stepId)
  if (!step) return
  step.status = 'paused'
  if (meta?.duration !== undefined) step.duration = meta.duration as number
}

/**
 * resumePausedStep flips a paused step/subagent block back to 'running' when
 * new activity lands in it: the first child event after a pause is the resume
 * proof. Delegated subagents have no explicit "resumed" marker in the replay —
 * the backend re-emits subagent_launch with the SAME task id on resume, which
 * collapses into the existing launch row (deterministic history id, idempotent
 * live upsert) — so without this the block would keep its stale 'paused' badge
 * while the resumed run streams children into it. Plan-step re-entries DO emit
 * a fresh plan_step_start row, which handlePlanStepStart converts into the
 * same flip; this helper covers the remaining child-insertion paths
 * (pushItem, reflections, checklists).
 */
export function resumePausedStep(step: StepLikeItem | null | undefined): void {
  if (step && step.status === 'paused') step.status = 'running'
}

export function handleSubAgentLaunch(
  msg: ChatMessageUI, meta: Record<string, unknown> | undefined,
  openSteps: Map<string, StepLikeItem>, items: DisplayItem[],
) {
  const stepId = metaString(meta, 'step_id') ?? ''
  const description = metaString(meta, 'description') ?? ''
  // The delegate's forced model override, when the launch event carries one
  // (additive `model` key — absent in payloads that predate it, so the badge
  // stays hidden and the render is unchanged).
  const model = metaString(meta, 'model') ?? ''
  // Delegated steps do not receive plan_step_start, so there is never a
  // pre-existing plan_step to convert — always create a fresh subagent block.
  const subItem: SubAgentItem = {
    kind: 'subagent', id: msg.id, stepId,
    title: description || stepId,
    description: description || undefined,
    model: model || undefined,
    status: 'running', children: [],
  }
  // Re-entry of an already-open block: a resume re-emits subagent_launch for
  // a delegation whose block is still open and unfinished — cooperatively
  // PAUSED (the pause handler keeps it in openSteps) or left RUNNING by an
  // abrupt interruption (a crash/restart: the relaunched unit re-emits the
  // launch; the persisted second launch row replays beside the original —
  // SaveMessage is append-always, so a reload carries both). Continue the
  // SAME block instead of opening a duplicate — a pause or an interruption
  // is a recoverable checkpoint, not a retry. The re-emitted launch flips
  // the block to 'running'; the eventual subagent_complete settles it, and
  // post-resume children keep nesting under the original block. Mirrors
  // handlePlanStepStart's plan-step re-entry.
  //
  // A genuinely COMPLETED/FAILED delegation is unaffected: subagent_complete
  // removed it from openSteps, so a new delegation with the same id still
  // opens a fresh block.
  const open = openSteps.get(stepId)
  if (open && open.kind === 'subagent' && (open.status === 'paused' || open.status === 'running')) {
    open.status = 'running'
    return
  }
  openSteps.set(stepId, subItem)
  // A nested delegation (a subagent launching its own subagent) carries the
  // parent delegation id as plan_step_id — nest under that OPEN parent block,
  // mirroring handlePlanStepStart. Guards mirror it too: only an open block
  // can capture, and never the block itself (a resume re-launch re-emits the
  // launch with the block's own id). Root-level delegations keep the root
  // placement.
  const parent = meta?.plan_step_id ? openSteps.get(meta.plan_step_id as string) : undefined
  if (parent && parent !== subItem) {
    resumePausedStep(parent)
    parent.children.push(subItem)
    return
  }
  items.push(subItem)
}

export function handleSubAgentComplete(
  meta: Record<string, unknown> | undefined,
  openSteps: Map<string, StepLikeItem>,
) {
  const stepId = (meta?.step_id as string) || ''
  const step = openSteps.get(stepId)
  if (!step) return
  step.status = (meta?.success as boolean) ? 'completed' : 'failed'
  if (meta?.duration !== undefined) step.duration = meta.duration as number
  // Surface the failure reason (present only when success is false), mirroring
  // handlePlanStepComplete — the SubAgentBlock header renders it.
  if (!meta?.success && meta?.error) step.error = meta.error as string
  // Remove from openSteps so late-arriving children no longer nest under a
  // completed subagent. In the plan_step→subagent conversion flow the
  // subsequent plan_step_complete becomes a no-op for openSteps (the step is
  // already removed), which is fine — the status/duration are authoritative
  // from subagent_complete. Standalone subagents (no plan_step_start) have no
  // later plan_step_complete, so without this delete they would leak.
  openSteps.delete(stepId)
}

/**
 * subagent_paused (pure delegate runs): the subagent stopped at a cooperative
 * pause checkpoint — recoverable, NOT terminal. Like handlePlanStepPaused the
 * block stays in openSteps: post-Resume children keep nesting under it and
 * subagent_complete settles it later.
 */
export function handleSubAgentPaused(
  meta: Record<string, unknown> | undefined,
  openSteps: Map<string, StepLikeItem>,
) {
  const stepId = (meta?.step_id as string) || ''
  const step = openSteps.get(stepId)
  if (!step) return
  step.status = 'paused'
  if (meta?.duration !== undefined) step.duration = meta.duration as number
}

export function handleReflection(
  msg: ChatMessageUI, meta: Record<string, unknown> | undefined,
  openSteps: Map<string, StepLikeItem>, items: DisplayItem[],
) {
  // Persisted reflection fields are re-read raw on history rebuild — a truthy
  // non-string survived the old `(meta?.x as string) || ''` cast and threw as
  // a React child inside ReflectionBlock (and `insights` reached
  // hypotheses.map). Narrow every field at this consumption point: malformed
  // values degrade to ''/[] instead of breaking the chat render.
  const item: DisplayItem = {
    kind: 'reflection', id: msg.id, summary: metaString(meta, 'summary') ?? '',
    suggestedAction: metaString(meta, 'suggested_action') ?? '', rootCause: metaString(meta, 'root_cause') ?? '',
    failureAnalysis: metaString(meta, 'failure_analysis') ?? '', actionPlan: metaString(meta, 'action_plan') ?? '',
    reasoning: metaString(meta, 'reasoning') ?? '',
    hypotheses: Array.isArray(meta?.insights)
      ? meta.insights.filter((s): s is string => typeof s === 'string')
      : [],
    attempt: typeof meta?.attempt === 'number' ? meta.attempt : 0,
    maxAttempts: typeof meta?.max_attempts === 'number' ? meta.max_attempts : 0,
  }
  const ref = meta?.plan_step_id as string | undefined
  const container = ref ? openSteps.get(ref) : null
  resumePausedStep(container)
  if (container) { container.children.push(item); return }
  const openEntries = [...openSteps.values()]
  if (openEntries.length > 0) { openEntries[openEntries.length - 1]!.children.push(item) } else { items.push(item) }
}

/** A tool_result that arrived before its tool_call card (or after a reload
 *  reorder), held until the card is grouped. `errorKind` is the typed class
 *  of an error result (ADR-137) — only the `invalid_call` discriminant is
 *  carried, since that is the one the card renders differently. `images`
 *  carries the sanitized per-image thumbnails (undefined on every text-only
 *  result, so old payloads without the field change nothing). */
export type PendingToolResult = { result?: string; resultLen?: number; error?: boolean; errorKind?: InvalidCallErrorKind; images?: ToolResultImage[] }

/** Read the typed error class off raw (persisted or live) tool metadata:
 *  only the `invalid_call` discriminant is surfaced; everything else —
 *  `execution`, a legacy row without the field, a malformed value — yields
 *  undefined and the card keeps the generic red X. */
function toolErrorKind(meta: Record<string, unknown> | undefined): InvalidCallErrorKind | undefined {
  return meta?.error_kind === 'invalid_call' ? 'invalid_call' : undefined
}

function applyPending(
  item: ToolLike, key: string | undefined,
  toolItemsByKey: Map<string, ToolLike>,
  pendingResults: Map<string, PendingToolResult>,
) {
  if (!key) return
  toolItemsByKey.set(key, item)
  const pending = pendingResults.get(key)
  if (!pending) return
  item.result = pending.result
  item.resultLen = pending.resultLen
  item.status = pending.error ? 'error' : 'success'
  item.errorKind = pending.errorKind
  item.images = pending.images
  pendingResults.delete(key)
}

export function handleToolCall(
  msg: ChatMessageUI, meta: Record<string, unknown> | undefined, planStepId: string | undefined,
  stepIndexMap: Map<string, { num: number; title: string; description: string }>,
  toolItemsByKey: Map<string, ToolLike>,
  pendingResults: Map<string, PendingToolResult>,
  pushItem: (item: DisplayItem, psId?: string) => DisplayItem[],
  toolItemById: Map<string, { item: ToolLike; container: DisplayItem[] }>,
) {
  // toolName/args/source are re-read raw from persisted metadata: the old
  // blind casts kept truthy non-strings, which later threw inside the tool
  // cards (toolName.endsWith / args.includes / source.startsWith). Narrow at
  // the consumption point — malformed values fall back to '' / undefined.
  const toolName = metaString(meta, 'tool') ?? ''
  if (toolName === 'subagent') return
  // The goal verdict tool (declare_verification) never renders a "Used:" card
  // — its structured verdict reaches the UI exclusively through the
  // goal_status / goal_proposal session events (see useGoalEvents.ts).
  if (toolName === 'declare_verification') return
  if (toolName === 'finish') {
    const num = planStepId ? stepIndexMap.get(planStepId)?.num : undefined
    pushItem({ kind: 'step_finish', id: msg.id, stepNum: num }, planStepId)
    return
  }
  const key = meta ? resolveToolKey(meta, planStepId) : undefined
  const hasResult = meta?.completed === true
  const isAwaiting = meta?.awaiting_confirmation === true
  const isError = meta?.error === true
  const parsedArgs = meta?.parsed_args
  const toolItem: DisplayItem & { kind: 'tool' } = {
    kind: 'tool', id: msg.id, toolName: toolName || 'Tool', args: metaString(meta, 'args') ?? '',
    parsedArgs: parsedArgs !== null && typeof parsedArgs === 'object' && !Array.isArray(parsedArgs)
      ? parsedArgs as Record<string, unknown>
      : undefined,
    result: hasResult ? (metaString(meta, 'result') ?? metaString(meta, 'result_preview')) : undefined,
    resultLen: hasResult && typeof meta?.result_len === 'number' ? meta.result_len : undefined,
    status: hasResult ? (isError ? 'error' : 'success') : (isAwaiting ? 'awaiting_confirmation' : 'running'),
    source: metaString(meta, 'source'),
    attachmentName: metaString(meta, 'attachment_name'),
    // A reloaded history row carries the same error_kind the live event
    // wrote, so it groups to the same glyph (ADR-137).
    errorKind: hasResult && isError ? toolErrorKind(meta) : undefined,
    // The live result merged into this row's metadata (updateMessage) carries
    // the sanitized images array; a text-only result or an absent field
    // sanitizes to undefined and the card renders as before.
    images: hasResult ? normalizeToolResultImages(meta?.images) : undefined,
  }
  applyPending(toolItem, key, toolItemsByKey, pendingResults)
  // Record the tool card by its message id and the container it landed in,
  // so a resolved tool_confirm can be anchored directly beneath it.
  const container = pushItem(toolItem, planStepId)
  toolItemById.set(toolItem.id, { item: toolItem, container })
}

export function handleToolResult(
  meta: Record<string, unknown> | undefined,
  toolItemsByKey: Map<string, ToolLike>,
  pendingResults: Map<string, PendingToolResult>,
) {
  if (!meta) return
  const resultPlanStepId = meta.plan_step_id as string | undefined
  const key = resolveToolKey(meta, resultPlanStepId)
  if (!key) return
  // result/result_preview are re-read raw from persisted metadata — a truthy
  // non-string would throw inside the tool-card bodies (.match/.split).
  const result = metaString(meta, 'result') ?? metaString(meta, 'result_preview')
  const resultLen = typeof meta.result_len === 'number' ? meta.result_len : undefined
  const isError = meta.error === true
  const errorKind = isError ? toolErrorKind(meta) : undefined
  const images = normalizeToolResultImages(meta.images)
  const toolItem = toolItemsByKey.get(key)
  if (toolItem) {
    toolItem.result = result
    toolItem.resultLen = resultLen
    toolItem.status = isError ? 'error' : 'success'
    toolItem.errorKind = errorKind
    toolItem.images = images
  } else {
    pendingResults.set(key, {
      result, resultLen, error: isError, errorKind, images,
    })
  }
}

export function handleActionMessage(
  msg: ChatMessageUI, meta: Record<string, unknown> | undefined,
  items: DisplayItem[], activeActions: ActionDisplayItem[],
  toolItemById: Map<string, { item: ToolLike; container: DisplayItem[] }>,
) {
  let item: ActionDisplayItem
  switch (msg.type) {
    case 'tool_confirm':
      item = { kind: 'tool_confirm', message: msg }; break
    case 'ask_user':
      item = { kind: 'ask_user', message: msg }; break
    case 'mcp_input':
      // An MCP server's elicitation question (ADR-148). Transient — live
      // events and the GetPendingActions sweep are the only producers (no
      // persisted rows); the metadata carries the raw payload
      // (request_id/server/message/schema), which the panel reads defensively.
      item = { kind: 'mcp_input', message: msg }; break
    case 'task_failed_resumable':
      item = { kind: 'resume_action', message: msg }; break
    case 'step_limit':
      item = { kind: 'step_limit', message: msg }; break
    case 'plan_review':
      item = { kind: 'plan_review', message: msg }; break
    case 'goal_proposal':
      item = {
        kind: 'goal_proposal',
        message: msg,
        condition: (meta?.condition as string) ?? '',
        verify: (meta?.verify as string) ?? '',
        verification_mode: (meta?.verification_mode as string) ?? '',
      }; break
    case 'goal_suggestion':
      item = {
        kind: 'goal_suggestion',
        message: msg,
        reason: (meta?.reason as string) ?? '',
      }; break
    default: return
  }
  // A resolved tool confirmation renders as a settled decision card. Anchor
  // it directly beneath the tool call that triggered it (linked via
  // tool_msg_id) rather than at its stream position near the bottom — so the
  // "Confirmed/Denied" card appears under the tool card, matching where the
  // decision was effectively about. The pending (unresolved) confirmation
  // still sinks to the very bottom via activeActions below.
  if (item.kind === 'tool_confirm' && meta?.resolved === true) {
    const toolMsgId = meta.tool_msg_id as string | undefined
    const ref = toolMsgId ? toolItemById.get(toolMsgId) : undefined
    if (ref) {
      const idx = ref.container.indexOf(ref.item)
      if (idx !== -1) ref.container.splice(idx + 1, 0, item)
      else ref.container.push(item)
      return
    }
  }
  // Pending actions always render in the root chat stream — never nested
  // inside a plan_step or subagent block, regardless of any plan_step_id in
  // the message metadata. Unresolved actions are tracked in activeActions so
  // the sinking post-pass in groupMessages can move them to the very bottom
  // of the chat (staying visible while new content streams in above them);
  // resolved actions without a linked tool call remain at their stream
  // position, like settled checklists.
  items.push(item)
  if (meta?.resolved !== true) activeActions.push(item)
}
