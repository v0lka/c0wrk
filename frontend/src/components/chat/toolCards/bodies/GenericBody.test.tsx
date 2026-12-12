// @vitest-environment jsdom
// GenericBody's search-reveal latch: opening via searchActive must not weld
// the fold shut — an explicit "Show less" click clears the latch and
// collapses (review 1a: the button used to become a permanent no-op once a
// search navigation had landed on the card).
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it } from 'vitest'
import { GenericBody } from './GenericBody'
import type { ToolBodyProps } from '../toolCardRegistry'

let root: Root | null = null

const LONG_RESULT = Array.from({ length: 40 }, (_, i) => `line ${i}`).join('\n')

function renderBody(props: Partial<ToolBodyProps>): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(<GenericBody {...({ args: '{"path":"main.go"}', status: 'success', ...props } as ToolBodyProps)} />)
  })
  return container
}

/** Re-render into the SAME root: a props update, component state preserved —
 *  the shape a real next/prev step arrives in. */
function rerenderBody(props: Partial<ToolBodyProps>): void {
  act(() => {
    root!.render(<GenericBody {...({ args: '{"path":"main.go"}', status: 'success', ...props } as ToolBodyProps)} />)
  })
}

function toggleButton(container: HTMLElement): HTMLButtonElement {
  const button = [...container.querySelectorAll('button')].find(
    (b) => b.textContent === 'Show less' || b.textContent === 'Show more',
  )
  if (!button) throw new Error('toggle button must render for a long body')
  return button
}

afterEach(() => {
  act(() => { root?.unmount() })
  root = null
  document.body.replaceChildren()
})

describe('GenericBody search-reveal latch', () => {
  it('the search latch opens the fold; an explicit Show less collapses it again', () => {
    const container = renderBody({ result: LONG_RESULT, searchActive: true })
    // Latched open: full content, "Show less".
    expect(container.textContent).toContain('line 39')
    expect(toggleButton(container).textContent).toBe('Show less')
    // The user collapses — the latch must clear, not win.
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(toggleButton(container).textContent).toBe('Show more')
    expect(container.textContent).not.toContain('line 39')
    // And the button keeps working (expand again).
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).toContain('line 39')
  })

  it('a manual expand/collapse without search behaves as before', () => {
    const container = renderBody({ result: LONG_RESULT })
    expect(toggleButton(container).textContent).toBe('Show more')
    expect(container.textContent).not.toContain('line 39')
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).toContain('line 39')
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).not.toContain('line 39')
  })

  it('a nav-stamp step re-opens the fold after an explicit Show less (next landing within the same card)', () => {
    const container = renderBody({ result: LONG_RESULT, searchActive: true, searchNavStamp: 0 })
    expect(container.textContent).toContain('line 39')
    // The user collapses while the match stays active...
    act(() => { toggleButton(container).dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).not.toContain('line 39')
    // ...and next lands on the SECOND match of the same card: searchActive
    // never flipped, only the stamp moved — the landing must reveal again
    // (the latch keyed on the boolean alone stayed dismissed here).
    rerenderBody({ result: LONG_RESULT, searchActive: true, searchNavStamp: 1 })
    expect(container.textContent).toContain('line 39')
  })
})
