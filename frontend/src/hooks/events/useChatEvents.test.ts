// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import {
  shouldAddTaskCompleteOutput,
  shouldTriggerReview,
  shouldAddReceivedUserMessage,
  MESSAGE_RECEIVED_ECHO_WINDOW_MS,
  MESSAGE_RECEIVED_SCAN_DEPTH,
  useChatEvents,
} from '@/hooks/events/useChatEvents'
import { useSubagentEvents } from '@/hooks/events/useSubagentEvents'
import { useChatStore, selectSessionMessages } from '@/stores/chatStore'
import { useGoalStore } from '@/stores/goalStore'
import { reportDroppedEvent } from '@/api/runtime'
import { resolveStalePrompt } from '@/api/chat'
import { groupMessages } from '@/lib/chatUtils'
import { useSessionStore } from '@/stores/sessionStore'
import { useAutonomyStore } from '@/stores/autonomyStore'
import { useProjectStore } from '@/stores/projectStore'
import { useGitPanelStore } from '@/stores/gitPanelStore'
import type { GitPanelEntry } from '@/stores/gitPanelStore'
import { useReviewStore } from '@/stores/reviewStore'
import type { ProjectInfo } from '@/types/models'
import { isSessionBusy } from '@/hooks/useSessionStatusIndicator'
import type { SessionInfo } from '@/types/models'
import type { ChatMessageUI, MessageType } from '@/stores/chatStore'
import { withVirtualTimers } from '@/test/virtualTime'

// The terminal-event tests below render the hook: capture the handlers it
// registers with onSessionEvent so tests can emit events without the Wails
// runtime (follows the createRoot + jsdom harness pattern, see
// usePasteHandler.test.tsx).
const runtimeHandlers = vi.hoisted(() => new Map<string, Array<(data: unknown) => void>>())

vi.mock('@/api/runtime', () => ({
  onSessionEvent: (_sessionId: string, event: string, cb: (data: unknown) => void) => {
    const list = runtimeHandlers.get(event) ?? []
    list.push(cb)
    runtimeHandlers.set(event, list)
    return () => {
      runtimeHandlers.set(event, (runtimeHandlers.get(event) ?? []).filter(fn => fn !== cb))
    }
  },
  reportDroppedEvent: vi.fn(),
}))

// Terminal handlers call refreshCompactionAvailability → getSessionRuntimeStatus.
// Stub the RPC (null status = no-op) so the node-free test never touches
// the Wails-backed wrapper.
vi.mock('@/api/chat', () => ({
  getSessionRuntimeStatus: vi.fn(async () => null),
  resolveStalePrompt: vi.fn(async () => undefined),
}))

// The auto-review loop reopen calls loadReview → getReview; stub it with a
// valid empty payload so the reopen test never touches the Wails runtime.
vi.mock('@/api/review', () => ({
  getReview: vi.fn(async () => ({
    session_id: 'sess-1',
    status: 'active',
    general_comment: '',
    hunk_comments: [],
    file_comments: [],
    updated_at: '',
  })),
}))

let counter = 0
function makeUI(overrides: Partial<ChatMessageUI> & { type: MessageType }): ChatMessageUI {
  counter++
  return {
    id: `msg-${counter}`,
    sessionId: 'sess-1',
    content: '',
    metadata: undefined,
    timestamp: 1000 + counter,
    ...overrides,
  }
}

/** Let pending promise chains (e.g. the async review reopen load) settle. */
const flush = () => withVirtualTimers(() => {})

describe('shouldAddTaskCompleteOutput', () => {
  it('returns false for empty output', () => {
    expect(shouldAddTaskCompleteOutput([], '')).toBe(false)
  })

  it('returns true when no assistant message exists', () => {
    // Explicit finish-tool path: no assistant_done was streamed, only the
    // finish tool result (buffered, not displayed). task_complete.output is
    // the only place the answer appears — must be added.
    const msgs = [makeUI({ type: 'user', content: 'do the task' })]
    expect(shouldAddTaskCompleteOutput(msgs, 'the answer')).toBe(true)
  })

  it('returns false when output matches the last assistant message (implicit finish dedup)', () => {
    // Implicit text-only finish: assistant_done flushed the streamed answer,
    // and task_complete carries the SAME output — must NOT add a duplicate.
    const msgs = [
      makeUI({ type: 'user', content: 'do the task' }),
      makeUI({ type: 'assistant', content: 'the answer' }),
    ]
    expect(shouldAddTaskCompleteOutput(msgs, 'the answer')).toBe(false)
  })

  it('returns true when output differs from the last assistant message', () => {
    // The streamed thought differs from the finish answer — both are real,
    // distinct content; task_complete.output must be added.
    const msgs = [
      makeUI({ type: 'user', content: 'do the task' }),
      makeUI({ type: 'assistant', content: 'thinking text' }),
    ]
    expect(shouldAddTaskCompleteOutput(msgs, 'the real answer')).toBe(true)
  })

  it('scopes the dedup to the current task (stops at the last user message)', () => {
    // A prior task's assistant message has the same content, but a new user
    // message started a fresh task with no assistant message yet — the
    // task_complete.output must be added (not falsely deduped across tasks).
    const msgs = [
      makeUI({ type: 'user', content: 'first task' }),
      makeUI({ type: 'assistant', content: 'same text' }),
      makeUI({ type: 'user', content: 'second task' }),
    ]
    expect(shouldAddTaskCompleteOutput(msgs, 'same text')).toBe(true)
  })

  it('ignores non-assistant messages between the last user message and the end', () => {
    // Tool calls / thoughts sit between the user message and the end, with no
    // assistant message — output must be added.
    const msgs = [
      makeUI({ type: 'user', content: 'do the task' }),
      makeUI({ type: 'thought', content: 'reasoning', metadata: { step_num: 1 } }),
      makeUI({ type: 'tool_call', metadata: { tool: 'bash', step: 1 } }),
    ]
    expect(shouldAddTaskCompleteOutput(msgs, 'the answer')).toBe(true)
  })
})

describe('shouldTriggerReview', () => {
  it('returns false in CHAT (No Project) mode even when there are git changes', () => {
    // Review is a CODE-mode-only feature: a leaked/stale isGitRepo must never
    // fire a review prompt in CHAT (No Project) mode.
    expect(shouldTriggerReview(true, true)).toBe(false)
  })

  it('returns false in CHAT mode when there are no git changes', () => {
    expect(shouldTriggerReview(true, false)).toBe(false)
  })

  it('returns true in CODE mode when there are git changes', () => {
    expect(shouldTriggerReview(false, true)).toBe(true)
  })

  it('returns false in CODE mode when there are no git changes', () => {
    expect(shouldTriggerReview(false, false)).toBe(false)
  })
})

describe('shouldAddReceivedUserMessage', () => {
  const NOW = 50_000
  const WINDOW = MESSAGE_RECEIVED_ECHO_WINDOW_MS

  it('returns false for empty text', () => {
    expect(shouldAddReceivedUserMessage([], '', NOW)).toBe(false)
  })

  it('returns true when the session holds no user messages (receiving surface)', () => {
    expect(shouldAddReceivedUserMessage([], 'hello', NOW)).toBe(true)
  })

  it('drops the echo when the tail user message matches within the window (sending surface)', () => {
    // The optimistic copy was added right before the send RPC; its delivery
    // echo arrives within milliseconds and must NOT add a duplicate.
    const msgs = [makeUI({ type: 'user', content: 'hello', timestamp: NOW - 50 })]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW)).toBe(false)
  })

  it('keeps the event when the only content match is older than the window', () => {
    // A previous task's identical message is not this send's optimistic copy
    // (same phrase re-sent much later) — the event must add its own card.
    const msgs = [makeUI({ type: 'user', content: 'hello', timestamp: NOW - WINDOW - 1 })]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW)).toBe(true)
  })

  it('keeps the event when the tail user message holds different content', () => {
    const msgs = [makeUI({ type: 'user', content: 'other', timestamp: NOW - 50 })]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW)).toBe(true)
  })

  it('scans past an interleaved received card to find the optimistic copy', () => {
    // Race: another surface's message_received rendered between this send's
    // optimistic card and its echo — the optimistic copy sits one card
    // deeper in the tail, the scan must still find it.
    const msgs = [
      makeUI({ type: 'user', content: 'hello', timestamp: NOW - 100 }),
      makeUI({ type: 'user', content: 'interjection', metadata: { received: true }, timestamp: NOW - 50 }),
    ]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW)).toBe(false)
  })

  it('never targets a card this handler rendered from a previous event', () => {
    // metadata.received marks a card synthesized from an earlier
    // message_received — the only content match must NOT swallow the event,
    // otherwise repeated identical messages would glue into one card.
    const msgs = [makeUI({ type: 'user', content: 'hello', metadata: { received: true }, timestamp: NOW - 50 })]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW)).toBe(true)
  })

  it('ignores non-user messages while scanning the tail', () => {
    const msgs = [
      makeUI({ type: 'user', content: 'hello', timestamp: NOW - 50 }),
      makeUI({ type: 'assistant', content: 'hello', timestamp: NOW - 40 }),
    ]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW)).toBe(false)
  })

  it('stops scanning at the bounded tail depth', () => {
    // The content match sits below the scan depth: no unbounded history walk,
    // and no false dedup against deep history.
    const msgs = [
      makeUI({ type: 'user', content: 'hello', timestamp: NOW - 100 }),
      ...Array.from({ length: MESSAGE_RECEIVED_SCAN_DEPTH + 2 }, (_, i) =>
        makeUI({ type: 'user', content: `filler ${i}`, timestamp: NOW - 90 + i })),
    ]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW)).toBe(true)
  })

  it('drops the echo by optimistic-card id even past an interleaved received card', () => {
    // Id-based dedup: the twin is identified by id, not content — the scan
    // must find it at the bounded tail depth like the content fallback.
    const msgs = [
      makeUI({ type: 'user', content: 'hello', id: 'opt-1', timestamp: NOW - 100 }),
      makeUI({ type: 'user', content: 'interjection', metadata: { received: true }, timestamp: NOW - 50 }),
    ]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW, 'opt-1')).toBe(false)
  })

  it('renders the event when the id has no twin (another surface sent identical text)', () => {
    // Surface A's optimistic card holds id opt-1; surface B sends the SAME
    // text — its echo carries a different id and must ADD a card. The
    // content+window fallback swallowed exactly this message (multi-surface
    // dedup bug); the id must not.
    const msgs = [makeUI({ type: 'user', content: 'hello', id: 'opt-1', timestamp: NOW - 50 })]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW, 'opt-2')).toBe(true)
  })

  it('stops the id scan at the bounded tail depth', () => {
    const msgs = [
      makeUI({ type: 'user', content: 'hello', id: 'opt-1', timestamp: NOW - 100 }),
      ...Array.from({ length: MESSAGE_RECEIVED_SCAN_DEPTH + 2 }, (_, i) =>
        makeUI({ type: 'user', content: `filler ${i}`, timestamp: NOW - 90 + i })),
    ]
    expect(shouldAddReceivedUserMessage(msgs, 'hello', NOW, 'opt-1')).toBe(true)
  })
})

describe('useChatEvents terminal events → live unfinished-task overlay', () => {
  const SESSION = 'sess-1'

  function makeSessionInfo(overrides: Partial<SessionInfo>): SessionInfo {
    return {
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
      has_unfinished_task: false,
      unfinished_task_status: '',
      ...overrides,
    }
  }

  function seedBusySession(): void {
    // Mirror the stale-list-snapshot bug: the DB snapshot still says the task
    // is unfinished while no live overlay is set and the task is no longer
    // running (taskActive false, no pending prompts).
    useChatStore.setState({
      messages: {},
      messageOrder: {},
      taskActive: { [SESSION]: false },
      unfinishedTaskStatus: {},
      paused: {},
      pausing: {},
      streamingText: {},
      activityStatus: {},
    })
    useSessionStore.setState({
      sessions: [makeSessionInfo({ has_unfinished_task: true, unfinished_task_status: 'in_progress' })],
    })
  }

  function emit(event: string, data?: unknown): void {
    act(() => {
      for (const cb of runtimeHandlers.get(event) ?? []) cb(data)
    })
  }

  function liveStatus(): string | undefined {
    return useChatStore.getState().unfinishedTaskStatus[SESSION]
  }

  let container: HTMLDivElement
  let root: Root

  function Harness(): null {
    useChatEvents(SESSION)
    return null
  }

  beforeEach(() => {
    seedBusySession()
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root.render(createElement(Harness))
    })
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    container.remove()
  })

  it('task_complete clears the overlay and the session passes isSessionBusy', () => {
    expect(isSessionBusy(SESSION)).toBe(true) // stale DB snapshot: busy before the event

    emit('task_complete', { success: true, output: 'done' })

    expect(liveStatus()).toBe('')
    expect(isSessionBusy(SESSION)).toBe(false) // no app restart needed
  })

  it('task_complete stamps the answer_id on the newly added final assistant message', () => {
    useChatStore.setState({ messages: {}, messageOrder: {} })
    emit('task_complete', { success: true, output: 'the answer', answer_id: 'ans-1' })
    const order = useChatStore.getState().messageOrder[SESSION] ?? []
    const id = order[order.length - 1]
    const last = id ? useChatStore.getState().messages[SESSION]?.[id] : undefined
    expect(last?.type).toBe('assistant')
    expect(last?.metadata?.answer_id).toBe('ans-1')
  })

  it('task_complete dedup stamps the answer_id onto the already-streamed final answer', () => {
    const streamed = {
      id: 'a-live',
      sessionId: SESSION,
      type: 'assistant' as const,
      content: 'the answer',
      timestamp: 1000,
      metadata: { other: 'kept' },
    }
    useChatStore.setState({
      messages: { [SESSION]: { 'a-live': streamed } },
      messageOrder: { [SESSION]: ['a-live'] },
    })
    emit('task_complete', { success: true, output: 'the answer', answer_id: 'ans-2' })
    const order = useChatStore.getState().messageOrder[SESSION] ?? []
    expect(order).toHaveLength(1)
    const row = useChatStore.getState().messages[SESSION]?.['a-live']
    expect(row?.metadata?.answer_id).toBe('ans-2')
    expect(row?.metadata?.other).toBe('kept')
  })

  it('a degraded task_complete also clears the overlay (task_failed_resumable re-arms it, see useActionEvents)', () => {
    // The backend emits task_failed_resumable right AFTER a degraded
    // completion whenever the task stays resumable — that handler owns
    // restoring the overlay as 'failed'.
    emit('task_complete', { success: false, output: 'partial' })

    expect(liveStatus()).toBe('')
  })

  it('task_cancelled clears the overlay', () => {
    emit('task_cancelled')

    expect(liveStatus()).toBe('')
    expect(isSessionBusy(SESSION)).toBe(false)
  })

  it('task_cancelled sweeps unresolved HITL cards stale and clears the goal mirror', () => {
    useChatStore.getState().addMessage(SESSION, {
      id: 'goal-proposal-r1',
      sessionId: SESSION,
      type: 'goal_proposal',
      content: 'c',
      metadata: { request_id: 'r1', condition: 'c', verify: 'v' },
      timestamp: Date.now(),
    })
    useGoalStore.getState().setPendingProposal(SESSION, { request_id: 'r1', session_id: SESSION, condition: 'c', verify: 'v' })

    emit('task_cancelled')

    const card = selectSessionMessages(useChatStore.getState(), SESSION).find(m => m.id === 'goal-proposal-r1')
    expect(card?.metadata?.resolved).toBe(true)
    expect(card?.metadata?.stale).toBe(true)
    expect(useGoalStore.getState().pendingProposal[SESSION]).toBeUndefined()
    expect(vi.mocked(resolveStalePrompt)).toHaveBeenCalledWith(SESSION, 'goal_proposal', 'request_id', 'r1', { resolved: true, stale: true })
  })

  it('a terminal error clears the overlay', () => {
    emit('error', { error: 'boom' })

    expect(liveStatus()).toBe('')
    expect(isSessionBusy(SESSION)).toBe(false)
  })

  // ── Post-task review interception ──
  const sessionMessages = () => selectSessionMessages(useChatStore.getState(), SESSION)

  function seedCodeModeWithChanges(): void {
    useProjectStore.setState({
      activeProjectId: 'p1',
      projects: [{ id: 'p1', is_no_project: false } as unknown as ProjectInfo],
    })
    useGitPanelStore.setState({
      isGitRepo: true,
      gitRepoProjectId: 'p1',
      entries: [{ path: 'src/a.ts' } as unknown as GitPanelEntry],
    })
  }

  it('a successful task_complete with changes injects NO review card (interactive mode)', async () => {
    seedCodeModeWithChanges()
    useReviewStore.setState({ reviewLoopActive: {}, reviewPageOpen: false, activeReviewSession: null })
    useAutonomyStore.getState().setAutonomy({ autonomy_mode: 'standard' })

    const before = sessionMessages()
    emit('task_complete', { success: true, output: 'done' })
    await flush()

    // No review card is injected at all — the only post-task review hook is
    // the auto-reopen of the review page when the loop is active. A type-based
    // probe would be trivially false since `review_prompt` left MessageType,
    // so assert the observable outcome: snapshot comparison shows the only
    // mutation is the task output landing as a regular assistant message.
    const after = sessionMessages()
    expect(after).toHaveLength(before.length + 1)
    expect(after[after.length - 1]).toMatchObject({ type: 'assistant', content: 'done' })
    expect(after.slice(0, before.length)).toEqual(before)
  })

  it('task_complete with reviewLoopActive reopens the review page (interactive mode)', async () => {
    seedCodeModeWithChanges()
    useReviewStore.setState({
      reviewLoopActive: { [SESSION]: true },
      reviewPageOpen: false,
      activeReviewSession: null,
    })
    useAutonomyStore.getState().setAutonomy({ autonomy_mode: 'standard' })

    emit('task_complete', { success: true, output: 'done' })
    await flush()

    const rs = useReviewStore.getState()
    expect(rs.reviewPageOpen).toBe(true)
    expect(rs.activeReviewSession).toBe(SESSION)
  })

  it('silent mode suppresses the auto-review reopen', async () => {
    seedCodeModeWithChanges()
    useReviewStore.setState({
      reviewLoopActive: { [SESSION]: true },
      reviewPageOpen: false,
      activeReviewSession: null,
    })
    useAutonomyStore.getState().setAutonomy({ autonomy_mode: 'silent' })

    emit('task_complete', { success: true, output: 'done' })
    await flush()

    const rs = useReviewStore.getState()
    expect(rs.reviewPageOpen).toBe(false)
    expect(rs.activeReviewSession).toBeNull()
  })
})

describe('useChatEvents scoped assistant answer (subagent / plan step)', () => {
  const SESSION = 'sess-1'

  function emit(event: string, data?: unknown): void {
    act(() => {
      for (const cb of runtimeHandlers.get(event) ?? []) cb(data)
    })
  }

  let container: HTMLDivElement
  let root: Root

  // Both hooks register their handlers with the mocked runtime; the scoped
  // subagent launch/complete events come from useSubagentEvents while the
  // assistant stream comes from useChatEvents — render both so the integration
  // path (launch → scoped answer → grouping) is exercised end to end.
  function Harness(): null {
    useChatEvents(SESSION)
    useSubagentEvents(SESSION)
    return null
  }

  beforeEach(() => {
    useChatStore.setState({
      messages: {},
      messageOrder: {},
      streamingText: {},
      activityStatus: {},
      taskActive: {},
      paused: {},
      pausing: {},
    })
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root.render(createElement(Harness))
    })
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    container.remove()
  })

  const messages = () => selectSessionMessages(useChatStore.getState(), SESSION)

  it('nests a subagent-scoped final answer in its block and keeps it out of the root chat', () => {
    emit('subagent_launch', { step_id: 'del_1', description: 'Research topic' })
    // The scoped emitter flushes chunk+done together, both tagged plan_step_id.
    emit('assistant_chunk', { content: 'the answer', accumulated_content: 'the answer', plan_step_id: 'del_1' })
    emit('assistant_done', { content: 'the answer', input_tokens: 1, output_tokens: 1, plan_step_id: 'del_1' })

    // The scoped chunk must not leak into the session-global streaming buffer
    // (which ChatArea renders at the root of the Conductor chat).
    expect(useChatStore.getState().streamingText[SESSION]).toBeUndefined()

    const { items } = groupMessages(messages())
    const sub = items.find(it => it.kind === 'subagent') as
      { children: Array<{ kind: string; message?: { content: string } }> } | undefined
    expect(sub).toBeDefined()
    // The answer nests INSIDE the subagent block...
    expect(sub!.children.some(c => c.kind === 'assistant' && c.message?.content === 'the answer')).toBe(true)
    // ...and no assistant item leaked into the root (Conductor) stream.
    expect(items.some(it => it.kind === 'assistant')).toBe(false)
  })

  it('still flushes a root (Conductor) assistant answer to the chat', () => {
    emit('assistant_chunk', { content: 'conductor answer', accumulated_content: 'conductor answer' })
    expect(useChatStore.getState().streamingText[SESSION]).toBe('conductor answer')

    emit('assistant_done', { content: 'conductor answer', input_tokens: 1, output_tokens: 1 })

    const { items } = groupMessages(messages())
    expect(items.some(it => it.kind === 'assistant')).toBe(true)
    expect(useChatStore.getState().streamingText[SESSION]).toBeUndefined()
  })
})

describe('useChatEvents memory_read', () => {
  const SESSION = 'sess-1'

  function emit(event: string, data?: unknown): void {
    act(() => {
      for (const cb of runtimeHandlers.get(event) ?? []) cb(data)
    })
  }

  let container: HTMLDivElement
  let root: Root

  function Harness(): null {
    useChatEvents(SESSION)
    return null
  }

  beforeEach(() => {
    useChatStore.setState({
      messages: {},
      messageOrder: {},
      streamingText: {},
      activityStatus: {},
      taskActive: {},
      paused: {},
      pausing: {},
    })
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root.render(createElement(Harness))
    })
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    container.remove()
  })

  const messages = () => selectSessionMessages(useChatStore.getState(), SESSION)

  it('renders the memory-read card live, matching the persisted-row restore shape', () => {
    emit('memory_read', { step_num: 0, content: 'Loaded 3 facts from previous execution' })

    const msgs = messages()
    expect(msgs).toHaveLength(1)
    expect(msgs[0]!.type).toBe('memory_read')
    expect(msgs[0]!.content).toBe('Loaded 3 facts from previous execution')
    expect(msgs[0]!.metadata).toEqual({ step_num: 0 })
    // The card must survive session switches via the persisted role-memory_read
    // row: the restored card (chatUtils 'memory_read' case) renders the row
    // content + the step_num metadata — identical to this live message shape.
    const { items } = groupMessages(msgs)
    expect(items.some(it => it.kind === 'memory_read' && it.content === 'Loaded 3 facts from previous execution')).toBe(true)
  })

  it('drops a malformed memory_read payload without adding a message', () => {
    emit('memory_read', { step_num: 0 }) // missing content — guard must reject

    expect(messages()).toHaveLength(0)
    expect(vi.mocked(reportDroppedEvent)).toHaveBeenCalledWith('memory_read', { step_num: 0 })
  })
})

describe('useChatEvents message_received', () => {
  const SESSION = 'sess-1'

  function emit(event: string, data?: unknown): void {
    act(() => {
      for (const cb of runtimeHandlers.get(event) ?? []) cb(data)
    })
  }

  let container: HTMLDivElement
  let root: Root

  function Harness(): null {
    useChatEvents(SESSION)
    return null
  }

  beforeEach(() => {
    useChatStore.setState({
      messages: {},
      messageOrder: {},
      streamingText: {},
      activityStatus: {},
      taskActive: {},
      paused: {},
      pausing: {},
    })
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root.render(createElement(Harness))
    })
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    container.remove()
  })

  const messages = () => selectSessionMessages(useChatStore.getState(), SESSION)

  function seedOptimisticSend(id: string, text: string): void {
    // Mirror useMessageSender / useReviewActions: the sending surface renders
    // the user card BEFORE the send RPC (no metadata.received marker).
    act(() => {
      useChatStore.getState().addMessage(SESSION, {
        id,
        sessionId: SESSION,
        type: 'user',
        content: text,
        timestamp: Date.now(),
      })
    })
  }

  it('renders the user card on a surface without an optimistic copy (cross-surface visibility)', () => {
    emit('message_received', { session_id: SESSION, text: 'hello from A' })

    const msgs = messages()
    expect(msgs).toHaveLength(1)
    expect(msgs[0]).toMatchObject({ type: 'user', content: 'hello from A' })
    // A fresh send carries no nudge flag — the card is stamped received-only
    // so the echo dedup never targets it.
    expect(msgs[0]!.metadata).toEqual({ received: true })
  })

  it('stamps is_nudge on the card so the Nudge badge renders on this surface too', () => {
    // A live interjection / nudge-resume echoes the flag the persisted row is
    // stamped by; the cross-surface card must show the badge immediately, not
    // after a history reload.
    emit('message_received', { session_id: SESSION, text: 'keep going', is_nudge: true })

    const msgs = messages()
    expect(msgs).toHaveLength(1)
    expect(msgs[0]!.metadata).toEqual({ received: true, is_nudge: true })
  })

  it('drops an event whose is_nudge is not a boolean (strictly typed additive field)', () => {
    emit('message_received', { session_id: SESSION, text: 'hello', is_nudge: 'yes' })

    expect(messages()).toHaveLength(0)
    expect(vi.mocked(reportDroppedEvent)).toHaveBeenCalledWith('message_received', { session_id: SESSION, text: 'hello', is_nudge: 'yes' })
  })

  it('drops the delivery echo when this surface already rendered the optimistic copy', () => {
    seedOptimisticSend('optimistic-1', 'hello')

    emit('message_received', { session_id: SESSION, text: 'hello' })

    const msgs = messages()
    expect(msgs).toHaveLength(1)
    expect(msgs[0]!.id).toBe('optimistic-1')
  })

  it('renders two distinct cards when the same phrase arrives twice in a row', () => {
    // The card rendered from the first event carries metadata.received, so
    // the second identical event is a NEW message — never glued to the first.
    emit('message_received', { session_id: SESSION, text: 'again' })
    emit('message_received', { session_id: SESSION, text: 'again' })

    const msgs = messages()
    expect(msgs).toHaveLength(2)
    expect(msgs[0]).toMatchObject({ type: 'user', content: 'again' })
    expect(msgs[1]).toMatchObject({ type: 'user', content: 'again' })
    expect(msgs[0]!.id).not.toBe(msgs[1]!.id)
  })

  it('keeps both optimistic copies when the same phrase is sent twice from this surface', () => {
    seedOptimisticSend('opt-1', 'repeat')
    emit('message_received', { session_id: SESSION, text: 'repeat' })
    seedOptimisticSend('opt-2', 'repeat')
    emit('message_received', { session_id: SESSION, text: 'repeat' })

    // Each echo is dropped against its own optimistic copy; neither send's
    // card may swallow the other's.
    expect(messages().map(m => m.id)).toEqual(['opt-1', 'opt-2'])
  })

  it('drops a malformed message_received payload without adding a message', () => {
    emit('message_received', { session_id: SESSION }) // missing text — guard must reject

    expect(messages()).toHaveLength(0)
    expect(vi.mocked(reportDroppedEvent)).toHaveBeenCalledWith('message_received', { session_id: SESSION })
  })
})
