// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { exportMock } = vi.hoisted(() => ({
  exportMock: vi.fn(),
}))
vi.mock('@/api/sessionTransfer', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/sessionTransfer')>()
  return { ...actual, exportSession: exportMock }
})

import { SessionExportDialog } from './SessionExportDialog'
import { defaultExportOptions } from '@/api/sessionTransfer'

const mountedRoots: Root[] = []

function renderDialog(open: boolean, onOpenChange: (o: boolean) => void): Root {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  mountedRoots.push(root)
  act(() => {
    root.render(<SessionExportDialog sessionId={open ? 's1' : null} sessionName="My Session" onOpenChange={onOpenChange} />)
  })
  return root
}

function findButton(text: string): HTMLButtonElement | undefined {
  return Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.trim() === text)
}

function checkboxes(): HTMLInputElement[] {
  return Array.from(document.querySelectorAll('input[type="checkbox"]'))
}

beforeEach(() => {
  exportMock.mockReset()
})

afterEach(() => {
  act(() => {
    for (const r of mountedRoots) r.unmount()
  })
  mountedRoots.length = 0
  document.body.innerHTML = ''
})

describe('SessionExportDialog', () => {
  it('renders five option checkboxes with images on and the rest off', () => {
    renderDialog(true, () => {})
    const boxes = checkboxes()
    expect(boxes).toHaveLength(5)
    const states = boxes.map((b) => b.checked)
    expect(states).toEqual([defaultExportOptions.include_images, false, false, false, false])
  })

  it('exports with the chosen options and closes after a successful write', async () => {
    exportMock.mockResolvedValue('/tmp/session.zip')
    const onOpenChange = vi.fn()
    renderDialog(true, onOpenChange)

    // Flip the terminal toggle on.
    const terminalToggle = checkboxes()[1]
    expect(terminalToggle).toBeDefined()
    act(() => {
      terminalToggle!.click()
    })
    await act(async () => {
      findButton('Export…')!.click()
      await Promise.resolve()
    })
    expect(exportMock).toHaveBeenCalledWith('s1', { ...defaultExportOptions, include_terminal: true })
    // The success panel replaced the form; Close dismisses.
    expect(findButton('Close')).toBeDefined()
    act(() => {
      findButton('Close')!.click()
    })
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('closes quietly when the native save dialog is cancelled', async () => {
    exportMock.mockResolvedValue(null)
    const onOpenChange = vi.fn()
    renderDialog(true, onOpenChange)
    await act(async () => {
      findButton('Export…')!.click()
      await Promise.resolve()
    })
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('keeps the dialog open and shows the backend error', async () => {
    exportMock.mockRejectedValue(new Error('disk full'))
    const onOpenChange = vi.fn()
    renderDialog(true, onOpenChange)
    await act(async () => {
      findButton('Export…')!.click()
      await Promise.resolve()
    })
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
    const body = document.body.textContent ?? ''
    expect(body).toContain('disk full')
    // The retry button is still available.
    expect(findButton('Export…')).toBeDefined()
  })
})
