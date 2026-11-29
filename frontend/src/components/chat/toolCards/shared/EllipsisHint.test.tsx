// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { EllipsisHint } from './EllipsisHint'
import { TOOLTIP_DELAY_MS, TooltipProvider } from '@/components/ui/tooltip'

describe('EllipsisHint', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    // The Radix tooltip opens on its real delayDuration timer — drive it with
    // vitest virtual time: a real promise-delay wait is forbidden timing debt
    // (internal/testtiming TestNoNewTimingDebt).
    vi.useFakeTimers()
    // jsdom lacks ResizeObserver, which the component measures overflow with.
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      unobserve() {}
      disconnect() {}
    })
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    // Unmount explicitly so a test's open portaled Radix tooltip is torn down
    // before the next test replaces document.body — a stale root attached to
    // swapped-out DOM makes React throw "the node to be removed is not a
    // child of this node".
    act(() => {
      root.unmount()
    })
    // Restore real timers only after unmount: the unmount cleanup clears any
    // pending Radix timer, so nothing fires into a dead tree.
    vi.useRealTimers()
    document.body.innerHTML = ''
    vi.unstubAllGlobals()
  })

  const render = (el: React.ReactElement) =>
    act(() => {
      root.render(el)
    })

  it('renders the visible children', () => {
    render(
      <EllipsisHint fullText="the full long value" className="truncate">
        short
      </EllipsisHint>,
    )
    expect(container.textContent).toContain('short')
  })

  it('applies the truncating classes (min-w-0 + className)', () => {
    render(
      <EllipsisHint fullText="full" className="text-sm truncate">
        short
      </EllipsisHint>,
    )
    const span = container.querySelector('span')
    expect(span).not.toBeNull()
    expect(span!.className).toContain('min-w-0')
    expect(span!.className).toContain('truncate')
    expect(span!.className).toContain('text-sm')
  })

  it('renders a plain span without a title when fullText is empty', () => {
    render(
      <EllipsisHint fullText="" className="truncate">
        short
      </EllipsisHint>,
    )
    expect(container.querySelector('span')!.hasAttribute('title')).toBe(false)
    expect(container.textContent).toContain('short')
  })

  it('carries no title when the content does not overflow', () => {
    render(
      <EllipsisHint fullText="the full long value" className="truncate">
        short
      </EllipsisHint>,
    )
    // jsdom reports scrollWidth === clientWidth === 0 → the overflow gate is
    // off, so the span renders without a title.
    expect(container.querySelector('span')!.hasAttribute('title')).toBe(false)
  })

  it('reveals the full value via title with alwaysShow, regardless of overflow', () => {
    const full = 'very long untruncated value here that should wrap'
    render(
      <EllipsisHint fullText={full} alwaysShow className="truncate">
        short
      </EllipsisHint>,
    )
    expect(container.querySelector('span')!.getAttribute('title')).toBe(full)
  })

  it('sets the title when the measured content overflows', () => {
    // jsdom has no layout — force every element to report overflow so the
    // mount measurement flips the overflow gate on.
    const scrollDesc = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollWidth')!
    const clientDesc = Object.getOwnPropertyDescriptor(Element.prototype, 'clientWidth')!
    Object.defineProperty(Element.prototype, 'scrollWidth', { configurable: true, get: () => 400 })
    Object.defineProperty(Element.prototype, 'clientWidth', { configurable: true, get: () => 100 })
    try {
      const full = 'a value too wide for the truncated span'
      render(
        <EllipsisHint fullText={full} className="truncate">
          short
        </EllipsisHint>,
      )
      expect(container.querySelector('span')!.getAttribute('title')).toBe(full)
    } finally {
      Object.defineProperty(Element.prototype, 'scrollWidth', scrollDesc)
      Object.defineProperty(Element.prototype, 'clientWidth', clientDesc)
    }
  })

  // --- custom-tooltip mode (tooltip prop) ---

  const forceOverflow = (): (() => void) => {
    const scrollDesc = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollWidth')!
    const clientDesc = Object.getOwnPropertyDescriptor(Element.prototype, 'clientWidth')!
    Object.defineProperty(Element.prototype, 'scrollWidth', { configurable: true, get: () => 400 })
    Object.defineProperty(Element.prototype, 'clientWidth', { configurable: true, get: () => 100 })
    return () => {
      Object.defineProperty(Element.prototype, 'scrollWidth', scrollDesc)
      Object.defineProperty(Element.prototype, 'clientWidth', clientDesc)
    }
  }

  const hover = (el: HTMLElement) =>
    act(async () => {
      el.dispatchEvent(new PointerEvent('pointerenter', { bubbles: true, pointerType: 'mouse' }))
      el.dispatchEvent(new PointerEvent('pointermove', { bubbles: true, pointerType: 'mouse' }))
      // Virtual time: fire the Radix open timer without a real wait.
      await vi.advanceTimersByTimeAsync(TOOLTIP_DELAY_MS + 50)
    })

  it('tooltip mode: never sets a native title, even when overflowing (R4)', () => {
    const restore = forceOverflow()
    try {
      render(
        <TooltipProvider>
          <EllipsisHint fullText="the full value" tooltip="**bold** reveal" className="truncate">
            short
          </EllipsisHint>
        </TooltipProvider>,
      )
      const span = container.querySelector('span')!
      expect(span.hasAttribute('title')).toBe(false)
      // The gate is armed: the span is a live Radix tooltip trigger.
      expect(span.getAttribute('data-slot')).toBe('tooltip-trigger')
    } finally {
      restore()
    }
  })

  it('tooltip mode: wires no tooltip at all while the content fits', async () => {
    // jsdom reports no overflow → the gate stays off → the span is a plain
    // truncating span with neither channel (no title, no Radix trigger), and
    // hovering it opens nothing.
    render(
      <TooltipProvider>
        <EllipsisHint fullText="the full value" tooltip="**bold** reveal" className="truncate">
          short
        </EllipsisHint>
      </TooltipProvider>,
    )
    const span = container.querySelector('span')!
    expect(span.hasAttribute('title')).toBe(false)
    expect(span.getAttribute('data-slot')).toBeNull()
    await hover(span)
    expect(document.body.querySelector('[data-slot="tooltip-content"]')).toBeNull()
  })

  it('tooltip mode: hover opens the custom tooltip with rendered markdown', async () => {
    const restore = forceOverflow()
    try {
      render(
        <TooltipProvider>
          <EllipsisHint fullText="the full value" tooltip="**bold** reveal" className="truncate">
            short
          </EllipsisHint>
        </TooltipProvider>,
      )
      const span = container.querySelector('span')!
      await hover(span)
      const tip = document.body.querySelector('[data-slot="tooltip-content"]')
      expect(tip).not.toBeNull()
      expect(tip!.textContent).toContain('bold reveal')
      // Markdown-rendered, not raw text: the **…** became a real <strong>.
      expect(tip!.querySelector('strong')).not.toBeNull()
    } finally {
      restore()
    }
  })

  it('tooltip mode: alwaysShow opens the tooltip even when the content fits', async () => {
    render(
      <TooltipProvider>
        <EllipsisHint fullText="the full value" tooltip="**bold** reveal" alwaysShow className="truncate">
          short
        </EllipsisHint>
      </TooltipProvider>,
    )
    const span = container.querySelector('span')!
    expect(span.getAttribute('data-slot')).toBe('tooltip-trigger')
    await hover(span)
    expect(document.body.querySelector('[data-slot="tooltip-content"]')).not.toBeNull()
  })
})
