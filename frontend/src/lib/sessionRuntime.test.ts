import { describe, it, expect, beforeEach, onTestFinished, vi } from 'vitest'
import { reconcileRuntimeStatus, reconcilePendingActions, refreshCompactionAvailability, stalePromptMatchField, applyRuntimeTaskFlags, sweepAbandonedHitlPrompts } from './sessionRuntime'
import { handleSessionPausedEvent, handleSessionResumedEvent } from '@/hooks/events/sessionLifecycleHandlers'
import { useChatStore } from '@/stores/chatStore'
import { selectSessionMessages } from '@/stores/chatStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useGoalStore } from '@/stores/goalStore'
import type { ChatMessageUI } from '@/types/messages'
import { getSessionRuntimeStatus, resolveStalePrompt } from '@/api/chat'
import type { PendingActionsResponse } from '@/api/chat'

// refreshCompactionAvailability calls the runtime-status RPC — stub it (the
// module also re-exports window-touching wails wrappers, so a factory mock
// keeps the node-env test free of the real module). resolveStalePrompt is the
// abandonment sweep's persist write — stubbed and asserted per test.
vi.mock('@/api/chat', () => ({
  getSessionRuntimeStatus: vi.fn(),
  resolveStalePrompt: vi.fn(async () => undefined),
}))

const SESSION = 'sess-1'

function fixedRuntimeClock(): void {
  const clock = vi.spyOn(Date, 'now').mockReturnValue(1_000_000)
  onTestFinished(() => clock.mockRestore())
}

function resetStore(): void {
  useChatStore.setState({
    messages: {},
    messageOrder: {},
    taskActive: {},
    unfinishedTaskStatus: {},
    streamingText: {},
    activityStatus: {},
    paused: {},
    pausing: {},
    compacting: {},
    compactionAvailability: {},
    runtimeEventAt: {},
    taskFlagsEventAt: {},
  })
  // reconcileRuntimeStatus re-seeds the live unfinished-task overlay; reset the
  // session list so tests start from a clean (null) snapshot state.
  useSessionStore.setState({ sessions: null, activeSessionId: null })
}

function addMsg(overrides: Partial<ChatMessageUI> & { id: string; type: ChatMessageUI['type'] }): void {
  useChatStore.getState().addMessage(SESSION, {
    sessionId: SESSION,
    content: '',
    timestamp: Date.now(),
    ...overrides,
  })
}

function sessionMessages(): ChatMessageUI[] {
  const s = useChatStore.getState()
  return (s.messageOrder[SESSION] ?? []).map(id => s.messages[SESSION]![id]!) 
}

describe('applyRuntimeTaskFlags', () => {
  beforeEach(resetStore)

  it('marks a cooperatively paused task (paused, not active, pausing cleared)', () => {
    useChatStore.setState({ pausing: { [SESSION]: true }, taskActive: { [SESSION]: true } })

    applyRuntimeTaskFlags(SESSION, { active: false, has_unfinished_task: true, paused: true })

    expect(useChatStore.getState().paused[SESSION]).toBe(true)
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
    expect(useChatStore.getState().pausing[SESSION]).toBeUndefined()
  })

  it('clears paused and restores taskActive for a running task, keeping an in-flight pause', () => {
    useChatStore.setState({ paused: { [SESSION]: true }, pausing: { [SESSION]: true } })

    applyRuntimeTaskFlags(SESSION, { active: true, has_unfinished_task: true, paused: true })

    // `active` wins over a stale paused flag; the in-memory pause window
    // (pausing) survives because the backend status cannot see it.
    expect(useChatStore.getState().paused[SESSION]).toBeUndefined()
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
    expect(useChatStore.getState().pausing[SESSION]).toBe(true)
  })

  it('clears paused/pausing for an idle (no unfinished task) session', () => {
    useChatStore.setState({ paused: { [SESSION]: true }, pausing: { [SESSION]: true } })

    applyRuntimeTaskFlags(SESSION, { active: false, has_unfinished_task: false, paused: false })

    expect(useChatStore.getState().paused[SESSION]).toBeUndefined()
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
    expect(useChatStore.getState().pausing[SESSION]).toBeUndefined()
  })

  it('never leaves a paused/pausing affordance while compacting', () => {
    useChatStore.setState({ paused: { [SESSION]: true }, pausing: { [SESSION]: true } })

    applyRuntimeTaskFlags(SESSION, { active: true, has_unfinished_task: true, paused: true, compacting: true })

    expect(useChatStore.getState().paused[SESSION]).toBeUndefined()
    expect(useChatStore.getState().pausing[SESSION]).toBeUndefined()
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
  })

  it('restores paused even when the switch-time fast restore wins the race and suppresses the reconcile', () => {
    // The reported bug: useTaskFlagRestore applies its snapshot FIRST (stamping
    // taskFlagsEventAt) while ChatArea's reconcile read an EARLIER snapshot, so
    // the reconcile's stale-snapshot guard skips its own flag restore. Because
    // the fast restore now applies the SAME snapshot via applyRuntimeTaskFlags,
    // the paused flag is correct regardless of which reader lands first.
    const olderReadAt = Date.now() - 5000
    const status = { active: false, has_unfinished_task: true, paused: true }

    applyRuntimeTaskFlags(SESSION, status)
    reconcileRuntimeStatus(SESSION, status, olderReadAt)

    expect(useChatStore.getState().paused[SESSION]).toBe(true)
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
  })
})

describe('reconcileRuntimeStatus', () => {
  beforeEach(resetStore)

  it('mirrors the compaction_availability prediction into the per-session store', () => {
    // The backend predicts which strategies would actually shrink the dialogue;
    // the compact menu must reflect it after the reconcile (session switch).
    const avail = [
      { strategy: 'sliding_window', available: true, reclaim_tokens: 120, exact: true },
      { strategy: 'summarization', available: false, reclaim_tokens: 0, exact: false },
      { strategy: 'hierarchical', available: false, reclaim_tokens: 0, exact: false },
    ]
    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false, compaction_availability: avail })
    expect(useChatStore.getState().compactionAvailability[SESSION]).toEqual(avail)
  })

  it('replaces the availability list when the backend reports a new prediction', () => {
    const before = [
      { strategy: 'sliding_window', available: false, reclaim_tokens: 0, exact: true },
    ]
    const after = [
      { strategy: 'sliding_window', available: true, reclaim_tokens: 800, exact: true },
    ]
    useChatStore.setState({ compactionAvailability: { [SESSION]: before } })
    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false, compaction_availability: after })
    expect(useChatStore.getState().compactionAvailability[SESSION]).toEqual(after)
  })

  it('leaves the availability untouched when the field is absent (fail-open)', () => {
    // Older backend without the field must not clobber an existing menu.
    const existing = [
      { strategy: 'sliding_window', available: true, reclaim_tokens: 10, exact: true },
    ]
    useChatStore.setState({ compactionAvailability: { [SESSION]: existing } })
    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })
    expect(useChatStore.getState().compactionAvailability[SESSION]).toEqual(existing)
  })

  it('replaces a frozen activity label with the backend-tracked phase for an active session', () => {    // Reproduces the "Routing request..." stuck bug: the label froze when the
    // user switched away mid-routing, while the session advanced far past it.
    useChatStore.setState({
      activityStatus: { [SESSION]: 'Routing request...' },
      taskActive: { [SESSION]: false },
    })

    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: true, paused: false, activity: 'Thinking...' })

    expect(useChatStore.getState().activityStatus[SESSION]).toBe('Thinking...')
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
  })

  it('falls back to the generic label for an active session without tracked activity', () => {
    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: false, paused: false })

    expect(useChatStore.getState().activityStatus[SESSION]).toBe('Processing...')
  })

  it('clears frozen streaming text when the backend reports no open stream', () => {
    useChatStore.setState({ streamingText: { [SESSION]: 'partial answer that end' } })

    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: false, paused: false, streaming: false })

    expect(useChatStore.getState().streamingText[SESSION]).toBeUndefined()
  })

  it('preserves streaming text while the backend reports an open stream', () => {
    useChatStore.setState({ streamingText: { [SESSION]: 'partial answ' } })

    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: false, paused: false, streaming: true })

    expect(useChatStore.getState().streamingText[SESSION]).toBe('partial answ')
  })

  it('clears activity and streaming for a session with no running task', () => {
    useChatStore.setState({
      activityStatus: { [SESSION]: 'Thinking...' },
      streamingText: { [SESSION]: 'stale partial' },
    })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })

    expect(useChatStore.getState().activityStatus[SESSION]).toBeUndefined()
    expect(useChatStore.getState().streamingText[SESSION]).toBeUndefined()
  })

  it('shows the paused label and clears streaming for a cooperatively paused task', () => {
    useChatStore.setState({ streamingText: { [SESSION]: 'frozen mid-stream' } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: true })

    expect(useChatStore.getState().paused[SESSION]).toBe(true)
    expect(useChatStore.getState().activityStatus[SESSION]).toBe('Paused')
    expect(useChatStore.getState().streamingText[SESSION]).toBeUndefined()
  })

  it('restores the running flag for an active session and leaves prompts untouched', () => {
    addMsg({ id: 'sl-1', type: 'step_limit', metadata: { request_id: 'r1' } })

    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: true, paused: false })

    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
    expect(sessionMessages()[0]!.metadata?.resolved).toBeUndefined()
  })

  it('restores the paused flag for a paused task without injecting a resume banner', () => {
    // A cooperatively paused task is a clean checkpoint: set paused, clear
    // taskActive, and do NOT inject the task_failed_resumable banner (it is
    // resumable via the Resume button / nudge, not a "did not finish" banner).
    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: true })

    expect(useChatStore.getState().paused[SESSION]).toBe(true)
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
    expect(sessionMessages().some(m => m.type === 'task_failed_resumable')).toBe(false)
  })

  it('clears a stale pause-in-flight flag when the task is paused (pause landed in the background)', () => {
    // The user clicked Pause and switched sessions before the step boundary;
    // the pause landed with no listener, so on switch-back the in-flight
    // spinner flag is stale while the backend reports paused.
    useChatStore.setState({ pausing: { [SESSION]: true }, taskActive: { [SESSION]: true } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: true })

    expect(useChatStore.getState().paused[SESSION]).toBe(true)
    expect(useChatStore.getState().pausing[SESSION]).toBeUndefined()
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
  })

  it('renders the active UI (never paused) when the snapshot carries a stale paused flag', () => {
    // Race: the snapshot was read before a resume that landed in the
    // background, and session_resumed arrived before the snapshot was
    // applied — the reconcile sees active=true with a leftover paused=true.
    // `active` wins: the paused branch is skipped, the ghost paused flag is
    // cleared, and the live task shows no white dot / "Paused" label / Resume
    // button.
    useChatStore.setState({ paused: { [SESSION]: true }, taskActive: { [SESSION]: false } })

    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: true, paused: true })

    expect(useChatStore.getState().paused[SESSION]).toBeUndefined()
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
    expect(useChatStore.getState().activityStatus[SESSION]).not.toBe('Paused')
  })

  it('preserves a pause-in-flight flag for a still-running task (pause not yet landed)', () => {
    useChatStore.setState({ pausing: { [SESSION]: true } })

    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: true, paused: false })

    expect(useChatStore.getState().pausing[SESSION]).toBe(true)
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
    expect(useChatStore.getState().paused[SESSION]).toBeUndefined()
  })

  it('resolves stale HITL prompts for a paused task without injecting a resume banner', () => {
    // A paused task with a lingering step_limit prompt: the executor waiting
    // for the response no longer exists, so the prompt must be resolved as
    // stale — consistent with the unfinished-task path. No banner is injected.
    addMsg({ id: 'sl-1', type: 'step_limit', metadata: { request_id: 'r1' } })

    const stale = reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: true })

    expect(useChatStore.getState().paused[SESSION]).toBe(true)
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
    const stepLimit = sessionMessages().find(m => m.type === 'step_limit')
    expect(stepLimit?.metadata?.resolved).toBe(true)
    expect(stepLimit?.metadata?.stale).toBe(true)
    expect(sessionMessages().some(m => m.type === 'task_failed_resumable')).toBe(false)
    expect(stale).toHaveLength(1)
    expect(stale[0]!.type).toBe('step_limit')
  })

  it('injects a resume banner when an unfinished task exists and none is pending', () => {
    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: false })

    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
    const msgs = sessionMessages()
    expect(msgs).toHaveLength(1)
    expect(msgs[0]!.type).toBe('task_failed_resumable')
    expect(msgs[0]!.metadata?.resolved).toBe(false)
  })

  it('does not duplicate an existing unresolved resume banner', () => {
    addMsg({ id: 'resume-1', type: 'task_failed_resumable', metadata: { resolved: false } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: false })

    expect(sessionMessages().filter(m => m.type === 'task_failed_resumable')).toHaveLength(1)
  })

  it('resolves stale step_limit prompts when the task is resumable but not running', () => {
    addMsg({ id: 'sl-1', type: 'step_limit', metadata: { request_id: 'r1' } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: false })

    const stepLimit = sessionMessages().find(m => m.type === 'step_limit')
    expect(stepLimit?.metadata?.resolved).toBe(true)
    expect(stepLimit?.metadata?.stale).toBe(true)
  })

  it('resolves stale resumable and step_limit prompts when nothing is unfinished', () => {
    addMsg({ id: 'resume-1', type: 'task_failed_resumable', metadata: { resolved: false } })
    addMsg({ id: 'sl-1', type: 'step_limit', metadata: { request_id: 'r1' } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })

    for (const msg of sessionMessages()) {
      expect(msg.metadata?.resolved).toBe(true)
    }
    expect(sessionMessages()).toHaveLength(2) // no banner injected
  })

  // --- stale plan_review / tool_confirm / ask_user after reload ---
  // These interactive prompts store `resolved: true` only in the in-memory
  // Zustand store — the flag is never persisted to the backend. After an app
  // reload the history comes back without `resolved`, so reconcileRuntimeStatus
  // must dismiss them as stale when the session is no longer active.

  it('resolves stale plan_review when the session completed successfully', () => {
    addMsg({ id: 'pr-1', type: 'plan_review', metadata: { request_id: 'r1', resolved: false } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })

    const planReview = sessionMessages().find(m => m.type === 'plan_review')
    expect(planReview?.metadata?.resolved).toBe(true)
    expect(planReview?.metadata?.stale).toBe(true)
  })

  it('resolves stale plan_review when the task is resumable but not running', () => {
    addMsg({ id: 'pr-1', type: 'plan_review', metadata: { request_id: 'r1', resolved: false } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: false })

    const planReview = sessionMessages().find(m => m.type === 'plan_review')
    expect(planReview?.metadata?.resolved).toBe(true)
    expect(planReview?.metadata?.stale).toBe(true)
  })

  it('resolves stale tool_confirm and ask_user when nothing is unfinished', () => {
    addMsg({ id: 'tc-1', type: 'tool_confirm', metadata: { confirm_id: 'c1' } })
    addMsg({ id: 'au-1', type: 'ask_user', metadata: { request_id: 'r1', questions: [] } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })

    const toolConfirm = sessionMessages().find(m => m.type === 'tool_confirm')
    expect(toolConfirm?.metadata?.resolved).toBe(true)
    expect(toolConfirm?.metadata?.stale).toBe(true)

    const askUser = sessionMessages().find(m => m.type === 'ask_user')
    expect(askUser?.metadata?.resolved).toBe(true)
    expect(askUser?.metadata?.stale).toBe(true)
  })

  it('resolves a stale goal_suggestion offer when nothing is unfinished', () => {
    // An offer card persisted before an app restart: the orchestrator
    // goroutine that awaited the answer is gone, so the card can never be
    // answered and must resolve as stale (goal_suggestion is in
    // HITL_PROMPT_TYPES, like every other HITL prompt).
    addMsg({ id: 'gs-1', type: 'goal_suggestion', metadata: { request_id: 'r7', reason: 'why', resolved: false } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })

    const suggestion = sessionMessages().find(m => m.type === 'goal_suggestion')
    expect(suggestion?.metadata?.resolved).toBe(true)
    expect(suggestion?.metadata?.stale).toBe(true)
  })

  it('leaves plan_review untouched when the session is still active', () => {
    addMsg({ id: 'pr-1', type: 'plan_review', metadata: { request_id: 'r1', resolved: false } })

    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: false, paused: false })

    const planReview = sessionMessages().find(m => m.type === 'plan_review')
    expect(planReview?.metadata?.resolved).toBe(false)
  })

  it('does not re-resolve already-resolved plan_review', () => {
    addMsg({ id: 'pr-1', type: 'plan_review', metadata: { request_id: 'r1', resolved: true, decision: 'approve' } })

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })

    const planReview = sessionMessages().find(m => m.type === 'plan_review')
    expect(planReview?.metadata?.resolved).toBe(true)
    expect(planReview?.metadata?.decision).toBe('approve')
    expect(planReview?.metadata?.stale).toBeUndefined() // not touched
  })

  it('returns the resolved stale messages so the caller can persist them', () => {
    addMsg({ id: 'pr-1', type: 'plan_review', metadata: { request_id: 'r1' } })
    addMsg({ id: 'resume-1', type: 'task_failed_resumable', metadata: { resolved: false, task_id: 't-9' } })

    const stale = reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })

    // Both resolved messages are returned, with their identifying metadata
    // intact, so the caller can map type → match field and persist.
    expect(stale).toHaveLength(2)
    expect(stale.map(m => m.type).sort()).toEqual(['plan_review', 'task_failed_resumable'])
    const resumable = stale.find(m => m.type === 'task_failed_resumable')!
    expect(resumable.metadata?.task_id).toBe('t-9')
  })

  it('returns an empty list (and does not mutate) for an active session', () => {
    addMsg({ id: 'pr-1', type: 'plan_review', metadata: { request_id: 'r1' } })

    const stale = reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: true, paused: false })

    expect(stale).toHaveLength(0)
  })

  // --- stale-snapshot guard (snapshotReadAt) ---

  it('keeps a newer live label and open stream over a stale snapshot', () => {
    fixedRuntimeClock()
    // An assistant_chunk lands while the status RPC is in flight (the event
    // subscription mounts before the RPC resolves): the live handler updated
    // the label and streaming text, stamping runtimeEventAt AFTER the caller
    // read the snapshot. The snapshot's older phase must not roll the label
    // back nor wipe the accumulating stream.
    useChatStore.setState({ streamingText: { [SESSION]: 'newer live partial' } })
    useChatStore.getState().setActivityStatus(SESSION, 'Generating response...')

    reconcileRuntimeStatus(
      SESSION,
      { active: true, has_unfinished_task: false, paused: false, activity: 'Thinking...', streaming: false },
      Date.now() - 5,
    )

    expect(useChatStore.getState().activityStatus[SESSION]).toBe('Generating response...')
    expect(useChatStore.getState().streamingText[SESSION]).toBe('newer live partial')
    // taskActive still comes from the snapshot (assistant_chunk does not own it).
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
  })

  it('applies the snapshot label/streaming when no live event beat the read', () => {
    fixedRuntimeClock()
    // Same shape as above, but the read is NEWER than the last live mark —
    // the snapshot is the freshest knowledge and applies normally.
    useChatStore.setState({ streamingText: { [SESSION]: 'frozen partial' } })
    useChatStore.getState().setActivityStatus(SESSION, 'Routing request...')

    reconcileRuntimeStatus(
      SESSION,
      { active: true, has_unfinished_task: false, paused: false, activity: 'Thinking...', streaming: false },
      Date.now() + 5_000,
    )

    expect(useChatStore.getState().activityStatus[SESSION]).toBe('Thinking...')
    expect(useChatStore.getState().streamingText[SESSION]).toBeUndefined()
  })

  it('keeps a live label over the paused snapshot but still sets the paused flag', () => {
    fixedRuntimeClock()
    // The pause landed live on switch-back (session_paused arrived after the
    // snapshot was read): its label survives; the paused flag itself still
    // comes from the snapshot, which stays authoritative for it.
    useChatStore.getState().setActivityStatus(SESSION, 'Paused')

    reconcileRuntimeStatus(
      SESSION,
      { active: false, has_unfinished_task: true, paused: true },
      Date.now() - 5,
    )

    expect(useChatStore.getState().activityStatus[SESSION]).toBe('Paused')
    expect(useChatStore.getState().paused[SESSION]).toBe(true)
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
  })

  it('keeps a live terminal clear over a stale active snapshot', () => {
    fixedRuntimeClock()
    // task_complete arrived live while the RPC was in flight and already
    // cleared the label/stream; an older active=true snapshot must not
    // resurrect them.
    useChatStore.setState({ streamingText: { [SESSION]: 'flushed away' } })
    useChatStore.getState().clearStreamingText(SESSION)
    useChatStore.getState().setActivityStatus(SESSION, null)

    reconcileRuntimeStatus(
      SESSION,
      { active: true, has_unfinished_task: false, paused: false, activity: 'Thinking...', streaming: true },
      Date.now() - 5,
    )

    expect(useChatStore.getState().activityStatus[SESSION]).toBeUndefined()
    expect(useChatStore.getState().streamingText[SESSION]).toBeUndefined()
  })

  it('flagsSnapshotReadAt: an activation landing during the load is never reverted by the snapshot', () => {
    fixedRuntimeClock()
    // The load effect started at 999_000; the user sent a message while the
    // history RPC was in flight — the optimistic activation stamped
    // taskFlagsEventAt at 1_000_000. The status RPC was READ at 1_000_500
    // (after the send) but the backend had not activated the session yet when
    // it was handled, so the snapshot still claims active=false. Guarding the
    // flags against the LOAD START (not the late read) must skip the flag
    // application: reverting here would settle the live turn's work block to
    // `interrupted` while the loop keeps streaming.
    useChatStore.setState({ taskFlagsEventAt: {} })
    useChatStore.getState().setTaskActive(SESSION, true)

    reconcileRuntimeStatus(
      SESSION,
      { active: false, has_unfinished_task: false, paused: false },
      1_000_500,
      999_000,
    )

    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
    // The rest of the snapshot still applies: the flag guard is scoped to the
    // flags only (no live activity event intervened, so the label comes from
    // the snapshot).
    expect(useChatStore.getState().activityStatus[SESSION]).toBeUndefined()
  })

  it('flagsSnapshotReadAt: a live terminal clear during the load still beats an active snapshot', () => {
    fixedRuntimeClock()
    // Mirror direction: the task settled live during the load (the terminal
    // event cleared the flag at 1_000_000); a snapshot read at 1_000_500 that
    // still says active=true must not resurrect it.
    useChatStore.setState({ taskFlagsEventAt: {} })
    useChatStore.getState().setTaskActive(SESSION, true)
    useChatStore.getState().setTaskActive(SESSION, false)

    reconcileRuntimeStatus(
      SESSION,
      { active: true, has_unfinished_task: false, paused: false },
      1_000_500,
      999_000,
    )

    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
  })

  it('without flagsSnapshotReadAt the flag guard defaults to the snapshot read (behavior unchanged)', () => {
    fixedRuntimeClock()
    // The legacy contract: only a flag write NEWER than the snapshot read
    // wins. A stamp older than the read is the snapshot's business — this is
    // what makes the plain switch-time reconcile authoritative for flags when
    // no live transition intervened.
    useChatStore.setState({ taskFlagsEventAt: {} })
    useChatStore.getState().setTaskActive(SESSION, true)

    reconcileRuntimeStatus(
      SESSION,
      { active: false, has_unfinished_task: false, paused: false },
      1_000_500,
    )

    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
  })
})

describe('reconcileRuntimeStatus → live unfinished-task overlay', () => {
  beforeEach(resetStore)

  function seedSession(flag: boolean): void {
    useSessionStore.setState({
      sessions: [{
        id: SESSION,
        project_id: 'proj-1',
        name: 'Session',
        created_at: '2026-01-01T00:00:00Z',
        last_active_at: '2026-01-01T00:00:00Z',
        archived: false,
        pinned: false,
        active: false,
        total_input_tokens: 0,
        total_output_tokens: 0,
        model: '',
        family: '',
        has_unfinished_task: flag,
        unfinished_task_status: '',
      }],
    })
  }

  it('clears the overlay when the snapshot reports no unfinished task (stale status superseded)', () => {
    // The switch-time snapshot is authoritative for the live overlay: a session
    // whose task finished while unviewed must not keep every status dot red and
    // the session busy.
    seedSession(true)

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false })

    expect(useChatStore.getState().unfinishedTaskStatus[SESSION]).toBe('')
  })

  it('re-seeds the overlay as failed when the snapshot reports a resumable task', () => {
    seedSession(false)

    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: false })

    expect(useChatStore.getState().unfinishedTaskStatus[SESSION]).toBe('failed')
  })

  it('seeds the overlay with the EXACT persisted status when the backend reports it', () => {
    // An orphaned 'in_progress' task must stay green so a visited session
    // agrees with an unvisited sibling (whose DB fallback still says
    // 'in_progress'), instead of collapsing to red 'failed'.
    reconcileRuntimeStatus(SESSION, {
      active: false,
      has_unfinished_task: true,
      paused: false,
      unfinished_task_status: 'in_progress',
    })

    expect(useChatStore.getState().unfinishedTaskStatus[SESSION]).toBe('in_progress')
  })

  it('pins the overlay to paused when the snapshot reports a paused task', () => {
    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: true, paused: true })

    expect(useChatStore.getState().unfinishedTaskStatus[SESSION]).toBe('paused')
  })

  it('pins the overlay to idle for a running session (green comes from taskActive)', () => {
    seedSession(true)

    reconcileRuntimeStatus(SESSION, { active: true, has_unfinished_task: true, paused: false })

    expect(useChatStore.getState().unfinishedTaskStatus[SESSION]).toBe('')
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
  })
})

describe('reconcilePendingActions', () => {
  beforeEach(resetStore)

  it('surfaces a waiting-for-response label when prompts are genuinely pending', () => {
    reconcilePendingActions(SESSION, {
      tool_confirms: [],
      step_limits: [],
      plan_approvals: [],
      ask_user: [{ request_id: 'r1', questions: [{ question: 'Proceed?', options: [] }] }],
      mcp_input: [],
      goal_proposals: [],
      goal_suggestions: [],
    } as unknown as PendingActionsResponse)

    expect(useChatStore.getState().activityStatus[SESSION]).toBe('Waiting for your response...')
  })

  it('resurfaces a pending mcp_input card from the sweep and resolves the stale one', () => {
    // The prompt event is transient — the sweep is the only reload path, so
    // a pending entry must re-add the card verbatim.
    reconcilePendingActions(SESSION, {
      ...EMPTY_PENDING,
      mcp_input: [{ request_id: 'mi-1', server: 'weather', message: 'City?', schema: '{}' }],
    } as PendingActionsResponse)
    const added = selectSessionMessages(useChatStore.getState(), SESSION).find(m => m.id === 'mcp-input-mi-1')
    expect(added).toBeDefined()
    expect(added!.type).toBe('mcp_input')
    expect(added!.metadata).toMatchObject({ request_id: 'mi-1', server: 'weather', message: 'City?', schema: '{}' })

    // The pending entry is gone (answered elsewhere / timed out) → the card
    // settles as stale instead of blocking the pending bar forever.
    reconcilePendingActions(SESSION, EMPTY_PENDING)
    const settled = selectSessionMessages(useChatStore.getState(), SESSION).find(m => m.id === 'mcp-input-mi-1')
    expect(settled?.metadata?.resolved).toBe(true)
    expect(settled?.metadata?.stale).toBe(true)
  })

  // After an app restart the in-memory pending maps are empty, so every
  // persisted HITL prompt is reported as "not pending" and must be resolved.
  const EMPTY_PENDING: PendingActionsResponse = {
    tool_confirms: [],
    step_limits: [],
    plan_approvals: [],
    ask_user: [],
    mcp_input: [],
    goal_proposals: [],
    goal_suggestions: [],
  }

  it('resolves HITL prompts absent from the pending set and returns them', () => {
    addMsg({ id: 'pr-1', type: 'plan_review', metadata: { request_id: 'r1' } })
    addMsg({ id: 'tc-1', type: 'tool_confirm', metadata: { confirm_id: 'c1' } })

    const stale = reconcilePendingActions(SESSION, EMPTY_PENDING)

    expect(stale.map(m => m.type).sort()).toEqual(['plan_review', 'tool_confirm'])
    for (const msg of sessionMessages()) {
      expect(msg.metadata?.resolved).toBe(true)
      expect(msg.metadata?.stale).toBe(true)
    }
  })

  it('leaves prompts untouched when they are still reported as pending', () => {
    addMsg({ id: 'pr-1', type: 'plan_review', metadata: { request_id: 'r1' } })
    const pending: PendingActionsResponse = {
      ...EMPTY_PENDING,
      plan_approvals: [{ request_id: 'r1', plan_path: '', plan_content: 'plan' }],
    }

    const stale = reconcilePendingActions(SESSION, pending)

    expect(stale).toHaveLength(0)
    expect(sessionMessages()[0]!.metadata?.resolved).toBeUndefined()
  })

  it('adds missing pending messages not present in the store', () => {
    const pending: PendingActionsResponse = {
      ...EMPTY_PENDING,
      ask_user: [{ request_id: 'r2', questions: [{ id: 'q1', question: 'Pick one', options: [{ label: 'A', value: 'a' }] }] }],
    }

    reconcilePendingActions(SESSION, pending)

    const added = sessionMessages().find(m => m.type === 'ask_user')
    expect(added?.id).toBe('ask-user-r2')
    expect(added?.metadata?.request_id).toBe('r2')
  })

  it('adds a missing goal_suggestion card and syncs the goal store', () => {
    const pending: PendingActionsResponse = {
      ...EMPTY_PENDING,
      goal_suggestions: [{ request_id: 'r9', reason: 'multi-step build' }],
    }

    reconcilePendingActions(SESSION, pending)

    const added = sessionMessages().find(m => m.type === 'goal_suggestion')
    expect(added?.id).toBe('goal-suggestion-r9')
    expect(added?.content).toBe('multi-step build')
    expect(added?.metadata?.request_id).toBe('r9')
    expect(added?.metadata?.resolved).toBe(false)
    expect(useGoalStore.getState().pendingSuggestion[SESSION]).toMatchObject({
      request_id: 'r9',
      reason: 'multi-step build',
    })
  })

  it('re-asserts taskActive when a live waiter is pending (heals a stale false flip)', () => {
    // A reported waiter exists exactly while the task goroutine blocks on the
    // user, so it is live proof the task runs — a runtime-status snapshot
    // that raced the task's backend activation must not leave taskActive
    // false (that settles the live work block to `interrupted` and buries
    // the prompt while the user must act on it).
    useChatStore.getState().setTaskActive(SESSION, false)

    reconcilePendingActions(SESSION, {
      ...EMPTY_PENDING,
      goal_suggestions: [{ request_id: 'r10', reason: 'goal-shaped' }],
    })

    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
  })

  it('leaves taskActive untouched when nothing is pending', () => {
    // No waiter → no live proof: an idle session's false flag stays false
    // (the direction is one-way; only terminal/pause events own false).
    useChatStore.getState().setTaskActive(SESSION, false)

    reconcilePendingActions(SESSION, EMPTY_PENDING)

    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
  })

  it('does not resurrect the flag over a flag transition newer than the pending read', () => {
    // The pending RPC raced a user pause: the read still reported the waiter
    // (the backend deletes it ON pause, but a read already in flight may have
    // captured it), while session_paused has since settled taskActive=false
    // and stamped taskFlagsEventAt. A read predating that stamp must not
    // flip the flag back — the guard mirrors every other snapshot
    // application in this module.
    useChatStore.getState().setTaskActive(SESSION, false)
    const readAt = Date.now() - 1000

    reconcilePendingActions(
      SESSION,
      { ...EMPTY_PENDING, ask_user: [{ request_id: 'r11', questions: [{ id: 'q1', question: 'Proceed?', options: [] }] }] },
      readAt,
    )

    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
    // A read that postdates the last flag transition (no fresher event) lets
    // the same heal apply again.
    reconcilePendingActions(
      SESSION,
      { ...EMPTY_PENDING, ask_user: [{ request_id: 'r12', questions: [{ id: 'q1', question: 'Proceed?', options: [] }] }] },
      Date.now(),
    )
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
  })

  it('heals a stale-false snapshot through the load-path compose (liveFlagsEventAt regression)', () => {
    // loadAndReconcile order: the stale active=false snapshot applies FIRST
    // (setUnfinishedTaskStatus + applyRuntimeTaskFlags → setTaskActive, each
    // stamping taskFlagsEventAt AFTER the read), then the pending sweep must
    // still heal. The caller captures the LIVE-transition stamp BEFORE the
    // status application and passes it; reading the map directly (the
    // default) would see the snapshot's own stamp and suppress the heal —
    // the exact interleaving that reproduced the interrupted-work-block bug.
    const now = Date.now()
    // Pre-load state: the optimistic send activation, stamped before the load.
    useChatStore.setState({ taskActive: { [SESSION]: true }, taskFlagsEventAt: { [SESSION]: now - 2000 } })
    const loadStartedAt = now - 1000
    const readAt = now - 10
    const liveFlagsEventAt = now - 2000

    // The stale snapshot (its read postdates the optimistic stamp, so the
    // flag guard legitimately passes): applies active=false and stamps the map.
    reconcileRuntimeStatus(SESSION, { active: false, has_unfinished_task: false, paused: false }, readAt, loadStartedAt)
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
    expect(useChatStore.getState().taskFlagsEventAt[SESSION] ?? 0).toBeGreaterThan(readAt)

    reconcilePendingActions(
      SESSION,
      { ...EMPTY_PENDING, ask_user: [{ request_id: 'r13', questions: [{ id: 'q1', question: 'Proceed?', options: [] }] }] },
      readAt,
      liveFlagsEventAt,
    )

    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
  })
})

describe('stalePromptMatchField', () => {
  it('maps each HITL type to its identifying metadata field', () => {
    expect(stalePromptMatchField('tool_confirm')).toBe('confirm_id')
    expect(stalePromptMatchField('ask_user')).toBe('request_id')
    expect(stalePromptMatchField('step_limit')).toBe('request_id')
    expect(stalePromptMatchField('plan_review')).toBe('request_id')
    expect(stalePromptMatchField('goal_proposal')).toBe('request_id')
    expect(stalePromptMatchField('goal_suggestion')).toBe('request_id')
    expect(stalePromptMatchField('task_failed_resumable')).toBe('task_id')
  })

  it('returns null for non-persistable types', () => {
    expect(stalePromptMatchField('assistant')).toBeNull()
    expect(stalePromptMatchField('error')).toBeNull()
  })
})

describe('refreshCompactionAvailability', () => {
  beforeEach(() => {
    vi.mocked(getSessionRuntimeStatus).mockReset()
    resetStore()
  })

  it('applies the fetched availability', async () => {
    const avail = [
      { strategy: 'sliding_window', available: false, reclaim_tokens: 0, exact: true },
    ]
    vi.mocked(getSessionRuntimeStatus).mockResolvedValue({
      active: false,
      has_unfinished_task: false,
      paused: false,
      compaction_availability: avail,
    })
    refreshCompactionAvailability(SESSION)
    await vi.waitFor(() => expect(useChatStore.getState().compactionAvailability[SESSION]).toEqual(avail))

    const updated = [
      { strategy: 'sliding_window', available: true, reclaim_tokens: 500, exact: true },
    ]
    vi.mocked(getSessionRuntimeStatus).mockResolvedValue({
      active: false,
      has_unfinished_task: false,
      paused: false,
      compaction_availability: updated,
    })
    refreshCompactionAvailability(SESSION)
    await vi.waitFor(() => expect(useChatStore.getState().compactionAvailability[SESSION]).toEqual(updated))
  })

  it('keeps the previous availability when the RPC fails, returns null, or omits the field (best-effort)', async () => {
    const existing = [
      { strategy: 'sliding_window', available: true, reclaim_tokens: 5, exact: true },
    ]
    useChatStore.setState({ compactionAvailability: { [SESSION]: existing } })

    vi.mocked(getSessionRuntimeStatus).mockResolvedValue(null)
    refreshCompactionAvailability(SESSION)
    await vi.waitFor(() => expect(getSessionRuntimeStatus).toHaveBeenCalled())
    expect(useChatStore.getState().compactionAvailability[SESSION]).toEqual(existing)

    // An absent field on a valid status must also be a no-op.
    vi.mocked(getSessionRuntimeStatus).mockResolvedValue({ active: false, has_unfinished_task: false, paused: false })
    refreshCompactionAvailability(SESSION)
    await vi.waitFor(() => expect(getSessionRuntimeStatus).toHaveBeenCalled())
    expect(useChatStore.getState().compactionAvailability[SESSION]).toEqual(existing)

    vi.mocked(getSessionRuntimeStatus).mockRejectedValue(new Error('rpc down'))
    refreshCompactionAvailability(SESSION)
    await vi.waitFor(() => expect(getSessionRuntimeStatus).toHaveBeenCalled())
    expect(useChatStore.getState().compactionAvailability[SESSION]).toEqual(existing)
  })
})

describe('reconcileRuntimeStatus → stale-snapshot guard for mirror flags', () => {
  beforeEach(resetStore)

  function seedSession(flag: boolean): void {
    useSessionStore.setState({
      sessions: [{
        id: SESSION,
        project_id: 'proj-1',
        name: 'Session',
        created_at: '2026-01-01T00:00:00Z',
        last_active_at: '2026-01-01T00:00:00Z',
        archived: false,
        pinned: false,
        active: false,
        total_input_tokens: 0,
        total_output_tokens: 0,
        model: '',
        family: '',
        has_unfinished_task: flag,
        unfinished_task_status: '',
      }],
    })
  }

  it('does not re-lock the input when a live compaction_finished beats the snapshot', () => {
    // Switch back to a session whose manual compaction just finished: the
    // live compaction_finished handler unlocked the input (setCompacting
    // false) AFTER the status RPC was read but BEFORE it resolved. The
    // snapshot still says compacting=true — it must not re-lock.
    const readAt = Date.now()
    useChatStore.getState().setCompacting(SESSION, true)
    useChatStore.getState().setCompacting(SESSION, false) // live finished (stamps)

    reconcileRuntimeStatus(
      SESSION,
      { active: false, has_unfinished_task: false, paused: false, compacting: true },
      readAt - 10,
    )

    expect(useChatStore.getState().compacting[SESSION]).toBeUndefined()
  })

  it('does not resurrect the unfinished flag when a live terminal event beats the snapshot', () => {
    // A live task_complete cleared the flag; its setActivityStatus(null) on
    // an already-null label must still stamp runtimeEventAt, and the stale
    // snapshot (has_unfinished_task=true, read before completion) must not
    // re-arm the archive/delete busy state.
    seedSession(false)
    const readAt = Date.now()
    useChatStore.getState().setActivityStatus(SESSION, null) // no-op clear — must stamp

    reconcileRuntimeStatus(
      SESSION,
      { active: false, has_unfinished_task: true, paused: false },
      readAt - 10,
    )

    expect(useSessionStore.getState().sessions![0]!.has_unfinished_task).toBe(false)
  })

  it('does not revert a live pause transition that beat the snapshot', () => {
    // The REAL live session_paused handler sets flags AND label; a snapshot
    // read before the pause landed must not flip them back to running.
    const readAt = Date.now() - 10
    handleSessionPausedEvent(SESSION)

    reconcileRuntimeStatus(
      SESSION,
      { active: true, has_unfinished_task: true, paused: false },
      readAt,
    )

    expect(useChatStore.getState().paused[SESSION]).toBe(true)
    expect(useChatStore.getState().taskActive[SESSION]).toBe(false)
  })

  it('does not revert a live resume transition that beat the snapshot', () => {
    // session_resumed landed after the snapshot was read: the snapshot still
    // says paused and must not re-paint the paused UI over the live task.
    const readAt = Date.now() - 10
    handleSessionPausedEvent(SESSION)
    handleSessionResumedEvent(SESSION)

    reconcileRuntimeStatus(
      SESSION,
      { active: false, has_unfinished_task: true, paused: true },
      readAt,
    )

    expect(useChatStore.getState().paused[SESSION]).toBeUndefined()
    expect(useChatStore.getState().taskActive[SESSION]).toBe(true)
  })

  it('skips the overlay re-seed while compacting (the flow owns the transition)', () => {
    reconcileRuntimeStatus(
      SESSION,
      { active: false, has_unfinished_task: true, paused: false, compacting: true },
      Date.now() + 1000, // snapshot newer than any live mark
    )

    expect(useChatStore.getState().unfinishedTaskStatus[SESSION]).toBeUndefined()
    expect(useChatStore.getState().compacting[SESSION]).toBe(true)
  })
})

describe('sweepAbandonedHitlPrompts', () => {
  beforeEach(() => {
    resetStore()
    useGoalStore.setState({ pendingProposal: {}, pendingSuggestion: {} })
    vi.mocked(resolveStalePrompt).mockClear()
  })

  it('resolves every unresolved HITL card stale and persists each id-carried kind', () => {
    addMsg({ id: 'gp-1', type: 'goal_proposal', metadata: { request_id: 'r1', resolved: false } })
    addMsg({ id: 'au-1', type: 'ask_user', metadata: { request_id: 'r2' } })
    addMsg({ id: 'cf-1', type: 'tool_confirm', metadata: { confirm_id: 'c1' } })
    addMsg({ id: 'mi-1', type: 'mcp_input', metadata: { request_id: 'r4' } })
    addMsg({ id: 'keep-1', type: 'assistant', content: 'answer' })

    const resolved = sweepAbandonedHitlPrompts(SESSION)

    expect(resolved.map(m => m.id).sort()).toEqual(['au-1', 'cf-1', 'gp-1', 'mi-1'])
    for (const m of sessionMessages()) {
      if (m.type === 'assistant') continue
      expect(m.metadata?.resolved, m.id).toBe(true)
      expect(m.metadata?.stale, m.id).toBe(true)
    }
    const calls = vi.mocked(resolveStalePrompt).mock.calls
    expect(calls.some(c => c[1] === 'goal_proposal' && c[3] === 'r1')).toBe(true)
    expect(calls.some(c => c[1] === 'ask_user' && c[3] === 'r2')).toBe(true)
    expect(calls.some(c => c[1] === 'tool_confirm' && c[3] === 'c1')).toBe(true)
    // mcp_input carries no persisted row — the in-memory settle is its whole
    // lifecycle; the persist must not fire for it.
    expect(calls.some(c => c[1] === 'mcp_input')).toBe(false)
  })

  it('skips already-resolved cards (idempotent with the hitl_resolved convergence)', () => {
    addMsg({ id: 'au-1', type: 'ask_user', metadata: { request_id: 'r2', resolved: true, decision: 'answered' } })

    const resolved = sweepAbandonedHitlPrompts(SESSION)

    expect(resolved).toHaveLength(0)
    expect(vi.mocked(resolveStalePrompt)).not.toHaveBeenCalled()
    const card = sessionMessages().find(m => m.id === 'au-1')!
    expect(card.metadata?.stale).toBeUndefined()
    expect(card.metadata?.decision).toBe('answered')
  })

  it('clears the goal mirror only for the abandoned prompt id', () => {
    useGoalStore.getState().setPendingProposal(SESSION, { request_id: 'r1', session_id: SESSION, condition: 'c', verify: 'v' })
    useGoalStore.getState().setPendingProposal('other-sess', { request_id: 'r9', session_id: 'other-sess', condition: 'c', verify: 'v' })
    addMsg({ id: 'gp-1', type: 'goal_proposal', metadata: { request_id: 'r1', resolved: false } })

    sweepAbandonedHitlPrompts(SESSION)

    expect(useGoalStore.getState().pendingProposal[SESSION]).toBeUndefined()
    // A NEWER prompt's mirror (or another session's) is never wiped.
    expect(useGoalStore.getState().pendingProposal['other-sess']?.request_id).toBe('r9')
  })

  it('keeps a mirror that has moved on to a newer prompt id', () => {
    useGoalStore.getState().setPendingSuggestion(SESSION, { request_id: 'new', session_id: SESSION, reason: 'why' })
    addMsg({ id: 'gs-old', type: 'goal_suggestion', metadata: { request_id: 'old', resolved: false } })

    sweepAbandonedHitlPrompts(SESSION)

    expect(useGoalStore.getState().pendingSuggestion[SESSION]?.request_id).toBe('new')
  })
})
