/**
 * Internal helpers for chatUtils.ts — not part of the public API.
 * Extracted to keep chatUtils.ts under 200 lines.
 */
import type { ChatMessageUI, DisplayItem } from '@/types/messages'
import type { GoalEvidence, PlanStepData } from '@/types/events'
import { isArrayOf } from '@/types/guards'
import { isPlanStepData, normalizeAgentMetricsData, isAutonomyDecisionData, isGoalEvidence } from '@/types/events'
import { autonomyDecisionContent } from './autonomyDecision'
import { goalPhaseMarkerId } from './goalTransition'

/** Build a composite tool key for correlating tool_call ↔ tool_result. */
export function makeToolKey(
  planStepId: string | undefined,
  step: number | string,
  callIdx?: number | string,
  retryAttempt?: number | string,
): string {
  return `${planStepId ?? ''}:${step}${callIdx !== undefined ? `:${callIdx}` : ''}${retryAttempt ? `:r${retryAttempt}` : ''}`
}

/** Narrow a raw metadata value into a validated GoalEvidence list for the
 *  goal_verdict card — persisted rows carry unparsed JSON, so a malformed
 *  entry drops out (an empty result reads as "no evidence"). Returns undefined
 *  for non-arrays and empty lists. */
export function parseGoalEvidenceList(v: unknown): readonly GoalEvidence[] | undefined {
  if (!Array.isArray(v)) return undefined
  const out: GoalEvidence[] = []
  for (const e of v) {
    if (isGoalEvidence(e)) out.push(e)
  }
  return out.length > 0 ? out : undefined
}

/**
 * Collapse consecutive thought DisplayItems into thought_group items.
 * A single isolated thought stays as-is.
 */
export function collapseThoughts(items: DisplayItem[]): DisplayItem[] {
  const result: DisplayItem[] = []
  let i = 0
  while (i < items.length) {
    const current = items[i]
    if (!current) break
    if (current.kind === 'thought') {
      const thoughts: Array<{ content: string; reasoning?: string }> = []
      const firstId = current.id
      while (i < items.length) {
        const item = items[i]
        if (!item || item.kind !== 'thought') break
        thoughts.push({ content: item.content, reasoning: item.reasoning })
        i++
      }
      if (thoughts.length === 1) {
        const prev = items[i - 1]!
        result.push(prev)
      } else {
        result.push({ kind: 'thought_group', id: `tg-${firstId}`, thoughts })
      }
    } else {
      result.push(current)
      i++
    }
  }
  return result
}

/**
 * Normalize a thought's text content for display.
 *
 * Reasoning models (DeepSeek/GLM) commonly emit empty text content on
 * tool-call steps, or the model may echo the "(proceeding)" placeholder back
 * into its own content. In both cases there is no meaningful visible content,
 * so the content block must be suppressed while `reasoning_content` keeps
 * rendering on its own in the collapsible "Reasoning" card.
 *
 * Returns the original content unchanged when it is meaningful, and '' when it
 * is empty or only the "(proceeding)" placeholder.
 */
export function normalizeThoughtContent(content: string): string {
  // Defensive string narrowing: callers pass persisted `thought` content that
  // a key-presence-only guard may have let through as a non-string (a present
  // non-string would throw on .trim() inside the chat render).
  const s = typeof content === 'string' ? content : ''
  const trimmed = s.trim()
  const normalized = trimmed.toLowerCase()
  if (normalized === '' || normalized === '(proceeding)' || normalized === 'proceeding') {
    return ''
  }
  return s
}

/**
 * Parse the persisted plan metadata's `steps` array for the history-rebuild
 * paths (groupMessages' plan index + rebuildPlanFromHistory).
 *
 * The live `plan_generated` event is gated by isPlanData/isPlanStepData, but
 * the metadata row is re-read raw on reload/fork — a truthy non-array (the old
 * `|| []` fallback did not fire) or a malformed element would throw inside
 * groupMessages and break the chat render. Degrade to [] and keep only
 * well-formed elements instead.
 */
export function parsePlanSteps(meta: Record<string, unknown> | undefined): PlanStepData[] {
  const steps: unknown = meta?.steps
  if (!Array.isArray(steps)) return []
  return steps.filter(isPlanStepData)
}

/**
 * Suppress the visible `content` of a thought that duplicates the final
 * answer delivered as an assistant message.
 *
 * The executor emits a `Thought` event carrying the model's text `content`
 * for every step — including the finish step. ThoughtBlock renders that
 * `content` as visible Markdown. So when the agent writes its answer as text
 * `content` AND delivers the same text via `finish` (task_complete.output),
 * the identical text would otherwise render twice: once as a thought and
 * once as the canonical assistant answer. The same duplication arises in the
 * implicit text-only finish path, where the streamed content becomes both a
 * thought and an assistant_done message.
 *
 * For each thought whose trimmed content exactly matches the trimmed content
 * of a LATER assistant item in the same container, this clears the redundant
 * thought content (preserving any reasoning) so the answer appears only as
 * the assistant message. A thought left with neither content nor reasoning
 * is dropped entirely. Only a LATER assistant is considered, so a thought is
 * never suppressed by an answer from an earlier exchange.
 *
 * Applied before collapseThoughts so it operates on individual thought items.
 */
export function dedupThoughtVsAnswer(items: DisplayItem[]): DisplayItem[] {
  const result: DisplayItem[] = []
  for (let i = 0; i < items.length; i++) {
    const it = items[i]!
    if (it.kind === 'thought') {
      const thoughtContent = (it.content ?? '').trim()
      if (thoughtContent !== '') {
        let duplicatesAnswer = false
        for (let j = i + 1; j < items.length; j++) {
          const later = items[j]!
          if (later.kind === 'assistant' && (later.message.content ?? '').trim() === thoughtContent) {
            duplicatesAnswer = true
            break
          }
        }
        if (duplicatesAnswer) {
          // Keep the thought only if it still carries reasoning to show.
          if (it.reasoning && it.reasoning.trim() !== '') {
            result.push({ ...it, content: '' })
          }
          // Otherwise drop the now-empty thought entirely.
          continue
        }
      }
    }
    result.push(it)
  }
  return result
}

// -- History reconstruction helpers (used by chatMessageToUI) --

/**
 * Parse `raw` as a JSON object, or return undefined when it is not one.
 *
 * Used to recover a single field from the raw JSON payload the Go persister
 * writes into `content` for non-assistant roles (see backend/session/
 * event_persister.go). Returns undefined for non-objects, arrays, and malformed
 * JSON so each caller can apply its own fallback.
 */
function asJsonObject(raw: string): Record<string, unknown> | undefined {
  if (!raw.startsWith('{')) return undefined
  try {
    const parsed: unknown = JSON.parse(raw)
    return parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : undefined
  } catch {
    return undefined
  }
}

/**
 * Extract a string field from a JSON object encoded in `raw`.
 *
 * Centralizes the "starts like JSON and carries the field" guard plus the type
 * check shared by the `thought` and `plan_review` reconstruction branches, so a
 * missing guard cannot creep into one copy. Returns the field value when `raw`
 * is a JSON object carrying `field` as a string; otherwise undefined.
 */
export function jsonStringField(raw: string, field: string): string | undefined {
  const value = asJsonObject(raw)?.[field]
  return typeof value === 'string' ? value : undefined
}

/** Reconstruct human-readable content from metadata to match live events. */
export function reconstructContent(role: string, rawContent: string, meta: Record<string, unknown> | undefined): string {
  if (!meta) return rawContent
  switch (role) {
    case 'routing': {
      const d = meta.domain as string | undefined, c = meta.complexity as string | undefined
      return (d || c) ? `Domain: ${d ?? ''} | Complexity: ${c ?? ''}` : rawContent
    }
    case 'tool_call': { const t = meta.tool as string | undefined; return t ? `${t}(${(meta.args as string) ?? ''})` : rawContent }
    case 'thought': {
      // Older persisted rows may have full JSON metadata as content when the actual content was empty.
      // Recover the "content" field so the UI doesn't render raw JSON. A JSON-looking payload with no
      // usable "content" string collapses to empty; genuinely non-JSON content passes through verbatim.
      if (rawContent.startsWith('{') && rawContent.includes('"content"')) {
        const content = jsonStringField(rawContent, 'content')
        if (content !== undefined) return content
        return asJsonObject(rawContent) !== undefined ? '' : rawContent
      }
      return rawContent
    }
    case 'thinking': return `Step ${(meta.step_num as number) ?? ''}...`
    case 'error': return (meta.error as string) || rawContent
    case 'plan_step_start': return (meta.description as string) || ''
    case 'plan_step_complete': case 'plan': return ''
    case 'retry': {
      const a = meta.attempt as number | undefined, m = meta.max_attempts as number | undefined
      return (a !== undefined && m !== undefined) ? `Retry attempt ${a}/${m}` : rawContent
    }
    case 'step_retry': {
      const a = meta.attempt as number | undefined, m = meta.max_attempts as number | undefined
      return (a !== undefined && m !== undefined) ? `Retrying step ${a}/${m}...` : rawContent
    }
    case 'subagent_launch': { const d = meta.description as string | undefined; return d ? `SubAgent: ${d}` : rawContent }
    case 'tool_confirm': { const t = meta.tool as string | undefined; return t ? `Confirm: ${t}` : rawContent }
    case 'ask_user': return (meta.question as string) || rawContent
    case 'task_cancelled': return 'Task was cancelled'
    case 'status': {
      // skills_activated events are persisted by the Go backend with an empty
      // content; the persister then writes the raw JSON payload
      // ({"skills":[...]}) as the message content (see backend/session/
      // event_persister.go: "skills_activated" → role "status"). Reconstruct
      // the same human-readable text the live useLifecycleEvents handler
      // produces ("Skills activated: …") so a reloaded session/project shows
      // an identical message instead of raw JSON. Type-guard the skills array
      // at this ingestion point so downstream rendering stays typed.
      if (isArrayOf(meta.skills, (s): s is string => typeof s === 'string')) {
        return `Skills activated: ${meta.skills.join(', ')}`
      }
      // mcp_servers_activated events follow the same persistence path as
      // skills_activated (role "status", raw JSON payload as content);
      // reconstruct the live handler's "Explicit used MCP: …" text on reload.
      if (isArrayOf(meta.servers, (s): s is string => typeof s === 'string')) {
        return `Explicit used MCP: ${meta.servers.join(', ')}`
      }
      // tools_assigned events follow the same persistence path: the persister
      // writes the raw JSON payload ({"tools":[...]}) as content. Reconstruct
      // the "Tools assigned: …" text on reload for messages saved by older
      // builds (the live handler was removed in ADR-035).
      if (isArrayOf(meta.tools, (s): s is string => typeof s === 'string')) {
        return `Tools assigned: ${meta.tools.join(', ')}`
      }
      // agent_metrics rows carry the per-run quality report; they are store-
      // state, not chat content — history-load restores them into
      // planStore.sessionStats (see lastAgentMetricsFromHistory) and filters
      // them out of the chat, so raw JSON never renders. The empty string is
      // the fallback for any path that converts rows without filtering.
      if (normalizeAgentMetricsData(meta) !== undefined) {
        return ''
      }
      return (meta.content as string) || rawContent
    }
    case 'plan_review': {
      // plan_review_ready is persisted with the raw JSON payload
      // ({"request_id","plan_path","plan_content"}) as content and the same
      // payload as metadata (see backend/session/event_persister.go). The live
      // handler renders data.plan_content (the SerializePlan Markdown), so
      // reconstruct that same Markdown here — otherwise the chat card and the
      // file viewer show raw JSON once the persisted row replaces the live one
      // on a history load. Fall back to parsing legacy rows whose metadata
      // predates this fix.
      const fromMeta = meta.plan_content
      if (typeof fromMeta === 'string' && fromMeta) return fromMeta
      const fromJson = jsonStringField(rawContent, 'plan_content')
      if (fromJson !== undefined) return fromJson
      return rawContent
    }
    case 'task_resumed': return rawContent
    case 'autonomy_decision': {
      // Automatic (no-human) decisions are persisted with their full payload
      // as metadata (see backend/session/event_persister.go). Rebuild the same
      // human-readable notice the live handler produced so a reloaded row reads
      // identically — the audit trail must not degrade to raw JSON.
      return isAutonomyDecisionData(meta) ? autonomyDecisionContent(meta) : rawContent
    }
    case 'goal_status':
      // Persisted goal_status rows carry the raw snapshot JSON as content (the
      // persister writes metadata into content for non-assistant roles). The
      // chat renders the transition notice from the metadata in groupMessages,
      // so keep content empty here — raw JSON must never surface.
      return ''
    case 'goal_verdict': {
      // The verifier's verdict message (rejection, blocked or met): the
      // persister writes the payload's `text` field as the row content, but
      // prefer the metadata's copy so an older row whose content fell back to
      // raw JSON still renders the message instead of the serialized payload.
      const fromMeta = meta.text
      return typeof fromMeta === 'string' && fromMeta ? fromMeta : rawContent
    }
    case 'goal_phase':
      // A phase marker's persisted row carries the payload JSON as content
      // (like goal_status). The marker renders its label from the structured
      // fields (goalPhaseLabel), so keep content empty — raw JSON must never
      // surface.
      return ''
    case 'task_failed_resumable':
      return (meta.message as string) || 'Plan execution failed. You can resume to retry from where it left off.'
    case 'step_limit': {
      const reason = meta.reason as string | undefined
      if (reason) return `Circuit breaker: ${reason}`
      const cur = meta.current_step as number | undefined, max = meta.max_steps as number | undefined
      return (cur !== undefined && max !== undefined) ? `Step limit reached: ${cur} of ${max}` : rawContent
    }
    default: return rawContent
  }
}

/** Build a semantic ID from history metadata for cross-referencing. */
export function buildHistoryId(
  dbId: number,
  role: string,
  meta: Record<string, unknown> | undefined,
  timestamp: number,
): string {
  if (!meta) return `history-${dbId}`

  switch (role) {
    case 'routing':
      return `routing-${timestamp}`
    case 'thinking':
    case 'step_done': {
      const stepNum = meta.step_num as number | undefined
      return stepNum !== undefined ? `step-${stepNum}` : `history-${dbId}`
    }
    case 'thought': {
      const stepNum = meta.step_num as number | undefined
      return `thought-${stepNum ?? 0}-${timestamp}`
    }
    case 'tool_call': {
      const toolCallId = meta.tool_call_id as string | undefined
      if (toolCallId) return `tool-${toolCallId}`
      const planStepId = meta.plan_step_id as string | undefined
      const step = meta.step as number | string | undefined
      const callIdx = meta.call_idx as number | string | undefined
      const retryAttempt = meta.retry_attempt as number | undefined
      const retrySuffix = retryAttempt ? `-r${retryAttempt}` : ''
      if (planStepId && step !== undefined) return `tool-${planStepId}-${step}${callIdx !== undefined ? `-${callIdx}` : ''}${retrySuffix}`
      if (step !== undefined) return `tool-${step}${callIdx !== undefined ? `-${callIdx}` : ''}${retrySuffix}`
      return `history-${dbId}`
    }
    case 'tool_result':
      return `history-${dbId}`
    case 'plan':
      return `plan-${timestamp}`
    case 'plan_step_start': {
      const stepId = meta.step_id as string | undefined
      return stepId ? `plan-step-start-${stepId}-${timestamp}` : `history-${dbId}`
    }
    case 'plan_step_complete': {
      const stepId = meta.step_id as string | undefined
      return stepId ? `plan-step-complete-${stepId}-${timestamp}` : `history-${dbId}`
    }
    case 'retry':
      return `retry-${timestamp}`
    case 'step_retry':
      return `step-retry-${timestamp}`
    case 'subagent_launch': {
      const stepId = meta.step_id as string | undefined
      return stepId ? `subagent-${stepId}-launch` : `history-${dbId}`
    }
    case 'subagent_complete': {
      const stepId = meta.step_id as string | undefined
      return stepId ? `subagent-${stepId}-complete` : `history-${dbId}`
    }
    case 'assistant':
      return `assistant-${timestamp}`
    case 'error':
      return `error-${timestamp}`
    case 'task_cancelled':
      return `cancelled-${timestamp}`
    case 'tool_confirm': {
      const confirmId = meta.confirm_id as string | undefined
      return confirmId ? `tool-confirm-${confirmId}` : `history-${dbId}`
    }
    case 'ask_user': {
      const requestId = meta.request_id as string | undefined
      return requestId ? `ask-user-${requestId}` : `history-${dbId}`
    }
    case 'status':
      return `status-${dbId}`
    case 'goal_verdict': {
      // Deterministic per goal run + rejected attempt — the live handler's
      // goal-verdict-{created_at}-{attempt} id and the reloaded row's id
      // match, so a re-emission of the same verdict dedupes instead of
      // stacking cards. The goal-run stamp (created_at, the same
      // GoalState.CreatedAt identity goal_status carries) is part of the key:
      // attempt numbers reset per goal run, so attempt-only ids would make a
      // second goal run's verdict card collide with (and overwrite) the
      // first run's same-attempt card. The attempt-only legacy form covers
      // rows persisted before the stamp existed.
      const attempt = meta.attempt as number | undefined
      const createdAt = meta.created_at as number | undefined
      if (attempt === undefined) return `history-${dbId}`
      return createdAt !== undefined ? `goal-verdict-${createdAt}-${attempt}` : `goal-verdict-${attempt}`
    }
    case 'goal_phase': {
      // The live handler (handleGoalPhaseEvent) and the persisted row share
      // the backend's documented marker-id family
      // (`goal-phase-{created_at}-{phase}-{turn}[-{attempt}]`, ADR-159 D6):
      // a marker landing during the history RPC dedupes against its reloaded
      // twin instead of rendering twice, and the timeline keeps the same ids
      // across rebuilds. A row without the identity fields (phase/turn) falls
      // back to the db id — it cannot be matched to a live marker anyway.
      const phase = meta.phase
      const turn = meta.turn
      if (typeof phase !== 'string' || phase.length === 0 || typeof turn !== 'number') {
        return `history-${dbId}`
      }
      const createdAt = meta.created_at
      const attempt = meta.attempt
      return goalPhaseMarkerId({
        phase,
        turn,
        created_at: typeof createdAt === 'number' ? createdAt : undefined,
        attempt: typeof attempt === 'number' ? attempt : undefined,
      })
    }
    case 'task_resumed':
      return `task-resumed-${timestamp}`
    case 'task_failed_resumable':
      return `resume-${timestamp}`
    case 'step_limit': {
      const requestId = meta.request_id as string | undefined
      return requestId ? `step-limit-${requestId}` : `history-${dbId}`
    }
    case 'plan_review': {
      const requestId = meta.request_id as string | undefined
      return requestId ? `plan-review-${requestId}` : `history-${dbId}`
    }
    case 'review_prompt': {
      // Legacy: the post-task review-prompt card was removed, but persisted
      // rows survive in existing databases. Keep deriving the id from the
      // backend-assigned prompt_id so history reloads stay id-stable across
      // repeated loads (the same row always converts to the same UI id).
      const promptId = meta.prompt_id as string | undefined
      return promptId ? `review-prompt-${promptId}` : `history-${dbId}`
    }
    case 'goal_proposal': {
      // The live card (handleGoalProposalEvent) and the pending-actions
      // reconciliation (reconcileRuntimeStatus) both use
      // `goal-proposal-${request_id}`. Without this case the reloaded history
      // record falls through to `history-${dbId}`, producing a second card with
      // a non-matching id that mergeHistoryMessages cannot dedupe — the stuck
      // "Proposed Goal" duplicate on background sessions.
      const requestId = meta.request_id as string | undefined
      return requestId ? `goal-proposal-${requestId}` : `history-${dbId}`
    }
    case 'goal_suggestion': {
      // Mirrors the goal_proposal case: the live card
      // (handleGoalSuggestionEvent) uses `goal-suggestion-${request_id}` so
      // the reloaded row dedupes against it instead of rendering twice.
      const requestId = meta.request_id as string | undefined
      return requestId ? `goal-suggestion-${requestId}` : `history-${dbId}`
    }
    case 'goal_status': {
      // The live handler (handleGoalStatusEvent) emits the turn-transition
      // notice with the deterministic id `goal-status-${run}-${turn}-${status}`
      // (run = created_at, the per-run identity). Give the persisted snapshot
      // the same id so a live event landing during the history RPC dedupes
      // against the reloaded row instead of rendering twice, and so two goal
      // runs whose turn counts both reset to 1 don't collide.
      const turn = meta.turn as number | undefined
      const status = meta.status as string | undefined
      const run = meta.created_at as number | undefined
      return (typeof turn === 'number' && typeof status === 'string')
        ? `goal-status-${run ?? 'legacy'}-${turn}-${status}`
        : `history-${dbId}`
    }
    case 'autonomy_decision':
      // No stable per-decision identifier exists to align the live card with
      // the reloaded row. The live handler (handleAutonomyDecisionEvent) uses a
      // random `autonomy-decision-${generateMessageId()}`, while the persisted
      // metadata is the verbatim Go coretools.AutonomyDecision payload
      // (core/tools/registry.go) — which carries NO unique id, and whose
      // `signature` REPEATS across re-escalations of the same effect (it doubles
      // as the silent-mode judge memo key). Keying on any of those fields would
      // wrongly dedupe two distinct decisions, so we deliberately keep the
      // `history-${dbId}` fallback: a decision landing during the history RPC
      // can duplicate, which is preferable to silently dropping a real one.
      return `history-${dbId}`
    default:
      return `history-${dbId}`
  }
}

/**
 * Resolve a tool matching key — prefers tool_call_id, falls back to composite key.
 */
export function resolveToolKey(meta: Record<string, unknown>, planStepId?: string): string | undefined {
  const toolCallId = meta.tool_call_id as string | undefined
  if (toolCallId) return toolCallId
  const step = meta.step as number | string | undefined
  if (step === undefined) return undefined
  const callIdx = meta.call_idx as number | undefined
  const retryAttempt = meta.retry_attempt as number | undefined
  return makeToolKey(planStepId, step, callIdx, retryAttempt)
}

/** Extracts typed metadata from a ChatMessageUI, or undefined if missing. */
export function extractMeta(msg: ChatMessageUI): Record<string, unknown> | undefined {
  return (typeof msg.metadata === 'object' && msg.metadata !== null) ? msg.metadata : undefined
}
