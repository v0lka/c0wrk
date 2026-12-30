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
    // is one line per key) — enough rows for TruncatedContent's 20-line cap,
    // yet well under the REQUEST_MAX_CHARS char cap, so only the line fold
    // shows its button here.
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

  // The char cap (the GenericBody corpus-vs-display bound): a single
  // `- key: value` line can carry an entire write_file content, so the
  // default view bounds the mount by characters too; the corpus still counts
  // the full projection and the reveal paths mount it in full.
  const overCapArgs = (() => {
    const value = 'A'.repeat(4096) + 'NEEDLE' + 'B'.repeat(200)
    return JSON.stringify({ content: value })
  })()

  it('caps an over-long single-line projection by characters with a truncation marker', () => {
    // One key, one line — TruncatedContent's 20-line cap never fires, so
    // the slice + marker and the char-fold button are all RequestBlock's.
    render({ args: overCapArgs })
    click(button()!)
    const text = container.textContent ?? ''
    expect(text).toContain('- content: AAAA')
    expect(text).toContain('...')
    // The needle and the tail sit past the 4096-char slice — not mounted.
    expect(text).not.toContain('NEEDLE')
    expect(text).not.toContain('BBBB')
    // The char-fold affordance exists; the line fold does not (the slice is
    // one line — no "Show all (N lines)" button from TruncatedContent).
    expect(container.querySelector('[data-testid="tool-request-expand"]')).not.toBeNull()
    expect(container.textContent).not.toContain('Show all (')
  })

  it('Show all reveals the full projection and Show less restores the cap', () => {
    render({ args: overCapArgs })
    click(button()!)
    const expand = container.querySelector<HTMLButtonElement>('[data-testid="tool-request-expand"]')!
    act(() => {
      expand.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    // The full text mounts (the corpus counts it; a deliberate reveal shows it).
    const full = container.textContent ?? ''
    expect(full).toContain('NEEDLE')
    expect(full).toContain('BBBB')
    // ...and the explicit collapse returns to the bounded default view.
    const collapse = container.querySelector<HTMLButtonElement>('[data-testid="tool-request-expand"]')!
    expect(collapse.textContent).toContain('Show less')
    act(() => {
      collapse.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(container.textContent).not.toContain('NEEDLE')
    expect(container.textContent).toContain('...')
  })

  it('a search landing reveals the full projection past the cap (the match must mount)', () => {
    // The corpus counts the FULL projection, so the active match may sit
    // beyond the char cap — the latch opens the spoiler AND reveals the
    // full text in one step (GenericBody's latch = the expanded state).
    render({ args: overCapArgs, searchActive: true })
    expect(container.textContent).toContain('NEEDLE')
    expect(button()!.getAttribute('aria-expanded')).toBe('true')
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
