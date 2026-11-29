// @vitest-environment jsdom
import { describe, it, expect, beforeEach } from 'vitest'
import { useGoalStore } from '@/stores/goalStore'
import { useChatStore } from '@/stores/chatStore'
import { handleGoalStatusEvent, handleGoalVerdictEvent } from './goalHandlers'
import type { GoalStatusData, GoalVerdictData } from '@/types/events'

const SESSION = 'sess-evidence'

function makeStatus(over: Partial<GoalStatusData> = {}): GoalStatusData {
  return {
    status: 'met',
    turn: 3,
    condition: 'ship it',
    max_turns: 10,
    verdict: 'met',
    reason: 'all green',
    evidence: [{ type: 'file', ref: 'core/x.go', summary: 'the fix' }],
    verification: 'confirmed',
    verification_reason: 'verifier: tests pass',
    verification_evidence: [{ type: 'command', ref: 'go test ./...', summary: 'all pass' }],
    verification_mode: 'executable',
    ...over,
  }
}

describe('handleGoalStatusEvent — evidence + verification', () => {
  beforeEach(() => {
    useGoalStore.getState().clearAll()
  })

  it('maps verdict evidence and verification outcome onto the active goal', () => {
    handleGoalStatusEvent(SESSION, makeStatus())

    const goal = useGoalStore.getState().activeGoal[SESSION]
    expect(goal).toBeDefined()
    expect(goal!.verdict).toBe('met')
    expect(goal!.reason).toBe('all green')
    expect(goal!.evidence).toEqual([{ type: 'file', ref: 'core/x.go', summary: 'the fix' }])
    expect(goal!.verification).toBe('confirmed')
    expect(goal!.verificationReason).toBe('verifier: tests pass')
    expect(goal!.verificationEvidence).toEqual([
      { type: 'command', ref: 'go test ./...', summary: 'all pass' },
    ])
  })

  it('keeps goalStatus in sync with the snapshot status', () => {
    handleGoalStatusEvent(SESSION, makeStatus({ status: 'exhausted' }))
    expect(useGoalStore.getState().goalStatus[SESSION]).toBe('exhausted')
  })

  it('leaves evidence/verification undefined when the snapshot carries no verdict', () => {
    handleGoalStatusEvent(SESSION, makeStatus({ verdict: undefined, reason: undefined, evidence: undefined, verification: undefined, verification_reason: undefined, verification_evidence: undefined }))

    const goal = useGoalStore.getState().activeGoal[SESSION]
    expect(goal!.verdict).toBeUndefined()
    expect(goal!.evidence).toBeUndefined()
    expect(goal!.verification).toBeUndefined()
    expect(goal!.verificationEvidence).toBeUndefined()
  })

  it('preserves a previously-confirmed verify across status snapshots', () => {
    // Seed an approved goal (mirrors GoalProposalPanel.onApprove seeding).
    useGoalStore.getState().setActiveGoal(SESSION, {
      condition: 'ship it',
      verify: 'run go test',
      status: 'active',
      turn: 0,
    })
    // A later status snapshot does not echo verify back.
    handleGoalStatusEvent(SESSION, makeStatus())

    expect(useGoalStore.getState().activeGoal[SESSION]!.verify).toBe('run go test')
  })
})

describe('handleGoalStatusEvent — chat turn-transition notification', () => {
  beforeEach(() => {
    useGoalStore.getState().clearAll()
    useChatStore.getState().setMessages(SESSION, [])
  })

  it('adds a visible chat message when the verifier rejects (retry transition)', () => {
    handleGoalStatusEvent(SESSION, makeStatus({
      status: 'active',
      turn: 1,
      max_turns: 5,
      verdict: 'not_met',
      reason: 'still two SHOULD-FIX findings',
      verification: 'rejected',
    }))

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const statusMsg = Object.values(messages).find(m => m.type === 'status')
    expect(statusMsg).toBeDefined()
    expect(statusMsg!.content).toContain('not met')
    expect(statusMsg!.content).toContain('verifier rejected')
    expect(statusMsg!.content).toContain('still two SHOULD-FIX findings')
    expect(statusMsg!.content).toContain('turn 1/5')
  })

  it('adds a chat message when the goal is met (terminal)', () => {
    handleGoalStatusEvent(SESSION, makeStatus({ status: 'met', turn: 2, max_turns: 5 }))

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const statusMsg = Object.values(messages).find(m => m.type === 'status')
    expect(statusMsg).toBeDefined()
    expect(statusMsg!.content).toContain('Goal met')
  })

  it('renders ∞ for an unlimited turn budget (max_turns = 0)', () => {
    handleGoalStatusEvent(SESSION, makeStatus({ status: 'met', turn: 1, max_turns: 0 }))

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const statusMsg = Object.values(messages).find(m => m.type === 'status')
    expect(statusMsg).toBeDefined()
    expect(statusMsg!.content).toContain('Goal met')
    expect(statusMsg!.content).toContain('turn 1/∞')
    expect(statusMsg!.content).not.toContain('turn 1/0')
  })

  it('does not add a chat message for a bare active status without a verdict', () => {
    handleGoalStatusEvent(SESSION, makeStatus({
      status: 'active',
      turn: 1,
      verdict: undefined,
      reason: undefined,
      evidence: undefined,
      verification: undefined,
    }))

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const statusMsg = Object.values(messages).find(m => m.type === 'status')
    expect(statusMsg).toBeUndefined()
  })
})

describe('handleGoalVerdictEvent — persistent verdict message', () => {
  beforeEach(() => {
    useChatStore.getState().setMessages(SESSION, [])
  })

  it('adds a goal_verdict chat card carrying the full verdict message', () => {
    const data: GoalVerdictData = {
      kind: 'goal_verdict',
      verdict: 'not_met',
      attempt: 2,
      turn: 2,
      created_at: 1724073600000,
      condition: 'ship it',
      reason: 'the build is red',
      evidence: [{ type: 'command', ref: 'make test', summary: 'fails' }],
      text: 'The independent verifier rejected attempt 2: the build is red. Address these findings before your next `finish`.',
    }
    handleGoalVerdictEvent(SESSION, data)

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const verdictMsg = Object.values(messages).find(m => m.type === 'goal_verdict')
    expect(verdictMsg).toBeDefined()
    // The message id is deterministic per goal run + rejected attempt so the
    // live card and the reloaded history row dedupe.
    expect(verdictMsg!.id).toBe('goal-verdict-1724073600000-2')
    expect(verdictMsg!.content).toContain('rejected attempt 2')
    expect(verdictMsg!.content).toContain('the build is red')
    // The metadata keeps the structured payload for the reload path (the
    // goal-run identity stamp included — buildHistoryId keys on it).
    expect((verdictMsg!.metadata as Record<string, unknown>).kind).toBe('goal_verdict')
    expect((verdictMsg!.metadata as Record<string, unknown>).attempt).toBe(2)
    expect((verdictMsg!.metadata as Record<string, unknown>).created_at).toBe(1724073600000)
  })

  it('re-emitting the same verdict does not stack cards (id stability)', () => {
    const data: GoalVerdictData = {
      kind: 'goal_verdict',
      verdict: 'not_met',
      attempt: 1,
      turn: 1,
      created_at: 1724073600000,
      condition: 'ship it',
      reason: 'nope',
      evidence: [],
      text: 'The independent verifier rejected attempt 1: nope.',
    }
    handleGoalVerdictEvent(SESSION, data)
    handleGoalVerdictEvent(SESSION, data)

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const verdictMsgs = Object.values(messages).filter(m => m.type === 'goal_verdict')
    expect(verdictMsgs).toHaveLength(1)
  })

  it('keeps two goal runs\u2019 same-attempt verdict cards separate (created_at in the id)', () => {
    // Attempt numbers reset per goal run: a second goal in the same session
    // re-emits attempt 1. Without the goal-run stamp in the deterministic id
    // the upsert would OVERWRITE the first run's card — the stamp keeps both.
    const runA: GoalVerdictData = {
      kind: 'goal_verdict',
      verdict: 'not_met',
      attempt: 1,
      turn: 1,
      created_at: 1724073600000,
      condition: 'ship it',
      reason: 'first goal rejected',
      text: 'The independent verifier rejected attempt 1: first goal rejected.',
    }
    const runB: GoalVerdictData = {
      kind: 'goal_verdict',
      verdict: 'not_met',
      attempt: 1,
      turn: 1,
      created_at: 1724073700000,
      condition: 'polish it',
      reason: 'second goal rejected',
      text: 'The independent verifier rejected attempt 1: second goal rejected.',
    }
    handleGoalVerdictEvent(SESSION, runA)
    handleGoalVerdictEvent(SESSION, runB)

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const verdictMsgs = Object.values(messages).filter(m => m.type === 'goal_verdict')
    expect(verdictMsgs).toHaveLength(2)
    expect(verdictMsgs.map(m => m.id).sort()).toEqual([
      'goal-verdict-1724073600000-1',
      'goal-verdict-1724073700000-1',
    ])
    expect(verdictMsgs.some(m => m.content.includes('first goal rejected'))).toBe(true)
    expect(verdictMsgs.some(m => m.content.includes('second goal rejected'))).toBe(true)
  })

  it('falls back to the attempt-only legacy id when the payload predates the stamp', () => {
    const data: GoalVerdictData = {
      kind: 'goal_verdict',
      verdict: 'not_met',
      attempt: 4,
      turn: 4,
      condition: 'ship it',
      reason: 'nope',
      text: 'The independent verifier rejected attempt 4: nope.',
    }
    handleGoalVerdictEvent(SESSION, data)

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const verdictMsg = Object.values(messages).find(m => m.type === 'goal_verdict')
    expect(verdictMsg!.id).toBe('goal-verdict-4')
  })

  it('adds a blocked verdict card and reports a blocked (not retrying) activity', () => {
    const data: GoalVerdictData = {
      kind: 'goal_verdict',
      verdict: 'blocked',
      attempt: 3,
      turn: 3,
      created_at: 1724073600000,
      condition: 'deploy to prod',
      reason: 'the target cluster is outside the workspace\u2019s control',
      evidence: [{ type: 'qualitative', ref: 'deploy step', summary: 'no credentials exist' }],
      text: 'The independent verifier assessed the goal as BLOCKED: the target cluster is outside the workspace\u2019s control.',
    }
    handleGoalVerdictEvent(SESSION, data)

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const verdictMsg = Object.values(messages).find(m => m.type === 'goal_verdict')
    expect(verdictMsg).toBeDefined()
    expect(verdictMsg!.id).toBe('goal-verdict-1724073600000-3')
    expect(verdictMsg!.content).toContain('BLOCKED')
    expect((verdictMsg!.metadata as Record<string, unknown>).verdict).toBe('blocked')
    // A blocked verdict halts the loop — the activity line must not claim a
    // retry is underway.
    expect(useChatStore.getState().activityStatus[SESSION]).toContain('blocked')
    expect(useChatStore.getState().activityStatus[SESSION]).not.toContain('retrying')
  })
})
