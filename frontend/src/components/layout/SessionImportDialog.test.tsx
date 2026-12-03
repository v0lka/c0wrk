// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { pickMock, inspectMock, importMock, createProjectMock, addProjectMock } = vi.hoisted(() => ({
  pickMock: vi.fn(),
  inspectMock: vi.fn(),
  importMock: vi.fn(),
  createProjectMock: vi.fn(),
  addProjectMock: vi.fn(),
}))
vi.mock('@/api/sessionTransfer', () => ({
  pickSessionArchive: pickMock,
  inspectSessionArchive: inspectMock,
  importSessionArchive: importMock,
  defaultExportOptions: {
    include_images: true, include_terminal: false, include_bookmarks: false,
    include_suggestions: false, include_dumps: false,
  },
}))
vi.mock('@/api/projects', () => ({
  createProject: createProjectMock,
}))
vi.mock('@/stores/projectStore', () => ({
  useProjectStore: (selector: (s: { projects: unknown[]; addProject: unknown }) => unknown) =>
    selector({
      projects: [
        { id: 'p1', name: 'Other', is_no_project: false },
        { id: 'p2', name: 'Archive Project', is_no_project: false },
        { id: '__no_project__', name: 'No Project', is_no_project: true },
      ],
      addProject: addProjectMock,
    }),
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
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', 'p2')
    expect(onImported).toHaveBeenCalledWith('new-s', 'p2')
    expect(onOpenChange).toHaveBeenCalledWith(false)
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
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', 'p-new')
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
    expect(importMock).toHaveBeenLastCalledWith('/tmp/a.zip', 'p-new')
    expect(onImported).toHaveBeenCalledWith('new-s', 'p-new')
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
    expect(importMock).toHaveBeenCalledWith('/tmp/a.zip', '__no_project__')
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
})
