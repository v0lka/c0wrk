// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { pickMock, inspectMock, importMock, createProjectMock, addProjectMock, storeState, defaultProjects } = vi.hoisted(() => {
  const projects = () => [
    { id: 'p1', name: 'Other', is_no_project: false },
    { id: 'p2', name: 'Archive Project', is_no_project: false },
    { id: '__no_project__', name: 'No Project', is_no_project: true },
  ]
  return {
    pickMock: vi.fn(),
    inspectMock: vi.fn(),
    importMock: vi.fn(),
    createProjectMock: vi.fn(),
    addProjectMock: vi.fn(),
    defaultProjects: projects,
    storeState: { projects: projects() as unknown[], addProject: undefined as unknown },
  }
})
vi.mock('@/api/sessionTransfer', () => ({
  pickSessionArchive: pickMock,
  inspectSessionArchive: inspectMock,
  importSessionArchive: importMock,
  defaultExportOptions: {
    include_images: true, include_terminal: false, include_bookmarks: false,
    include_suggestions: false, include_dumps: false,
    include_temp: false, include_plans: true, include_logs: false,
    include_workspace: true,
  },
}))
vi.mock('@/api/projects', () => ({
  createProject: createProjectMock,
}))
vi.mock('@/stores/projectStore', () => ({
  useProjectStore: (selector: (s: { projects: unknown[]; addProject: unknown }) => unknown) =>
    selector(storeState),
}))

import { SessionImportDialog } from './SessionImportDialog'

const mountedRoots: Root[] = []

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

function renderDialog(props: Partial<React.ComponentProps<typeof SessionImportDialog>> = {}): Root {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  mountedRoots.push(root)
  act(() => {
    root.render(
      <SessionImportDialog
        open
        onImported={() => {}}
        onOpenChange={() => {}}
        {...props}
      />,
    )
  })
  return root
}

function findButton(text: string): HTMLButtonElement | undefined {
  return Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.trim() === text)
}

function findSelect(): HTMLSelectElement | undefined {
  return document.querySelector<HTMLSelectElement>('select') ?? undefined
}

async function settle() {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
  })
}

beforeEach(() => {
  pickMock.mockReset()
  inspectMock.mockReset()
  importMock.mockReset()
  createProjectMock.mockReset()
  addProjectMock.mockReset()
  storeState.projects = defaultProjects()
  storeState.addProject = addProjectMock
})

afterEach(() => {
  act(() => {
    for (const r of mountedRoots) r.unmount()
  })
  mountedRoots.length = 0
  document.body.innerHTML = ''
})

describe('SessionImportDialog', () => {
  it('picker cancel closes the dialog without importing', async () => {
    pickMock.mockResolvedValue(null)
    const onOpenChange = vi.fn()
    renderDialog({ onOpenChange })
    await settle()
    expect(onOpenChange).toHaveBeenCalledWith(false)
    expect(importMock).not.toHaveBeenCalled()
  })

  it('inspect failure keeps the dialog open with the error', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockRejectedValue(new Error('bad manifest'))
    renderDialog({})
    await settle()
    expect(document.body.textContent).toContain('bad manifest')
    expect(importMock).not.toHaveBeenCalled()
  })

  it('preselects the project whose name matches the archive', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockResolvedValue({ session_id: 'new-s', warnings: [] })
    const onImported = vi.fn()
    const onOpenChange = vi.fn()
    renderDialog({ onImported, onOpenChange })
    await settle()

    expect(findSelect()!.value).toBe('p2')
    expect(document.body.textContent).toContain('matches archive')
    expect(document.body.textContent).toContain('Archived Session')

    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', 'p2', INSPECT.options)
    expect(onImported).toHaveBeenCalledWith('new-s', 'p2')
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('a projects-list refresh does not override the auto-selected target', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    const root = renderDialog({})
    await settle()
    expect(findSelect()!.value).toBe('p2')

    // A better name-match arriving first (what a projects refresh would
    // deliver) must not re-run the prefill while the dialog is open — the
    // user is the only one who changes the target after the initial pick.
    storeState.projects = [{ id: 'p9', name: 'Archive Project', is_no_project: false }, ...defaultProjects()]
    await act(async () => {
      root.render(<SessionImportDialog open onImported={() => {}} onOpenChange={() => {}} />)
      await Promise.resolve()
    })
    expect(findSelect()!.value).toBe('p2')
  })

  it('the review phase surfaces archive warnings and the work-dirs note', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({
      ...INSPECT,
      counts: { messages: 3, tasks: 1, work_dirs: 2 },
      warnings: ['unknown entry ignored: junk.bin'],
    })
    renderDialog({})
    await settle()
    expect(document.body.textContent).toContain('unknown entry ignored: junk.bin')
    expect(document.body.textContent).toContain('2 work directories')
    expect(document.body.textContent).toContain('not imported')
  })

  it('no name match falls back to create-new with the archive name prefilled', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({ ...INSPECT, source_project_name: 'Brand New' })
    createProjectMock.mockResolvedValue({ id: 'p-new', name: 'Brand New' })
    importMock.mockResolvedValue({ session_id: 'new-s' })
    const onImported = vi.fn()
    renderDialog({ onImported })
    await settle()

    expect(findSelect()!.value).toBe('__new_project__')
    const nameInput = document.querySelector<HTMLInputElement>('#session-import-new-name')
    expect(nameInput!.value).toBe('Brand New')

    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(createProjectMock).toHaveBeenCalledWith('Brand New', '')
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', 'p-new', INSPECT.options)
    expect(onImported).toHaveBeenCalledWith('new-s', 'p-new')
  })

  it('import failure returns to the review phase with the error visible', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockRejectedValue(new Error('schema refused'))
    renderDialog({})
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(document.body.textContent).toContain('schema refused')
    expect(findButton('Import')).toBeDefined()
  })

  it('retry after a failed import reuses the already-created project', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({ ...INSPECT, source_project_name: 'Brand New' })
    createProjectMock.mockResolvedValue({ id: 'p-new', name: 'Brand New' })
    importMock.mockRejectedValueOnce(new Error('disk full')).mockResolvedValueOnce({ session_id: 'new-s' })
    const onImported = vi.fn()
    renderDialog({ onImported })
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(document.body.textContent).toContain('disk full')
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    // The first attempt's project is reused — no second create call.
    expect(createProjectMock).toHaveBeenCalledTimes(1)
    expect(addProjectMock).toHaveBeenCalledTimes(1)
    expect(importMock).toHaveBeenLastCalledWith('/tmp/a.zip', 'p-new', INSPECT.options)
    expect(onImported).toHaveBeenCalledWith('new-s', 'p-new')
  })

  it('a failed inline create returns to review and the retry re-creates', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({ ...INSPECT, source_project_name: 'Brand New' })
    createProjectMock.mockRejectedValueOnce(new Error('name taken')).mockResolvedValueOnce({ id: 'p-new', name: 'Brand New' })
    importMock.mockResolvedValue({ session_id: 'new-s' })
    const onImported = vi.fn()
    renderDialog({ onImported })
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(document.body.textContent).toContain('name taken')
    expect(importMock).not.toHaveBeenCalled()
    // Back in the review phase: Import is active again, not wedged in
    // "importing".
    const importBtn = findButton('Import') as HTMLButtonElement | undefined
    expect(importBtn).toBeDefined()
    expect(importBtn!.disabled).toBe(false)
    await act(async () => {
      importBtn!.click()
      await Promise.resolve()
    })
    expect(createProjectMock).toHaveBeenCalledTimes(2)
    expect(createProjectMock).toHaveBeenLastCalledWith('Brand New', '')
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', 'p-new', INSPECT.options)
    expect(onImported).toHaveBeenCalledWith('new-s', 'p-new')
  })

  it('switching back to create-new after a failed import honors the edited name', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({ ...INSPECT, source_project_name: 'Brand New' })
    createProjectMock.mockResolvedValueOnce({ id: 'p-new', name: 'Brand New' })
    importMock.mockRejectedValueOnce(new Error('disk full')).mockResolvedValueOnce({ session_id: 'new-s' })
    const onImported = vi.fn()
    renderDialog({ onImported })
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(document.body.textContent).toContain('disk full')

    // The user changes their mind about the target: back to create-new with
    // a different name — the failed attempt's project must be abandoned, so
    // the retry creates under the field's current name (ADR-143 §6).
    const setSelectValue = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!
    await act(async () => {
      const select = findSelect()!
      setSelectValue.call(select, '__new_project__')
      select.dispatchEvent(new Event('change', { bubbles: true }))
    })
    const setInputValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    await act(async () => {
      const nameInput = document.querySelector<HTMLInputElement>('#session-import-new-name')!
      setInputValue.call(nameInput, 'Renamed')
      nameInput.dispatchEvent(new Event('input', { bubbles: true }))
    })

    createProjectMock.mockResolvedValueOnce({ id: 'p-renamed', name: 'Renamed' })
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(createProjectMock).toHaveBeenLastCalledWith('Renamed', '')
    expect(importMock).toHaveBeenLastCalledWith('/tmp/a.zip', 'p-renamed', INSPECT.options)
    expect(onImported).toHaveBeenCalledWith('new-s', 'p-renamed')
  })

  it('a failed inspect offers picking another file', async () => {
    pickMock.mockRejectedValueOnce(new Error('dialog failed'))
    renderDialog({})
    await settle()
    expect(document.body.textContent).toContain('dialog failed')
    pickMock.mockResolvedValue('/tmp/b.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockResolvedValue({ session_id: 'new-s' })
    await act(async () => {
      findButton('Choose another file…')!.click()
      await Promise.resolve()
    })
    await settle()
    expect(findSelect()!.value).toBe('p2')
  })

  it('warnings keep the dialog open in the done phase until Close', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockResolvedValue({ session_id: 'new-s', warnings: ['unknown entry skipped', 'count mismatch'] })
    const onImported = vi.fn()
    const onOpenChange = vi.fn()
    renderDialog({ onImported, onOpenChange })
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    // The import succeeded and the caller switched to the fresh session...
    expect(onImported).toHaveBeenCalledWith('new-s', 'p2')
    // ...but the backend's aggregated warnings must stay visible — the
    // dialog holds open in the done phase instead of closing instantly.
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
    expect(document.body.textContent).toContain('Imported successfully')
    expect(document.body.textContent).toContain('unknown entry skipped')
    expect(document.body.textContent).toContain('count mismatch')
    // Close dismisses the dialog.
    await act(async () => {
      findButton('Close')!.click()
      await Promise.resolve()
    })
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('renames keep the dialog open in the done phase with the summary and pairs', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockResolvedValue({
      session_id: 'new-s',
      renamed_files: [
        { original: 'workspace/report_10:30.md', restored: 'workspace/report_10_30.md', reason: 'forbidden filename characters' },
        { original: 'workspace/NUL.txt', restored: 'workspace/_NUL.txt', reason: 'Windows reserved device name' },
      ],
    })
    const onImported = vi.fn()
    const onOpenChange = vi.fn()
    renderDialog({ onImported, onOpenChange })
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(onImported).toHaveBeenCalledWith('new-s', 'p2')
    // The rename report must stay visible — the imported session now
    // references files under names the archive does not carry, so the
    // dialog holds open in the done phase even without warnings.
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
    expect(document.body.textContent).toContain('Imported successfully')
    expect(document.body.textContent).toContain('2 entries restored with renaming:')
    expect(document.body.textContent).toContain('workspace/report_10:30.md → workspace/report_10_30.md (forbidden filename characters)')
    expect(document.body.textContent).toContain('workspace/NUL.txt → workspace/_NUL.txt (Windows reserved device name)')
    // Close dismisses the dialog.
    await act(async () => {
      findButton('Close')!.click()
      await Promise.resolve()
    })
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('a single rename renders the singular summary line', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockResolvedValue({
      session_id: 'new-s',
      renamed_files: [
        { original: 'workspace/NUL.txt', restored: 'workspace/_NUL.txt', reason: 'Windows reserved device name' },
      ],
    })
    renderDialog({})
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(document.body.textContent).toContain('1 entry restored with renaming:')
    expect(document.body.textContent).toContain('workspace/NUL.txt → workspace/_NUL.txt')
  })

  it('renames and warnings render together in the done phase', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockResolvedValue({
      session_id: 'new-s',
      warnings: ['workspace/... skipped: no writable form'],
      renamed_files: [
        { original: 'workspace/report_10:30.md', restored: 'workspace/report_10_30.md', reason: 'forbidden filename characters' },
      ],
    })
    const onOpenChange = vi.fn()
    renderDialog({ onOpenChange })
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
    expect(document.body.textContent).toContain('Imported successfully')
    expect(document.body.textContent).toContain('1 entry restored with renaming:')
    expect(document.body.textContent).toContain('workspace/report_10:30.md → workspace/report_10_30.md (forbidden filename characters)')
    expect(document.body.textContent).toContain('workspace/... skipped: no writable form')
  })

  it('fixed target skips the project step and imports into the given id', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockResolvedValue({ session_id: 'new-s', warnings: [] })
    const onImported = vi.fn()
    const onOpenChange = vi.fn()
    renderDialog({ fixedProjectId: '__no_project__', onImported, onOpenChange })
    await settle()

    // The inspect card stays, but no picker and no inline-create: the
    // archive's name-match ('p2') must NOT override the caller's target.
    expect(document.body.textContent).toContain('Archived Session')
    expect(findSelect()).toBeUndefined()
    expect(document.querySelector('#session-import-new-name')).toBeNull()

    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', '__no_project__', INSPECT.options)
    expect(createProjectMock).not.toHaveBeenCalled()
    expect(addProjectMock).not.toHaveBeenCalled()
    expect(onImported).toHaveBeenCalledWith('new-s', '__no_project__')
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('fixed target still surfaces import errors in the review phase', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockRejectedValue(new Error('gate closed'))
    renderDialog({ fixedProjectId: '__no_project__' })
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(document.body.textContent).toContain('gate closed')
    expect(findButton('Import')).toBeDefined()
    expect(createProjectMock).not.toHaveBeenCalled()
  })

  it('fixed target keeps warnings visible in the done phase until Close', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    importMock.mockResolvedValue({ session_id: 'new-s', warnings: ['unknown entry skipped'] })
    const onOpenChange = vi.fn()
    renderDialog({ fixedProjectId: '__no_project__', onOpenChange })
    await settle()
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(document.body.textContent).toContain('Imported successfully')
    expect(document.body.textContent).toContain('unknown entry skipped')
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
    await act(async () => {
      findButton('Close')!.click()
      await Promise.resolve()
    })
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('review shows checkboxes only for the parts the archive carries', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({
      ...INSPECT,
      counts: { messages: 3, tasks: 1, terminal: 2, bookmarks: 1, temp_files: 4 },
      options: { ...INSPECT.options, include_terminal: true, include_bookmarks: true, include_temp: true },
    })
    renderDialog({})
    await settle()

    const block = document.querySelector('[data-testid="import-selection"]')!
    const labels = Array.from(block.querySelectorAll('span.text-sm')).map((s) => s.textContent)
    // Present parts render: tables via their counts, temp via temp_files.
    expect(labels).toContain('Images')
    expect(labels).toContain('Terminal history')
    expect(labels).toContain('Bookmarks')
    expect(labels).toContain('Temp files')
    // Parts the archive does not carry render no checkbox.
    expect(labels).not.toContain('LLM dumps')
    expect(labels).not.toContain('Prompt suggestions')
    expect(labels).not.toContain('Orchestrator plans')
    expect(labels).not.toContain('Session log')
    expect(labels).not.toContain('Workspace files')
    // Counters render from the manifest counts; the core (messages/tasks)
    // stays in the summary card, never a checkbox.
    expect(block.textContent).toContain('2 commands')
    expect(block.textContent).toContain('4 files')
    expect(labels).not.toContain('Messages')
    expect(labels).not.toContain('Tasks')
  })

  it('unchecking a part drops it from the import payload', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({
      ...INSPECT,
      counts: { messages: 3, tasks: 1, terminal: 2 },
      options: { ...INSPECT.options, include_terminal: true },
    })
    importMock.mockResolvedValue({ session_id: 'new-s' })
    renderDialog({})
    await settle()

    // The archive's pre-check state seeds the checkboxes — terminal on.
    const terminalBox = Array.from(document.querySelectorAll('input[type="checkbox"]')).find(
      (el) => el.closest('label')?.textContent?.includes('Terminal history'),
    ) as HTMLInputElement | undefined
    expect(terminalBox?.checked).toBe(true)

    await act(async () => {
      terminalBox!.click()
      await Promise.resolve()
    })
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', 'p2', { ...INSPECT.options, include_terminal: false })
  })

  it('a workspace-carrying archive keeps the flag in the payload on a real-project target so the backend can warn', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({
      ...INSPECT,
      counts: { messages: 3, tasks: 1, workspace_files: 2 },
      options: { ...INSPECT.options, include_workspace: true },
    })
    // The backend restores nothing (a real project has no workspace
    // destination) but appends its "workspace entries skipped" warning
    // (ADR-143 §5) — visible only when the flag actually rides the payload.
    importMock.mockResolvedValue({
      session_id: 'new-s',
      warnings: ['workspace entries skipped: project sessions have no isolated workspace'],
    })
    const onOpenChange = vi.fn()
    renderDialog({ onOpenChange })
    await settle()

    // The picker flow targets real projects only — no workspace checkbox.
    expect(document.body.textContent).not.toContain('Workspace files')
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    // The flag rides verbatim — forcing it off would silence the backend's
    // warning and the CHAT→CODE import would drop the workspace files
    // silently.
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', 'p2', { ...INSPECT.options, include_workspace: true })
    // The warning surfaces in the done phase instead of vanishing.
    expect(document.body.textContent).toContain('workspace entries skipped')
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
  })

  it('a CHAT fixed target shows the workspace checkbox and honors unchecking', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({
      ...INSPECT,
      counts: { messages: 3, tasks: 1, workspace_files: 2 },
      options: { ...INSPECT.options, include_workspace: true },
    })
    importMock.mockResolvedValue({ session_id: 'new-s' })
    renderDialog({ fixedProjectId: '__no_project__' })
    await settle()

    const block = document.querySelector('[data-testid="import-selection"]')!
    expect(block.textContent).toContain('Workspace files')
    expect(block.textContent).toContain('2 files')
    const workspaceBox = Array.from(block.querySelectorAll('input[type="checkbox"]')).find(
      (el) => el.closest('label')?.textContent?.includes('Workspace files'),
    ) as HTMLInputElement | undefined
    expect(workspaceBox?.checked).toBe(true)

    await act(async () => {
      workspaceBox!.click()
      await Promise.resolve()
    })
    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', '__no_project__', { ...INSPECT.options, include_workspace: false })
  })

  it('a re-picked archive re-seeds the selection from its own manifest', async () => {
    pickMock.mockRejectedValueOnce(new Error('dialog failed'))
    renderDialog({})
    await settle()
    expect(document.body.textContent).toContain('dialog failed')

    pickMock.mockResolvedValue('/tmp/b.zip')
    inspectMock.mockResolvedValue({
      ...INSPECT,
      session_name: 'Second Archive',
      counts: { messages: 2, tasks: 0, terminal: 1, logs_files: 3 },
      options: { ...INSPECT.options, include_terminal: true, include_logs: true },
    })
    await act(async () => {
      findButton('Choose another file…')!.click()
      await Promise.resolve()
    })
    await settle()

    // The second archive's manifest seeds the selection: terminal renders
    // CHECKED (the shared defaults keep it off), logs appears via its
    // logs_files count.
    const terminalBox = Array.from(document.querySelectorAll('input[type="checkbox"]')).find(
      (el) => el.closest('label')?.textContent?.includes('Terminal history'),
    ) as HTMLInputElement | undefined
    expect(terminalBox?.checked).toBe(true)
    expect(document.body.textContent).toContain('3 files')
    expect(document.body.textContent).toContain('Second Archive')
  })

  it('an in-flight pick blocks closing and its resolution lands in the still-open dialog', async () => {
    // The regression this pins: closing while the native picker is still
    // open used to let the late resolution flip the CLOSED dialog into
    // review, and the next open skipped the pick entirely.
    let resolvePick!: (value: string | null) => void
    pickMock.mockReturnValue(new Promise<string | null>((resolve) => { resolvePick = resolve }))
    inspectMock.mockResolvedValue(INSPECT)
    const onOpenChange = vi.fn()
    renderDialog({ onOpenChange })
    await settle()

    // While the native dialog is open the c0wrk dialog cannot be dismissed:
    // the footer Cancel is disabled, so the blocked state is visible and no
    // close reaches the caller.
    const cancel = findButton('Cancel') as HTMLButtonElement
    expect(cancel.disabled).toBe(true)
    expect(onOpenChange).not.toHaveBeenCalledWith(false)

    // The late resolution lands in the still-open dialog — review of the
    // picked archive, never a stranded closed-dialog state.
    await act(async () => {
      resolvePick('/tmp/a.zip')
      await Promise.resolve()
    })
    await settle()
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
    expect(document.body.textContent).toContain('Archived Session')
    expect(findSelect()!.value).toBe('p2')
    expect((findButton('Cancel') as HTMLButtonElement).disabled).toBe(false)
  })

  it('a cancelled pick leaves no stranded review — reopening starts a fresh pick', async () => {
    pickMock.mockResolvedValueOnce(null)
    const onOpenChange = vi.fn()
    const root = renderDialog({ onOpenChange })
    await settle()
    expect(onOpenChange).toHaveBeenCalledWith(false)

    // The parent applies the close; the dialog's own state stays in the
    // clean picking phase (no archive was picked).
    await act(async () => {
      root.render(<SessionImportDialog open={false} onImported={() => {}} onOpenChange={onOpenChange} />)
      await Promise.resolve()
    })

    // Reopening must re-run the pick — never skip straight to a stale
    // review of an archive nobody picked this round.
    pickMock.mockResolvedValueOnce('/tmp/b.zip')
    inspectMock.mockResolvedValue(INSPECT)
    await act(async () => {
      root.render(<SessionImportDialog open onImported={() => {}} onOpenChange={onOpenChange} />)
      await Promise.resolve()
    })
    await settle()
    expect(pickMock).toHaveBeenCalledTimes(2)
    expect(document.body.textContent).toContain('Archived Session')
    expect(findSelect()!.value).toBe('p2')
    expect(importMock).not.toHaveBeenCalled()
  })

  it('caller prefill loses to the archive name match', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue(INSPECT)
    renderDialog({ prefillProjectId: 'p1', prefillAsNew: true })
    await settle()
    // 'Archive Project' matches p2 — the match wins over the caller's row.
    expect(findSelect()!.value).toBe('p2')
  })

  it('caller prefill applies when the archive has no name match', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({ ...INSPECT, source_project_name: 'Brand New' })
    importMock.mockResolvedValue({ session_id: 'new-s' })
    const onImported = vi.fn()
    renderDialog({ prefillProjectId: 'p1', prefillAsNew: true, onImported })
    await settle()
    expect(findSelect()!.value).toBe('p1')

    await act(async () => {
      findButton('Import')!.click()
      await Promise.resolve()
    })
    // The prefilled existing project is the target — no inline create.
    expect(createProjectMock).not.toHaveBeenCalled()
    expect(addProjectMock).not.toHaveBeenCalled()
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', 'p1', INSPECT.options)
    expect(onImported).toHaveBeenCalledWith('new-s', 'p1')
  })

  it('a prefill without prefillAsNew keeps the create-new fallback', async () => {
    pickMock.mockResolvedValue('/tmp/a.zip')
    inspectMock.mockResolvedValue({ ...INSPECT, source_project_name: 'Brand New' })
    renderDialog({ prefillProjectId: 'p1' })
    await settle()
    expect(findSelect()!.value).toBe('__new_project__')
    const nameInput = document.querySelector<HTMLInputElement>('#session-import-new-name')
    expect(nameInput!.value).toBe('Brand New')
  })
})
