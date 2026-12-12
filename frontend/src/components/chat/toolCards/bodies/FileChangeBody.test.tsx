// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { FileChangeBody } from './FileChangeBody'
import { buildSearchHighlightToken } from '@/lib/rehypeSearchMark'
import type { ToolBodyProps } from '../toolCardRegistry'

// The resolver factory runs at render (hooks above the early returns) — the
// same seams SearchBody/ListDirBody tests mock, so no Wails runtime is
// touched.
const chatRootMock = vi.hoisted(() => ({
  resolveChatWorkspaceRoot: vi.fn(),
}))
const fileViewerMock = vi.hoisted(() => ({
  openFile: vi.fn(),
  openFileAtLine: vi.fn(),
}))
vi.mock('@/lib/chatWorkspaceRoot', () => ({
  resolveChatWorkspaceRoot: chatRootMock.resolveChatWorkspaceRoot,
}))
vi.mock('@/stores/fileViewerStore', () => ({
  useFileViewerStore: { getState: () => fileViewerMock },
}))

function makeProps(overrides: Partial<ToolBodyProps>): ToolBodyProps {
  return { args: '', status: 'success', ...overrides }
}

describe('FileChangeBody per-line search marks', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    container.remove()
    document.body.replaceChildren()
  })

  const render = (props: ToolBodyProps) =>
    act(() => {
      root.render(<FileChangeBody {...props} />)
    })

  it('marks exactly the corpus slice (+/-/@@ lines) with aligned offsets', () => {
    // diffPreviewLines = ['+ab', '- gone ab', '@@ hunk', '+ab ab', '+more'];
    // matches per line 1 / 1 / 0 / 2 / 0 → offsets 0 / 1 / 2 / 2 / 4.
    const token = buildSearchHighlightToken({ query: 'ab', activeOccurrence: 3 })
    render(makeProps({ result: '+ab\n context\n- gone ab\n@@ hunk\n+ab ab\n+more', resultHighlight: token }))
    const pre = container.querySelector('pre')!
    const rows = [...pre.children] as HTMLElement[]
    expect(rows).toHaveLength(5)
    expect(pre.querySelectorAll('mark[data-search-mark]')).toHaveLength(4)
    expect(rows[0]!.querySelectorAll('mark')).toHaveLength(1)
    expect(rows[1]!.querySelectorAll('mark')).toHaveLength(1)
    expect(rows[2]!.querySelectorAll('mark')).toHaveLength(0)
    expect(rows[4]!.querySelectorAll('mark')).toHaveLength(0)
    // Global rank 3 = the SECOND 'ab' of the '+ab ab' row (offset 2, local
    // 1). One active mark, on the right row.
    const active = container.querySelectorAll('mark[data-search-mark="active"]')
    expect(active).toHaveLength(1)
    expect(rows[3]!.contains(active[0]!)).toBe(true)
    expect(active[0]!.textContent).toBe('ab')
  })

  it('keeps the error branch marked on the FULL result (its own corpus text)', () => {
    const token = buildSearchHighlightToken({ query: 'boom' })
    render(makeProps({ status: 'error', result: 'boom: the file changed', resultHighlight: token }))
    const marks = container.querySelectorAll('mark[data-search-mark]')
    expect(marks).toHaveLength(1)
    expect(marks[0]!.textContent).toBe('boom')
  })

  it('no token — the diff renders plain text', () => {
    render(makeProps({ result: '+ab\n@@\n+ab', resultHighlight: null }))
    expect(container.querySelectorAll('mark')).toHaveLength(0)
  })
})
