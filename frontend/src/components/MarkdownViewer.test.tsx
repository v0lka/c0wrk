// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Markdown is replaced with a spied stub so the MEMO GATE itself is
// observable: the spy fires exactly when the comparator lets a re-render
// through (the real parser/cache is covered in lib/markdownConfig.test.tsx).
const markdownSpy = vi.hoisted(() => vi.fn())
vi.mock('@/lib/markdownConfig', () => ({
  Markdown: (props: { content: string; searchHighlight?: string | null }) => {
    markdownSpy(props)
    return <div data-testid="markdown-stub" data-highlight={props.searchHighlight ?? null} />
  },
}))

import { MarkdownViewer } from './MarkdownViewer'

/** Parent with buttons to drive each prop independently, like a message list
 *  re-rendering a row while only the search state (or the content) moved. */
function Harness() {
  const [content, setContent] = useState('alpha beta')
  const [token, setToken] = useState<string | null>(null)
  return (
    <>
      <button onClick={() => setToken('token-1')}>t1</button>
      <button onClick={() => setToken('token-2')}>t2</button>
      <button onClick={() => setContent('gamma')}>content</button>
      <MarkdownViewer content={content} searchHighlight={token} />
    </>
  )
}

describe('MarkdownViewer search-highlight threading', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    markdownSpy.mockClear()
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    document.body.replaceChildren()
  })

  function mount() {
    return act(async () => {
      root.render(<Harness />)
    })
  }

  function click(label: string) {
    return act(async () => {
      const button = [...container.querySelectorAll('button')].find((b) => b.textContent === label)!
      button.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
  }

  const lastProps = () => markdownSpy.mock.lastCall?.[0] as
    | { content: string; searchHighlight?: string | null }
    | undefined

  it('forwards content and the search token to Markdown', async () => {
    await mount()
    await click('t1')
    expect(lastProps()).toEqual({ content: 'alpha beta', searchHighlight: 'token-1' })
  })

  it('does NOT re-render Markdown when the parent re-renders with the same token', async () => {
    await mount()
    await click('t1')
    const callsAfterFirst = markdownSpy.mock.calls.length
    // Same token again — a message list re-render with unchanged search
    // state must bail out (identical element → subtree untouched).
    await click('t1')
    expect(markdownSpy.mock.calls.length).toBe(callsAfterFirst)
  })

  it('re-renders Markdown when ONLY the token changes (comparator includes it)', async () => {
    await mount()
    await click('t1')
    const callsBefore = markdownSpy.mock.calls.length
    await click('t2')
    expect(markdownSpy.mock.calls.length).toBe(callsBefore + 1)
    expect(lastProps()?.searchHighlight).toBe('token-2')
  })

  it('still re-renders on content changes (existing comparator behavior intact)', async () => {
    await mount()
    await click('t1')
    const callsBefore = markdownSpy.mock.calls.length
    await click('content')
    expect(markdownSpy.mock.calls.length).toBe(callsBefore + 1)
    expect(lastProps()).toEqual({ content: 'gamma', searchHighlight: 'token-1' })
  })
})
