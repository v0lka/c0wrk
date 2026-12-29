// @vitest-environment jsdom
//
// Integration guard for the archived-project read-only mode (ADR-169 D5):
// while the ACTIVE project is archived, ChatArea replaces the message input
// shell with the project-level "Archived" banner — the input is unreachable
// (sends would be refused by the backend's typed gate), and the banner takes
// priority over the session-level one (restoring the project is the
// actionable gesture).
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { ChatMessageUI } from '@/types/messages'
import type { ProjectInfo, SessionInfo } from '@/types/models'

vi.mock('@/api/chat', () => ({
  getSessionHistory: vi.fn().mockResolvedValue([]),
  getSessionRuntimeStatus: vi.fn().mockResolvedValue(null),
  getPendingActions: vi.fn().mockResolvedValue(null),
  resolveStalePrompt: vi.fn().mockResolvedValue(undefined),
}))
vi.mock('@/lib/logger', () => ({ logger: { error: vi.fn(), debug: vi.fn(), warn: vi.fn(), info: vi.fn() } }))
vi.mock('./ChatInput', () => ({ ChatInput: () => <div data-testid="chat-input-stub" /> }))
vi.mock('./ExecutionPanels', () => ({ ExecutionPanels: () => null }))
vi.mock('./BlackboardPanel', () => ({ BlackboardPanel: () => null }))
vi.mock('./BookmarksPanel', () => ({ BookmarksPanel: () => null }))
// The banner's shared unarchive gesture: the RPC and the reconcile switch
// stay out of this render-level test. The runtime's `emit` is the REAL
// module — a silent no-op under the test transport (no assertions on it
// here; the toast paths are covered by the hook's own tests).
vi.mock('@/api/projects', () => ({ archiveProject: vi.fn() }))
vi.mock('@/hooks/useProjectSwitchState', () => ({
  useProjectSwitchState: () => vi.fn(),
}))

import { ChatArea } from './ChatArea'
import { useChatStore } from '@/stores/chatStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useProjectStore } from '@/stores/projectStore'

const S = 's1'
const P = 'p1'

function msg(id: string, type: ChatMessageUI['type'], content: string, metadata: Record<string, unknown> = {}): ChatMessageUI {
  return { id, sessionId: S, type, content, metadata, timestamp: Date.now() }
}
function session(overrides: Partial<SessionInfo> = {}): SessionInfo {
  return {
    id: S, project_id: P, name: 'S', created_at: '2026-01-01T00:00:00Z',
    last_active_at: '2026-01-01T00:00:00Z', archived: false, pinned: false, active: false,
    total_input_tokens: 0, total_output_tokens: 0, model: '', family: '',
    has_unfinished_task: false, unfinished_task_status: '',
    ...overrides,
  }
}
function project(overrides: Partial<ProjectInfo> = {}): ProjectInfo {
  return {
    id: P, name: 'Alpha', workspace_path: '/tmp/alpha', is_external: false,
    is_no_project: false, archived: false,
    created_at: '2026-01-01T00:00:00Z', last_active_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

let root: Root | null = null
function render(): HTMLElement {
  const c = document.createElement('div')
  document.body.appendChild(c)
  root = createRoot(c)
  act(() => { root!.render(<ChatArea />) })
  return c
}

async function flushEffects(): Promise<void> {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
  })
}

/** Count text occurrences across the whole document (portals included). */
function textContains(t: string): boolean {
  return (document.body.textContent ?? '').includes(t)
}

beforeEach(() => {
  document.body.innerHTML = ''
  root = null
  useSessionStore.setState({ sessions: [session()], activeSessionId: S } as never)
  useProjectStore.setState({ projects: [project()], activeProjectId: P, lastRealProjectId: P })
  useChatStore.setState({
    messages: { [S]: { u1: msg('u1', 'user', 'hello'), a1: msg('a1', 'assistant', 'world') } },
    messageOrder: { [S]: ['u1', 'a1'] },
    taskActive: {},
    activityStatus: {},
    streamingText: {},
    paused: {},
    pausing: {},
    workUnitStatus: {},
  } as never)
})

afterEach(() => { act(() => { root?.unmount() }); root = null })

describe('ChatArea — archived project read-only mode (ADR-169 D5)', () => {
  it('replaces the input shell with the project banner while the active project is archived', async () => {
    useProjectStore.setState({ projects: [project({ archived: true })] })
    render()
    await flushEffects()

    // The input shell is GONE — no send surface for a read-only project.
    expect(document.querySelector('[data-testid="chat-input-stub"]')).toBeNull()
    // The project banner names the project and offers the restore gesture.
    expect(textContains('Project "Alpha" is archived')).toBe(true)
    expect(textContains('restore it to send messages')).toBe(true)
    const restore = Array.from(document.body.querySelectorAll('button')).find((b) => b.textContent?.includes('Restore'))
    expect(restore).toBeDefined()
  })

  it('the project banner takes priority over the session-level banner', async () => {
    useProjectStore.setState({ projects: [project({ archived: true })] })
    useSessionStore.setState({ sessions: [session({ archived: true })] } as never)
    render()
    await flushEffects()

    expect(textContains('Project "Alpha" is archived')).toBe(true)
    // The session-level banner must not double the read-only message.
    expect(textContains('This session is archived')).toBe(false)
    expect(document.querySelector('[data-testid="chat-input-stub"]')).toBeNull()
  })

  it('an archived SESSION in a live project still gets the session banner', async () => {
    useSessionStore.setState({ sessions: [session({ archived: true })] } as never)
    render()
    await flushEffects()

    expect(textContains('This session is archived')).toBe(true)
    expect(textContains('Project "Alpha" is archived')).toBe(false)
    expect(document.querySelector('[data-testid="chat-input-stub"]')).toBeNull()
  })

  it('a live project keeps the regular input shell', async () => {
    render()
    await flushEffects()

    expect(document.querySelector('[data-testid="chat-input-stub"]')).not.toBeNull()
    expect(textContains('is archived')).toBe(false)
  })

  it('an empty archived-project session shows the banner in the placeholder branch too', async () => {
    useProjectStore.setState({ projects: [project({ archived: true })] })
    useChatStore.setState({
      messages: { [S]: {} },
      messageOrder: { [S]: [] },
    } as never)
    render()
    await flushEffects()

    expect(textContains('Project "Alpha" is archived')).toBe(true)
    expect(document.querySelector('[data-testid="chat-input-stub"]')).toBeNull()
  })

  it('a null-session view of an archived project shows the banner instead of the input (D5 gates without a selection)', async () => {
    useProjectStore.setState({ projects: [project({ archived: true })] })
    // No session selected: the active session was deleted, or the archive
    // landed before a session restore. The read-only gate must hold anyway —
    // a live input would auto-create a session the backend then refuses
    // with a generic "no active project" error.
    useSessionStore.setState({ sessions: [session()], activeSessionId: null } as never)
    render()
    await flushEffects()

    expect(textContains('Project "Alpha" is archived')).toBe(true)
    expect(document.querySelector('[data-testid="chat-input-stub"]')).toBeNull()
  })

  it('a null-session view of a LIVE project keeps the regular input (the gate is not over-applied)', async () => {
    useSessionStore.setState({ sessions: [session()], activeSessionId: null } as never)
    render()
    await flushEffects()

    expect(document.querySelector('[data-testid="chat-input-stub"]')).not.toBeNull()
    expect(textContains('is archived')).toBe(false)
  })
})
