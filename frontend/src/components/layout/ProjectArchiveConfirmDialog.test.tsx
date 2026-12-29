// @vitest-environment jsdom
//
// Unit tests for ProjectArchiveConfirmDialog — the honest destructive copy
// for archiving a project (ADR-169 D1/D3/D4/D6): the loss inventory (disk
// artifacts, managed worktrees, vector index) and the survivors (database
// history, the project workspace, per-session chat workspaces) must both be
// stated, exactly as the ADR's consequence section demands.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { ProjectArchiveConfirmDialog } from './ProjectArchiveConfirmDialog'
import { assertTokenBreaks } from '@/test/wrapAssertions'

let onConfirm: () => void
let onCancel: () => void
let root: Root
let container: HTMLDivElement

function renderDialog(pending: { id: string; name: string } | null): void {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(
      <ProjectArchiveConfirmDialog pending={pending} onConfirm={onConfirm} onCancel={onCancel} />,
    )
  })
}

// Radix Dialog portals content into document.body.
function allButtons(): HTMLButtonElement[] {
  return Array.from(document.body.querySelectorAll('button'))
}

function buttonByText(text: string): HTMLButtonElement | undefined {
  return allButtons().find((b) => b.textContent?.includes(text))
}

beforeEach(() => {
  onConfirm = vi.fn()
  onCancel = vi.fn()
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  if (container) container.remove()
  document.body.innerHTML = ''
})

describe('ProjectArchiveConfirmDialog', () => {
  it('renders nothing when there is no pending archive', () => {
    renderDialog(null)
    expect(document.body.textContent).not.toContain('Archive project?')
    expect(allButtons().length).toBe(0)
  })

  it('states the honest loss inventory: what is purged AND what survives', () => {
    renderDialog({ id: 'p1', name: 'my-project' })
    expect(document.body.textContent).toContain('Archive project?')
    expect(document.body.textContent).toContain('"my-project"')
    // Purged and LOST: the disk-only artifacts (D1/D6) — with the ADR-143
    // export-before-archive escape hatch named right next to the loss.
    expect(document.body.textContent).toContain(
      'each session\'s images, dumps, step dumps and logs are lost and not recoverable',
    )
    expect(document.body.textContent).toContain('export a session before archiving')
    // Purged but REBUILDABLE: exactly the managed worktrees and the vector
    // index (D1/D2) — never a blanket "artifacts rebuild" claim that would
    // imply the purged data comes back.
    expect(document.body.textContent).toContain(
      'The managed worktrees and the vector index are purged too, but they rebuild on demand after unarchive',
    )
    expect(document.body.textContent).not.toContain('artifacts and indices rebuild')
    // Kept: the database history, the project workspace (D3/D4) and the
    // per-session chat workspaces (D6).
    expect(document.body.textContent).toContain('The database history')
    expect(document.body.textContent).toContain(
      'the project\'s workspace (internal Workspace/ or your external checkout)',
    )
    expect(document.body.textContent).toContain('each session\'s chat workspace survive')
    // Read-only + task cancellation.
    expect(document.body.textContent).toContain('cancel every running task')
    expect(document.body.textContent).toContain('make all of its sessions read-only')
  })

  it('confirm and cancel wire to the callbacks', () => {
    renderDialog({ id: 'p1', name: 'my-project' })
    act(() => {
      buttonByText('Archive')!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(onConfirm).toHaveBeenCalledTimes(1)
    expect(onCancel).not.toHaveBeenCalled()

    renderDialog({ id: 'p1', name: 'my-project' })
    act(() => {
      buttonByText('Cancel')!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(onCancel).toHaveBeenCalledTimes(1)
  })

  it('wraps a long project-name token at separators without altering the text', () => {
    const longName = 'proj/very/deeply/nested/long-project-name'
    renderDialog({ id: 'p1', name: longName })
    assertTokenBreaks(longName)
    expect(document.body.textContent).toContain(`"${longName}"`)
  })
})
