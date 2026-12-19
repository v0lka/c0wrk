// All message and display item types for the chat system

import { isObj } from '@/types/guards'
import type { AskUserOption, AskUserQuestion, InvalidCallErrorKind, GoalEvidence, GoalPhaseName, ToolResultImage } from '@/types/events'
export type { AskUserOption, AskUserQuestion }

export type MessageType =
  | 'user' | 'assistant' | 'thinking' | 'step_done' | 'tool_call' | 'tool_result'
  | 'tool_confirm' | 'ask_user' | 'routing' | 'reflection' | 'plan' | 'error' | 'thought'
  | 'mcp_input'
  | 'plan_step_start' | 'plan_step_complete' | 'plan_step_paused' | 'retry' | 'step_retry'
  | 'subagent_launch' | 'subagent_complete' | 'subagent_paused' | 'status'
  | 'task_failed_resumable' | 'task_resumed' | 'step_limit' | 'context_compaction'
  | 'step_todo_update' | 'memory_read' | 'plan_review'
  | 'service'
  | 'autonomy_decision'
  | 'goal_proposal'
  | 'goal_status'
  | 'goal_suggestion'
  | 'goal_verdict'
  | 'goal_phase'

export interface ChatMessageUI {
  id: string
  sessionId: string
  type: MessageType
  content: string
  metadata?: Record<string, unknown>
  timestamp: number
}

export type DisplayItemKind =
  | 'user' | 'assistant' | 'thought' | 'thought_group' | 'tool' | 'tool_confirm'
  | 'ask_user' | 'mcp_input' | 'step_limit' | 'resume_action' | 'error' | 'service' | 'plan_step'
  | 'subagent' | 'reflection' | 'step_finish'
  | 'context_compaction' | 'memory_read' | 'plan_review' | 'checklist'
  | 'autonomy_decision'
  | 'goal_proposal'
  | 'goal_suggestion'
  | 'goal_verdict'
  | 'goal_phase'

/**
 * Lifecycle status of a subagent / plan-step chat block. `interrupted` is a
 * state the live event stream never produces — it is applied by the
 * session-load reconciliation (see reconcileWorkUnits) when the durable
 * work-unit snapshot reports that a delegate/plan step was abandoned before it
 * settled, so the block is not left misleadingly "running" after a restart.
 */
export type WorkUnitBlockStatus = 'running' | 'paused' | 'completed' | 'failed' | 'interrupted'

export type DisplayItem =
  | { kind: 'user'; message: ChatMessageUI }
  | { kind: 'assistant'; message: ChatMessageUI }
  | { kind: 'thought'; id: string; stepNum: number; content: string; reasoning?: string }
  | { kind: 'thought_group'; id: string; thoughts: Array<{ content: string; reasoning?: string }> }
  | { kind: 'tool'; id: string; toolName: string; args: string; parsedArgs?: Record<string, unknown>; result?: string; resultLen?: number; status: 'running' | 'success' | 'error' | 'awaiting_confirmation'; source?: string; attachmentName?: string; errorKind?: InvalidCallErrorKind;
      /** Per-image UI payloads from the paired tool_result (`images` metadata,
       *  sanitized by normalizeToolResultImages at every ingestion point).
       *  Present only when the tool returned image blocks — a 64px JPEG
       *  data-URI thumbnail per block, never the full bytes; the card renders
       *  one thumbnail chip per entry and old payloads without the field
       *  render exactly as before. */
      images?: ToolResultImage[] }
  | { kind: 'tool_confirm'; message: ChatMessageUI }
  | { kind: 'ask_user'; message: ChatMessageUI }
  | { kind: 'mcp_input'; message: ChatMessageUI }
  | { kind: 'step_limit'; message: ChatMessageUI }
  | { kind: 'resume_action'; message: ChatMessageUI }
  | { kind: 'error'; message: ChatMessageUI }
  | { kind: 'service'; id: string; variant: 'routing' | 'retry' | 'step_retry' | 'status'; content: string; metadata?: Record<string, unknown> }
  | { kind: 'plan_step'; id: string; stepId: string; stepNum: number; title: string; description?: string; status: WorkUnitBlockStatus; duration?: number; error?: string; isRetry?: boolean; children: DisplayItem[]
      /** The delegated step's honored profile model pin (ADR-122) — set only
       *  when the plan_step_start event carried one (absent = no badge). */
      model?: string }
  | { kind: 'subagent'; id: string; stepId: string; title: string; description?: string; status: WorkUnitBlockStatus; duration?: number; error?: string; model?: string; children: DisplayItem[] }
  | { kind: 'reflection'; id: string; summary: string; suggestedAction: string; rootCause: string; failureAnalysis: string; actionPlan: string; reasoning: string; hypotheses: string[]; attempt: number; maxAttempts: number }
  | { kind: 'step_finish'; id: string; stepNum?: number }
  | { kind: 'context_compaction'; id: string; beforePercent: number; afterPercent: number }
  | { kind: 'memory_read'; id: string; content: string; stepNum?: number }
  | { kind: 'plan_review'; message: ChatMessageUI }
  | { kind: 'autonomy_decision'; message: ChatMessageUI }
  | {
      kind: 'goal_proposal'
      message: ChatMessageUI
      condition: string
      verify: string
      /** Per-goal verification mode ('executable' | 're_derivation'); empty
       *  means the default ('executable'). Shown/editable in the approval
       *  panel and round-tripped through confirmGoal. */
      verification_mode: string
    }
  | {
      kind: 'goal_suggestion'
      message: ChatMessageUI
      /** The classifier's user-facing explanation of why the request fits
       *  goal mode (in the user's language). */
      reason: string
    }
  | {
      kind: 'goal_verdict'
      message: ChatMessageUI
      /** The verdict outcome: 'met' = the verifier confirmed the claim (the
       *  loop terminates as met — the card is the confirmation's only
       *  reader-facing surface); 'not_met' = the verifier rejected the "met"
       *  claim (the loop retries); 'blocked' = the verifier judged the goal
       *  unachievable as formulated (the loop halts resumable-blocked). */
      verdict: 'met' | 'not_met' | 'blocked'
      /** The iteration whose finish report the verdict adjudicates. */
      attempt: number
      /** The verifier's reason (confirmation, rejection finding or unachievability). */
      reason: string
      /** The verifier's supporting artifacts, when it reported any. */
      evidence?: readonly GoalEvidence[]
    }
  | {
      /** One goal-loop phase-entry marker (ADR-161 D6) — a compact one-line
       *  timeline row. PINNED like the verdict card: `splitTurnWork` keeps
       *  every goal_phase / goal_verdict item outside the collapsible work
       *  blocks, in stream order, so the goal's timeline reads the same
       *  collapsed or expanded, live or reloaded. */
      kind: 'goal_phase'
      message: ChatMessageUI
      phase: GoalPhaseName
      /** The loop's turn counter at the entry (0 for derivation). */
      turn: number
      /** 1-based ordinal within the adjudication (claim number / pass attempt). */
      attempt?: number
      /** turn_started: the remediation iteration after a rejection. */
      remediation?: boolean
      /** verification_started: the pass's resolved shape (mode / pass_mode). */
      mode?: string
      pass_mode?: string
      /** verification_started: the pass continues an earlier attempt. */
      resumed?: boolean
    }
  | { kind: 'checklist'; id: string; stepId: string | null; items: Array<{ text: string; checked: boolean }>; active: boolean }

export interface GroupedMessages {
  items: DisplayItem[]
}

// --- Metadata type helpers for action components ---

// isObj imported from @/types/guards

// -- Typed resolution metadata (write side) --

export type ToolConfirmDecision = 'confirmed' | 'denied'
export type StepLimitDecision = 'allow_once' | 'allow_more' | 'allow_always' | 'deny'
export type ResumeDecision = 'resumed' | 'cancelled'
export type PlanReviewDecision = 'approve' | 'request_changes' | 'abandon'
/**
 * The elicitation action that settled an mcp_input card (the MCP wire
 * vocabulary, ADR-151): `accept` = the user submitted an answer, `decline` =
 * the user refused to answer (the server may re-ask), `cancel` = the
 * question was dismissed outright. These are the same strings the backend
 * carries on the hitl_resolved decision field and expects on the
 * mcp_input_response action field.
 */
export type MCPInputDecision = 'accept' | 'decline' | 'cancel'

interface ToolConfirmResolved { resolved: true; decision: ToolConfirmDecision; [key: string]: unknown }
interface StepLimitResolved { resolved: true; decision: StepLimitDecision; [key: string]: unknown }
interface AskUserResolved { resolved: true; answer: string; [key: string]: unknown }
interface ResumeResolved { resolved: true; decision: ResumeDecision; [key: string]: unknown }
/** The settle record for an mcp_input card: the elicitation action that ended
 *  it, plus (on accept) the JSON content the user sent — kept for the settled
 *  card's audit display, never re-used as an answer. */
interface MCPInputResolved { resolved: true; decision: MCPInputDecision; answer?: string; [key: string]: unknown }

export function toolConfirmResolved(decision: ToolConfirmDecision): ToolConfirmResolved {
  return { resolved: true, decision }
}

export function stepLimitResolved(decision: StepLimitDecision): StepLimitResolved {
  return { resolved: true, decision }
}

export function askUserResolved(answer: string): AskUserResolved {
  return { resolved: true, answer }
}

/**
 * Build the settle record for an mcp_input card. `answer` carries the JSON
 * content the user submitted on accept (shown on the settled card; empty for
 * decline/cancel, which send no content).
 */
export function mcpInputResolved(decision: MCPInputDecision, answer?: string): MCPInputResolved {
  return answer !== undefined ? { resolved: true, decision, answer } : { resolved: true, decision }
}

export function resumeResolved(decision: ResumeDecision): ResumeResolved {
  return { resolved: true, decision }
}

// -- Read-side type guards --

const TOOL_CONFIRM_DECISIONS: ReadonlySet<string> = new Set(['confirmed', 'denied'])

export function getToolConfirmResolution(metadata: Record<string, unknown> | undefined): ToolConfirmDecision | null {
  if (!isObj(metadata) || metadata.resolved !== true) return null
  return typeof metadata.decision === 'string' && TOOL_CONFIRM_DECISIONS.has(metadata.decision)
    ? metadata.decision as ToolConfirmDecision
    : null
}

const STEP_LIMIT_DECISIONS: ReadonlySet<string> = new Set(['allow_once', 'allow_more', 'allow_always', 'deny'])

export function getStepLimitResolution(metadata: Record<string, unknown> | undefined): StepLimitDecision | null {
  if (!isObj(metadata) || metadata.resolved !== true) return null
  return typeof metadata.decision === 'string' && STEP_LIMIT_DECISIONS.has(metadata.decision)
    ? metadata.decision as StepLimitDecision
    : null
}

export function getAskUserResolution(metadata: Record<string, unknown> | undefined): string | null {
  if (!isObj(metadata) || metadata.resolved !== true) return null
  return typeof metadata.answer === 'string' ? metadata.answer : ''
}

const MCP_INPUT_DECISIONS: ReadonlySet<string> = new Set(['accept', 'decline', 'cancel'])

/**
 * Read the decision that settled an mcp_input card, validated against the
 * elicitation action vocabulary; null = not resolved (or an unrecognized
 * non-empty value, which settles the card neutrally — never an unchecked
 * cast, the same discipline as the other HITL kinds).
 */
export function getMCPInputResolution(metadata: Record<string, unknown> | undefined): MCPInputDecision | null {
  if (!isObj(metadata) || metadata.resolved !== true) return null
  return typeof metadata.decision === 'string' && MCP_INPUT_DECISIONS.has(metadata.decision)
    ? metadata.decision as MCPInputDecision
    : null
}

const RESUME_DECISIONS: ReadonlySet<string> = new Set(['resumed', 'cancelled'])

export function getResumeResolution(metadata: Record<string, unknown> | undefined): ResumeDecision | null {
  if (!isObj(metadata) || metadata.resolved !== true) return null
  return typeof metadata.decision === 'string' && RESUME_DECISIONS.has(metadata.decision)
    ? metadata.decision as ResumeDecision
    : null
}

const PLAN_REVIEW_DECISIONS: ReadonlySet<string> = new Set(['approve', 'request_changes', 'abandon'])

export function getPlanReviewResolution(metadata: Record<string, unknown> | undefined): PlanReviewDecision | null {
  if (!isObj(metadata) || metadata.resolved !== true) return null
  return typeof metadata.decision === 'string' && PLAN_REVIEW_DECISIONS.has(metadata.decision)
    ? metadata.decision as PlanReviewDecision
    : null
}

export function isResolved(metadata: Record<string, unknown> | undefined): boolean {
  return isObj(metadata) && metadata.resolved === true
}

export function parseAskUserQuestions(metadata: Record<string, unknown> | undefined): AskUserQuestion[] {
  if (!isObj(metadata) || !Array.isArray(metadata.questions)) return []
  const questions: AskUserQuestion[] = []
  for (const q of metadata.questions) {
    if (!isObj(q) || typeof q.id !== 'string' || typeof q.question !== 'string' || !Array.isArray(q.options)) continue
    // Normalize options: every option needs a non-empty, usable value for Set
    // keying in AskUserPanel. If the model omitted `value` (or left it blank),
    // fall back to the label so a single click doesn't select every option at
    // once (all sharing value=""). Drops options with neither label nor value.
    const options = q.options
      .map((o): AskUserOption | null => {
        if (!isObj(o)) return null
        const label = typeof o.label === 'string' ? o.label : ''
        const value = typeof o.value === 'string' ? o.value : ''
        if (!label && !value) return null
        const option: AskUserOption = { label: label || value, value: value || label }
        if (typeof o.description === 'string') option.description = o.description
        return option
      })
      .filter((o): o is AskUserOption => o !== null)
    const question: AskUserQuestion = { id: q.id, question: q.question, options }
    if (typeof q.multi_select === 'boolean') question.multi_select = q.multi_select
    if (Array.isArray(q.recommended)) {
      question.recommended = q.recommended.filter((r): r is string => typeof r === 'string')
    }
    questions.push(question)
  }
  return questions
}
