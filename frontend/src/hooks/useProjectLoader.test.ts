// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// --- Mock the backend boundary so tests never touch the Wails runtime ---
const { apiMocks, switchMocks, subscribeHandlers } = vi.hoisted(() => ({
  apiMocks: {
    listProjects: vi.fn(),
    getLastActiveProjectID: vi.fn(),
  },
  switchMocks: {
    switchProjectWithState: vi.fn(),
  },
  // Captures the callbacks the hook registers so tests can drive lifecycle
  // events (e.g. project:deleted) directly.
  subscribeHandlers: new Map<string, (data: unknown) => void>(),
}))

vi.mock('@/api/projects', () => apiMocks)
vi.mock('@/api/runtime', () => ({
  subscribe: (event: string, handler: (data: unknown) => void) => {
    subscribeHandlers.set(event, handler)
    return () => {
      subscribeHandlers.delete(event)
    }
  },
}))
vi.mock('@/hooks/useProjectSwitchState', () => ({
  useProjectSwitchState: () => switchMocks.switchProjectWithState,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { pickMostRecentRealProject, pickStartupRestoreTarget, useProjectLoader } from './useProjectLoader'
import { useProjectStore } from '@/stores/projectStore'
import { useGitPanelStore } from '@/stores/gitPanelStore'
import { useUIStore } from '@/stores/uiStore'
import type { ProjectInfo } from '@/types/models'

const NO_PROJECT_ID = '__no_project__'

function makeProject(overrides: Partial<ProjectInfo> & { id: string }): ProjectInfo {
  return {
    name: overrides.name ?? `Project ${overrides.id}`,
    workspace_path: overrides.workspace_path ?? '/tmp',
    is_external: overrides.is_external ?? false,
    is_no_project: overrides.is_no_project ?? false,
    archived: overrides.archived ?? false,
    created_at: overrides.created_at ?? '2026-01-01T00:00:00Z',
    last_active_at: overrides.last_active_at ?? '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

describe('pickMostRecentRealProject', () => {
  it('returns null for an empty list', () => {
    expect(pickMostRecentRealProject([])).toBeNull()
  })

  it('returns null when only No Project exists', () => {
    const projects = [makeProject({ id: 'no-project', is_no_project: true })]
    expect(pickMostRecentRealProject(projects)).toBeNull()
  })

  it('ignores No Project and returns the single real project', () => {
    const noProject = makeProject({ id: 'no-project', is_no_project: true })
    const real = makeProject({ id: 'real-1' })
    expect(pickMostRecentRealProject([noProject, real])).toEqual(real)
  })

  it('picks the most recently active real project', () => {
    const older = makeProject({ id: 'old', last_active_at: '2026-01-01T00:00:00Z' })
    const newer = makeProject({ id: 'new', last_active_at: '2026-06-01T00:00:00Z' })
    expect(pickMostRecentRealProject([older, newer])).toEqual(newer)
  })

  it('tie-breaks deterministically by timestamp regardless of input order', () => {
    const newer = makeProject({ id: 'new', last_active_at: '2026-06-01T00:00:00Z' })
    const older = makeProject({ id: 'old', last_active_at: '2026-01-01T00:00:00Z' })
    expect(pickMostRecentRealProject([newer, older])).toEqual(newer)
  })

  it('falls back to created_at when last_active_at is missing', () => {
    const a = makeProject({ id: 'a', last_active_at: '', created_at: '2026-01-01T00:00:00Z' })
    const b = makeProject({ id: 'b', last_active_at: '', created_at: '2026-05-01T00:00:00Z' })
    expect(pickMostRecentRealProject([a, b])).toEqual(b)
  })

  it('falls back to 0 for invalid timestamps without throwing', () => {
    const a = makeProject({ id: 'a', last_active_at: 'not-a-date', created_at: 'also-bad' })
    const b = makeProject({ id: 'b', last_active_at: '2026-05-01T00:00:00Z' })
    expect(pickMostRecentRealProject([a, b])).toEqual(b)
  })

  it('does not mutate the input array', () => {
    const projects = [
      makeProject({ id: 'old', last_active_at: '2026-01-01T00:00:00Z' }),
      makeProject({ id: 'new', last_active_at: '2026-06-01T00:00:00Z' }),
    ]
    pickMostRecentRealProject(projects)
    expect(projects.map((p) => p.id)).toEqual(['old', 'new'])
  })

  it('skips archived projects (ADR-169 D5) — the CODE-first default never lands in a read-only project', () => {
    const archived = makeProject({ id: 'arch', archived: true, last_active_at: '2026-08-01T00:00:00Z' })
    const live = makeProject({ id: 'live', last_active_at: '2026-01-01T00:00:00Z' })
    expect(pickMostRecentRealProject([archived, live])).toEqual(live)
  })

  it('returns null when every real project is archived', () => {
    const archived = makeProject({ id: 'arch', archived: true })
    expect(pickMostRecentRealProject([archived])).toBeNull()
  })
})

describe('pickStartupRestoreTarget', () => {
  it('returns null for an empty id', () => {
    const projects = [makeProject({ id: 'real-1' })]
    expect(pickStartupRestoreTarget(projects, '')).toBeNull()
  })

  it('returns null when the id is not in the list (project deleted while closed)', () => {
    const projects = [makeProject({ id: 'real-1' })]
    expect(pickStartupRestoreTarget(projects, 'deleted-project')).toBeNull()
  })

  it('returns the matching real project', () => {
    const a = makeProject({ id: 'a' })
    const b = makeProject({ id: 'b' })
    expect(pickStartupRestoreTarget([a, b], 'b')).toEqual(b)
  })

  it('returns the No Project entry when it matches (CHAT restore)', () => {
    const noProject = makeProject({ id: NO_PROJECT_ID, is_no_project: true })
    const real = makeProject({ id: 'real-1' })
    expect(pickStartupRestoreTarget([noProject, real], NO_PROJECT_ID)).toEqual(noProject)
  })

  it('skips an archived project (the backend already blanks the persisted id; this is the backstop)', () => {
    const archived = makeProject({ id: 'arch', archived: true })
    const live = makeProject({ id: 'live' })
    expect(pickStartupRestoreTarget([archived, live], 'arch')).toBeNull()
  })
})

// --- Hook-level startup restore flow ---

let root: Root | null = null
let container: HTMLDivElement | null = null

function Harness() {
  useProjectLoader()
  return null
}

function renderLoader(): void {
  container = document.createElement('div')
  document.body.appendChild(container)
  const r = createRoot(container)
  root = r
  act(() => {
    r.render(createElement(Harness))
  })
}

/** Give a fire-and-forget effect chain a chance to settle past a store write. */
async function flushMicrotasks(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve()
  })
}

beforeEach(() => {
  apiMocks.listProjects.mockReset()
  apiMocks.getLastActiveProjectID.mockReset()
  switchMocks.switchProjectWithState.mockReset()
  switchMocks.switchProjectWithState.mockResolvedValue(undefined)
  subscribeHandlers.clear()
  useProjectStore.setState({
    projects: null,
    activeProjectId: null,
    lastRealProjectId: null,
    createDialogOpen: false,
  })
  // Clear the per-project tab maps so each test starts from a known state.
  useGitPanelStore.setState({ activeTabByProject: {} })
  useUIStore.setState({ workspaceTabByProject: {} })
})

afterEach(() => {
  if (root) {
    const r = root
    root = null
    act(() => {
      r.unmount()
    })
  }
  container?.remove()
  container = null
})

describe('useProjectLoader — startup restore', () => {
  it('restores CHAT mode when No Project was active at exit', async () => {
    const noProject = makeProject({ id: NO_PROJECT_ID, is_no_project: true })
    const real = makeProject({ id: 'real-a', last_active_at: '2026-06-01T00:00:00Z' })
    apiMocks.listProjects.mockResolvedValue([noProject, real])
    apiMocks.getLastActiveProjectID.mockResolvedValue(NO_PROJECT_ID)

    renderLoader()

    await vi.waitFor(() => {
      expect(switchMocks.switchProjectWithState).toHaveBeenCalledWith(NO_PROJECT_ID)
    })
    expect(switchMocks.switchProjectWithState).toHaveBeenCalledTimes(1)
    expect(useProjectStore.getState().createDialogOpen).toBe(false)
  })

  it('restores the last active real project instead of the most recent one', async () => {
    const a = makeProject({ id: 'proj-a', last_active_at: '2026-06-01T00:00:00Z' })
    const b = makeProject({ id: 'proj-b', last_active_at: '2026-01-01T00:00:00Z' })
    apiMocks.listProjects.mockResolvedValue([a, b])
    apiMocks.getLastActiveProjectID.mockResolvedValue('proj-b')

    renderLoader()

    await vi.waitFor(() => {
      expect(switchMocks.switchProjectWithState).toHaveBeenCalledWith('proj-b')
    })
    expect(switchMocks.switchProjectWithState).toHaveBeenCalledTimes(1)
    expect(useProjectStore.getState().createDialogOpen).toBe(false)
  })

  it('falls back to the most recent real project when no last active id was persisted', async () => {
    // No Project carries the NEWEST timestamp to prove the CODE-first filter
    // still excludes it from the fallback.
    const noProject = makeProject({ id: NO_PROJECT_ID, is_no_project: true, last_active_at: '2026-07-01T00:00:00Z' })
    const older = makeProject({ id: 'old', last_active_at: '2026-01-01T00:00:00Z' })
    const newer = makeProject({ id: 'new', last_active_at: '2026-06-01T00:00:00Z' })
    apiMocks.listProjects.mockResolvedValue([noProject, older, newer])
    apiMocks.getLastActiveProjectID.mockResolvedValue('')

    renderLoader()

    await vi.waitFor(() => {
      expect(switchMocks.switchProjectWithState).toHaveBeenCalledWith('new')
    })
    expect(switchMocks.switchProjectWithState).toHaveBeenCalledTimes(1)
  })

  it('falls back to the most recent real project when the last active project was deleted', async () => {
    const a = makeProject({ id: 'proj-a', last_active_at: '2026-06-01T00:00:00Z' })
    apiMocks.listProjects.mockResolvedValue([a])
    apiMocks.getLastActiveProjectID.mockResolvedValue('deleted-project')

    renderLoader()

    await vi.waitFor(() => {
      expect(switchMocks.switchProjectWithState).toHaveBeenCalledWith('proj-a')
    })
    expect(switchMocks.switchProjectWithState).toHaveBeenCalledTimes(1)
  })

  it('falls back to CODE-first when CHAT was active but No Project is missing from the list', async () => {
    const a = makeProject({ id: 'proj-a', last_active_at: '2026-06-01T00:00:00Z' })
    apiMocks.listProjects.mockResolvedValue([a])
    apiMocks.getLastActiveProjectID.mockResolvedValue(NO_PROJECT_ID)

    renderLoader()

    await vi.waitFor(() => {
      expect(switchMocks.switchProjectWithState).toHaveBeenCalledWith('proj-a')
    })
  })

  it('opens the Create Project dialog when nothing was persisted and no real project exists', async () => {
    const noProject = makeProject({ id: NO_PROJECT_ID, is_no_project: true })
    apiMocks.listProjects.mockResolvedValue([noProject])
    apiMocks.getLastActiveProjectID.mockResolvedValue('')

    renderLoader()

    await vi.waitFor(() => {
      expect(useProjectStore.getState().createDialogOpen).toBe(true)
    })
    expect(switchMocks.switchProjectWithState).not.toHaveBeenCalled()
  })

  it('does not block startup when the last-active RPC fails', async () => {
    const a = makeProject({ id: 'proj-a', last_active_at: '2026-06-01T00:00:00Z' })
    const b = makeProject({ id: 'proj-b', last_active_at: '2026-01-01T00:00:00Z' })
    apiMocks.listProjects.mockResolvedValue([a, b])
    apiMocks.getLastActiveProjectID.mockRejectedValue(new Error('RPC unavailable'))

    renderLoader()

    // Startup continues with the CODE-first default despite the RPC failure.
    await vi.waitFor(() => {
      expect(switchMocks.switchProjectWithState).toHaveBeenCalledWith('proj-a')
    })
    expect(useProjectStore.getState().projects).toHaveLength(2)
    expect(useProjectStore.getState().createDialogOpen).toBe(false)
  })

  it('does not override a project the user activated while the last-active RPC was in flight', async () => {
    let releaseLastActive: ((id: string) => void) | undefined
    const gate = new Promise<string>((resolve) => {
      releaseLastActive = resolve
    })
    const a = makeProject({ id: 'proj-a', last_active_at: '2026-06-01T00:00:00Z' })
    const b = makeProject({ id: 'proj-b', last_active_at: '2026-01-01T00:00:00Z' })
    apiMocks.listProjects.mockResolvedValue([a, b])
    apiMocks.getLastActiveProjectID.mockImplementation(() => gate)

    renderLoader()
    await vi.waitFor(() => {
      expect(useProjectStore.getState().projects).toHaveLength(2)
    })

    // The user switches projects manually while the restore RPC is pending.
    act(() => {
      useProjectStore.getState().setActiveProjectId('proj-user')
    })
    releaseLastActive?.('proj-b')
    await flushMicrotasks()

    expect(switchMocks.switchProjectWithState).not.toHaveBeenCalled()
    expect(useProjectStore.getState().activeProjectId).toBe('proj-user')
  })

  it('does not query the last active id when a project is already active', async () => {
    useProjectStore.setState({ activeProjectId: 'proj-a' })
    const a = makeProject({ id: 'proj-a' })
    apiMocks.listProjects.mockResolvedValue([a])
    apiMocks.getLastActiveProjectID.mockResolvedValue('proj-b')

    renderLoader()

    await vi.waitFor(() => {
      expect(useProjectStore.getState().projects).toHaveLength(1)
    })
    await flushMicrotasks()
    expect(apiMocks.getLastActiveProjectID).not.toHaveBeenCalled()
    expect(switchMocks.switchProjectWithState).not.toHaveBeenCalled()
  })
})

describe('useProjectLoader — project:deleted cleanup', () => {
  it("drops the deleted project's entries from both maps, leaving other projects intact", async () => {
    apiMocks.listProjects.mockResolvedValue([])
    // Seed both per-project maps for two projects.
    useGitPanelStore.getState().setActiveTab('p1', 'changes')
    useGitPanelStore.getState().setActiveTab('p2', 'history')
    useUIStore.getState().setWorkspaceTab('p1', 'git')
    useUIStore.getState().setWorkspaceTab('p2', 'semantics')

    renderLoader()
    await flushMicrotasks()

    const onDeleted = subscribeHandlers.get('project:deleted')
    expect(onDeleted).toBeTypeOf('function')

    act(() => {
      onDeleted!('p1')
    })

    // The deleted project's tab entries are gone from both persisted maps...
    expect(useGitPanelStore.getState().activeTabByProject['p1']).toBeUndefined()
    expect(useUIStore.getState().workspaceTabByProject['p1']).toBeUndefined()
    // ...while every other project's entries are untouched.
    expect(useGitPanelStore.getState().activeTabByProject['p2']).toBe('history')
    expect(useUIStore.getState().workspaceTabByProject['p2']).toBe('semantics')
  })
})

describe('useProjectLoader — project:archived (ADR-169 D1)', () => {
  it('applies the event delta to the project store in both directions', async () => {
    apiMocks.listProjects.mockResolvedValue([
      makeProject({ id: 'p1', name: 'Alpha' }),
      makeProject({ id: 'p2', name: 'Beta' }),
    ])
    renderLoader()
    await flushMicrotasks()

    const onArchived = subscribeHandlers.get('project:archived')
    expect(onArchived).toBeTypeOf('function')

    act(() => {
      onArchived!({ id: 'p1', archived: true })
    })
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p1')?.archived).toBe(true)
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p2')?.archived).toBe(false)

    act(() => {
      onArchived!({ id: 'p1', archived: false })
    })
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p1')?.archived).toBe(false)
  })

  it('drops malformed payloads without touching the store', async () => {
    apiMocks.listProjects.mockResolvedValue([makeProject({ id: 'p1', name: 'Alpha' })])
    renderLoader()
    await flushMicrotasks()

    const onArchived = subscribeHandlers.get('project:archived')!
    act(() => {
      onArchived('not-an-object')
    })
    act(() => {
      onArchived({ id: 'p1' })
    })
    act(() => {
      onArchived({ id: 1, archived: true })
    })
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p1')?.archived).toBe(false)
  })
})

describe('useProjectLoader — archived startup restore', () => {
  it('falls back to the most recent LIVE project when the persisted last-active project is archived', async () => {
    const archived = makeProject({ id: 'arch', archived: true, last_active_at: '2026-08-01T00:00:00Z' })
    const live = makeProject({ id: 'live', last_active_at: '2026-01-01T00:00:00Z' })
    apiMocks.listProjects.mockResolvedValue([archived, live])
    // A stale list can still name the archived project even though the
    // backend blanks the id while archived — the frontend skips it too.
    apiMocks.getLastActiveProjectID.mockResolvedValue('arch')

    renderLoader()

    await vi.waitFor(() => {
      expect(switchMocks.switchProjectWithState).toHaveBeenCalledWith('live')
    })
    expect(switchMocks.switchProjectWithState).toHaveBeenCalledTimes(1)
  })
})
