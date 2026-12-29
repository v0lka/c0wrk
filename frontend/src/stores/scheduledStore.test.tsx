// @vitest-environment jsdom
// Unit tests for stores/scheduledStore.ts — the reducer (incremental merge,
// cross-project reset, selection/runs pruning), selector reference stability
// (React #185), the session↔task selection mutual exclusion, the
// project-switch reset, the backend-sync supersede guards, and the
// scheduled:changed → refetch wiring (through a real React root, mirroring
// activeSessionsEvents.test.tsx).

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { ScheduledRunInfo, ScheduledTaskInfo } from '@/types/models'

const mocks = vi.hoisted(() => ({
  getScheduledTasksMock: vi.fn<(projectId: string) => Promise<ScheduledTaskInfo[]>>(),
  listScheduledTaskRunsMock: vi.fn<(taskId: string) => Promise<ScheduledRunInfo[]>>(),
  // event name → subscribed callbacks, so tests can fire push events.
  subscribers: new Map<string, Array<(data: unknown) => void>>(),
}))

vi.mock('@/api/scheduled', () => ({
  getScheduledTasks: mocks.getScheduledTasksMock,
  listScheduledTaskRuns: mocks.listScheduledTaskRunsMock,
}))

vi.mock('@/api/runtime', () => ({
  onGlobalEvent: (eventName: string, callback: (data: unknown) => void) => {
    const list = mocks.subscribers.get(eventName) ?? []
    list.push(callback)
    mocks.subscribers.set(eventName, list)
    return () => {
      const current = mocks.subscribers.get(eventName) ?? []
      mocks.subscribers.set(eventName, current.filter((cb) => cb !== callback))
    }
  },
  subscribe: vi.fn(() => () => {}),
  getApp: () => {
    throw new Error('getApp must not be reached in this suite')
  },
}))

import {
  fetchScheduledTaskRuns,
  fetchScheduledTasks,
  selectActiveScheduledTask,
  selectActiveScheduledTaskId,
  selectScheduledError,
  selectScheduledLoading,
  selectScheduledProjectId,
  selectScheduledTasks,
  useActiveScheduledTask,
  useScheduledStore,
  useScheduledTaskRuns,
  useScheduledTasksSync,
} from './scheduledStore'
import { useProjectStore } from './projectStore'
import { useSessionStore } from './sessionStore'

// --- Fixtures ---

function taskOf(id: string, overrides: Partial<ScheduledTaskInfo> = {}): ScheduledTaskInfo {
  return {
    id,
    project_id: 'p1',
    name: `Task ${id}`,
    message_text: 'Review the diff and summarize',
    next_run_at: '2027-01-01T09:00:00Z',
    recurrence: { kind: 'daily', time: '09:00' },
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
    ...overrides,
  }
}

function runOf(id: string, overrides: Partial<ScheduledRunInfo> = {}): ScheduledRunInfo {
  return {
    id,
    task_id: 't1',
    session_id: `sess-${id}`,
    started_at: '2026-12-26T09:00:00Z',
    status: 'dispatched',
    ...overrides,
  }
}

/** Deferred promise for stalling an RPC mid-flight (supersede tests). */
function deferred<T>(): { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void } {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function resetAll(): void {
  useScheduledStore.getState().reset()
  useSessionStore.setState({ sessions: null, activeSessionId: null })
  useProjectStore.setState({
    projects: null,
    activeProjectId: null,
    lastRealProjectId: null,
    createDialogOpen: false,
  })
}

beforeEach(() => {
  mocks.subscribers.clear()
  mocks.getScheduledTasksMock.mockReset()
  mocks.listScheduledTaskRunsMock.mockReset()
  resetAll()
})

// --- Reducer ---

describe('scheduledStore reducer', () => {
  it('starts empty', () => {
    const s = useScheduledStore.getState()
    expect(s.projectId).toBeNull()
    expect(s.tasks).toEqual([])
    expect(s.activeScheduledTaskId).toBeNull()
    expect(s.isLoading).toBe(false)
    expect(s.error).toBeNull()
  })

  it('applyTasks loads the list, the index and the project stamp, settling the spinner', () => {
    useScheduledStore.getState().setLoading(true)
    useScheduledStore.getState().setError('old error')

    useScheduledStore.getState().applyTasks('p1', [taskOf('t1'), taskOf('t2')])

    const s = useScheduledStore.getState()
    expect(s.projectId).toBe('p1')
    expect(s.tasks.map((t) => t.id)).toEqual(['t1', 't2'])
    expect(s.taskById['t2']?.name).toBe('Task t2')
    expect(s.isLoading).toBe(false)
    expect(s.error).toBeNull()
  })

  it('applyTasks reuses the previous task object when the content is unchanged', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1'), taskOf('t2')])
    const before = useScheduledStore.getState().tasks

    // Same content, fresh objects (a refetch re-marshals the whole list).
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1'), taskOf('t2')])
    const after = useScheduledStore.getState().tasks

    expect(after[0]).toBe(before[0])
    expect(after[1]).toBe(before[1])
  })

  it('applyTasks replaces the object identity of a changed task', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    const before = useScheduledStore.getState().tasks

    useScheduledStore
      .getState()
      .applyTasks('p1', [taskOf('t1', { runs: { total: 3, dispatched: 3, failed: 0, skipped: 0 } })])
    const after = useScheduledStore.getState().tasks

    expect(after[0]).not.toBe(before[0])
    expect(after[0]?.runs.total).toBe(3)
  })

  it('a genuinely unchanged delivery is a no-op (no store write, no listener fire)', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    const before = useScheduledStore.getState()
    const listener = vi.fn()
    const unsubscribe = useScheduledStore.subscribe(listener)

    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])

    expect(listener).not.toHaveBeenCalled()
    expect(useScheduledStore.getState()).toBe(before)
    unsubscribe()
  })

  it('a cross-project apply does not inherit the previous project\'s index', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1', { name: 'p1 task' })])

    // Same task id in another project — a collision, not an update.
    useScheduledStore
      .getState()
      .applyTasks('p2', [taskOf('t1', { project_id: 'p2', name: 'p2 task' })])

    const s = useScheduledStore.getState()
    expect(s.projectId).toBe('p2')
    expect(s.taskById['t1']?.name).toBe('p2 task')
  })

  it('applyTasks prunes a selection that points at a task the list no longer carries', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1'), taskOf('t2')])
    useScheduledStore.getState().selectScheduledTask('t1')

    useScheduledStore.getState().applyTasks('p1', [taskOf('t2')])

    expect(useScheduledStore.getState().activeScheduledTaskId).toBeNull()
  })

  it('applyTasks drops the run ledgers of tasks that vanished from the list', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1'), taskOf('t2')])
    useScheduledStore.getState().applyRuns('t1', [runOf('r1')])
    useScheduledStore.getState().applyRuns('t2', [runOf('r2', { task_id: 't2' })])

    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])

    expect(useScheduledStore.getState().runsByTaskId['t1']).toHaveLength(1)
    expect(useScheduledStore.getState().runsByTaskId['t2']).toBeUndefined()
  })

  it('applyRuns sets the ledger and clears the per-task loading flag', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    useScheduledStore.getState().setRunsLoading('t1', true)

    useScheduledStore.getState().applyRuns('t1', [runOf('r1'), runOf('r2')])

    const s = useScheduledStore.getState()
    expect(s.runsByTaskId['t1']).toHaveLength(2)
    expect(s.runsLoadingByTaskId['t1']).toBe(false)
  })

  it('applyRuns keeps the previous array reference for a duplicate delivery', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    useScheduledStore.getState().applyRuns('t1', [runOf('r1')])
    const before = useScheduledStore.getState().runsByTaskId['t1']

    useScheduledStore.getState().applyRuns('t1', [runOf('r1')])

    expect(useScheduledStore.getState().runsByTaskId['t1']).toBe(before)
  })

  it('reset returns every field to initial', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    useScheduledStore.getState().selectScheduledTask('t1')
    useScheduledStore.getState().applyRuns('t1', [runOf('r1')])

    useScheduledStore.getState().reset()

    const s = useScheduledStore.getState()
    expect(s.projectId).toBeNull()
    expect(s.tasks).toEqual([])
    expect(s.taskById).toEqual({})
    expect(s.runsByTaskId).toEqual({})
    expect(s.activeScheduledTaskId).toBeNull()
  })
})

// --- Selectors (reference stability) ---

describe('scheduledStore selectors (reference stability)', () => {
  beforeEach(() => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1'), taskOf('t2')])
    useScheduledStore.getState().selectScheduledTask('t2')
    useScheduledStore.getState().applyRuns('t2', [runOf('r1', { task_id: 't2' })])
  })

  it('every selector returns a referentially stable value (no allocation)', () => {
    const state = useScheduledStore.getState()
    const after = useScheduledStore.getState()

    expect(selectScheduledTasks(after)).toBe(selectScheduledTasks(state))
    expect(selectScheduledProjectId(after)).toBe('p1')
    expect(selectScheduledLoading(after)).toBe(false)
    expect(selectScheduledError(after)).toBeNull()
    expect(selectActiveScheduledTaskId(after)).toBe('t2')
    expect(selectActiveScheduledTask(after)).toBe(after.tasks[1])
    expect(selectActiveScheduledTask(after)).toBe(selectActiveScheduledTask(state))
  })

  it('selectActiveScheduledTask returns null for a missing id or absent selection', () => {
    useScheduledStore.getState().clearActiveScheduledTask()
    expect(selectActiveScheduledTask(useScheduledStore.getState())).toBeNull()
  })

  it('selectScheduledTasks returns a direct store reference (a view/mutation write leaves it untouched)', () => {
    const tasks = selectScheduledTasks(useScheduledStore.getState())
    useScheduledStore.getState().setLoading(true)
    expect(selectScheduledTasks(useScheduledStore.getState())).toBe(tasks)
  })
})

// --- Hooks (granular selectors through a real React root) ---

describe('scheduledStore hooks', () => {
  let root: Root | undefined
  let container: HTMLDivElement | undefined
  let runsCapture: ScheduledRunInfo[] | undefined
  let activeCapture: ScheduledTaskInfo | null | undefined

  function Probe({ taskId }: { taskId: string }) {
    runsCapture = useScheduledTaskRuns(taskId)
    activeCapture = useActiveScheduledTask()
    return null
  }

  beforeEach(() => {
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    root = undefined
    container?.remove()
    container = undefined
    runsCapture = undefined
    activeCapture = undefined
  })

  it('useScheduledTaskRuns returns the SAME empty-array reference before the first fetch', () => {
    act(() => {
      root!.render(<Probe taskId="missing" />)
    })
    const first = runsCapture
    act(() => {
      root!.render(<Probe taskId="missing" />)
    })
    expect(runsCapture).toBe(first)
    expect(runsCapture).toEqual([])

    // And a loaded ledger is returned by direct reference.
    act(() => {
      useScheduledStore.getState().applyTasks('p1', [taskOf('loaded')])
      useScheduledStore.getState().applyRuns('loaded', [runOf('r1', { task_id: 'loaded' })])
    })
    act(() => {
      root!.render(<Probe taskId="loaded" />)
    })
    expect(runsCapture).toBe(useScheduledStore.getState().runsByTaskId['loaded'])
  })

  it('useActiveScheduledTask follows the selection by direct reference', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    useScheduledStore.getState().selectScheduledTask('t1')

    act(() => {
      root!.render(<Probe taskId="t1" />)
    })
    expect(activeCapture).toBe(useScheduledStore.getState().tasks[0])

    act(() => {
      useScheduledStore.getState().selectScheduledTask(null)
    })
    act(() => {
      root!.render(<Probe taskId="t1" />)
    })
    expect(activeCapture).toBeNull()
  })
})

// --- Selection mutual exclusion (session ↔ task) ---

describe('selection mutual exclusion', () => {
  it('selecting a task clears the active session', () => {
    useSessionStore.setState({ activeSessionId: 'sess-1' })

    useScheduledStore.getState().selectScheduledTask('t1')

    expect(useScheduledStore.getState().activeScheduledTaskId).toBe('t1')
    expect(useSessionStore.getState().activeSessionId).toBeNull()
  })

  it('selecting a task with no active session leaves the session store alone', () => {
    useScheduledStore.getState().selectScheduledTask('t1')
    expect(useSessionStore.getState().activeSessionId).toBeNull()
  })

  it('selecting a session clears the task selection', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    useScheduledStore.getState().selectScheduledTask('t1')

    act(() => {
      useSessionStore.setState({ activeSessionId: 'sess-1' })
    })

    expect(useScheduledStore.getState().activeScheduledTaskId).toBeNull()
    expect(useSessionStore.getState().activeSessionId).toBe('sess-1')
  })

  it('deselecting a session (id → null) leaves the task selection alone', () => {
    useSessionStore.setState({ activeSessionId: 'sess-1' })
    useScheduledStore.getState().selectScheduledTask('t1')

    // A session deselect — e.g. its removal — must not clear the task view.
    act(() => {
      useSessionStore.setState({ activeSessionId: null })
    })

    expect(useScheduledStore.getState().activeScheduledTaskId).toBe('t1')
  })

  it('selecting the same task twice is a no-op for both stores', () => {
    useSessionStore.setState({ activeSessionId: 'sess-1' })
    useScheduledStore.getState().selectScheduledTask('t1')
    const stateBefore = useScheduledStore.getState()
    const sessionListener = vi.fn()
    const unsubscribe = useSessionStore.subscribe(sessionListener)

    useScheduledStore.getState().selectScheduledTask('t1')

    expect(useScheduledStore.getState()).toBe(stateBefore)
    expect(sessionListener).not.toHaveBeenCalled()
    unsubscribe()
  })
})

// --- Project-switch reset ---

describe('project-switch reset', () => {
  it('a project switch clears the loaded tasks, run ledgers and selection', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    useScheduledStore.getState().selectScheduledTask('t1')
    useScheduledStore.getState().applyRuns('t1', [runOf('r1')])

    act(() => {
      useProjectStore.setState({ activeProjectId: 'p2' })
    })

    const s = useScheduledStore.getState()
    expect(s.projectId).toBeNull()
    expect(s.tasks).toEqual([])
    expect(s.runsByTaskId).toEqual({})
    expect(s.activeScheduledTaskId).toBeNull()
  })

  it('a same-project state write does not reset', () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])

    act(() => {
      useProjectStore.setState({ createDialogOpen: true })
    })

    expect(useScheduledStore.getState().projectId).toBe('p1')
  })
})

// --- Backend sync ---

describe('scheduledStore backend sync', () => {
  it('fetchScheduledTasks applies the fetched list and reports applied', async () => {
    mocks.getScheduledTasksMock.mockResolvedValue([taskOf('t1')])

    const applied = await fetchScheduledTasks('p1')

    expect(applied).toBe(true)
    expect(mocks.getScheduledTasksMock).toHaveBeenCalledWith('p1')
    const s = useScheduledStore.getState()
    expect(s.projectId).toBe('p1')
    expect(s.tasks).toHaveLength(1)
    expect(s.isLoading).toBe(false)
  })

  it('a failed fetch keeps the previous list and records the error', async () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    mocks.getScheduledTasksMock.mockRejectedValue(new Error('db is locked'))

    const applied = await fetchScheduledTasks('p1')

    expect(applied).toBe(false)
    const s = useScheduledStore.getState()
    expect(s.tasks).toHaveLength(1)
    expect(s.error).toBe('db is locked')
    expect(s.isLoading).toBe(false)
  })

  it('a superseded fetch is dropped wholesale (last-write-wins by initiation order)', async () => {
    const stalled = deferred<ScheduledTaskInfo[]>()
    mocks.getScheduledTasksMock.mockReturnValueOnce(stalled.promise)
    mocks.getScheduledTasksMock.mockResolvedValueOnce([taskOf('fresh')])

    const slow = fetchScheduledTasks('p1')
    const fast = fetchScheduledTasks('p1')
    stalled.resolve([taskOf('stale')])
    await Promise.all([slow, fast])

    expect(useScheduledStore.getState().tasks.map((t) => t.id)).toEqual(['fresh'])
  })

  it('reset() invalidates an in-flight fetch so it cannot repopulate the store', async () => {
    const pending = deferred<ScheduledTaskInfo[]>()
    mocks.getScheduledTasksMock.mockReturnValueOnce(pending.promise)

    const fetch = fetchScheduledTasks('p1')
    expect(useScheduledStore.getState().isLoading).toBe(true)

    // The user switches project before the slow fetch resolves.
    useScheduledStore.getState().reset()

    pending.resolve([taskOf('t1')])
    await fetch

    const s = useScheduledStore.getState()
    expect(s.projectId).toBeNull()
    expect(s.tasks).toEqual([])
    expect(s.isLoading).toBe(false)
  })

  it('fetchScheduledTaskRuns applies the ledger and reports applied', async () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1')])
    mocks.listScheduledTaskRunsMock.mockResolvedValue([runOf('r1')])

    const applied = await fetchScheduledTaskRuns('t1')

    expect(applied).toBe(true)
    expect(mocks.listScheduledTaskRunsMock).toHaveBeenCalledWith('t1')
    expect(useScheduledStore.getState().runsByTaskId['t1']).toHaveLength(1)
    expect(useScheduledStore.getState().runsLoadingByTaskId['t1']).toBe(false)
  })

  it('a superseded run fetch for one task does not drop another task\'s in-flight fetch', async () => {
    useScheduledStore.getState().applyTasks('p1', [taskOf('t1'), taskOf('t2')])
    const stalled = deferred<ScheduledRunInfo[]>()
    mocks.listScheduledTaskRunsMock.mockImplementationOnce(() => stalled.promise)
    mocks.listScheduledTaskRunsMock.mockResolvedValueOnce([runOf('r-fast')])

    const slow = fetchScheduledTaskRuns('t1')
    const fast = fetchScheduledTaskRuns('t1')
    stalled.resolve([runOf('r-stale')])
    await Promise.all([slow, fast])

    // Refetching t2 while t1's fetch is in flight: t1's result still lands.
    const t1Pending = deferred<ScheduledRunInfo[]>()
    mocks.listScheduledTaskRunsMock.mockImplementationOnce(() => t1Pending.promise)
    mocks.listScheduledTaskRunsMock.mockResolvedValueOnce([runOf('r-t2', { task_id: 't2' })])
    const t1Fetch = fetchScheduledTaskRuns('t1')
    const t2Fetch = fetchScheduledTaskRuns('t2')
    t1Pending.resolve([runOf('r1')])
    await Promise.all([t1Fetch, t2Fetch])

    expect(useScheduledStore.getState().runsByTaskId['t1']?.map((r) => r.id)).toEqual(['r1'])
    expect(useScheduledStore.getState().runsByTaskId['t2']?.map((r) => r.id)).toEqual(['r-t2'])
  })

  it('drops both late runs and failures after reset, even with a new fetch for the same id', async () => {
    const store = useScheduledStore.getState()
    store.applyTasks('p1', [taskOf('t1'), taskOf('t2')])
    const stale = deferred<ScheduledRunInfo[]>()
    const failed = deferred<ScheduledRunInfo[]>()
    const fresh = deferred<ScheduledRunInfo[]>()
    mocks.listScheduledTaskRunsMock.mockReturnValueOnce(stale.promise)
      .mockReturnValueOnce(failed.promise).mockReturnValueOnce(fresh.promise)
    const oldReads = [fetchScheduledTaskRuns('t1'), fetchScheduledTaskRuns('t2')]
    store.reset()
    store.applyTasks('p2', [taskOf('t1'), taskOf('t2')])
    const retry = fetchScheduledTaskRuns('t1')
    const before = useScheduledStore.getState()
    stale.resolve([runOf('stale')])
    failed.reject(new Error('stale failure'))
    const outcomes = await Promise.all(oldReads)
    const after = useScheduledStore.getState()
    fresh.resolve([runOf('fresh')])
    expect(await retry).toBe(true)
    expect(outcomes).toEqual([false, false])
    expect(after).toBe(before)
    expect(after.runsLoadingByTaskId).toEqual({ t1: true })
    expect(useScheduledStore.getState().runsByTaskId.t1).toEqual([runOf('fresh')])
  })

  it('prunes ledger state on deletion and rejects unowned writes and delayed errors', async () => {
    const store = useScheduledStore.getState()
    store.applyTasks('p1', [taskOf('t1')])
    store.applyRuns('t1', [runOf('r1')])
    store.setRunsError('t1', 'old')
    const pending = deferred<ScheduledRunInfo[]>()
    mocks.listScheduledTaskRunsMock.mockReturnValueOnce(pending.promise)
    const read = fetchScheduledTaskRuns('t1')
    store.applyTasks('p1', [])
    const cleared = useScheduledStore.getState()
    store.applyRuns('t1', [runOf('late')])
    store.setRunsError('t1', 'late')
    pending.reject(new Error('deleted'))
    expect(await read).toBe(false)
    expect(await fetchScheduledTaskRuns('t1')).toBe(false)
    expect(useScheduledStore.getState()).toBe(cleared)
    expect(cleared.runsByTaskId).toEqual({})
    expect(cleared.runsLoadingByTaskId).toEqual({})
    expect(cleared.runsErrorByTaskId).toEqual({})
    expect(mocks.listScheduledTaskRunsMock).toHaveBeenCalledTimes(1)
  })

  it('isolates failures and settles identical list and ledger retries without replacing cached data', async () => {
    const store = useScheduledStore.getState()
    store.applyTasks('p1', [taskOf('t1'), taskOf('t2')])
    store.applyRuns('t1', [runOf('r1')])
    const { tasks, runsByTaskId } = useScheduledStore.getState()
    const pending = deferred<ScheduledTaskInfo[]>()
    mocks.getScheduledTasksMock.mockReturnValueOnce(pending.promise)
    const list = fetchScheduledTasks('p1')
    mocks.listScheduledTaskRunsMock.mockRejectedValueOnce(new Error('ledger unavailable'))
    const loaded = await fetchScheduledTaskRuns('t1')
    const during = useScheduledStore.getState()
    pending.reject(new Error('list unavailable'))
    expect(await list).toBe(false)
    expect(loaded).toBe(false)
    expect(during.isLoading).toBe(true)
    expect(during.error).toBeNull()
    expect(during.runsLoadingByTaskId.t1).toBe(false)
    expect(during.runsErrorByTaskId).toEqual({ t1: 'ledger unavailable' })
    expect(during.runsByTaskId).toBe(runsByTaskId)
    store.setRunsError('t2', 'other')
    mocks.listScheduledTaskRunsMock.mockResolvedValueOnce(runsByTaskId.t1!.map((run) => ({ ...run })))
    expect(await fetchScheduledTaskRuns('t1')).toBe(true)
    const recovered = useScheduledStore.getState()
    expect(recovered.error).toBe('list unavailable')
    expect(recovered.runsByTaskId.t1).toBe(runsByTaskId.t1)
    expect(recovered.runsErrorByTaskId).toEqual({ t2: 'other' })
    expect(recovered.runsLoadingByTaskId.t1).toBe(false)
    mocks.getScheduledTasksMock.mockResolvedValueOnce(tasks.map((task) => ({ ...task })))
    expect(await fetchScheduledTasks('p1')).toBe(true)
    const done = useScheduledStore.getState()
    expect(done.tasks).toBe(tasks)
    expect(done.isLoading).toBe(false)
    expect(done.error).toBeNull()
    expect(done.runsErrorByTaskId).toEqual({ t2: 'other' })
  })
})

// --- Event sync (scheduled:changed → refetch), through a real React root ---

describe('useScheduledTasksSync × scheduled:changed', () => {
  let root: Root | undefined
  let container: HTMLDivElement | undefined

  function Harness() {
    useScheduledTasksSync()
    return null
  }

  function renderSync() {
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root!.render(<Harness />)
    })
  }

  function fireScheduledChanged() {
    const callbacks = mocks.subscribers.get('scheduled:changed') ?? []
    if (callbacks.length === 0) throw new Error('no subscribers for scheduled:changed')
    act(() => {
      for (const cb of callbacks) cb(undefined)
    })
  }

  beforeEach(() => {
    vi.useFakeTimers()
    useProjectStore.setState({ activeProjectId: 'p1' })
    mocks.getScheduledTasksMock.mockResolvedValue([taskOf('t1')])
  })

  afterEach(() => {
    vi.useRealTimers()
    if (root) {
      act(() => {
        root!.unmount()
      })
      root = undefined
    }
    container?.remove()
    container = undefined
  })

  it('loads the active project\'s task list on mount', async () => {
    renderSync()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60)
    })

    expect(mocks.getScheduledTasksMock).toHaveBeenCalledTimes(1)
    expect(mocks.getScheduledTasksMock).toHaveBeenCalledWith('p1')
    expect(useScheduledStore.getState().tasks.map((t) => t.id)).toEqual(['t1'])
  })

  it('the scheduled:changed event refetches the list (the event updates the list)', async () => {
    renderSync()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60)
    })
    expect(useScheduledStore.getState().tasks.map((t) => t.id)).toEqual(['t1'])

    // A mutation landed: the backend announces it, the refreshed list differs.
    mocks.getScheduledTasksMock.mockResolvedValue([taskOf('t1'), taskOf('t2')])
    fireScheduledChanged()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50)
      await vi.advanceTimersByTimeAsync(1)
    })

    expect(mocks.getScheduledTasksMock).toHaveBeenCalledTimes(2)
    expect(useScheduledStore.getState().tasks.map((t) => t.id)).toEqual(['t1', 't2'])
  })

  it('coalesces a burst of events into a single refetch', async () => {
    renderSync()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60)
    })
    expect(mocks.getScheduledTasksMock).toHaveBeenCalledTimes(1)

    fireScheduledChanged()
    fireScheduledChanged()
    fireScheduledChanged()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50)
      await vi.advanceTimersByTimeAsync(1)
    })

    expect(mocks.getScheduledTasksMock).toHaveBeenCalledTimes(2)
  })

  it('a pending debounce is cancelled by unmount (no refetch after unmount)', async () => {
    renderSync()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60)
    })
    expect(mocks.getScheduledTasksMock).toHaveBeenCalledTimes(1)

    fireScheduledChanged()
    act(() => {
      root!.unmount()
    })
    root = undefined
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000)
    })

    expect(mocks.getScheduledTasksMock).toHaveBeenCalledTimes(1)
  })

  it('loads the No Project task list (a CHAT task is listed like any other)', async () => {
    useProjectStore.setState({
      projects: [
        {
          id: '__no_project__',
          name: 'No Project',
          workspace_path: '',
          is_external: false,
          is_no_project: true,
          archived: false,
          created_at: '2026-01-01T00:00:00Z',
          last_active_at: '2026-01-01T00:00:00Z',
        },
      ],
      activeProjectId: '__no_project__',
    })
    mocks.getScheduledTasksMock.mockResolvedValue([
      taskOf('chat-1', { project_id: '__no_project__' }),
    ])
    renderSync()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60)
    })

    // The pseudo-project's list loads through the same single fetch path —
    // the RPC accepts the No Project id (the contract's "No Project
    // included" authoring rule), so the CHAT session list's SCHEDULED
    // section has data to render.
    expect(mocks.getScheduledTasksMock).toHaveBeenCalledWith('__no_project__')
    expect(useScheduledStore.getState().projectId).toBe('__no_project__')
    expect(useScheduledStore.getState().tasks.map((t) => t.id)).toEqual(['chat-1'])

    // Events while in No Project refresh the CHAT list too.
    mocks.getScheduledTasksMock.mockResolvedValue([])
    fireScheduledChanged()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50)
      await vi.advanceTimersByTimeAsync(1)
    })
    expect(mocks.getScheduledTasksMock).toHaveBeenLastCalledWith('__no_project__')
    expect(useScheduledStore.getState().tasks).toEqual([])
  })

  it('reloads on a project switch', async () => {
    renderSync()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60)
    })
    expect(mocks.getScheduledTasksMock).toHaveBeenCalledTimes(1)

    // Plant the destination project's answer BEFORE the switch: act() flushes
    // the refresh effect synchronously with the setState, so the fetch call
    // consumes whatever default is installed at that moment.
    mocks.getScheduledTasksMock.mockResolvedValue([taskOf('t9', { project_id: 'p2' })])
    act(() => {
      useProjectStore.setState({ activeProjectId: 'p2' })
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60)
    })

    expect(mocks.getScheduledTasksMock).toHaveBeenLastCalledWith('p2')
    expect(useScheduledStore.getState().projectId).toBe('p2')
    expect(useScheduledStore.getState().tasks.map((t) => t.id)).toEqual(['t9'])
  })
})
