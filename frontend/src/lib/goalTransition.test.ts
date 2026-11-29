import { describe, it, expect } from 'vitest'
import { buildGoalTransitionNotice, goalStatusToActiveGoal } from './goalTransition'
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
