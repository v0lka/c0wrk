// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { ScheduledSessionGlyph } from './ScheduledSessionGlyph'
import { useScheduledStore } from '@/stores/scheduledStore'
import type { ScheduledTaskInfo } from '@/types/models'

// --- Fixtures ---

function taskOf(id: string, recurring: boolean): ScheduledTaskInfo {
  return {
    id,
    project_id: 'p1',
    name: `Task ${id}`,
    message_text: 'Review the diff and summarize',
    recurrence: recurring ? { kind: 'daily', time: '09:00' } : undefined,
    single_session: false,
    pinned: false,
    created_at: '2026-12-01T00:00:00Z',
    runs: { total: 0, dispatched: 0, failed: 0, skipped: 0 },
    params: {
      active_skills: [],
      active_agents: [],
      active_mcp_servers: [],
      model_override: '',
      reasoning_effort: '',
      workdirs: [],
      attachments: [],
    },
  }
}

let container: HTMLElement | null = null
let root: Root | null = null

function renderGlyph(taskId: string | null | undefined, recurring?: boolean): HTMLElement {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(<ScheduledSessionGlyph taskId={taskId} recurring={recurring} />)
  })
  return container
}

function applyTasks(...tasks: ScheduledTaskInfo[]): void {
  act(() => {
    useScheduledStore.getState().applyTasks('p1', tasks)
  })
}

beforeEach(() => {
  useScheduledStore.getState().reset()
})

afterEach(() => {
  act(() => {
    root?.unmount()
  })
  container?.remove()
  container = null
  root = null
})

describe('ScheduledSessionGlyph', () => {
  it.each([undefined, null, ''])('renders nothing without a marker (%s)', (taskId) => {
    expect(renderGlyph(taskId, true).innerHTML).toBe('')
  })

  it('renders the one-shot Clock for an unknown task id', () => {
    const el = renderGlyph('task-gone')
    const clock = el.querySelector('[aria-label="Scheduled task session"]')
    expect(clock).not.toBeNull()
    expect(clock?.closest('span[title="Spawned by a scheduled task"]')).not.toBeNull()
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).toBeNull()
  })

  it('renders the one-shot Clock for a known one-shot task', () => {
    applyTasks(taskOf('task-once', false))
    const el = renderGlyph('task-once')
    expect(el.querySelector('[aria-label="Scheduled task session"]')).not.toBeNull()
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).toBeNull()
  })

  it('renders Repeat without a live task', () => {
    const el = renderGlyph('task-daily', true)
    const repeat = el.querySelector('[aria-label="Recurring scheduled task session"]')
    expect(repeat).not.toBeNull()
    expect(repeat?.closest('span[title="Spawned by a recurring scheduled task"]')).not.toBeNull()
    expect(el.querySelector('[aria-label="Scheduled task session"]')).toBeNull()
  })

  it('keeps Clock when the task later becomes recurring', () => {
    const el = renderGlyph('task-once', false)
    applyTasks(taskOf('task-once', true))
    expect(el.querySelector('[aria-label="Scheduled task session"]')).not.toBeNull()
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).toBeNull()
  })

  it('keeps Repeat across task edits and deletion', () => {
    applyTasks(taskOf('task-daily', true))
    const el = renderGlyph('task-daily', true)
    applyTasks(taskOf('task-daily', false))
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).not.toBeNull()
    applyTasks()
    expect(el.querySelector('[aria-label="Recurring scheduled task session"]')).not.toBeNull()
  })
})
