// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { SettingHint } from './SettingHint'
import { TOOLTIP_DELAY_MS } from '@/components/ui/tooltip'

describe('SettingHint', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    // The Radix tooltip opens on its real delayDuration timer — drive it with
    // vitest virtual time: a real promise-delay wait is forbidden timing debt
    // (internal/testtiming TestNoNewTimingDebt).
    vi.useFakeTimers()
    // jsdom lacks ResizeObserver, which Radix floating-ui measures with.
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

  const hover = (el: HTMLElement) =>
    act(async () => {
      el.dispatchEvent(new PointerEvent('pointerenter', { bubbles: true, pointerType: 'mouse' }))
      el.dispatchEvent(new PointerEvent('pointermove', { bubbles: true, pointerType: 'mouse' }))
      // Virtual time: fire the Radix open timer without a real wait.
      await vi.advanceTimersByTimeAsync(TOOLTIP_DELAY_MS + 50)
    })

  it('renders an icon-only, aria-named focusable button with no native title', () => {
    // The local TooltipProvider makes the component self-sufficient: no
    // app-root provider is mounted here on purpose.
    render(<SettingHint text="the full explanation" />)
    const button = container.querySelector('button[data-testid="setting-hint"]') as HTMLElement
    expect(button).not.toBeNull()
    expect(button.getAttribute('aria-label')).toBe('More information')
    // Single hover channel: the Radix tooltip is the trigger, no `title`
    // alongside it (title policy — channels are mutually exclusive).
    expect(button.hasAttribute('title')).toBe(false)
    expect(button.getAttribute('data-slot')).toBe('tooltip-trigger')
    // Icon-only: the lucide question-in-circle glyph, not text.
    expect(button.querySelector('svg')).not.toBeNull()
    expect(button.textContent).toBe('')
    // Muted resting color: a fraction of muted-foreground — quieter than the
    // caption text it trails — brightening to full muted-foreground on hover.
    expect(button.getAttribute('class')).toContain('text-muted-foreground/60')
    expect(button.getAttribute('class')).toContain('hover:text-muted-foreground')
  })

  it('reveals the full hint text in the tooltip on hover', async () => {
    const full = 'The complete explanation, kept one hover away from the one-line digest.'
    render(<SettingHint text={full} />)
    const button = container.querySelector('button[data-testid="setting-hint"]') as HTMLElement
    await hover(button)
    const tip = document.body.querySelector('[data-slot="tooltip-content"]')
    expect(tip).not.toBeNull()
    expect(tip!.textContent).toContain(full)
  })

  it('opens nothing before the hover delay elapses', async () => {
    render(<SettingHint text="the full explanation" />)
    const button = container.querySelector('button[data-testid="setting-hint"]') as HTMLElement
    await act(async () => {
      button.dispatchEvent(new PointerEvent('pointerenter', { bubbles: true, pointerType: 'mouse' }))
      button.dispatchEvent(new PointerEvent('pointermove', { bubbles: true, pointerType: 'mouse' }))
      // Just under the open delay: the tooltip stays closed.
      await vi.advanceTimersByTimeAsync(TOOLTIP_DELAY_MS - 50)
    })
    expect(document.body.querySelector('[data-slot="tooltip-content"]')).toBeNull()
  })
})
