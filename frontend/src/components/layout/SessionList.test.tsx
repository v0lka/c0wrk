// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { TooltipProvider } from '@/components/ui/tooltip'

// --- Mock the session API wrapper so tests never touch the Wails backend ---
const { apiMocks } = vi.hoisted(() => ({
  apiMocks: {
    createSession: vi.fn(),
    deleteSession: vi.fn(),
    archiveSession: vi.fn(),
    renameSession: vi.fn(),
    pinSession: vi.fn(),
    forkSession: vi.fn(),
  },
}))
vi.mock('@/api/sessions', () => apiMocks)
vi.mock('@/lib/logger', () => ({ logger: { error: vi.fn() } }))

// --- Mock the session store with a controllable state handle ---
type SessionRow = {
  id: string
  project_id: string
  name: string
  archived: boolean
  pinned: boolean
  last_active_at: string
  has_unfinished_task: boolean
}
const { sessionMocks } = vi.hoisted(() => ({
  sessionMocks: {
    sessions: null as SessionRow[] | null,
    activeSessionId: null as string | null,
    setActiveSessionId: vi.fn(),
    selectSession: vi.fn(),
    addSession: vi.fn(),
    removeSession: vi.fn(),
    updateSession: vi.fn(),
  },
}))
vi.mock('@/stores/sessionStore', () => {
  // `subscribe` is required by scheduledStore's module-level cross-store
  // wiring: SessionListItem renders the scheduled-session glyph, whose
  // import chain pulls scheduledStore (which subscribes to the session
  // store) into this module graph. `getState` serves scheduledStore's
  // selectScheduledTask (the mutual-exclusion session deselect).
  const useSessionStore = Object.assign(
    (selector: (s: typeof sessionMocks) => unknown) => selector(sessionMocks),
    { subscribe: () => () => {} },
  )
  ;(useSessionStore as unknown as { getState: () => typeof sessionMocks }).getState = () => sessionMocks
  return { useSessionStore }
})

// --- Mock the scheduled-task API (the SCHEDULED section's row actions) ---
const { scheduledApiMocks } = vi.hoisted(() => ({
  scheduledApiMocks: {
    getScheduledTasks: vi.fn(),
    pinScheduledTask: vi.fn(),
    renameScheduledTask: vi.fn(),
    deleteScheduledTask: vi.fn(),
  },
}))
vi.mock('@/api/scheduled', () => scheduledApiMocks)

// The runtime_error toast transport (useScheduledTaskActions failure paths) —
// jsdom has no Wails runtime, so the emit is mocked.
const { runtimeMocks } = vi.hoisted(() => ({ runtimeMocks: { emit: vi.fn() } }))
vi.mock('@/api/runtime', () => runtimeMocks)

// The session item reads live task state via the chat store + status indicator.
// Provide a no-op chat store so the indicator resolves to 'idle'. The creation
// gestures also seed the new session's confirmed-empty transcript through the
// store's action surface (ADR-091).
vi.mock('@/stores/chatStore', () => ({
  useChatStore: Object.assign(() => 'idle', {
    getState: () => ({ ensureEmptyTranscript: vi.fn() }),
  }),
}))

// --- Mock the session-transfer API (export/import RPCs + native pick) ---
const { transferMocks } = vi.hoisted(() => ({
  transferMocks: {
    pickSessionArchive: vi.fn(),
    inspectSessionArchive: vi.fn(),
    importSessionArchive: vi.fn(),
    exportSession: vi.fn(),
    defaultExportOptions: {
      include_images: true, include_terminal: false, include_bookmarks: false,
      include_suggestions: false, include_dumps: false,
      include_temp: false, include_plans: true, include_logs: false,
      include_workspace: true,
    },
  },
}))
vi.mock('@/api/sessionTransfer', () => transferMocks)

import { SessionList } from './SessionList'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useProjectStore } from '@/stores/projectStore'
import { useScheduledStore } from '@/stores/scheduledStore'
import { formatScheduledNextRun } from '@/lib/formatters'
import type { ScheduledTaskInfo } from '@/types/models'

function makeSession(overrides: Partial<SessionRow> = {}): SessionRow {
  return {
    id: 's1',
    project_id: 'proj-1',
    name: 'Session One',
    archived: false,
    pinned: false,
    last_active_at: new Date(Date.now() - 60_000).toISOString(),
    has_unfinished_task: false,
    ...overrides,
  }
}

/** A scheduled-task record for the SCHEDULED section (driven through the
 *  REAL scheduledStore — the component consumes its hooks directly). */
function makeTask(overrides: Partial<ScheduledTaskInfo> = {}): ScheduledTaskInfo {
  return {
    id: 't1',
    project_id: '__no_project__',
    name: 'Nightly review',
    message_text: 'Review the diff and summarize',
    next_run_at: new Date(Date.now() + 3600_000).toISOString(),
    recurrence: undefined,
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

/** Load the SCHEDULED section's data into the real scheduledStore. */
function loadTasks(tasks: ScheduledTaskInfo[]): void {
  act(() => {
    useScheduledStore.getState().applyTasks('__no_project__', tasks)
  })
}

function render(ui: React.ReactNode): { root: Root; container: HTMLElement } {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  mountedRoots.push(root)
  act(() => {
    root.render(<TooltipProvider>{ui}</TooltipProvider>)
  })
  return { root, container }
}

// Roots are tracked so the afterEach cleanup can unmount them — the export/
// import dialogs portal into document.body, and a leftover open dialog from
// one test would bleed into the next test's document-level assertions.
const mountedRoots: Root[] = []

async function settle(turns = 3) {
  await act(async () => {
    for (let i = 0; i < turns; i++) await Promise.resolve()
  })
}

// The No Project pseudo-project entry (CHAT mode) and a real project whose
// NAME matches the fixture archive's source project — with a choose-or-create
// dialog the name-match would preselect it, so a fixed-target import landing
// in No Project proves the fixed target wins.
const NO_PROJECT = {
  id: '__no_project__',
  name: 'No Project',
  workspace_path: '',
  is_external: false,
  is_no_project: true,
  archived: false,
  created_at: '2026-01-01T00:00:00Z',
  last_active_at: '2026-01-01T00:00:00Z',
}
const MATCHING_REAL_PROJECT = {
  id: 'p-real',
  name: 'Archive Project',
  workspace_path: '/ws/p-real',
  is_external: false,
  is_no_project: false,
  archived: false,
  created_at: '2026-01-01T00:00:00Z',
  last_active_at: '2026-01-01T00:00:00Z',
}

const INSPECT = {
  schema_version: 1,
  source_project_name: 'Archive Project',
  session_name: 'Archived Session',
  session_created_at: '2026-01-01T00:00:00Z',
  session_last_active_at: '2026-01-02T00:00:00Z',
  model: 'm',
  family: 'f',
  counts: { messages: 3, tasks: 1 },
  options: {
    include_images: true, include_terminal: false, include_bookmarks: false,
    include_suggestions: false, include_dumps: false,
    include_temp: false, include_plans: true, include_logs: false,
    include_workspace: false,
  },
}

beforeEach(() => {
  vi.clearAllMocks()
  sessionMocks.sessions = []
  sessionMocks.activeSessionId = null
  // The SCHEDULED section reads the REAL scheduledStore — start every test
  // from the empty store (a previous test's loaded list must not leak).
  useScheduledStore.getState().reset()
  // The experimental gate defaults to off and the project store to its
  // initial (unloaded) shape — the same environment the pre-gate tests were
  // written against. Individual gate-on tests opt in via setState.
  useExperimentalStore.setState({ enabled: false, loaded: true })
  useProjectStore.setState({ projects: null, activeProjectId: null, lastRealProjectId: null, createDialogOpen: false })
})

afterEach(() => {
  act(() => {
    for (const r of mountedRoots) r.unmount()
  })
  mountedRoots.length = 0
  document.body.innerHTML = ''
})

describe('SessionList', () => {
  it('renders the loading skeleton instead of the empty text while sessions are not loaded (null sentinel)', () => {
    sessionMocks.sessions = null
    const { container } = render(<SessionList />)

    const status = container.querySelector('[role="status"]')
    expect(status).not.toBeNull()
    expect(status?.getAttribute('aria-label')).toBe('Loading sessions')
    // Skeleton rows are pulsing placeholders, not the empty-state copy.
    expect(status?.querySelectorAll('.animate-pulse').length).toBeGreaterThan(0)
    expect(container.textContent).not.toContain('No sessions yet')
  })

  it('keeps the "No sessions yet" empty state for a genuinely empty loaded list', () => {
    sessionMocks.sessions = []
    const { container } = render(<SessionList />)

    expect(container.querySelector('[role="status"]')).toBeNull()
    expect(container.textContent).toContain('No sessions yet')
  })

  it('renders sessions from the store as flat rows', () => {
    sessionMocks.sessions = [
      makeSession({ id: 's1', name: 'Alpha' }),
      makeSession({ id: 's2', name: 'Beta' }),
    ]
    const { container } = render(<SessionList />)

    // Flat rows are div[role="button"] elements (SessionItem variant="flat").
    // The rows used to be matched as untitled <button>s; every button now
    // carries a native title (button-title guard), so the selector keys off
    // the row role instead.
    const rows = container.querySelectorAll('[role="button"]')
    const names = Array.from(container.querySelectorAll('span'))
      .map((s) => s.textContent ?? '')
      .filter((t) => t === 'Alpha' || t === 'Beta')
    expect(names).toContain('Alpha')
    expect(names).toContain('Beta')
    expect(rows.length).toBeGreaterThan(0)
  })

  it('the "New" header button calls createSession', async () => {
    apiMocks.createSession.mockResolvedValue(makeSession({ id: 'new', name: 'New' }))
    const { container } = render(<SessionList />)

    const newBtn = Array.from(container.querySelectorAll('button')).find(
      (b) => (b.textContent ?? '').toLowerCase().includes('new'),
    ) as HTMLButtonElement | undefined
    expect(newBtn).toBeTruthy()

    await act(async () => {
      newBtn!.click()
    })
    expect(apiMocks.createSession).toHaveBeenCalledTimes(1)
    expect(sessionMocks.addSession).toHaveBeenCalledTimes(1)
    // A created session becomes the visible active one — an explicit
    // activation persisted under its owning project (see selectSession).
    expect(sessionMocks.selectSession).toHaveBeenCalledWith('new', 'proj-1')
  })

  it('does not render the search box until there are ≥ 5 sessions', () => {
    sessionMocks.sessions = [makeSession({ id: 's1' })]
    const { container } = render(<SessionList />)
    const search = container.querySelector('input[placeholder*="Search"]')
    expect(search).toBeNull()
  })

  it('renders the search box once there are ≥ 5 sessions', () => {
    sessionMocks.sessions = Array.from({ length: 5 }, (_, i) =>
      makeSession({ id: `s${i}`, name: `Session ${i}` }),
    )
    const { container } = render(<SessionList />)
    const search = container.querySelector('input[placeholder*="Search"]')
    expect(search).not.toBeNull()
  })

  it('marks the active session with aria-current', () => {
    sessionMocks.sessions = [
      makeSession({ id: 's1', name: 'Active' }),
      makeSession({ id: 's2', name: 'Other' }),
    ]
    sessionMocks.activeSessionId = 's1'
    const { container } = render(<SessionList />)
    const active = container.querySelector('[aria-current="true"]')
    expect(active).toBeTruthy()
    expect(active?.textContent ?? '').toContain('Active')
  })
})

describe('SessionList export/import (experimental gate, ADR-143)', () => {
  it('gate on: every row — active and archived — offers the Export hover action', async () => {
    useExperimentalStore.setState({ enabled: true })
    useProjectStore.setState({ projects: [NO_PROJECT], activeProjectId: NO_PROJECT.id })
    sessionMocks.sessions = [
      makeSession({ id: 's1', name: 'Alpha', project_id: '__no_project__' }),
      makeSession({ id: 's2', name: 'Old', project_id: '__no_project__', archived: true }),
    ]
    const { container } = render(<SessionList />)

    // The active row offers Export immediately; the archived row lives in
    // the collapsed Archived section — expanding it reveals its own action.
    expect(container.querySelectorAll('button[title="Export session"]').length).toBe(1)
    const archivedToggle = Array.from(container.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').includes('Archived (1)'),
    )
    expect(archivedToggle).toBeTruthy()
    await act(async () => {
      archivedToggle!.click()
    })
    expect(container.querySelectorAll('button[title="Export session"]').length).toBe(2)
  })

  it('gate off: neither the Export row action nor the Import header button renders', () => {
    sessionMocks.sessions = [
      makeSession({ id: 's1', name: 'Alpha', project_id: '__no_project__' }),
      makeSession({ id: 's2', name: 'Old', project_id: '__no_project__', archived: true }),
    ]
    const { container } = render(<SessionList />)

    expect(container.querySelectorAll('button[title="Export session"]').length).toBe(0)
    expect(container.querySelector('button[title="Import a session archive"]')).toBeNull()
    // Neither dialog surface renders either.
    expect(document.body.textContent).not.toContain('Export session')
    expect(document.body.textContent).not.toContain('Import session')
  })

  it("gate on: clicking a row's Export action opens the export dialog for that session", async () => {
    useExperimentalStore.setState({ enabled: true })
    useProjectStore.setState({ projects: [NO_PROJECT], activeProjectId: NO_PROJECT.id })
    sessionMocks.sessions = [makeSession({ id: 's1', name: 'Alpha', project_id: '__no_project__' })]
    const { container } = render(<SessionList />)

    const exportBtn = container.querySelector<HTMLButtonElement>('button[title="Export session"]')!
    await act(async () => {
      exportBtn.click()
    })
    // The dialog portals to document.body and is keyed to the row's session.
    expect(document.body.textContent).toContain('Export session')
    expect(document.body.textContent).toContain('Alpha')
  })

  it('gate on: Import opens fixed to No Project and a successful import selects the imported session', async () => {
    useExperimentalStore.setState({ enabled: true })
    useProjectStore.setState({ projects: [NO_PROJECT, MATCHING_REAL_PROJECT], activeProjectId: NO_PROJECT.id })
    sessionMocks.sessions = []
    transferMocks.pickSessionArchive.mockResolvedValue('/tmp/a.zip')
    transferMocks.inspectSessionArchive.mockResolvedValue(INSPECT)
    transferMocks.importSessionArchive.mockResolvedValue({ session_id: 'imp-1', warnings: [] })
    const { container } = render(<SessionList />)

    const importBtn = container.querySelector<HTMLButtonElement>('button[title="Import a session archive"]')!
    await act(async () => {
      importBtn.click()
      await Promise.resolve()
    })
    await settle()
    // Review phase with the fixed target: the choose-or-create picker is
    // gone — even though the archive's source name matches a real project.
    expect(document.querySelector('#session-import-target')).toBeNull()
    expect(document.body.textContent).toContain('Archived Session')

    await act(async () => {
      // Scope to the dialog portal — the header's Import entry (still in the
      // container) would otherwise match first in document order.
      const importSubmit = Array.from(
        document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button'),
      ).find((b) => b.textContent?.trim() === 'Import')!
      importSubmit.click()
      await Promise.resolve()
    })
    await settle()
    // The import lands in No Project — the caller-fixed target, not the
    // name-matched real project — and the fresh session becomes active.
    // The archive carries no workspace part, so the selection payload is
    // exactly the archive's manifest options.
    expect(transferMocks.importSessionArchive).toHaveBeenCalledWith('/tmp/a.zip', '__no_project__', INSPECT.options)
    expect(sessionMocks.selectSession).toHaveBeenCalledWith('imp-1', '__no_project__')
  })
})

describe('SessionList — SCHEDULED section (CHAT)', () => {
  it('offers retry even without tasks and shows loading until the No Project list arrives', async () => {
    useProjectStore.setState({ projects: [NO_PROJECT], activeProjectId: NO_PROJECT.id })
    useScheduledStore.getState().setError('list offline')
    let resolve!: (tasks: ScheduledTaskInfo[]) => void
    scheduledApiMocks.getScheduledTasks.mockReturnValueOnce(new Promise<ScheduledTaskInfo[]>((done) => { resolve = done }))
    const { container } = render(<SessionList />)
    const error = container.querySelector('[data-testid="scheduled-tasks-error"]')!
    expect(error.textContent).toContain('list offline')
    act(() => error.querySelector('button')!.click())
    const pending = container.textContent
    await act(async () => resolve([makeTask({ name: 'Recovered task' })]))
    expect(scheduledApiMocks.getScheduledTasks).toHaveBeenCalledWith(NO_PROJECT.id)
    expect(pending).toContain('Loading scheduled tasks')
    expect(pending).not.toContain('list offline')
    expect(container.textContent).toContain('Recovered task')
    expect(container.textContent).not.toContain('Loading scheduled tasks')
    expect(container.querySelector('[data-testid="scheduled-tasks-error"]')).toBeNull()
  })

  function sectionButton(container: HTMLElement, label: string): HTMLButtonElement {
    const button = Array.from(container.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').startsWith(label),
    )
    expect(button, `section header "${label}"`).toBeTruthy()
    return button as HTMLButtonElement
  }

  /** A scheduled-task row: the div[role=button] carrying the task name. */
  function taskRow(container: HTMLElement, name: string): HTMLElement {
    const row = Array.from(container.querySelectorAll('[role="button"]')).find((r) =>
      (r.textContent ?? '').includes(name),
    )
    expect(row, `task row "${name}"`).toBeTruthy()
    return row as HTMLElement
  }

  it('renders the SCHEDULED section (expanded by default) before the Archived section', () => {
    sessionMocks.sessions = [
      makeSession({ id: 's1', name: 'Alpha' }),
      makeSession({ id: 's2', name: 'Old', archived: true }),
    ]
    const task = makeTask()
    loadTasks([task])
    const { container } = render(<SessionList />)

    const scheduled = sectionButton(container, 'Scheduled (1)')
    const archived = sectionButton(container, 'Archived (1)')
    // SCHEDULED sits BEFORE Archived in DOM order.
    expect(scheduled.compareDocumentPosition(archived) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()

    // Expanded by default: the row (name + kind glyph + next firing) renders
    // without touching the header.
    const row = taskRow(container, 'Nightly review')
    expect(row.querySelector('svg.lucide-clock')).not.toBeNull()
    expect(container.textContent).toContain(formatScheduledNextRun(task.next_run_at))
    // The archive still starts collapsed.
    expect(container.textContent).not.toContain('Old')
  })

  it('hides the SCHEDULED section when the project has no tasks', () => {
    sessionMocks.sessions = [makeSession({ id: 's1', name: 'Alpha' })]
    const { container } = render(<SessionList />)

    expect(Array.from(container.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').startsWith('Scheduled'),
    )).toBeUndefined()
  })

  it('renders the Repeat glyph and the pinned badge for a recurring pinned task', () => {
    loadTasks([makeTask({ recurrence: { kind: 'daily', time: '09:00' }, pinned: true })])
    const { container } = render(<SessionList />)

    const row = taskRow(container, 'Nightly review')
    expect(row.querySelector('svg.lucide-repeat')).not.toBeNull()
    expect(row.querySelector('svg.lucide-clock')).toBeNull()
    expect(row.querySelector('svg.lucide-pin')).not.toBeNull()
  })

  it('collapses and expands through the section header', async () => {
    loadTasks([makeTask()])
    const { container } = render(<SessionList />)

    const header = sectionButton(container, 'Scheduled (1)')
    expect(container.textContent).toContain('Nightly review')
    await act(async () => {
      header.click()
    })
    expect(container.textContent).not.toContain('Nightly review')
    await act(async () => {
      header.click()
    })
    expect(container.textContent).toContain('Nightly review')
  })

  it('clicking a task row selects the task (opens the detail view) and deselects the session', async () => {
    sessionMocks.sessions = [makeSession({ id: 's1', name: 'Alpha' })]
    sessionMocks.activeSessionId = 's1'
    loadTasks([makeTask()])
    const { container } = render(<SessionList />)

    await act(async () => {
      taskRow(container, 'Nightly review').click()
    })
    expect(useScheduledStore.getState().activeScheduledTaskId).toBe('t1')
    // Mutual exclusion: opening a task's view deselects the active session
    // (in memory — the persisted saved session survives).
    expect(sessionMocks.setActiveSessionId).toHaveBeenCalledWith(null)
  })

  it('marks the row of the active task with aria-current', async () => {
    loadTasks([makeTask()])
    const { container } = render(<SessionList />)
    await act(async () => {
      useScheduledStore.getState().selectScheduledTask('t1')
    })

    const row = taskRow(container, 'Nightly review')
    expect(row.getAttribute('aria-current')).toBe('true')
  })

  it('the Pin action calls the pin RPC with the target state', async () => {
    loadTasks([makeTask()])
    scheduledApiMocks.pinScheduledTask.mockResolvedValue(undefined)
    const { container } = render(<SessionList />)

    await act(async () => {
      taskRow(container, 'Nightly review')
        .querySelector<HTMLButtonElement>('button[title="Pin"]')!
        .click()
    })
    expect(scheduledApiMocks.pinScheduledTask).toHaveBeenCalledWith('t1', true)
    // No local echo — the list refresh rides the scheduled:changed event.
    expect(useScheduledStore.getState().tasks[0]?.pinned).toBe(false)

    // The refresh lands (the event-driven refetch the RPC triggers): the
    // updated list re-renders the row — the pin badge shows and the action
    // flips to Unpin.
    loadTasks([makeTask({ pinned: true })])
    const refreshed = taskRow(container, 'Nightly review')
    expect(refreshed.querySelector('svg.lucide-pin')).not.toBeNull()
    expect(refreshed.querySelector('button[title="Unpin"]')).not.toBeNull()
  })

  it('the Delete action calls the delete RPC', async () => {
    loadTasks([makeTask()])
    scheduledApiMocks.deleteScheduledTask.mockResolvedValue(undefined)
    const { container } = render(<SessionList />)

    await act(async () => {
      taskRow(container, 'Nightly review')
        .querySelector<HTMLButtonElement>('button[title="Delete"]')!
        .click()
    })
    expect(scheduledApiMocks.deleteScheduledTask).toHaveBeenCalledWith('t1')
  })

  it('a failed action surfaces the runtime_error toast instead of a dead click', async () => {
    loadTasks([makeTask()])
    scheduledApiMocks.deleteScheduledTask.mockRejectedValue(new Error('boom'))
    const { container } = render(<SessionList />)

    await act(async () => {
      taskRow(container, 'Nightly review')
        .querySelector<HTMLButtonElement>('button[title="Delete"]')!
        .click()
    })
    await settle()
    expect(runtimeMocks.emit).toHaveBeenCalledWith('runtime_error', {
      id: expect.any(String),
      message: expect.stringContaining('Failed to delete "Nightly review": boom'),
    })
  })

  it('Rename swaps the row for an editor and Enter commits the rename RPC', async () => {
    loadTasks([makeTask()])
    scheduledApiMocks.renameScheduledTask.mockResolvedValue(undefined)
    const { container } = render(<SessionList />)

    await act(async () => {
      taskRow(container, 'Nightly review')
        .querySelector<HTMLButtonElement>('button[title="Rename"]')!
        .click()
    })
    const input = container.querySelector('input')
    expect(input).not.toBeNull()
    expect(container.textContent).not.toContain('Nightly review')

    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
    await act(async () => {
      setter!.call(input!, 'Morning brief')
      input!.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => {
      input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    })
    await settle()
    expect(scheduledApiMocks.renameScheduledTask).toHaveBeenCalledWith('t1', 'Morning brief')
    // The editor cleared — the row is back (with the old name: the refresh
    // rides the event, never a local echo).
    expect(container.querySelector('input')).toBeNull()
    expect(container.textContent).toContain('Nightly review')
  })

  it('the section follows the search filter by task name', () => {
    sessionMocks.sessions = Array.from({ length: 5 }, (_, i) =>
      makeSession({ id: `s${i}`, name: `Session ${i}` }),
    )
    loadTasks([makeTask({ name: 'Nightly review' }), makeTask({ id: 't2', name: 'Weekly report' })])
    const { container } = render(<SessionList />)

    const search = container.querySelector<HTMLInputElement>('input[placeholder*="Search"]')!
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
    act(() => {
      setter!.call(search, 'nightly')
      search.dispatchEvent(new Event('input', { bubbles: true }))
    })

    expect(sectionButton(container, 'Scheduled (1)')).toBeTruthy()
    expect(container.textContent).toContain('Nightly review')
    expect(container.textContent).not.toContain('Weekly report')
    // The sessions all filtered out — but the matching task keeps the list
    // from reading as a total miss.
    expect(container.textContent).toContain('No matching sessions')
  })
})
