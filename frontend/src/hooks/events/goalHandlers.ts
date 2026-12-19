// Shared goal event handlers — used by both the active-session event hook
// (useGoalEvents) and the background-session watcher
// (useBackgroundSessionWatcher) so goal state reaches the goal store
// regardless of which session the user is currently viewing. Mirrors the
// hitlHandlers.ts pattern: a background session that blocks on a goal
// proposal must not lose its event (the agent goroutine would then hang
// forever with no UI to respond).

import { useGoalStore } from '@/stores/goalStore'
import { useChatStore } from '@/stores/chatStore'
import { assertTaskActiveFromPrompt } from './hitlHandlers'
import type { GoalProgress } from '@/stores/goalStore'
import type { GoalProposalData, GoalStatusData, GoalProgressData, GoalVerdictData, GoalSuggestionData, GoalPhaseData } from '@/types/events'
import { buildGoalTransitionNotice, goalStatusToActiveGoal, goalPhaseMarkerId } from '@/lib/goalTransition'

/** Record a pending goal proposal for a session (active or background).
 *
 *  Writes BOTH the goal store entry (for the goal progress panel / active-goal
 *  display) AND a chat message of type `goal_proposal` (so the editable
 *  approval panel renders inline in the chat stream, mirroring plan_review).
 *  The message id is deterministic (`goal-proposal-${request_id}`) so the live
 *  card and the session-switch reconciliation share an id. */
export function handleGoalProposalEvent(sessionId: string, data: GoalProposalData): void {
  useGoalStore.getState().setPendingProposal(sessionId, data)
  useChatStore.getState().addMessage(sessionId, {
    id: `goal-proposal-${data.request_id}`,
    sessionId,
    type: 'goal_proposal',
    content: data.condition,
    metadata: {
      request_id: data.request_id,
      condition: data.condition,
      verify: data.verify,
      // Surface the derivation-chosen verification mode so the approval panel
      // can show/edit it and round-trip a user edit back via confirmGoal.
      verification_mode: data.verification_mode ?? '',
      resolved: false,
    } as Record<string, unknown>,
    timestamp: Date.now(),
  })
  assertTaskActiveFromPrompt(sessionId)
  useChatStore.getState().setActivityStatus(sessionId, 'Goal proposed — awaiting your approval...')
}

/** Apply a goal_status snapshot to a session's goal store entry. */
export function handleGoalStatusEvent(sessionId: string, data: GoalStatusData): void {
  const store = useGoalStore.getState()
  const prev = store.activeGoal[sessionId]
  // goalStatusToActiveGoal preserves a previously-confirmed verify clause and
  // verification mode across snapshots (the status event does not always echo
  // them back).
  store.setActiveGoal(sessionId, goalStatusToActiveGoal(data, prev))

  // Surface a visible turn-transition notification in the chat stream. Without
  // this, the user sees no signal that the verifier finished or that the goal
  // loop advanced to a new turn — the previous service-piggybacked emission was
  // lost in transit and nothing rendered regardless. Rendered as a `status`
  // message → ServiceMessage (the same compact one-liner used for routing
  // notices). A terminal `met` renders NO notice: its confirmation is the
  // pinned `goal_verdict` (met) card (buildGoalTransitionNotice returns null).
  const notice = buildGoalTransitionNotice(data)
  if (notice) {
    // id is deterministic per (run, turn, status): run identity (created_at)
    // disambiguates consecutive goal runs whose turn counts both reset to 1,
    // so a re-emission of the same snapshot is idempotent without colliding
    // across runs.
    useChatStore.getState().addMessage(sessionId, {
      id: `goal-status-${data.created_at ?? 'legacy'}-${data.turn}-${data.status}`,
      sessionId,
      type: 'status',
      content: notice,
      timestamp: Date.now(),
    })
    useChatStore.getState().setActivityStatus(sessionId, notice)
  }
}

/** Apply mid-loop goal progress telemetry to a session's goal store entry. */
export function handleGoalProgressEvent(sessionId: string, data: GoalProgressData): void {
  const progress: GoalProgress = {
    turn: data.turn,
    maxTurns: data.max_turns,
    condition: data.condition,
  }
  useGoalStore.getState().setGoalProgress(sessionId, progress)
}

/** Render the verifier's persistent verdict message in the chat stream.
 *
 *  The verdict message is chat CONTENT (the full reason + evidence
 *  references), not store state — the same text the goal loop injects into
 *  the next iteration's conversation context and the persister stores as a
 *  goal_verdict row. The message id is deterministic
 *  (`goal-verdict-{created_at}-{attempt}`, keyed by the goal run's identity
 *  stamp AND the adjudicated attempt — attempt numbers reset per goal run, so
 *  the stamp keeps a second goal run's verdict card from colliding with (and
 *  overwriting) the first run's same-attempt card; the attempt-only legacy
 *  form covers payloads that predate the stamp) so the live card and the
 *  reloaded history row share an id (see buildHistoryId's goal_verdict
 *  case). */
export function handleGoalVerdictEvent(sessionId: string, data: GoalVerdictData): void {
  const attemptId = data.created_at !== undefined
    ? `goal-verdict-${data.created_at}-${data.attempt}`
    : `goal-verdict-${data.attempt}`
  useChatStore.getState().addMessage(sessionId, {
    id: attemptId,
    sessionId,
    type: 'goal_verdict',
    content: data.text,
    metadata: {
      kind: data.kind,
      verdict: data.verdict,
      attempt: data.attempt,
      turn: data.turn,
      created_at: data.created_at,
      condition: data.condition,
      reason: data.reason,
      evidence: data.evidence ?? [],
      text: data.text,
    } as Record<string, unknown>,
    timestamp: Date.now(),
  })
  // A blocked verdict HALTS the loop (resumable-blocked) — "retrying" would
  // misreport it; the paired goal_status snapshot lands the follow-up notice.
  // A `met` verdict ENDS the loop: the confirmation is the card itself (no
  // status notice follows it), so the activity line names the outcome.
  useChatStore.getState().setActivityStatus(
    sessionId,
    data.verdict === 'blocked'
      ? 'Verifier blocked the goal — unachievable as formulated'
      : data.verdict === 'met'
        ? 'Verifier confirmed the goal — met'
        : 'Verifier rejected the attempt — retrying…',
  )
}

/** Render a goal-loop phase-entry marker in the chat stream (ADR-161 D6).
 *
 *  The marker is a persistent timeline row (the persister stores it with role
 *  `goal_phase`), not store state: `derivation_started` → `turn_started` →
 *  `claim_submitted` → `verification_started` → the verdict card, plus the
 *  pause/resume entries, read the same collapsed or expanded because
 *  `splitTurnWork` pins every goal_phase item outside the collapsible work
 *  blocks. The message id is the backend's documented deterministic marker id
 *  (`goal-phase-{created_at}-{phase}-{turn}[-{attempt}]`, shared with the
 *  reloaded row through buildHistoryId) so a live marker merges with its
 *  persisted twin on reload and a re-emission never stacks a duplicate. The
 *  content stays empty on both paths — the label is derived from the
 *  structured fields (goalPhaseLabel), never from the row content (which the
 *  persister fills with the payload JSON). */
export function handleGoalPhaseEvent(sessionId: string, data: GoalPhaseData): void {
  useChatStore.getState().addMessage(sessionId, {
    id: goalPhaseMarkerId(data),
    sessionId,
    type: 'goal_phase',
    content: '',
    metadata: { ...data } as Record<string, unknown>,
    timestamp: Date.now(),
  })
}

/** Record a pending goal-mode suggestion for a session (active or background).
 *
 *  Writes BOTH the goal store entry (usePendingGoalSuggestion) AND a chat
 *  message of type `goal_suggestion` (so the offer card renders inline in the
 *  chat stream, mirroring goal_proposal). The message id is deterministic
 *  (`goal-suggestion-${request_id}`) so the live card and the reloaded history
 *  row share an id (see buildHistoryId's goal_suggestion case). */
export function handleGoalSuggestionEvent(sessionId: string, data: GoalSuggestionData): void {
  useGoalStore.getState().setPendingSuggestion(sessionId, data)
  useChatStore.getState().addMessage(sessionId, {
    id: `goal-suggestion-${data.request_id}`,
    sessionId,
    type: 'goal_suggestion',
    content: data.reason,
    metadata: {
      request_id: data.request_id,
      reason: data.reason,
      resolved: false,
    } as Record<string, unknown>,
    timestamp: Date.now(),
  })
  // The gate blocks the task BEFORE any execution starts — no step_start ever
  // follows while it waits, so this arrival is the ONLY live-proof site that
  // can heal a stale taskActive flip for a session parked at the gate.
  assertTaskActiveFromPrompt(sessionId)
  useChatStore.getState().setActivityStatus(sessionId, 'Goal mode suggested — awaiting your answer...')
}
