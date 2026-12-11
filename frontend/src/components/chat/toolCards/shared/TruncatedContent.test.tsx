// @vitest-environment jsdom
// TruncatedContent's forceExpand (search-reveal) latch: an explicit "Show
// less" click must collapse despite the latch (review 1a — the click used to
// be a no-op while the latch held `revealed` open).
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it } from 'vitest'
import { TruncatedContent } from './TruncatedContent'

let root: Root | null = null

const CONTENT = Array.from({ length: 30 }, (_, i) => `row ${i}`).join('\n')

function renderContent(props: { forceExpand?: boolean; navStamp?: number }): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(<TruncatedContent content={CONTENT} maxLines={5} {...props} />)
  })
  return container
}

/** Re-render into the SAME root: a props update, component state preserved —
 *  the shape a real next/prev step arrives in. */
function rerender(props: { forceExpand?: boolean; navStamp?: number }): void {
  act(() => {
    root!.render(<TruncatedContent content={CONTENT} maxLines={5} {...props} />)
  })
}

function toggleButton(container: HTMLElement): HTMLButtonElement {
  const button = [...container.querySelectorAll('button')].find(
    (b) => b.textContent === 'Show less' || b.textContent!.startsWith('Show all'),
  )
  if (!button) throw new Error('toggle button must render for a long content')
  return button
}

afterEach(() => {
  act(() => { root?.unmount() })
  root = null
  document.body.replaceChildren()
})

describe('TruncatedContent forceExpand latch', () => {
  it('forceExpand latches the fold open; an explicit Show less collapses it again', () => {
    const container = renderContent({ forceExpand: true })
    expect(container.textContent).toContain('row 29')
    expect(toggleButton(container).textContent).toBe('Show less')
    // The user collapses — the latch must clear, not win.
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(toggleButton(container).textContent).toBe('Show all (30 lines)')
    expect(container.textContent).not.toContain('row 29')
    // And the button keeps working (expand again).
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).toContain('row 29')
  })

  it('renders collapsed by default and toggles normally without a latch', () => {
    const container = renderContent({})
    expect(toggleButton(container).textContent).toBe('Show all (30 lines)')
    expect(container.textContent).not.toContain('row 29')
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).toContain('row 29')
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).not.toContain('row 29')
  })

  it('a nav-stamp step re-opens the fold after an explicit Show less (next landing within the same content)', () => {
    const container = renderContent({ forceExpand: true, navStamp: 0 })
    expect(container.textContent).toContain('row 29')
    // The user collapses while the match stays active...
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).not.toContain('row 29')
    // ...and next lands on the SECOND match of the same content: forceExpand
    // never flipped, only the stamp moved — the landing must reveal again
    // (the latch keyed on the boolean alone stayed dismissed here).
    rerender({ forceExpand: true, navStamp: 1 })
    expect(container.textContent).toContain('row 29')
  })
})
