// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Mock everything the banner's shared unarchive gesture touches so the test
// never reaches the Wails backend: the ArchiveProject RPC, the runtime_error
// emitter, the reconcile switch hook, and the logger.
const { archiveProjectMock, emitMock, switchProjectWithStateMock, logErrorMock } = vi.hoisted(() => ({
  archiveProjectMock: vi.fn(),
  emitMock: vi.fn(),
  switchProjectWithStateMock: vi.fn<(id: string) => Promise<void>>(),
  logErrorMock: vi.fn(),
}))
vi.mock('@/api/projects', () => ({ archiveProject: archiveProjectMock }))
vi.mock('@/api/runtime', () => ({ emit: emitMock }))
vi.mock('@/hooks/useProjectSwitchState', () => ({
  useProjectSwitchState: () => switchProjectWithStateMock,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: logErrorMock, warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { ArchivedProjectBanner } from './ArchivedProjectBanner'
import { useProjectStore } from '@/stores/projectStore'
import type { ProjectInfo } from '@/types/models'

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

let root: Root | null = null

function render(el: React.ReactElement): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(el)
  })
  return container
}

describe('ArchivedProjectBanner', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    archiveProjectMock.mockResolvedValue(undefined)
    switchProjectWithStateMock.mockResolvedValue(undefined)
    useProjectStore.setState({
      projects: [makeProject({ id: 'p1', name: 'Alpha', archived: true })],
      activeProjectId: 'p1',
      lastRealProjectId: 'p1',
    })
    document.body.innerHTML = ''
    root = null
  })

  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    root = null
  })

  it('renders the project-archived message naming the project, with a Restore button', () => {
    const container = render(<ArchivedProjectBanner />)
    expect(container.textContent).toContain('Project "Alpha" is archived')
    expect(container.textContent).toContain('restore it to send messages')
    expect(container.querySelector('button')?.textContent).toContain('Restore')
  })

  it('falls back to a nameless copy when the active project cannot be resolved', () => {
    useProjectStore.setState({ activeProjectId: null })
    const container = render(<ArchivedProjectBanner />)
    expect(container.textContent).toContain('This project is archived')
  })

  it('Restore unarchives the ACTIVE project and reconciles the backend active marker', async () => {
    const container = render(<ArchivedProjectBanner />)
    const btn = container.querySelector('button') as HTMLButtonElement

    await act(async () => {
      btn.click()
    })

    // The backend ArchiveProject toggle flips the archived flag...
    expect(archiveProjectMock).toHaveBeenCalledWith('p1')
    // ...the store delta drops the banner (read-only mode ends)...
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p1')?.archived).toBe(false)
    // ...and the idempotent reconcile switch re-establishes the backend's
    // active-project state (cleared when the project was archived).
    expect(switchProjectWithStateMock).toHaveBeenCalledWith('p1')
  })

  it('disables the Restore button while the request is in flight', async () => {
    let resolveArchive: () => void = () => {}
    archiveProjectMock.mockReturnValueOnce(
      new Promise<void>((resolve) => {
        resolveArchive = resolve
      }),
    )
    const container = render(<ArchivedProjectBanner />)
    const btn = container.querySelector('button') as HTMLButtonElement

    act(() => {
      btn.click()
    })

    expect(btn.disabled).toBe(true)

    await act(async () => {
      resolveArchive()
      await Promise.resolve()
    })

    expect(btn.disabled).toBe(false)
  })

  it('keeps the banner up and toasts when the unarchive RPC fails', async () => {
    archiveProjectMock.mockRejectedValueOnce(new Error('boom'))
    const container = render(<ArchivedProjectBanner />)
    const btn = container.querySelector('button') as HTMLButtonElement

    await act(async () => {
      btn.click()
      await Promise.resolve()
      await Promise.resolve()
    })

    // The project stays archived (the banner stays truthful) and the failure
    // is visible through the app-wide toast, not just the console.
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p1')?.archived).toBe(true)
    expect(emitMock).toHaveBeenCalledTimes(1)
    expect(switchProjectWithStateMock).not.toHaveBeenCalled()
  })

  it('a missing active project id makes Restore a no-op', async () => {
    useProjectStore.setState({ activeProjectId: null })
    const container = render(<ArchivedProjectBanner />)
    const btn = container.querySelector('button') as HTMLButtonElement

    await act(async () => {
      btn.click()
    })

    expect(archiveProjectMock).not.toHaveBeenCalled()
  })
})
