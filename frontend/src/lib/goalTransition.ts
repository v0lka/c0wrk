// Pure goal-status helpers shared by the live goal event handlers
// (hooks/events/goalHandlers.ts) and the history-rebuild path
// (lib/chatUtils.ts). Keeping them here avoids an awkward dependency from the
// pure history/rendering layer onto a hooks module.

import type { GoalStatusData } from '@/types/events'
import type { ActiveGoal } from '@/stores/goalStore'

/** The subset of a prior ActiveGoal that a status snapshot must carry forward:
 *  the verify clause (never echoed by goal_status) and the verification mode
 *  (absent on older backend snapshots). Callers pass a previously-confirmed
 *  ActiveGoal (live path) or the fields recovered from the persisted proposal
 *  (history-rebuild path). */
export type GoalCarryOver = Pick<ActiveGoal, 'verify' | 'verificationMode'>

/** Map a goal_status snapshot to the store's ActiveGoal shape.
 *
 *  Mirrors the live handler's mapping. `prev` optionally carries a
 *  previously-confirmed `verify` clause and/or `verificationMode` to preserve
 *  across snapshots (the status event does not always echo them back).
 */
export function goalStatusToActiveGoal(data: GoalStatusData, prev?: GoalCarryOver): ActiveGoal {
  const goal: ActiveGoal = {
    condition: data.condition,
    status: data.status,
    turn: data.turn,
    maxTurns: data.max_turns,
    verdict: data.verdict,
    reason: data.reason,
    evidence: data.evidence,
    verification: data.verification,
    verificationReason: data.verification_reason,
    verificationEvidence: data.verification_evidence,
    rejections: data.rejections,
    attemptCount: data.attempt,
    createdAt: data.created_at,
  }
  if (prev?.verify !== undefined) goal.verify = prev.verify
  // Thread the verification mode: prefer the snapshot's value, else preserve a
  // previously-seen one (e.g. from the approval), else leave unset (the default
  // 'executable' is implied by absence).
  if (data.verification_mode) {
    goal.verificationMode = data.verification_mode
  } else if (prev?.verificationMode) {
    goal.verificationMode = prev.verificationMode
  }
  return goal
}

/** buildGoalTransitionNotice returns a human-readable, one-line summary of a
 *  goal_status snapshot's turn transition, or null when the snapshot carries no
 *  user-relevant transition (a bare mid-loop active status without a verdict
 *  or verification outcome — store state, not chat content — or a CONFIRMED
 *  terminal `met`, whose confirmation renders as the pinned `goal_verdict`
 *  card; a verifier-less `met` keeps its "Goal met" notice, see the case). */
export function buildGoalTransitionNotice(data: GoalStatusData): string | null {
  // max_turns <= 0 (or unset) means an unlimited turn budget (see
  // goal.GoalBudget.MaxTurns contract: 0 = unlimited). Render the ∞ glyph so an
  // exhausted goal reads "turn 1/∞" rather than the misleading "turn 1/0". Mirrors
  // GoalStatusIndicator.tsx and BudgetCombobox.tsx.
  const budgetLabel = data.max_turns > 0 ? String(data.max_turns) : '∞'
  const turnLabel = `turn ${data.turn}/${budgetLabel}`

  // Terminal outcomes take precedence over the retry branches: a terminal
  // snapshot can still carry a trailing "rejected" verification marker or a
  // "not_met" verdict from the final turn (e.g. a rejected met claim that then
  // exhausted the budget). Rendering that as "retrying" after the loop has
  // already ended would misreport the outcome.
  switch (data.status) {
    case 'met':
      // A CONFIRMED claim renders as the pinned `goal_verdict` (met) card —
      // the verifier's own reason and evidence (ADR-161 D5). The former
      // "Goal met" status notice was a work marker by kind: it folded into
      // the collapsible turn-work block whenever the turn had later work, so
      // the outcome vanished on collapse; a second one-line notice beside
      // the card would only duplicate it. The verifier-less met paths —
      // `goal_loop.verification: off` (`verification: "off"`) and the
      // defensive no-verifier seam (`"no_verifier"`) — emit NO card, so for
      // them the notice is the only line marking the goal met in the
      // transcript (and after a reload): the card replaces the notice only
      // where a card exists. (A confirmed-met snapshot recorded before the
      // met card existed renders neither — the pre-existing legacy shape.)
      if (data.verification !== 'confirmed') return `Goal met (${turnLabel})`
      return null
    case 'exhausted':
      return `Goal not reached — turn budget exhausted (${turnLabel})`
    case 'blocked_idle':
      // A verifier-blocked goal (unachievable as formulated) reads differently
      // from an anti-spin idle halt — the reason rides the snapshot's verdict.
      if (data.verification === 'blocked') {
        const why = data.reason ? ` — ${truncate(data.reason, 140)}` : ''
        return `Goal blocked — unachievable as formulated${why} (${turnLabel})`
      }
      return `Goal blocked — agent could not make progress (${turnLabel})`
    default:
      break
  }

  // The verifier rejected the agent's "met" claim → the loop will retry. This
  // is the transition the user most needs to see (it explains why work
  // continues after the agent declared success). The rejected attempt is
  // named from the journal's newest entry (its iteration number); older
  // snapshots without a journal fall back to the adjudication counter.
  if (data.verification === 'rejected') {
    const why = data.reason ? ` — ${truncate(data.reason, 140)}` : ''
    const rejectedAttempt = data.rejections?.[data.rejections.length - 1]?.attempt
    const attemptLabel = rejectedAttempt !== undefined
      ? `attempt ${rejectedAttempt}`
      : data.attempt !== undefined && data.attempt > 0
        ? `attempt ${data.attempt}`
        : 'the claim'
    return `Goal not met (${turnLabel}) — verifier rejected ${attemptLabel}, retrying${why}`
  }
  // The agent self-declared the goal not met → retrying.
  if (data.verdict === 'not_met') {
    const why = data.reason ? ` — ${truncate(data.reason, 140)}` : ''
    return `Goal not met (${turnLabel}) — retrying${why}`
  }
  return null
}

/** truncate clamps a string to `max` chars, appending an ellipsis when cut. */
function truncate(s: string, max: number): string {
  const trimmed = s.trim().replace(/\s+/g, ' ')
  if (trimmed.length <= max) return trimmed
  return trimmed.slice(0, max - 1).trimEnd() + '…'
}

// -- Goal-loop phase markers (goal_phase) ---------------------------------

/** The identity inputs of a goal_phase marker — the subset of the payload the
 *  deterministic marker id and the rendered label derive from. Both the live
 *  handler (a validated GoalPhaseData) and the history-rebuild path (raw
 *  persisted metadata) pass the same shape, so a live marker and its
 *  reloaded twin always agree. */
export interface GoalPhaseMarkerFields {
  phase: string
  turn: number
  attempt?: number
  created_at?: number
  remediation?: boolean
  resumed?: boolean
}

/** The deterministic chat id of a goal-loop phase marker:
 *  `goal-phase-{created_at}-{phase}-{turn}[-{attempt}]` (the backend's
 *  documented id family, ADR-161 D6). Keyed on the goal run's identity stamp
 *  (turn counters and attempt ordinals both reset per run, so a second run's
 *  markers never collide with the first run's), the phase, the turn, and the
 *  optional attempt ordinal (a retried verification pass at the same turn is
 *  a distinct entry). The live handler and buildHistoryId (persisted row)
 *  both call this, so a live marker merges with its reloaded twin instead of
 *  duplicating. The attempt is appended only when positive — phases without
 *  one (derivation, plain turn entries) carry no suffix; `claim_submitted`
 *  and `verification_started` carry their adjudication ordinals, and
 *  `goal_paused` / `goal_resumed` carry the goal run's pause / resume cycle
 *  ordinal (ADR-161 D6): the turn counter does not change across a
 *  pause → resume → pause at the same turn, so without the ordinal the second
 *  cycle's rows would collide with the first's and the upsert would collapse
 *  them — the id merges a live marker with its persisted twin, never two
 *  distinct entries. */
export function goalPhaseMarkerId(fields: GoalPhaseMarkerFields): string {
  const run = fields.created_at !== undefined ? String(fields.created_at) : 'legacy'
  const attempt = fields.attempt !== undefined && fields.attempt > 0 ? `-${fields.attempt}` : ''
  return `goal-phase-${run}-${fields.phase}-${fields.turn}${attempt}`
}

/** The one-line label a goal_phase marker renders — the marker's ONLY visible
 *  text (and therefore its whole search corpus, see extractFields). Shared by
 *  the marker component, the chat-search corpus and the bookmark title so the
 *  three can never drift. An unknown phase (a newer backend) renders a
 *  readable fallback instead of dropping the timeline entry. */
export function goalPhaseLabel(fields: GoalPhaseMarkerFields): string {
  const attempt = fields.attempt !== undefined && fields.attempt > 0 ? ` — attempt ${fields.attempt}` : ''
  switch (fields.phase) {
    case 'derivation_started':
      return 'Deriving the goal'
    case 'turn_started':
      return `Turn ${fields.turn} started${fields.remediation ? ' — remediation' : ''}`
    case 'turn_continued':
      return `Turn ${fields.turn} continued`
    case 'claim_submitted':
      return `Claim submitted${attempt}`
    case 'verification_started':
      return `Verification started${attempt}${fields.resumed ? ' (resumed)' : ''}`
    case 'goal_paused':
      return 'Goal paused'
    case 'goal_resumed':
      return 'Goal resumed'
    default: {
      const readable = fields.phase.replace(/_/g, ' ')
      return readable.charAt(0).toUpperCase() + readable.slice(1)
    }
  }
}
