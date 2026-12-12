// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { SearchBody } from './SearchBody'
import type { ToolBodyProps } from '../toolCardRegistry'
import { buildSearchHighlightToken } from '@/lib/rehypeSearchMark'

// The click path resolves entry paths against the chat workspace root (the
// search root for relative shapes), then opens the viewer — both seams are
// mocked so click tests assert exactly which path reaches the viewer.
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
  return {
    args: '',
    status: 'success',
    ...overrides,
  }
}

describe('SearchBody', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    fileViewerMock.openFile.mockClear()
    fileViewerMock.openFileAtLine.mockClear()
    chatRootMock.resolveChatWorkspaceRoot.mockReset()
    chatRootMock.resolveChatWorkspaceRoot.mockResolvedValue('/ws')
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
    act(async () => {
      root.render(<SearchBody {...props} />)
      await Promise.resolve()
      await Promise.resolve()
    })

  const links = () => Array.from(container.querySelectorAll('span[role="button"]'))

  const clickFirst = async () => {
    await act(async () => {
      links()[0]!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
      await Promise.resolve()
    })
  }

  it('links only the path of a ripgrep match, keeping the full line as display', async () => {
    await render(makeProps({
      toolName: 'ripgrep',
      result: '/ws/src/loop.go:42: run(ctx)\nFound 1 match in 1 file\n',
    }))
    expect(links()).toHaveLength(1)
    const link = links()[0]!
    expect(link.textContent).toBe('/ws/src/loop.go:42: run(ctx)')
    await clickFirst()
    expect(fileViewerMock.openFileAtLine).toHaveBeenCalledTimes(1)
    expect(fileViewerMock.openFileAtLine).toHaveBeenCalledWith('/ws/src/loop.go', 42)
    expect(fileViewerMock.openFile).not.toHaveBeenCalled()
  })

  it('renders the ripgrep summary line as plain text', async () => {
    await render(makeProps({
      toolName: 'ripgrep',
      result: '/ws/src/loop.go:42: run(ctx)\n\nFound 1 match in 1 file\n',
    }))
    // Only the match line links; "Found N matches…" is not a path.
    expect(links()).toHaveLength(1)
    await clickFirst()
    expect(fileViewerMock.openFileAtLine).toHaveBeenCalledWith('/ws/src/loop.go', 42)
  })

  it('parses context lines (dash separator) with their line number', async () => {
    await render(makeProps({
      toolName: 'ripgrep',
      result: '/ws/src/loop.go:40-func run(ctx) {\n',
    }))
    await clickFirst()
    expect(fileViewerMock.openFileAtLine).toHaveBeenCalledWith('/ws/src/loop.go', 40)
  })

  it('links glob matches, resolving them against the search root', async () => {
    // glob results are relative to the call's own `path` argument.
    await render(makeProps({
      toolName: 'glob',
      args: '{"pattern":"**/*.ts","path":"specs"}',
      result: 'domains/a.ts\nb.ts\n\nwarning: results limited to 2 matches; narrow the pattern or path\n',
    }))
    expect(links()).toHaveLength(2)
    const plain = Array.from(container.querySelectorAll('span'))
      .map(el => el.textContent)
      .filter(t => t?.startsWith('warning:'))
    expect(plain).toEqual(['warning: results limited to 2 matches; narrow the pattern or path'])
    await clickFirst()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/ws/specs/domains/a.ts')
    expect(fileViewerMock.openFileAtLine).not.toHaveBeenCalled()
  })

  it('renders glob directory entries (trailing "/") as plain text', async () => {
    // fl1nt's glob marks directories with a trailing slash (type: dirs|all);
    // the viewer reads files only, so dir entries stay unlinked.
    await render(makeProps({
      toolName: 'glob',
      args: '{"pattern":"**","path":"specs","type":"all"}',
      result: 'domains/\nb.ts\n',
    }))
    expect(links()).toHaveLength(1)
    const texts = Array.from(container.querySelectorAll('span')).map(el => el.textContent)
    expect(texts).toContain('domains/')
    await clickFirst()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/ws/specs/b.ts')
  })

  it('renders the glob zero-match summary as plain text', async () => {
    await render(makeProps({
      toolName: 'glob',
      args: '{"pattern":"*.zz"}',
      result: 'no matching files found',
    }))
    expect(links()).toHaveLength(0)
    expect(container.textContent).toContain('no matching files found')
  })

  it('renders an errored glob result as plain text (no links)', async () => {
    // The result of a failed call is diagnostic text ("glob error: …",
    // "path error: …") — the status gate keeps every line unlinked.
    await render(makeProps({
      toolName: 'glob',
      status: 'error',
      args: '{"pattern":"[["}',
      result: 'glob error: malformed pattern "[["',
    }))
    expect(links()).toHaveLength(0)
    expect(container.textContent).toContain('glob error: malformed pattern "[["')
  })

  it('renders an errored ripgrep result as plain text', async () => {
    await render(makeProps({
      toolName: 'ripgrep',
      status: 'error',
      result: 'search error: invalid regex',
    }))
    expect(links()).toHaveLength(0)
  })

  it('keeps the legacy absolute-line heuristic for unknown producers', async () => {
    await render(makeProps({
      args: '{"pattern":"x"}',
      result: '/ws/src/a.go\nsome other text\n',
    }))
    expect(links()).toHaveLength(1)
    await clickFirst()
    // An absolute candidate opens normalized, without a speculative probe.
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/ws/src/a.go')
  })

  it('passes a relative unknown-producer path through the workspace root', async () => {
    await render(makeProps({
      args: '{"path":"src"}',
      result: './a.go\n',
    }))
    expect(links()).toHaveLength(1)
    await clickFirst()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/ws/src/a.go')
  })

  // The search-reveal latch must not weld the fold shut: an explicit "Show
  // less" click clears the latch and collapses (same contract as
  // GenericBody/TruncatedContent — the button used to disappear once a
  // search navigation had landed on the card).
  describe('search-reveal latch', () => {
    const LONG_RESULT = Array.from({ length: 25 }, (_, i) => `/ws/src/f${i}.go:1:match ${i}`).join('\n')

    const toggle = () => [...container.querySelectorAll('button')].find(
      (b) => b.textContent === 'Show less' || b.textContent!.startsWith('Show all'),
    )!

    it('the search latch opens the fold; an explicit Show less collapses it again', async () => {
      await render(makeProps({ toolName: 'ripgrep', result: LONG_RESULT, searchActive: true }))
      // Latched open: all 25 entries, "Show less".
      expect(links()).toHaveLength(25)
      expect(toggle().textContent).toBe('Show less')
      // The user collapses — the latch must clear, not win.
      await act(async () => { toggle().dispatchEvent(new MouseEvent('click', { bubbles: true })) })
      expect(links()).toHaveLength(15)
      expect(toggle().textContent).toBe('Show all (25 results)')
      // And the button keeps working (expand again).
      await act(async () => { toggle().dispatchEvent(new MouseEvent('click', { bubbles: true })) })
      expect(links()).toHaveLength(25)
    })

    it('a manual expand/collapse without search behaves as before', async () => {
      await render(makeProps({ toolName: 'ripgrep', result: LONG_RESULT }))
      expect(links()).toHaveLength(15)
      expect(toggle().textContent).toBe('Show all (25 results)')
      await act(async () => { toggle().dispatchEvent(new MouseEvent('click', { bubbles: true })) })
      expect(links()).toHaveLength(25)
      await act(async () => { toggle().dispatchEvent(new MouseEvent('click', { bubbles: true })) })
      expect(links()).toHaveLength(15)
    })

    it('a nav-stamp step re-opens the fold after an explicit Show less (next landing within the card)', async () => {
      await render(makeProps({ toolName: 'ripgrep', result: LONG_RESULT, searchActive: true, searchNavStamp: 0 }))
      expect(links()).toHaveLength(25)
      // The user collapses while the match stays active...
      await act(async () => { toggle().dispatchEvent(new MouseEvent('click', { bubbles: true })) })
      expect(links()).toHaveLength(15)
      // ...and next lands on the SECOND match of the SAME card: searchActive
      // never flipped, only the stamp moved — the landing must reveal again
      // (the latch keyed on the boolean alone stayed dismissed here).
      await render(makeProps({ toolName: 'ripgrep', result: LONG_RESULT, searchActive: true, searchNavStamp: 1 }))
      expect(links()).toHaveLength(25)
    })
  })
})

describe('SearchBody per-line search marks', () => {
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
    act(async () => {
      root.render(<SearchBody {...props} />)
      await Promise.resolve()
      await Promise.resolve()
    })

  it('marks every counted line and lands the global active rank on the right line', async () => {
    // Unknown-producer lines render plain (no path shape): 1 / 0 / 2 matches
    // for 'ab' — cumulative offsets 0 / 1 / 1.
    const token = buildSearchHighlightToken({ query: 'ab', activeOccurrence: 2 })
    await render(makeProps({ result: 'ab here\nno match\nab ab', resultHighlight: token }))
    const rows = container.querySelectorAll('.space-y-0\\.5 > div')
    expect(rows).toHaveLength(3)
    expect(container.querySelectorAll('mark[data-search-mark]')).toHaveLength(3)
    expect(rows[0]!.querySelectorAll('mark[data-search-mark]')).toHaveLength(1)
    expect(rows[1]!.querySelectorAll('mark[data-search-mark]')).toHaveLength(0)
    expect(rows[2]!.querySelectorAll('mark[data-search-mark]')).toHaveLength(2)
    // Global rank 2 = the SECOND 'ab' of the third line (offset 1, local 1).
    const active = container.querySelectorAll('mark[data-search-mark="active"]')
    expect(active).toHaveLength(1)
    expect(rows[2]!.contains(active[0]!)).toBe(true)
    // No token — no marks (the matchless body renders plain text).
    await render(makeProps({ result: 'ab here\nno match\nab ab', resultHighlight: null }))
    expect(container.querySelectorAll('mark')).toHaveLength(0)
  })

  it('marks survive inside the file links (glob path entries)', async () => {
    const token = buildSearchHighlightToken({ query: 'src' })
    await render(makeProps({ toolName: 'glob', result: 'src/a.ts\nsrc/b.ts\nno matching files found', resultHighlight: token }))
    const links = container.querySelectorAll('span[role="button"]')
    expect(links).toHaveLength(2)
    expect(links[0]!.querySelectorAll('mark[data-search-mark]')).toHaveLength(1)
    expect(links[1]!.querySelectorAll('mark[data-search-mark]')).toHaveLength(1)
    // The zero-match summary line stays unmarked plain text.
    const rows = container.querySelectorAll('.space-y-0\\.5 > div')
    expect(rows[2]!.querySelectorAll('mark')).toHaveLength(0)
  })
})
