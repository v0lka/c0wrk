// @vitest-environment jsdom
//
// Invariant under test: a project-select click is NEVER short-circuited
// locally — even when the clicked project is already the active one. The RPC
// must always be dispatched so the backend's idempotent switch path can
// re-emit `project:switched` and repair a frontend↔backend desync without an
// app restart (see ProjectSelector.handleSwitch and
// useProjectSwitchState.performSwitch's reconcile path).
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import type { ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { ProjectSelector } from './ProjectSelector'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useSessionWorkspaceStore } from '@/stores/sessionWorkspaceStore'
import { useGitPanelStore } from '@/stores/gitPanelStore'
import { useUIStore } from '@/stores/uiStore'
import type { ProjectInfo, SessionInfo } from '@/types/models'

const { switchProjectWithStateMock, deleteProjectMock, renameProjectMock, dropProjectSnapshotMock, archiveProjectMock, emitMock } = vi.hoisted(() => ({
  switchProjectWithStateMock: vi.fn<(id: string) => Promise<void>>(),
  deleteProjectMock: vi.fn<(id: string) => Promise<void>>(),
  renameProjectMock: vi.fn<(id: string, name: string) => Promise<void>>(),
  dropProjectSnapshotMock: vi.fn<(id: string) => void>(),
  archiveProjectMock: vi.fn<(id: string) => Promise<void>>(),
  emitMock: vi.fn(),
}))

vi.mock('@/hooks/useProjectSwitchState', () => ({
  useProjectSwitchState: () => switchProjectWithStateMock,
}))

// The snapshot cache is a module-level singleton; mock it so the delete path
// can be asserted without touching real store state.
vi.mock('@/lib/projectSnapshotCache', () => ({
  drop: dropProjectSnapshotMock,
}))

vi.mock('@/api/projects', () => ({
  renameProject: renameProjectMock,
  deleteProject: deleteProjectMock,
  archiveProject: archiveProjectMock,
}))

// The archive gesture's visible-failure channel — assert toasts without
// touching the runtime transport.
vi.mock('@/api/runtime', () => ({
  emit: emitMock,
}))

// The real logger writes expected error noise to the console for the failure
// branches; the component under test does not assert on logging.
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

// Keep the create dialog (and its own API imports) out of this render.
vi.mock('@/components/project/CreateProjectDialog', () => ({
  CreateProjectDialog: () => null,
}))

// ItemAction now carries a native `title` instead of a Radix Tooltip, so the
// real component renders fine without the app-root TooltipProvider — no mock
// needed. Delete buttons are located by `button[title="Delete"]`.

// Radix dropdown positioning observes the trigger with ResizeObserver, which
// jsdom does not provide.
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

function makeProject(id: string, name: string, archived = false): ProjectInfo {
  return {
    id,
    name,
    workspace_path: `/tmp/${id}`,
    is_external: false,
    is_no_project: false,
    archived,
    created_at: '2026-01-01T00:00:00Z',
    last_active_at: '2026-01-01T00:00:00Z',
  }
}

let activeRoot: Root | null = null

async function render(el: ReactNode): Promise<HTMLElement> {
  const container = document.createElement('div')
  document.body.replaceChildren(container)
  const root = createRoot(container)
  activeRoot = root
  await act(async () => {
    root.render(el)
  })
  return container
}

const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 0)) })

async function openMenu(container: HTMLElement): Promise<HTMLElement> {
  const trigger = container.querySelector<HTMLButtonElement>('button')!
  await act(async () => {
    trigger.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    await new Promise((r) => setTimeout(r, 10))
  })
  const menu = document.body.querySelector('[role="menu"]')
  expect(menu).not.toBeNull()
  return menu as HTMLElement
}

function menuItems(menu: HTMLElement): HTMLElement[] {
  return Array.from(menu.querySelectorAll<HTMLElement>('[role="menuitem"]'))
}

/** The ARCHIVED section header is a registered menu item — its text is
 *  `Archived (N)`; undefined when the section is not rendered. */
function archivedHeader(menu: HTMLElement): HTMLElement | undefined {
  return menuItems(menu).find((i) => i.textContent?.includes('Archived ('))
}

async function selectItem(item: HTMLElement): Promise<void> {
  await act(async () => {
    item.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    item.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
  await flush()
}

beforeEach(() => {
  vi.clearAllMocks()
  switchProjectWithStateMock.mockResolvedValue(undefined)
  archiveProjectMock.mockResolvedValue(undefined)
  useProjectStore.setState({
    projects: [makeProject('p1', 'Alpha'), makeProject('p2', 'Beta')],
    activeProjectId: 'p1',
    lastRealProjectId: 'p1',
  })
  // Clear the per-project tab maps so each test starts from a known state.
  useGitPanelStore.setState({ activeTabByProject: {} })
  useUIStore.setState({ workspaceTabByProject: {} })
})

afterEach(() => {
  if (activeRoot) {
    act(() => {
      activeRoot!.unmount()
    })
    activeRoot = null
  }
})

describe('ProjectSelector — switch invariant', () => {
  it('clicking the already-active project still calls switchProjectWithState', async () => {
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const active = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!

    await selectItem(active)

    // The active id is NOT filtered out locally — the RPC is always dispatched
    // so the backend can re-emit project:switched and repair desync.
    expect(switchProjectWithStateMock).toHaveBeenCalledTimes(1)
    expect(switchProjectWithStateMock).toHaveBeenCalledWith('p1')
  })

  it('clicking a different project calls switchProjectWithState with that id', async () => {
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const other = menuItems(menu).find((i) => i.textContent?.includes('Beta'))!

    await selectItem(other)

    expect(switchProjectWithStateMock).toHaveBeenCalledTimes(1)
    expect(switchProjectWithStateMock).toHaveBeenCalledWith('p2')
  })
})

describe('ProjectSelector — snapshot invalidation', () => {
  it('deleting a project drops its cached snapshot', async () => {
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const alphaRow = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!
    const deleteButton = alphaRow.querySelector<HTMLButtonElement>('button[title="Delete"]')!

    await selectItem(deleteButton)

    expect(deleteProjectMock).toHaveBeenCalledWith('p1')
    // The deleted project's in-memory snapshot must be dropped so a later
    // switch can never rehydrate a tree/session list for a gone project.
    expect(dropProjectSnapshotMock).toHaveBeenCalledWith('p1')
  })
})

describe('ProjectSelector — per-project tab cleanup', () => {
  it('deleting a project drops its entries from both maps, leaving other projects intact', async () => {
    // Seed both per-project maps for two projects.
    useGitPanelStore.getState().setActiveTab('p1', 'changes')
    useGitPanelStore.getState().setActiveTab('p2', 'history')
    useUIStore.getState().setWorkspaceTab('p1', 'git')
    useUIStore.getState().setWorkspaceTab('p2', 'semantics')

    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const alphaRow = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!
    const deleteButton = alphaRow.querySelector<HTMLButtonElement>('button[title="Delete"]')!

    await selectItem(deleteButton)

    expect(deleteProjectMock).toHaveBeenCalledWith('p1')
    // The deleted project's tab entries are gone from both persisted maps...
    expect(useGitPanelStore.getState().activeTabByProject['p1']).toBeUndefined()
    expect(useUIStore.getState().workspaceTabByProject['p1']).toBeUndefined()
    // ...while every other project's entries are untouched.
    expect(useGitPanelStore.getState().activeTabByProject['p2']).toBe('history')
    expect(useUIStore.getState().workspaceTabByProject['p2']).toBe('semantics')
  })
})

describe('ProjectSelector — per-session workspace-choice cleanup', () => {
  const makeSession = (id: string, projectId: string): SessionInfo => ({
    id,
    project_id: projectId,
    name: id,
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
  })

  beforeEach(() => {
    useSessionWorkspaceStore.setState({ choices: {}, consumingFor: null })
    useSessionStore.setState({ sessions: [], activeSessionId: null })
  })

  it('deleting a project drops the deleted sessions workspace choices, leaving other sessions intact', async () => {
    useSessionStore.setState({
      sessions: [makeSession('s-p1', 'p1'), makeSession('s-p2', 'p2')],
    })
    useSessionWorkspaceStore.getState().setChoice('s-p1', { kind: 'branch', branch: 'feat/x', createBranch: false, startPoint: '' })
    useSessionWorkspaceStore.getState().setChoice('s-p2', { kind: 'branch', branch: 'feat/y', createBranch: false, startPoint: '' })

    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const alphaRow = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!
    const deleteButton = alphaRow.querySelector<HTMLButtonElement>('button[title="Delete"]')!

    await selectItem(deleteButton)

    expect(deleteProjectMock).toHaveBeenCalledWith('p1')
    // The deleted project's sessions' transient choices are gone — a deleted
    // session can never send them, so the entries would go stale.
    expect(useSessionWorkspaceStore.getState().choices['s-p1']).toBeUndefined()
    // The surviving project's fresh sessions keep their choices.
    expect(useSessionWorkspaceStore.getState().choices['s-p2']).toEqual({
      kind: 'branch', branch: 'feat/y', createBranch: false, startPoint: '',
    })
  })
})

describe('ProjectSelector — ARCHIVED section (ADR-169 D1)', () => {
  it('renders archived projects in a collapsed ARCHIVED section with a count, separate from the active list', async () => {
    useProjectStore.setState({
      projects: [makeProject('p1', 'Alpha'), makeProject('p2', 'Beta', true)],
    })
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)

    // The active list holds the live project only...
    expect(menu.textContent).toContain('Alpha')
    // ...the archived one lives behind the section header, which carries the
    // count and stays COLLAPSED by default (the session selector's rule).
    const header = archivedHeader(menu)
    expect(header).toBeDefined()
    expect(header!.textContent).toContain('Archived (1)')
    expect(header!.getAttribute('aria-expanded')).toBe('false')
    expect(menu.textContent).not.toContain('Beta')
  })

  it('renders no ARCHIVED section when no project is archived', async () => {
    useProjectStore.setState({ projects: [makeProject('p1', 'Alpha')] })
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    expect(archivedHeader(menu)).toBeUndefined()
  })

  it('expands on header click and reveals the archived rows (muted, with the archived title)', async () => {
    useProjectStore.setState({
      projects: [makeProject('p1', 'Alpha'), makeProject('p2', 'Beta', true)],
    })
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)

    await selectItem(archivedHeader(menu)!)

    // The row is rendered and reachable; its title explains the read-only
    // state and the way out.
    const betaRow = menuItems(menu).find((i) => i.textContent?.includes('Beta'))
    expect(betaRow).toBeDefined()
    expect(betaRow!.getAttribute('title')).toContain('Archived project — unarchive it to open')
    expect(archivedHeader(menu)!.getAttribute('aria-expanded')).toBe('true')
  })

  it('clicking an archived project still dispatches the switch (the backend owns the refusal toast)', async () => {
    useProjectStore.setState({
      projects: [makeProject('p1', 'Alpha'), makeProject('p2', 'Beta', true)],
    })
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    await selectItem(archivedHeader(menu)!)

    const betaRow = menuItems(menu).find((i) => i.textContent?.includes('Beta'))!
    await selectItem(betaRow)

    // The always-reach-the-backend invariant: the backend refuses the switch
    // into an archived project with its own runtime_error toast — the click
    // must not be short-circuited (or silenced) client-side.
    expect(switchProjectWithStateMock).toHaveBeenCalledWith('p2')
  })

  it('a search (5+ projects) filters both lists and force-expands the ARCHIVED section', async () => {
    useProjectStore.setState({
      projects: [
        makeProject('p1', 'Alpha'),
        makeProject('p2', 'Beta'),
        makeProject('p3', 'Gamma'),
        makeProject('p4', 'Delta'),
        makeProject('p5', 'Epsilon', true),
      ],
    })
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)

    const input = menu.querySelector('input')!
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
      setter.call(input, 'eps')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })

    // The search force-expands the ARCHIVED section (matches inside a
    // collapsed one stay reachable) and narrows both lists to the match;
    // the header count follows the FILTERED set (never disagrees with rows).
    expect(archivedHeader(menu)!.getAttribute('aria-expanded')).toBe('true')
    expect(menu.textContent).toContain('Epsilon')
    expect(menu.textContent).not.toContain('Alpha')
    expect(archivedHeader(menu)!.textContent).toContain('Archived (1)')

    // A search that hides every archived row hides the section entirely.
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
      setter.call(input, 'alpha')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect(archivedHeader(menu)).toBeUndefined()
  })
})

describe('ProjectSelector — archive/unarchive actions', () => {
  it('archiving a live project arms the confirmation dialog with the honest copy; Cancel runs no RPC', async () => {
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const alphaRow = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!
    const archiveButton = alphaRow.querySelector<HTMLButtonElement>('button[title="Archive"]')!

    await selectItem(archiveButton)

    // The dialog (portaled into document.body) states the loss inventory.
    expect(document.body.textContent).toContain('Archive project?')
    expect(document.body.textContent).toContain(
      'images, dumps, step dumps and logs are lost and not recoverable',
    )
    expect(document.body.textContent).toContain('export a session before archiving')
    // The rebuildable part is named precisely — worktrees and the vector
    // index ONLY; the contradictory blanket "artifacts ... rebuild" claim
    // is gone (the purged disk-only artifacts never come back).
    expect(document.body.textContent).toContain(
      'The managed worktrees and the vector index are purged too, but they rebuild on demand after unarchive',
    )
    expect(document.body.textContent).not.toContain('artifacts and indices rebuild')
    // Nothing ran yet — the confirmation is the gate.
    expect(archiveProjectMock).not.toHaveBeenCalled()

    const cancel = Array.from(document.body.querySelectorAll('button')).find((b) => b.textContent === 'Cancel')!
    await act(async () => {
      cancel.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    expect(archiveProjectMock).not.toHaveBeenCalled()
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p1')?.archived).toBe(false)
  })

  it('confirming the dialog runs the archive RPC and flips the store flag', async () => {
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const alphaRow = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!
    const archiveButton = alphaRow.querySelector<HTMLButtonElement>('button[title="Archive"]')!

    await selectItem(archiveButton)
    const confirm = Array.from(document.body.querySelectorAll('button')).find((b) => b.textContent === 'Archive')!
    await act(async () => {
      confirm.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    expect(archiveProjectMock).toHaveBeenCalledWith('p1')
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p1')?.archived).toBe(true)
  })

  it('unarchiving an ARCHIVED section row runs the RPC directly — no confirmation', async () => {
    useProjectStore.setState({
      projects: [makeProject('p1', 'Alpha'), makeProject('p2', 'Beta', true)],
    })
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    await selectItem(archivedHeader(menu)!)

    const betaRow = menuItems(menu).find((i) => i.textContent?.includes('Beta'))!
    const unarchiveButton = betaRow.querySelector<HTMLButtonElement>('button[title="Unarchive"]')!

    await selectItem(unarchiveButton)
    await flush()

    // Unarchive is the non-destructive flag flip — it never asks.
    expect(document.body.textContent).not.toContain('Archive project?')
    expect(archiveProjectMock).toHaveBeenCalledWith('p2')
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p2')?.archived).toBe(false)
  })

  it('a failed archive (worktree release gate) surfaces the runtime_error toast; the flag never flips', async () => {
    archiveProjectMock.mockRejectedValueOnce(
      new Error('project still contains managed worktrees; remove them explicitly before deleting the project'),
    )
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const alphaRow = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!
    const archiveButton = alphaRow.querySelector<HTMLButtonElement>('button[title="Archive"]')!

    await selectItem(archiveButton)
    const confirm = Array.from(document.body.querySelectorAll('button')).find((b) => b.textContent === 'Archive')!
    await act(async () => {
      confirm.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    expect(archiveProjectMock).toHaveBeenCalledWith('p1')
    expect(useProjectStore.getState().projects?.find((p) => p.id === 'p1')?.archived).toBe(false)
    // The refusal is visible with its verbatim reason — not a dead click.
    expect(emitMock).toHaveBeenCalledWith(
      'runtime_error',
      expect.objectContaining({
        message: expect.stringContaining('project still contains managed worktrees'),
      }),
    )
  })
})

describe('ProjectSelector — delete fallback never targets an archived project (ADR-169 D5)', () => {
  it('deleting the active project falls back to the most recently active LIVE real project', async () => {
    // Beta is the most recently active remaining project, but it is
    // ARCHIVED: the backend's SwitchProject refuses archived targets, so
    // the fallback must skip it and land on the live Gamma instead of
    // dead-ending the UI on a read-only view.
    useProjectStore.setState({
      projects: [
        makeProject('p1', 'Alpha'),
        { ...makeProject('p2', 'Beta', true), last_active_at: '2026-03-01T00:00:00Z' },
        { ...makeProject('p3', 'Gamma'), last_active_at: '2026-02-01T00:00:00Z' },
      ],
      activeProjectId: 'p1',
    })
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const alphaRow = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!
    const deleteButton = alphaRow.querySelector<HTMLButtonElement>('button[title="Delete"]')!

    await selectItem(deleteButton)

    expect(deleteProjectMock).toHaveBeenCalledWith('p1')
    expect(switchProjectWithStateMock).toHaveBeenCalledTimes(1)
    expect(switchProjectWithStateMock).toHaveBeenCalledWith('p3')
  })

  it('with no live real project left, the fallback lands on No Project (CHAT)', async () => {
    const noProject = { ...makeProject('np', 'No Project'), is_no_project: true }
    useProjectStore.setState({
      projects: [makeProject('p1', 'Alpha'), noProject, makeProject('p2', 'Beta', true)],
      activeProjectId: 'p1',
    })
    const container = await render(<ProjectSelector />)
    const menu = await openMenu(container)
    const alphaRow = menuItems(menu).find((i) => i.textContent?.includes('Alpha'))!
    const deleteButton = alphaRow.querySelector<HTMLButtonElement>('button[title="Delete"]')!

    await selectItem(deleteButton)

    expect(deleteProjectMock).toHaveBeenCalledWith('p1')
    // No live real project remains — CHAT (No Project) is the usable state.
    expect(switchProjectWithStateMock).toHaveBeenCalledTimes(1)
    expect(switchProjectWithStateMock).toHaveBeenCalledWith('np')
  })
})