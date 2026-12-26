// @vitest-environment jsdom
//
// Unit tests for useProjectArchiveActions — the shared frontend path for the
// backend's ArchiveProject toggle (ADR-169 D1): the RPC, the store delta,
// the visible-failure toast, the reconcile switch that re-establishes the
// backend's active-project marker after an active project is unarchived, and
// the guaranteed session-list re-read that repopulates the sidebar after the
// switch (instead of trusting the sessions:changed debounce to win the race
// against the switch chain).
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { archiveProjectMock, emitMock, switchProjectWithStateMock, listSessionsMock, logErrorMock, logWarnMock } = vi.hoisted(() => ({
  archiveProjectMock: vi.fn(),
  emitMock: vi.fn(),
  switchProjectWithStateMock: vi.fn<(id: string) => Promise<void>>(),
  listSessionsMock: vi.fn<() => Promise<SessionInfo[]>>(),
  logErrorMock: vi.fn(),
  logWarnMock: vi.fn(),
}))

vi.mock('@/api/projects', () => ({ archiveProject: archiveProjectMock }))
vi.mock('@/api/sessions', () => ({ listSessions: listSessionsMock }))
vi.mock('@/api/runtime', () => ({ emit: emitMock }))
vi.mock('@/hooks/useProjectSwitchState', () => ({
  useProjectSwitchState: () => switchProjectWithStateMock,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: logErrorMock, warn: logWarnMock, info: vi.fn(), debug: vi.fn() },
}))

import { useProjectArchiveActions, type ProjectArchiveActions } from './useProjectArchiveActions'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import { issueSessionListFetch } from '@/hooks/useSessionLoader'
import type { ProjectInfo, SessionInfo } from '@/types/models'

function makeProject(overrides: Partial<ProjectInfo> & { id: string }): ProjectInfo {
  return {
    name: overrides.name ?? `Project ${overrides.id}`,
    workspace_path: '/tmp',
    is_external: false,
    is_no_project: false,
    archived: overrides.archived ?? false,
    created_at: '2026-01-01T00:00:00Z',
    last_active_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

function makeSession(overrides: Partial<SessionInfo> & { id: string }): SessionInfo {
  return {
    project_id: 'p1',
    name: `Session ${overrides.id}`,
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
    ...overrides,
  }
}

let captured: ProjectArchiveActions | null = null
let root: Root | null = null
let container: HTMLDivElement | null = null

function Harness() {
  captured = useProjectArchiveActions()
  return null
}

function projectFlag(id: string): boolean | undefined {
  return useProjectStore.getState().projects?.find((p) => p.id === id)?.archived
}

beforeEach(() => {
  vi.clearAllMocks()
  switchProjectWithStateMock.mockResolvedValue(undefined)
  archiveProjectMock.mockResolvedValue(undefined)
  listSessionsMock.mockResolvedValue([])
  captured = null
  useProjectStore.setState({
    projects: [makeProject({ id: 'p1', name: 'Alpha' }), makeProject({ id: 'p2', name: 'Beta' })],
    activeProjectId: 'p1',
    lastRealProjectId: 'p1',
  })
  // Start every test from a determinate (empty) session list: the
  // repopulation assertions below prove the gesture's own re-read applies.
  useSessionStore.setState({ sessions: [], activeSessionId: null })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(<Harness />)
  })
})

afterEach(() => {
  act(() => {
    root?.unmount()
  })
  root = null
  if (container) container.remove()
  document.body.innerHTML = ''
})

describe('useProjectArchiveActions — archive', () => {
  it('issues the toggle RPC and flips the store flag on', async () => {
    await act(async () => {
      await captured!.archive('p1', 'Alpha')
    })

    expect(archiveProjectMock).toHaveBeenCalledWith('p1')
    expect(projectFlag('p1')).toBe(true)
    expect(emitMock).not.toHaveBeenCalled()
    expect(logErrorMock).not.toHaveBeenCalled()
  })

  it('surfaces a worktree-gate refusal through the runtime_error toast, verbatim, and keeps the project live', async () => {
    const refusal = new Error(
      'project still contains managed worktrees; remove them explicitly before deleting the project',
    )
    archiveProjectMock.mockRejectedValueOnce(refusal)

    await act(async () => {
      await captured!.archive('p1', 'Alpha')
    })

    // Nothing archived; the click never feels dead — the toast carries the
    // backend's verbatim reason so the user knows what to release first.
    expect(projectFlag('p1')).toBe(false)
    expect(emitMock).toHaveBeenCalledTimes(1)
    const [event, payload] = emitMock.mock.calls[0]!
    expect(event).toBe('runtime_error')
    expect((payload as { message: string }).message).toContain('Failed to archive "Alpha":')
    expect((payload as { message: string }).message).toContain(
      'project still contains managed worktrees',
    )
    expect(logErrorMock).toHaveBeenCalled()
  })
})

describe('useProjectArchiveActions — unarchive', () => {
  it('flips the flag without a reconcile switch when the project is not the active one', async () => {
    await act(async () => {
      await captured!.unarchive('p2')
    })

    expect(archiveProjectMock).toHaveBeenCalledWith('p2')
    expect(projectFlag('p2')).toBe(false)
    expect(switchProjectWithStateMock).not.toHaveBeenCalled()
    // No reconcile switch ran — no repair re-read either.
    expect(listSessionsMock).not.toHaveBeenCalled()
  })

  it('re-establishes the backend active marker through the reconcile switch when the project IS active', async () => {
    // The backend cleared its active marker when this project was archived;
    // the frontend kept its (read-only) view. Unarchiving must reconcile.
    await act(async () => {
      await captured!.unarchive('p1')
    })

    expect(archiveProjectMock).toHaveBeenCalledWith('p1')
    expect(projectFlag('p1')).toBe(false)
    expect(switchProjectWithStateMock).toHaveBeenCalledWith('p1')
    expect(emitMock).not.toHaveBeenCalled()
  })

  it('guarantees the session-list repopulation after the reconcile switch (not the debounce race)', async () => {
    // The archive-time re-read emptied the list (the backend's active
    // marker was cleared); the debounced sessions:changed re-read serves
    // the backend's active project and can fire BEFORE the switch chain
    // restores the marker — applying the empty state with no later reload.
    // The gesture itself must re-read and apply the list.
    listSessionsMock.mockResolvedValue([makeSession({ id: 's1' }), makeSession({ id: 's2' })])

    await act(async () => {
      await captured!.unarchive('p1')
    })

    expect(switchProjectWithStateMock).toHaveBeenCalledWith('p1')
    expect(listSessionsMock).toHaveBeenCalledTimes(1)
    // The sidebar is repopulated — ADR-169 D1: "lists ... return exactly as
    // they were".
    expect(useSessionStore.getState().sessions?.map((s) => s.id)).toEqual(['s1', 's2'])
    expect(emitMock).not.toHaveBeenCalled()
    expect(logErrorMock).not.toHaveBeenCalled()
  })

  it('drops the repair re-read apply when a concurrent switch moved away mid-flight', async () => {
    listSessionsMock.mockResolvedValue([makeSession({ id: 's1' })])
    // The switch chain moved the user to another project while the repair
    // read was in flight: the new activation owns the session store.
    switchProjectWithStateMock.mockImplementation(async () => {
      useProjectStore.getState().setActiveProjectId('p2')
    })

    await act(async () => {
      await captured!.unarchive('p1')
    })

    expect(listSessionsMock).toHaveBeenCalledTimes(1)
    // The foreign list was NOT applied to the destination project's store.
    expect(useSessionStore.getState().sessions).toEqual([])
  })

  it('drops a superseded repair re-read (a newer session-list fetch owns the store)', async () => {
    // The repair read captures its fetch generation, then a NEWER fetch is
    // issued (the sessions:changed debounce firing after the switch, or a
    // project switch) before the result resolves — the stale result must
    // never clobber the newer fetch's list.
    listSessionsMock.mockImplementationOnce(() => {
      issueSessionListFetch()
      return Promise.resolve([makeSession({ id: 's1' })])
    })

    await act(async () => {
      await captured!.unarchive('p1')
    })

    expect(listSessionsMock).toHaveBeenCalledTimes(1)
    expect(useSessionStore.getState().sessions).toEqual([])
  })

  it('logs without toasting when the repair re-read itself fails; the unarchive stands', async () => {
    listSessionsMock.mockRejectedValueOnce(new Error('list rpc down'))

    await act(async () => {
      await captured!.unarchive('p1')
    })

    // The gesture succeeded — a failed repair read is not a failed
    // unarchive: no runtime_error toast (the next sessions:changed event
    // or project switch repopulates), just the visible warning.
    expect(emitMock).not.toHaveBeenCalled()
    expect(logWarnMock).toHaveBeenCalledWith(
      'Failed to re-read the session list after unarchive:',
      expect.any(Error),
    )
    expect(projectFlag('p1')).toBe(false)
    expect(useSessionStore.getState().sessions).toEqual([])
  })

  it('toasts and keeps the archived state when the unarchive RPC fails', async () => {
    useProjectStore.setState({
      projects: [makeProject({ id: 'p1', name: 'Alpha', archived: true }), makeProject({ id: 'p2' })],
    })
    archiveProjectMock.mockRejectedValueOnce(new Error('boom'))

    await act(async () => {
      await captured!.unarchive('p1')
    })

    expect(projectFlag('p1')).toBe(true)
    expect(emitMock).toHaveBeenCalledTimes(1)
    const [event, payload] = emitMock.mock.calls[0]!
    expect(event).toBe('runtime_error')
    expect((payload as { message: string }).message).toContain('Failed to unarchive project:')
    // A failed unarchive never runs the reconcile switch.
    expect(switchProjectWithStateMock).not.toHaveBeenCalled()
    expect(listSessionsMock).not.toHaveBeenCalled()
  })

  it('keeps the flipped flag and toasts a follow-up when only the reconcile switch fails', async () => {
    useProjectStore.setState({
      projects: [makeProject({ id: 'p1', name: 'Alpha', archived: true }), makeProject({ id: 'p2' })],
    })
    switchProjectWithStateMock.mockRejectedValueOnce(new Error('switch failed'))

    await act(async () => {
      await captured!.unarchive('p1')
    })

    // The flag flip succeeded — it is the truth; only the re-open failed.
    expect(projectFlag('p1')).toBe(false)
    expect(logErrorMock).toHaveBeenCalled()
    expect(emitMock).toHaveBeenCalledTimes(1)
    const [event, payload] = emitMock.mock.calls[0]!
    expect(event).toBe('runtime_error')
    expect((payload as { message: string }).message).toContain('select it in the project list')
    // The switch failed before the repair re-read — nothing to re-read.
    expect(listSessionsMock).not.toHaveBeenCalled()
  })
})
