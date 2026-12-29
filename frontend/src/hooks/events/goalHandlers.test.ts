// @vitest-environment jsdom
import { describe, it, expect, beforeEach } from 'vitest'
import { useGoalStore } from '@/stores/goalStore'
import { useChatStore } from '@/stores/chatStore'
import { handleGoalStatusEvent, handleGoalVerdictEvent, handleGoalPhaseEvent } from './goalHandlers'
import type { GoalStatusData, GoalVerdictData, GoalPhaseData } from '@/types/events'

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

  it('adds NO status notice when the goal is met — the pinned verdict card is the surface (ADR-161 D5)', () => {
    // The former "Goal met (turn N/M)" service notice is gone: a confirmed
    // claim renders as the `goal_verdict` (met) card, which stays pinned
    // outside the collapsible work block. A second one-line notice here would
    // only duplicate the card.
    handleGoalStatusEvent(SESSION, makeStatus({ status: 'met', turn: 2, max_turns: 5 }))

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const statusMsg = Object.values(messages).find(m => m.type === 'status')
    expect(statusMsg).toBeUndefined()
  })

  it('renders ∞ for an unlimited turn budget (max_turns = 0)', () => {
    handleGoalStatusEvent(SESSION, makeStatus({ status: 'exhausted', turn: 7, max_turns: 0 }))

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const statusMsg = Object.values(messages).find(m => m.type === 'status')
    expect(statusMsg).toBeDefined()
    expect(statusMsg!.content).toContain('turn 7/∞')
    expect(statusMsg!.content).not.toContain('turn 7/0')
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

  it('adds a met verdict card (the same id family) and reports the outcome, not a retry', () => {
    // A confirmed claim is a `goal_verdict` too (ADR-161 D5): the card is the
    // confirmation's only reader-facing surface — the loop ends on met, so
    // the text is never injected into a next iteration's context.
    const data: GoalVerdictData = {
      kind: 'goal_verdict',
      verdict: 'met',
      attempt: 1,
      turn: 2,
      created_at: 1724073600000,
      condition: 'ship it',
      reason: 'tests pass and the build is green',
      evidence: [{ type: 'command', ref: 'go test ./...', summary: 'all pass' }],
      text: 'The independent verifier confirmed attempt 1: tests pass and the build is green.',
    }
    handleGoalVerdictEvent(SESSION, data)

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const verdictMsg = Object.values(messages).find(m => m.type === 'goal_verdict')
    expect(verdictMsg).toBeDefined()
    expect(verdictMsg!.id).toBe('goal-verdict-1724073600000-1')
    expect(verdictMsg!.content).toContain('confirmed attempt 1')
    expect((verdictMsg!.metadata as Record<string, unknown>).verdict).toBe('met')
    expect(useChatStore.getState().activityStatus[SESSION]).toContain('met')
    expect(useChatStore.getState().activityStatus[SESSION]).not.toContain('retrying')
    // The met status snapshot that follows adds no duplicate status notice.
    handleGoalStatusEvent(SESSION, makeStatus({ status: 'met', turn: 2 }))
    expect(Object.values(useChatStore.getState().messages[SESSION] ?? {}).find(m => m.type === 'status')).toBeUndefined()
  })
})

describe('handleGoalPhaseEvent — goal-loop phase markers (ADR-161 D6)', () => {
  beforeEach(() => {
    useChatStore.getState().setMessages(SESSION, [])
  })

  const marker = (over: Partial<GoalPhaseData> = {}): GoalPhaseData => ({
    kind: 'goal_phase',
    phase: 'verification_started',
    turn: 1,
    created_at: 1724073600000,
    condition: 'ship it',
    attempt: 1,
    mode: 'executable',
    pass_mode: 'executable',
    resumed: false,
    ...over,
  })

  it('adds a goal_phase chat row with the backend-documented deterministic id', () => {
    handleGoalPhaseEvent(SESSION, marker())

    const messages = useChatStore.getState().messages[SESSION] ?? {}
    const row = Object.values(messages).find(m => m.type === 'goal_phase')
    expect(row).toBeDefined()
    // goal-phase-{created_at}-{phase}-{turn}[-{attempt}] — the same id the
    // reloaded persisted row gets from buildHistoryId, so a live marker
    // merges with its twin on reload.
    expect(row!.id).toBe('goal-phase-1724073600000-verification_started-1-1')
    expect(row!.content).toBe('')
    const meta = row!.metadata as Record<string, unknown>
    expect(meta.kind).toBe('goal_phase')
    expect(meta.phase).toBe('verification_started')
    expect(meta.turn).toBe(1)
    expect(meta.attempt).toBe(1)
    expect(meta.resumed).toBe(false)
    expect(meta.created_at).toBe(1724073600000)
  })

  it('keeps the phase-specific fields out of the identity keys (attempt is appended only when positive)', () => {
    handleGoalPhaseEvent(SESSION, marker())
    handleGoalPhaseEvent(SESSION, marker({ phase: 'derivation_started', turn: 0, attempt: undefined, condition: '' }))
    handleGoalPhaseEvent(SESSION, marker({ phase: 'turn_started', turn: 1, attempt: undefined, remediation: true }))
    handleGoalPhaseEvent(SESSION, marker({ phase: 'claim_submitted', turn: 1, attempt: 1 }))
    handleGoalPhaseEvent(SESSION, marker({ phase: 'verification_started', turn: 1, attempt: 2, resumed: true }))
    handleGoalPhaseEvent(SESSION, marker({ phase: 'goal_paused', turn: 1, attempt: undefined }))
    handleGoalPhaseEvent(SESSION, marker({ phase: 'goal_resumed', turn: 1, attempt: undefined }))

    const ids = Object.values(useChatStore.getState().messages[SESSION] ?? {})
      .filter(m => m.type === 'goal_phase').map(m => m.id).sort()
    expect(ids).toEqual([
      'goal-phase-1724073600000-claim_submitted-1-1',
      'goal-phase-1724073600000-derivation_started-0',
      'goal-phase-1724073600000-goal_paused-1',
      'goal-phase-1724073600000-goal_resumed-1',
      'goal-phase-1724073600000-turn_started-1',
      // A retried pass at the same turn is a distinct entry (attempt in the id).
      'goal-phase-1724073600000-verification_started-1-1',
      'goal-phase-1724073600000-verification_started-1-2',
    ])
  })

  it('re-emitting the same marker does not stack rows (id stability)', () => {
    handleGoalPhaseEvent(SESSION, marker())
    handleGoalPhaseEvent(SESSION, marker())

    const rows = Object.values(useChatStore.getState().messages[SESSION] ?? {}).filter(m => m.type === 'goal_phase')
    expect(rows).toHaveLength(1)
  })

  it('a second goal run at the same turn never collides with the first run (created_at in the id)', () => {
    handleGoalPhaseEvent(SESSION, marker({ phase: 'turn_started', turn: 1, attempt: undefined }))
    handleGoalPhaseEvent(SESSION, marker({ phase: 'turn_started', turn: 1, attempt: undefined, created_at: 1724073700000 }))

    const ids = Object.values(useChatStore.getState().messages[SESSION] ?? {})
      .filter(m => m.type === 'goal_phase').map(m => m.id).sort()
    expect(ids).toEqual([
      'goal-phase-1724073600000-turn_started-1',
      'goal-phase-1724073700000-turn_started-1',
    ])
  })

  it('two pause/resume cycles at the same turn stay distinct rows in stream order (the cycle ordinal rides in the id)', () => {
    // ADR-160's headline flow — pause inside verification → resume → pause
    // again → resume → verdict — pauses and resumes twice at the SAME turn.
    // The backend carries the pause / resume cycle ordinal as `attempt`
    // (ADR-161 D6); without it the second pair had identical ids and the
    // id-upsert collapsed them into the first rows, so the second cycle
    // vanished from the timeline and two consecutive "resumed" verifications
    // appeared with nothing between them.
    const flow: Array<Partial<GoalPhaseData>> = [
      { phase: 'verification_started', turn: 1, attempt: 1, resumed: false },
      { phase: 'goal_paused', turn: 1, attempt: 1 },
      { phase: 'goal_resumed', turn: 1, attempt: 1 },
      { phase: 'verification_started', turn: 1, attempt: 2, resumed: true },
      { phase: 'goal_paused', turn: 1, attempt: 2 },
      { phase: 'goal_resumed', turn: 1, attempt: 2 },
      { phase: 'verification_started', turn: 1, attempt: 3, resumed: true },
    ]
    for (const over of flow) handleGoalPhaseEvent(SESSION, marker(over))

    const rows = Object.values(useChatStore.getState().messages[SESSION] ?? {})
      .filter(m => m.type === 'goal_phase')
    expect(rows.map(m => m.id)).toEqual([
      'goal-phase-1724073600000-verification_started-1-1',
      'goal-phase-1724073600000-goal_paused-1-1',
      'goal-phase-1724073600000-goal_resumed-1-1',
      'goal-phase-1724073600000-verification_started-1-2',
      'goal-phase-1724073600000-goal_paused-1-2',
      'goal-phase-1724073600000-goal_resumed-1-2',
      'goal-phase-1724073600000-verification_started-1-3',
    ])
    // The persisted twin of a live marker (the same cycle, reloaded) still
    // merges — the ordinal separates cycles, never a row from its own twin.
    handleGoalPhaseEvent(SESSION, marker({ phase: 'goal_paused', turn: 1, attempt: 2 }))
    expect(Object.values(useChatStore.getState().messages[SESSION] ?? {}).filter(m => m.type === 'goal_phase')).toHaveLength(7)
  })
})
