import { describe, it, expect } from 'vitest'
import { buildGoalTransitionNotice, goalStatusToActiveGoal, goalPhaseMarkerId, goalPhaseLabel } from './goalTransition'
import type { GoalStatusData } from '@/types/events'
import type { ActiveGoal } from '@/stores/goalStore'

function status(over: Partial<GoalStatusData> = {}): GoalStatusData {
  return {
    status: 'met',
    turn: 2,
    condition: 'ship it',
    max_turns: 5,
    ...over,
  }
}

describe('buildGoalTransitionNotice', () => {
  it('prefers a terminal status over a trailing retry marker', () => {
    // A rejected met claim that then exhausted the budget emits status
    // "exhausted" alongside verification "rejected" and a synthesized
    // not_met verdict. It must read as the terminal outcome, not "retrying".
    const notice = buildGoalTransitionNotice(status({
      status: 'exhausted',
      verdict: 'not_met',
      verification: 'rejected',
      reason: 'still failing',
    }))
    expect(notice).toBe('Goal not reached — turn budget exhausted (turn 2/5)')
  })

  it('renders a rejected-verification retry notice for an active snapshot', () => {
    // A snapshot WITH a rejection journal names the rejected attempt from the
    // journal's newest entry; one without (older backend) falls back to the
    // adjudication counter, and a bare snapshot names "the claim".
    const notice = buildGoalTransitionNotice(status({
      status: 'active',
      verification: 'rejected',
      reason: 'tests red',
      rejections: [
        { attempt: 1, reason: 'build red', at: 1724073600000 },
        { attempt: 2, reason: 'tests red', at: 1724073660000 },
      ],
    }))
    expect(notice).toContain('verifier rejected attempt 2, retrying')
    expect(notice).toContain('tests red')

    const counterOnly = buildGoalTransitionNotice(status({
      status: 'active',
      verification: 'rejected',
      attempt: 1,
    }))
    expect(counterOnly).toContain('verifier rejected attempt 1, retrying')

    const bare = buildGoalTransitionNotice(status({
      status: 'active',
      verification: 'rejected',
      reason: 'tests red',
    }))
    expect(bare).toContain('verifier rejected the claim, retrying')
    expect(bare).toContain('tests red')
  })

  it('renders a not_met retry notice for an active snapshot', () => {
    const notice = buildGoalTransitionNotice(status({ status: 'active', verdict: 'not_met' }))
    expect(notice).toContain('retrying')
  })

  it('returns null for a bare active snapshot', () => {
    expect(buildGoalTransitionNotice(status({ status: 'active' }))).toBeNull()
  })

  it('returns null for a CONFIRMED met snapshot — the pinned verdict card replaces the "Goal met" notice', () => {
    // ADR-159 D5: the confirmation is the goal_verdict (met) card; a status
    // notice beside it would only duplicate the outcome (and, as a work
    // marker by kind, used to vanish inside the collapsed turn block).
    expect(buildGoalTransitionNotice(status({ verification: 'confirmed' }))).toBeNull()
    expect(buildGoalTransitionNotice(status({ verification: 'confirmed', turn: 1, max_turns: 0 }))).toBeNull()
  })

  it('keeps the "Goal met" notice for a verifier-less met snapshot — no verdict card exists for it', () => {
    // `goal_loop.verification: off` and the defensive no-verifier seam emit a
    // met snapshot with no goal_verdict card; without the notice the
    // completion would be invisible in the chat and after a reload.
    expect(buildGoalTransitionNotice(status({ verification: 'off' }))).toBe('Goal met (turn 2/5)')
    expect(buildGoalTransitionNotice(status({ verification: 'no_verifier' }))).toBe('Goal met (turn 2/5)')
    // A met snapshot carrying no verification marker at all (an older
    // backend) is likewise not a confirmed card.
    expect(buildGoalTransitionNotice(status())).toBe('Goal met (turn 2/5)')
    expect(buildGoalTransitionNotice(status({ verification: 'off', turn: 3, max_turns: 0 }))).toBe('Goal met (turn 3/∞)')
  })

  it('renders a verifier-blocked halt distinctly from an anti-spin idle halt', () => {
    // A blocked verdict halts the loop as blocked_idle with verification
    // marker "blocked" and the verifier's reason on the verdict — the notice
    // must read as the unachievability judgment, not "could not make progress".
    const notice = buildGoalTransitionNotice(status({
      status: 'blocked_idle',
      verdict: 'blocked',
      verification: 'blocked',
      reason: 'the condition requires an external cluster the workspace cannot reach',
    }))
    expect(notice).toContain('unachievable as formulated')
    expect(notice).toContain('external cluster')
    expect(notice).not.toContain('could not make progress')
    // The anti-spin idle halt (no verification marker) keeps its own line.
    const idleNotice = buildGoalTransitionNotice(status({ status: 'blocked_idle' }))
    expect(idleNotice).toBe('Goal blocked — agent could not make progress (turn 2/5)')
  })
})

describe('goalStatusToActiveGoal', () => {
  it('maps snapshot fields and preserves a previously-confirmed verify/mode', () => {
    const prev: ActiveGoal = {
      condition: 'ship it',
      status: 'active',
      turn: 0,
      verify: 'go test ./...',
      verificationMode: 're_derivation',
    }
    const goal = goalStatusToActiveGoal(status({ verification_mode: '' }), prev)
    expect(goal.verify).toBe('go test ./...')
    expect(goal.verificationMode).toBe('re_derivation')
    expect(goal.status).toBe('met')
    expect(goal.turn).toBe(2)
  })

  it('prefers the snapshot verification mode when present', () => {
    const goal = goalStatusToActiveGoal(status({ verification_mode: 'executable' }))
    expect(goal.verificationMode).toBe('executable')
  })

  it('maps the per-run created_at identity onto createdAt', () => {
    const goal = goalStatusToActiveGoal(status({ created_at: 1724073600000 }))
    expect(goal.createdAt).toBe(1724073600000)
  })

  it('leaves createdAt undefined when the snapshot omits it', () => {
    const goal = goalStatusToActiveGoal(status())
    expect(goal.createdAt).toBeUndefined()
  })

  it('maps the rejection journal and the adjudication counter', () => {
    // The goal store keeps the verifier's rejection history (per-attempt
    // findings) and the attempt counter so the status UI can render why
    // earlier attempts failed without re-deriving the journal.
    const journal = [
      { attempt: 1, reason: 'build red', at: 1724073600000 },
      { attempt: 2, reason: 'tests red', at: 1724073660000 },
    ]
    const goal = goalStatusToActiveGoal(status({ attempt: 2, rejections: journal }))
    expect(goal.attemptCount).toBe(2)
    expect(goal.rejections).toEqual(journal)
  })

  it('leaves the journal fields undefined on older snapshots without them', () => {
    const goal = goalStatusToActiveGoal(status())
    expect(goal.attemptCount).toBeUndefined()
    expect(goal.rejections).toBeUndefined()
  })
})

describe('goalPhaseMarkerId / goalPhaseLabel (goal_phase markers, ADR-159 D6)', () => {
  it('builds the backend-documented id family: goal-phase-{created_at}-{phase}-{turn}[-{attempt}]', () => {
    expect(goalPhaseMarkerId({ phase: 'derivation_started', turn: 0, created_at: 1724073600000 }))
      .toBe('goal-phase-1724073600000-derivation_started-0')
    expect(goalPhaseMarkerId({ phase: 'claim_submitted', turn: 1, attempt: 1, created_at: 1724073600000 }))
      .toBe('goal-phase-1724073600000-claim_submitted-1-1')
    // A retried verification pass at the same turn is a distinct entry.
    expect(goalPhaseMarkerId({ phase: 'verification_started', turn: 1, attempt: 2, created_at: 1724073600000 }))
      .toBe('goal-phase-1724073600000-verification_started-1-2')
  })

  it('appends the attempt only when positive and falls back to the legacy run segment without a stamp', () => {
    expect(goalPhaseMarkerId({ phase: 'goal_paused', turn: 3, attempt: 0, created_at: 1724073600000 }))
      .toBe('goal-phase-1724073600000-goal_paused-3')
    expect(goalPhaseMarkerId({ phase: 'goal_paused', turn: 3, attempt: -1, created_at: 1724073600000 }))
      .toBe('goal-phase-1724073600000-goal_paused-3')
    expect(goalPhaseMarkerId({ phase: 'goal_resumed', turn: 3 })).toBe('goal-phase-legacy-goal_resumed-3')
    // ADR-159 D6: pause / resume carry their cycle ordinal as `attempt`, so
    // a second pause → resume cycle at the SAME turn is a distinct entry —
    // the backend's counters (GoalState.PauseCount / ResumeCount) keep
    // counting across an app restart, so the ids never collide with the
    // first cycle's persisted rows.
    expect(goalPhaseMarkerId({ phase: 'goal_paused', turn: 1, attempt: 1, created_at: 1724073600000 }))
      .toBe('goal-phase-1724073600000-goal_paused-1-1')
    expect(goalPhaseMarkerId({ phase: 'goal_paused', turn: 1, attempt: 2, created_at: 1724073600000 }))
      .toBe('goal-phase-1724073600000-goal_paused-1-2')
    expect(goalPhaseMarkerId({ phase: 'goal_resumed', turn: 1, attempt: 2, created_at: 1724073600000 }))
      .toBe('goal-phase-1724073600000-goal_resumed-1-2')
  })

  it('labels every phase, carrying the attempt / remediation / resumed qualifiers', () => {
    expect(goalPhaseLabel({ phase: 'derivation_started', turn: 0 })).toBe('Deriving the goal')
    expect(goalPhaseLabel({ phase: 'turn_started', turn: 1 })).toBe('Turn 1 started')
    expect(goalPhaseLabel({ phase: 'turn_started', turn: 3, remediation: true })).toBe('Turn 3 started — remediation')
    expect(goalPhaseLabel({ phase: 'turn_continued', turn: 3 })).toBe('Turn 3 continued')
    expect(goalPhaseLabel({ phase: 'claim_submitted', turn: 3, attempt: 2 })).toBe('Claim submitted — attempt 2')
    expect(goalPhaseLabel({ phase: 'claim_submitted', turn: 3 })).toBe('Claim submitted')
    expect(goalPhaseLabel({ phase: 'verification_started', turn: 3, attempt: 1, resumed: false }))
      .toBe('Verification started — attempt 1')
    expect(goalPhaseLabel({ phase: 'verification_started', turn: 3, attempt: 2, resumed: true }))
      .toBe('Verification started — attempt 2 (resumed)')
    expect(goalPhaseLabel({ phase: 'goal_paused', turn: 3 })).toBe('Goal paused')
    expect(goalPhaseLabel({ phase: 'goal_resumed', turn: 3 })).toBe('Goal resumed')
    // The pause / resume cycle ordinal is an id discriminator only — the
    // label never reads "Goal paused — attempt 2" (a pause is not an attempt).
    expect(goalPhaseLabel({ phase: 'goal_paused', turn: 3, attempt: 2 })).toBe('Goal paused')
    expect(goalPhaseLabel({ phase: 'goal_resumed', turn: 3, attempt: 2 })).toBe('Goal resumed')
  })

  it('renders a readable fallback for a phase this build predates (never a dropped entry)', () => {
    expect(goalPhaseLabel({ phase: 'some_future_phase', turn: 4 })).toBe('Some future phase')
  })
})
