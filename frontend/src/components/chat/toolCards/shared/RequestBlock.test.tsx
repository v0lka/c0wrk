// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { RequestBlock } from './RequestBlock'

// Conventions mirror ToolCard.test.tsx: raw react-dom/client createRoot +
// act, no testing-library, jsdom environment declared in the header comment.
// No tooltip/timer stubbing: the block renders no Radix surface and owns no
// timers — its latch is a plain state effect.

describe('RequestBlock', () => {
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

  const render = (props: Parameters<typeof RequestBlock>[0]) =>
    act(() => {
      root.render(<RequestBlock {...props} />)
    })

  const button = () => container.querySelector<HTMLButtonElement>('[data-testid="tool-request-block"] > button')

  const click = (el: Element) =>
    act(() => {
      el.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })

  it('renders collapsed by default (header only, no content)', () => {
    render({ args: '{"command":"npm test"}' })
    const btn = button()
    expect(btn).not.toBeNull()
    expect(btn!.getAttribute('aria-expanded')).toBe('false')
    // The projected text is NOT mounted while collapsed — the spoiler is the
    // whole point, and the corpus's counted text must live behind it.
    expect(container.textContent).not.toContain('npm test')
  })

  it('expands on click and shows the shared - key: value projection', () => {
    render({ args: '{"command":"npm test"}' })
    click(button()!)
    expect(button()!.getAttribute('aria-expanded')).toBe('true')
    // formatGenericArgs projects {"command":"npm test"} to "- command: npm test"
    expect(container.textContent).toContain('- command: npm test')
  })

  it('falls back to the raw string for args that do not parse as JSON', () => {
    render({ args: 'not-json{' })
    click(button()!)
    expect(container.textContent).toContain('not-json{')
  })

  it('renders nothing when the projection is empty (no args at all)', () => {
    render({ args: '' })
    expect(container.querySelector('[data-testid="tool-request-block"]')).toBeNull()
  })

  it('latches open while searchActive and an explicit click closes it anyway', () => {
    render({ args: '{"path":"main.go"}', searchActive: true })
    // The latch opened it without any click — a counted match inside a
    // collapsed spoiler would be invisible, so the latch is the contract.
    expect(container.textContent).toContain('main.go')
    // The explicit collapse wins over the still-true searchActive (the
    // GenericBody fold pattern): the latch clears together with the toggle.
    click(button()!)
    expect(button()!.getAttribute('aria-expanded')).toBe('false')
    expect(container.textContent).not.toContain('main.go')
  })

  it('caps long content at 20 lines with the Show all affordance', () => {
    // 40 distinct keys project to 40 `- key: value` LINES (formatGenericArgs
    // is one line per key) — enough rows for TruncatedContent's 20-line cap.
    const args = JSON.stringify(Object.fromEntries(Array.from({ length: 40 }, (_, i) => [`k${i}`, `v${i}`])))
    render({ args })
    click(button()!)
    const text = container.textContent ?? ''
    expect(text).toContain('k0')
    expect(text).not.toContain('k30')
    const showAll = Array.from(container.querySelectorAll('button')).find(b => b.textContent?.includes('Show all'))
    expect(showAll).toBeDefined()
    act(() => {
      showAll!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(container.textContent).toContain('k30')
  })

  it('stops the header click from bubbling into the owning card collapsible', () => {
    // The spy sits on document.body — an ANCESTOR above the React root:
    // stopPropagation cannot cancel sibling listeners on the same node the
    // React root listens on, only the propagation into higher ancestors.
    const bubbled = vi.fn()
    document.body.addEventListener('click', bubbled)
    render({ args: '{"command":"ls"}' })
    click(button()!)
    expect(bubbled).not.toHaveBeenCalled()
    document.body.removeEventListener('click', bubbled)
  })
})
