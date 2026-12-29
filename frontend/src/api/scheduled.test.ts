// Unit tests for api/scheduled.ts — RPC wrapper validation and error paths.

import { describe, it, expect, vi, beforeEach } from 'vitest'

const mockApp: Record<string, (...args: unknown[]) => Promise<unknown>> = {}

vi.mock('@/api/runtime', () => ({
  getApp: () => mockApp,
}))
// The failure-path tests below make the wrapper report a rejected payload on
// purpose; the real logger would print the report for each. That output is
// the expected behavior under test, not a regression — mock the logger to
// keep the suite output clean.
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import {
  cancelScheduledTaskTitle,
  createScheduledTask,
  deleteScheduledTask,
  getScheduledTasks,
  listScheduledTaskRuns,
  pinScheduledTask,
  renameScheduledTask,
  suggestScheduledTaskTitle,
  updateScheduledTask,
} from '@/api/scheduled'
import type { ScheduledTaskInput } from '@/types/models'

// --- Fixtures (canonical wire shapes — see types/guards.test.ts) ---

const validTask = {
  id: 'task-1',
  project_id: 'p1',
  name: 'Nightly review',
  message_text: 'Review the diff and summarize',
  next_run_at: '2027-01-01T09:00:00Z',
  recurrence: { kind: 'weekly', time: '09:00', weekdays: [1, 3, 5] },
  single_session: true,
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

const validRun = {
  id: 'run-1',
  task_id: 'task-1',
  session_id: 'sess-1',
  started_at: '2026-12-26T09:00:00Z',
  status: 'dispatched',
}

const validInput: ScheduledTaskInput = {
  project_id: 'p1',
  name: 'Nightly review',
  message_text: 'Review the diff and summarize',
  next_run_at: '2027-01-01T09:00:00Z',
  recurrence: { kind: 'weekly', time: '09:00', weekdays: [1] },
  single_session: true,
  active_skills: [],
  active_agents: [],
  active_mcp_servers: [],
  model_override: '',
  reasoning_effort: '',
  workdirs: [],
}

describe('getScheduledTasks', () => {
  beforeEach(() => {
    delete mockApp.GetScheduledTasks
  })

  it('returns the task list on success', async () => {
    mockApp.GetScheduledTasks = vi.fn(() => Promise.resolve([validTask]))

    const result = await getScheduledTasks('p1')

    expect(mockApp.GetScheduledTasks).toHaveBeenCalledWith('p1')
    expect(result).toHaveLength(1)
    expect(result[0]?.id).toBe('task-1')
  })

  it('returns [] when the backend returns an unexpected response shape', async () => {
    mockApp.GetScheduledTasks = vi.fn(() => Promise.resolve({ nope: true }))
    await expect(getScheduledTasks('p1')).resolves.toEqual([])
  })

  it('returns [] when any element fails the guard', async () => {
    mockApp.GetScheduledTasks = vi.fn(() => Promise.resolve([validTask, { id: 'bad' }]))
    await expect(getScheduledTasks('p1')).resolves.toEqual([])
  })

  it('propagates RPC errors', async () => {
    mockApp.GetScheduledTasks = vi.fn(() => Promise.reject(new Error('project not found')))
    await expect(getScheduledTasks('missing')).rejects.toThrow('project not found')
  })
})

describe('createScheduledTask / updateScheduledTask', () => {
  beforeEach(() => {
    delete mockApp.CreateScheduledTask
    delete mockApp.UpdateScheduledTask
  })

  it('returns the save result on success and passes the input verbatim', async () => {
    const saveResult = { task: validTask }
    mockApp.CreateScheduledTask = vi.fn(() => Promise.resolve(saveResult))

    const result = await createScheduledTask(validInput)

    expect(mockApp.CreateScheduledTask).toHaveBeenCalledWith(validInput)
    expect(result.task.id).toBe('task-1')
  })

  it('carries the freeze failures through', async () => {
    mockApp.UpdateScheduledTask = vi.fn(() =>
      Promise.resolve({
        task: validTask,
        failed_attachments: [{ path: '/tmp/scan.pdf', error: 'markitdown failed' }],
      }),
    )

    const result = await updateScheduledTask('task-1', validInput)

    expect(mockApp.UpdateScheduledTask).toHaveBeenCalledWith('task-1', validInput)
    expect(result.failed_attachments?.[0]?.path).toBe('/tmp/scan.pdf')
  })

  it('throws when the backend returns an invalid task', async () => {
    mockApp.CreateScheduledTask = vi.fn(() => Promise.resolve({ task: { id: 'x' } }))
    await expect(createScheduledTask(validInput)).rejects.toThrow(/invalid data/)
  })

  it('throws when the backend returns a non-object result', async () => {
    mockApp.UpdateScheduledTask = vi.fn(() => Promise.resolve(null))
    await expect(updateScheduledTask('task-1', validInput)).rejects.toThrow(/invalid data/)
  })

  it('propagates the backend validation refusal intact', async () => {
    const refusal = new Error('scheduled task validation: next_run_at is in the past')
    mockApp.CreateScheduledTask = vi.fn(() => Promise.reject(refusal))
    await expect(createScheduledTask(validInput)).rejects.toBe(refusal)
  })
})

describe('listScheduledTaskRuns', () => {
  beforeEach(() => {
    delete mockApp.ListScheduledTaskRuns
  })

  it('returns the run ledger on success', async () => {
    mockApp.ListScheduledTaskRuns = vi.fn(() => Promise.resolve([validRun]))

    const result = await listScheduledTaskRuns('task-1')

    expect(mockApp.ListScheduledTaskRuns).toHaveBeenCalledWith('task-1')
    expect(result).toHaveLength(1)
    expect(result[0]?.status).toBe('dispatched')
  })

  it('returns [] when the backend returns an unexpected response shape', async () => {
    mockApp.ListScheduledTaskRuns = vi.fn(() => Promise.resolve('runs'))
    await expect(listScheduledTaskRuns('task-1')).resolves.toEqual([])
  })

  it('returns [] when any element fails the guard', async () => {
    mockApp.ListScheduledTaskRuns = vi.fn(() =>
      Promise.resolve([validRun, { ...validRun, status: 'queued' }]),
    )
    await expect(listScheduledTaskRuns('task-1')).resolves.toEqual([])
  })

  it('propagates RPC errors', async () => {
    mockApp.ListScheduledTaskRuns = vi.fn(() => Promise.reject(new Error('no such task')))
    await expect(listScheduledTaskRuns('missing')).rejects.toThrow('no such task')
  })
})

describe('fire-and-forget mutations', () => {
  beforeEach(() => {
    delete mockApp.DeleteScheduledTask
    delete mockApp.RenameScheduledTask
    delete mockApp.PinScheduledTask
  })

  it('deleteScheduledTask passes the id and settles', async () => {
    mockApp.DeleteScheduledTask = vi.fn(() => Promise.resolve())
    await expect(deleteScheduledTask('task-1')).resolves.toBeUndefined()
    expect(mockApp.DeleteScheduledTask).toHaveBeenCalledWith('task-1')
  })

  it('renameScheduledTask passes the id and name', async () => {
    mockApp.RenameScheduledTask = vi.fn(() => Promise.resolve())
    await expect(renameScheduledTask('task-1', 'New name')).resolves.toBeUndefined()
    expect(mockApp.RenameScheduledTask).toHaveBeenCalledWith('task-1', 'New name')
  })

  it('pinScheduledTask passes the id and flag', async () => {
    mockApp.PinScheduledTask = vi.fn(() => Promise.resolve())
    await expect(pinScheduledTask('task-1', true)).resolves.toBeUndefined()
    expect(mockApp.PinScheduledTask).toHaveBeenCalledWith('task-1', true)
  })

  it('propagates RPC errors', async () => {
    mockApp.DeleteScheduledTask = vi.fn(() => Promise.reject(new Error('cascade failed')))
    await expect(deleteScheduledTask('task-1')).rejects.toThrow('cascade failed')
  })
})

describe('suggestScheduledTaskTitle', () => {
  beforeEach(() => {
    delete mockApp.SuggestScheduledTaskTitle
  })

  it('returns the suggested title on success', async () => {
    mockApp.SuggestScheduledTaskTitle = vi.fn(() => Promise.resolve('Nightly diff review'))

    const result = await suggestScheduledTaskTitle('Review the diff and summarize', 'req-1')

    expect(mockApp.SuggestScheduledTaskTitle).toHaveBeenCalledWith('Review the diff and summarize', 'req-1')
    expect(result).toBe('Nightly diff review')
  })

  it('cancels by request ID only', async () => {
    mockApp.CancelScheduledTaskTitle = vi.fn().mockResolvedValue(undefined)
    await cancelScheduledTaskTitle('req-2')
    expect(mockApp.CancelScheduledTaskTitle).toHaveBeenCalledWith('req-2')
  })

  it('throws when the backend returns a non-string', async () => {
    mockApp.SuggestScheduledTaskTitle = vi.fn(() => Promise.resolve({ title: 'x' }))
    await expect(suggestScheduledTaskTitle('msg', 'req-3')).rejects.toThrow(/invalid data/)
  })

  it('propagates RPC errors', async () => {
    mockApp.SuggestScheduledTaskTitle = vi.fn(() => Promise.reject(new Error('title timeout')))
    await expect(suggestScheduledTaskTitle('msg', 'req-4')).rejects.toThrow('title timeout')
  })
})
