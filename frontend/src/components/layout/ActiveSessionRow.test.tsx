// @vitest-environment jsdom
import { describe, it, expect, vi, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { ActiveSessionRow } from './ActiveSessionRow'
import type { SessionDisplayStatus } from '@/lib/activeSessions'
import type { SessionInfo } from '@/types/models'

// EllipsisHint measures text truncation with ResizeObserver, which jsdom
// does not provide (the standard record-only stub).
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

// --- Fixtures ---

function sessionOf(overrides: Partial<SessionInfo> = {}): SessionInfo {
  return {
    id: 's1',
    project_id: 'proj-1',
    name: 'Working Session',
    created_at: '2026-01-01T00:00:00Z',
    last_active_at: new Date(Date.now() - 60_000).toISOString(),
    archived: false,
    pinned: false,
    active: false,
    total_input_tokens: 0,
    total_output_tokens: 0,
    model: 'test-model',
    family: 'test-family',
    has_unfinished_task: false,
    ...overrides,
  }
}

let container: HTMLElement | null = null
let root: Root | null = null

function renderRow(props: {
  session: SessionInfo
  status?: SessionDisplayStatus
  isActive?: boolean
  isChat?: boolean
  projectName?: string
}): HTMLElement {
  const { session, status = 'active', isActive = false, isChat = false, projectName } = props
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(
      <ActiveSessionRow session={session} status={status} isActive={isActive} isChat={isChat} projectName={projectName} />,
    )
  })
  return container
}

afterEach(() => {
  act(() => {
    root?.unmount()
  })
  container?.remove()
  container = null
  root = null
})

describe('ActiveSessionRow', () => {
  it('renders the name, project label and relative time from props', () => {
    const el = renderRow({ session: sessionOf(), projectName: 'My Project' })
    expect(el.textContent).toContain('Working Session')
    expect(el.textContent).toContain('My Project')
    expect(el.querySelector('[aria-label="Code session"]')).not.toBeNull()
  })

  it('renders the chat mode icon for CHAT (No Project) sessions', () => {
    const el = renderRow({ session: sessionOf(), isChat: true })
    expect(el.querySelector('[aria-label="Chat session"]')).not.toBeNull()
    expect(el.querySelector('[aria-label="Code session"]')).toBeNull()
  })

  it('renders no glyph for an ordinary session', () => {
    const el = renderRow({ session: sessionOf() })
    expect(el.querySelector('[aria-label="Scheduled task session"]')).toBeNull()
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).toBeNull()
  })

  it('renders the one-shot Clock for a scheduled session with an unknown task id', () => {
    const el = renderRow({ session: sessionOf({ scheduled_task_id: 'task-other-project' }) })
    expect(el.querySelector('[aria-label="Scheduled task session"]')).not.toBeNull()
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).toBeNull()
  })

  it('renders Repeat for another project after the task is deleted', () => {
    const el = renderRow({
      session: sessionOf({ project_id: 'proj-2', scheduled_task_id: 'task-monthly', scheduled_task_recurring: true }),
      projectName: 'Other project',
    })
    expect(el.textContent).toContain('Other project')
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).not.toBeNull()
    expect(el.querySelector('[aria-label="Scheduled task session"]')).toBeNull()
  })

  it('renders the one-shot Clock for a scheduled session of a one-shot task', () => {
    const el = renderRow({ session: sessionOf({ scheduled_task_id: 'task-once', scheduled_task_recurring: false }) })
    expect(el.querySelector('[aria-label="Scheduled task session"]')).not.toBeNull()
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).toBeNull()
  })
})
