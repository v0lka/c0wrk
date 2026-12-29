// @vitest-environment jsdom
// Radix Presence needs requestAnimationFrame; jsdom lacks it. Also stubs
// ResizeObserver for the same reason (see the bookmarks tests).
import { vi, describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { PlanStepBlock } from './PlanStepBlock'
import { turnWorkOwners } from './turnWorkOwners'
import { TooltipProvider, TOOLTIP_DELAY_MS } from '@/components/ui/tooltip'
import { BookmarkableContext } from './BookmarkableContext'
import { SearchHighlightContext, type SearchRenderState } from './SearchHighlightContext'
import { useChatStore } from '@/stores/chatStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import type { DisplayItem } from '@/types/messages'

type PlanStepItem = Extract<DisplayItem, { kind: 'plan_step' }>

function makeStep(overrides: Partial<PlanStepItem> = {}): PlanStepItem {
  return {
    kind: 'plan_step',
    id: 'step-1',
    stepId: 'step_1',
    stepNum: 1,
    title: 'Do the thing',
    status: 'running',
    children: [],
    ...overrides,
  }
}

const CHILD: DisplayItem = { kind: 'memory_read', id: 'mem-1', content: 'BODY_MARKER' }

describe('PlanStepBlock', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    // The Radix tooltip opens on its real delayDuration timer — drive it with
    // vitest virtual time: a real promise-delay wait is forbidden timing debt
    // (internal/testtiming TestNoNewTimingDebt).
    vi.useFakeTimers()
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback): number => {
      cb(0)
      return 0
    })
    vi.stubGlobal('cancelAnimationFrame', () => {})
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      unobserve() {}
      disconnect() {}
    })
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
    useSessionStore.setState({ activeSessionId: 'sess-1' })
    useChatStore.setState({ sessionTokens: {}, stepContextFill: {}, stepContextTokens: {} })
    useSearchStore.getState().clear()
    useInputModeStore.setState({ mode: 'chat' })
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    // Restore real timers only after unmount: the unmount cleanup cleared any
    // pending Radix timer, so nothing fires into a dead tree.
    vi.useRealTimers()
    frameQueue = []
    vi.unstubAllGlobals()
    container.remove()
    document.body.replaceChildren()
  })

  const render = (item: PlanStepItem) =>
    act(() => {
      // bookmarkable=false keeps the test free of the hover/bookmark stores.
      root.render(
        <TooltipProvider>
          <BookmarkableContext.Provider value={false}>
            <PlanStepBlock item={item} />
          </BookmarkableContext.Provider>
        </TooltipProvider>,
      )
    })

  // Radix keeps CollapsibleContent mounted and toggles `data-state`
  // (open/closed) + `hidden`, so assert on that rather than on presence.
  const state = () =>
    container.querySelector('[data-slot="collapsible-content"]')?.getAttribute('data-state')
  const trigger = () => container.querySelector('[data-slot="collapsible-trigger"]') as HTMLElement

  it('renders collapsed by default while running (no auto-open)', () => {
    render(makeStep({ status: 'running', children: [CHILD] }))
    expect(state()).toBe('closed')
  })

  // --- forced model badge (additive: absent = unchanged render) ---
  // The badge is visible only when the pin differs from the conductor's
  // session model (the shared DelegateModelBadge rule); with no session tokens the
  // conductor model is unknown, so the badge stays visible.

  it('renders the forced model badge when the start event carried one', () => {
    render(makeStep({ status: 'running', model: 'local-llm/qwen3:8b' }))
    const badge = container.querySelector('[data-slot="badge"][title="local-llm/qwen3:8b"]')
    expect(badge).not.toBeNull()
    expect(badge!.textContent).toBe('qwen3:8b')
    // The shared status-bar pill: outline variant, bare model name as the
    // visible text (provider prefix stripped), full composite as the tooltip.
    expect(badge!.getAttribute('data-variant')).toBe('outline')
    // The badge is a header hint, not an auto-expanded body.
    expect(state()).toBe('closed')
  })

  it('hides the badge when the pinned model bare-matches the session model', () => {
    useChatStore.setState({
      sessionTokens: {
        'sess-1': { total_input_tokens: 1, total_output_tokens: 1, model: 'qwen3:8b', family: 'qwen' },
      },
    })
    render(makeStep({ status: 'running', model: 'local-llm/qwen3:8b' }))
    // The provider prefix is an implementation detail — same bare model as the
    // conductor's carries no information.
    expect(container.querySelector('[data-slot="badge"]')).toBeNull()
  })

  it('shows the badge when the pinned model differs from the session model', () => {
    useChatStore.setState({
      sessionTokens: {
        'sess-1': { total_input_tokens: 1, total_output_tokens: 1, model: 'claude-sonnet', family: 'anthropic' },
      },
    })
    render(makeStep({ status: 'running', model: 'local-llm/qwen3:8b' }))
    // Shared status-bar pill: the visible text is the bare model name, the
    // tooltip carries the full composite.
    const badge = container.querySelector('[data-slot="badge"][title="local-llm/qwen3:8b"]')
    expect(badge).not.toBeNull()
    expect(badge!.textContent).toBe('qwen3:8b')
  })

  it('renders no model badge when the start event carries none', () => {
    render(makeStep({ status: 'completed' }))
    expect(container.querySelector('[data-slot="badge"]')).toBeNull()
    expect(container.textContent).not.toContain('Forced model')
  })

  it('renders collapsed by default once completed', () => {
    render(makeStep({ status: 'completed', children: [CHILD] }))
    expect(state()).toBe('closed')
  })

  it('renders collapsed by default when failed', () => {
    render(makeStep({ status: 'failed', error: 'boom', children: [CHILD] }))
    expect(state()).toBe('closed')
  })

  it('expands its body when the user clicks the header', () => {
    render(makeStep({ status: 'running', children: [CHILD] }))
    act(() => {
      trigger().dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(state()).toBe('open')
  })

  // --- work-unit recovery statuses (applied by the session-load reconciliation) ---

  it('renders an interrupted step with an "— interrupted" hint', () => {
    render(makeStep({ status: 'interrupted', children: [CHILD] }))
    expect(container.textContent).toContain('interrupted')
    expect(state()).toBe('closed')
  })

  it('gives a paused step the warning status icon', () => {
    render(makeStep({ status: 'paused', children: [CHILD] }))
    expect(container.querySelector('svg.text-warning')).not.toBeNull()
  })

  // --- header cluster: checklist progress + context fill ---

  const checklist = (checked: boolean[]): DisplayItem => ({
    kind: 'checklist',
    id: 'cl-1',
    stepId: 'step_1',
    active: true,
    items: checked.map(c => ({ text: c ? 'done thing' : 'todo thing', checked: c })),
  })

  it('shows the checklist progress (icon, status-colored bar, N/M) before the context fill', () => {
    useChatStore.setState({ stepContextFill: { 'sess-1': { step_1: 42 } } })
    render(makeStep({ status: 'running', children: [CHILD, checklist([true, true, false])] }))
    const header = container.querySelector('[data-slot="collapsible-trigger"]')!
    expect(header.textContent).toContain('2/3')
    expect(header.textContent).toContain('42%')
    const checklistWrap = header.querySelector('[title="Checklist: 2 of 3"]')
    expect(checklistWrap).not.toBeNull()
    const fillWrap = header.querySelector('[title="Context fill: 42%"]')
    expect(fillWrap).not.toBeNull()
    // Order: the checklist cluster precedes the context control.
    expect(
      checklistWrap!.compareDocumentPosition(fillWrap!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    // The bar follows the step's current status color (running → info blue),
    // not a fixed success green.
    expect(checklistWrap!.querySelector('.bg-info')).not.toBeNull()
    expect(checklistWrap!.querySelector('.bg-success')).toBeNull()
  })

  it('tints the checklist indicator with each status accent', () => {
    const barClass = (status: PlanStepItem['status']) => {
      render(makeStep({ status, children: [CHILD, checklist([false])] }))
      const wrap = container.querySelector('[title^="Checklist:"]')!
      return {
        success: !!wrap.querySelector('.bg-success'),
        destructive: !!wrap.querySelector('.bg-destructive'),
        warning: !!wrap.querySelector('.bg-warning'),
        muted: !!wrap.querySelector('.bg-muted-foreground'),
      }
    }
    expect(barClass('completed').success).toBe(true)
    expect(barClass('failed').destructive).toBe(true)
    expect(barClass('paused').warning).toBe(true)
    expect(barClass('interrupted').muted).toBe(true)
  })

  it('renders the context fill without a checklist (no checklist cluster)', () => {
    useChatStore.setState({ stepContextFill: { 'sess-1': { step_1: 7 } } })
    render(makeStep({ status: 'running', children: [CHILD] }))
    const header = container.querySelector('[data-slot="collapsible-trigger"]')!
    expect(header.querySelector('[title^="Checklist:"]')).toBeNull()
    expect(header.querySelector('[title="Context fill: 7%"]')).not.toBeNull()
  })

  it('renders no header cluster without checklist or fill data', () => {
    render(makeStep({ status: 'running', children: [CHILD] }))
    const header = container.querySelector('[data-slot="collapsible-trigger"]')!
    expect(header.querySelector('[title^="Checklist:"]')).toBeNull()
    expect(header.querySelector('[title^="Context fill:"]')).toBeNull()
  })

  it('shows the token counts in the context tooltip (N of M)', () => {
    useChatStore.setState({
      stepContextFill: { 'sess-1': { step_1: 50 } },
      stepContextTokens: { 'sess-1': { step_1: { used_tokens: 4000, max_tokens: 8000 } } },
    })
    render(makeStep({ status: 'running', children: [CHILD] }))
    expect(container.querySelector('[title="Context fill: 4.0K of 8.0K"]')).not.toBeNull()
  })

  it('hides the context fill when tokens are spent but percent is missing', () => {
    useChatStore.setState({ stepContextFill: {}, stepContextTokens: { 'sess-1': { step_1: { used_tokens: 1, max_tokens: 10 } } } })
    render(makeStep({ status: 'running', children: [CHILD] }))
    expect(container.querySelector('[title^="Context fill:"]')).toBeNull()
  })

  it('re-renders the header when the checklist child updates', () => {
    render(makeStep({ status: 'running', children: [CHILD, checklist([true, false])] }))
    const header = () => container.querySelector('[data-slot="collapsible-trigger"]')!
    expect(header().querySelector('[title="Checklist: 1 of 2"]')).not.toBeNull()

    // Fresh wrapper objects (what groupMessages produces on every rebuild);
    // the recursive memo comparator must see the checked flip and re-render.
    const updated = makeStep({ status: 'running', children: [CHILD, checklist([true, true])] })
    act(() => {
      root.render(
        <TooltipProvider>
          <BookmarkableContext.Provider value={false}>
            <PlanStepBlock item={updated} />
          </BookmarkableContext.Provider>
        </TooltipProvider>,
      )
    })
    expect(header().querySelector('[title="Checklist: 1 of 2"]')).toBeNull()
    expect(header().querySelector('[title="Checklist: 2 of 2"]')).not.toBeNull()
  })

  // --- summary hint: overflow-gated custom ToolTip (rendered markdown) ---

  // Floating-ui's updatePositionStrategy="always" (StepTooltip) drives a
  // requestAnimationFrame LOOP while a tooltip is open. The file-wide
  // synchronous rAF stub (above, for Radix Presence) would recurse into that
  // loop forever — these tests swap in a bounded frame queue: frames are
  // collected and flushed a few rounds per hover instead of looping.
  let frameQueue: Array<FrameRequestCallback> = []
  const queueFramesStub = (cb: FrameRequestCallback): number => {
    frameQueue.push(cb)
    return frameQueue.length
  }
  const flushFrames = (rounds: number): void => {
    for (let i = 0; i < rounds; i++) {
      const pending = frameQueue
      frameQueue = []
      for (const cb of pending) cb(0)
      if (frameQueue.length === 0) break
    }
  }

  /** jsdom has no layout — force every element to report horizontal overflow
   * so the mount measurement arms the EllipsisHint gate. Returns the restore
   * function (descriptor hygiene). */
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

  /** Hover a span long enough for its Radix tooltip to open (virtual time).
   * Swaps the file-wide synchronous rAF stub for the bounded frame queue for
   * the duration of the call (afterEach's unstubAllGlobals restores). */
  const hover = (el: HTMLElement) => {
    vi.stubGlobal('requestAnimationFrame', queueFramesStub)
    return act(async () => {
      el.dispatchEvent(new PointerEvent('pointerenter', { bubbles: true, pointerType: 'mouse' }))
      el.dispatchEvent(new PointerEvent('pointermove', { bubbles: true, pointerType: 'mouse' }))
      // Virtual time: fire the Radix open timer without a real wait.
      await vi.advanceTimersByTimeAsync(TOOLTIP_DELAY_MS + 50)
      flushFrames(4)
    })
  }

  /** The header's summary-hint span, keyed by its exact visible text. */
  const hintSpan = (text: string): HTMLElement | undefined =>
    Array.from(trigger().querySelectorAll<HTMLElement>('span[data-slot="tooltip-trigger"]'))
      .find((s) => s.textContent === text)

  it('wires no hint at all without a description (even when the line overflows)', async () => {
    const restore = forceOverflow()
    try {
      render(makeStep({ status: 'running', description: '' }))
      const label = trigger().querySelector('span.text-sm') as HTMLElement | null
      expect(label?.textContent).toBe('Step 1: Do the thing')
      // No native title (R4) and no Radix trigger wired.
      expect(trigger().hasAttribute('title')).toBe(false)
      expect(label?.hasAttribute('title')).toBe(false)
      expect(label?.getAttribute('data-slot')).not.toBe('tooltip-trigger')
      await hover(label!)
      expect(document.body.querySelector('[data-slot="tooltip-content"]')).toBeNull()
    } finally {
      restore()
    }
  })

  it('wires no hint while the summary line fits', async () => {
    // jsdom lays out nothing: a plain render reports no overflow, so the
    // description-bearing label carries no tooltip trigger at all.
    render(makeStep({ status: 'running', description: 'A description' }))
    const label = trigger().querySelector('span.text-sm') as HTMLElement | null
    expect(label?.textContent).toBe('Step 1: Do the thing')
    expect(trigger().hasAttribute('title')).toBe(false)
    expect(label?.getAttribute('data-slot')).not.toBe('tooltip-trigger')
    await hover(label!)
    expect(document.body.querySelector('[data-slot="tooltip-content"]')).toBeNull()
  })

  it('reveals the description through the custom ToolTip only when the line overflows', async () => {
    const restore = forceOverflow()
    try {
      // Fresh mount under forced overflow: the gate is measured on mount (the
      // fullText-keyed effect would not re-run on a same-text re-render).
      act(() => { root.unmount() })
      container.replaceChildren()
      root = createRoot(container)
      render(makeStep({ status: 'running', description: 'Runs **vitest** twice' }))
      const label = hintSpan('Step 1: Do the thing')
      expect(label).not.toBeUndefined()
      // No native title anywhere — the Radix tooltip is the only channel (R4).
      expect(trigger().hasAttribute('title')).toBe(false)
      expect(label!.hasAttribute('title')).toBe(false)
      await hover(label!)
      const tip = document.body.querySelector('[data-slot="tooltip-content"]')
      expect(tip).not.toBeNull()
      expect(tip!.textContent).toContain('Runs vitest twice')
      // Markdown-RENDERED, not a raw string: the bold span became real markup
      // inside the markdown wrapper div.
      expect(tip!.querySelector('div')).not.toBeNull()
      expect(tip!.querySelector('strong')?.textContent).toBe('vitest')
    } finally {
      restore()
    }
  })

  // Collapse-owner registration: the card publishes its CHILDREN's anchor
  // keys under its own revealId so the scroll manager's reveal loop can open
  // it for a nested match (silent-mode autonomy audit rows etc. — the
  // "first N matches never display" regression). Unmounting restores/removes.
  it('registers its children as collapse-owned and unregisters on unmount', () => {
    const item = makeStep({ status: 'completed', children: [CHILD] })
    render(item)
    expect(turnWorkOwners.get('mem-1')).toBe('step-1')
    act(() => { root.unmount() })
    expect(turnWorkOwners.get('mem-1')).toBeUndefined()
  })

  it('registers a plan/subagent child under BOTH its bookmark key and stepId', () => {
    const nested = {
      kind: 'plan_step',
      id: 'nested-step-9',
      stepId: 'nested_step_9',
      stepNum: 9,
      title: 'Nested',
      status: 'completed',
      children: [],
    } as DisplayItem
    render(makeStep({ status: 'completed', children: [nested] }))
    expect(turnWorkOwners.get('nested-step-9')).toBe('step-1')
    expect(turnWorkOwners.get('nested_step_9')).toBe('step-1')
    act(() => { root.unmount() })
    expect(turnWorkOwners.get('nested-step-9')).toBeUndefined()
    expect(turnWorkOwners.get('nested_step_9')).toBeUndefined()
  })

  // --- chat-search navigation latch + the body-only corpus copies ---
  // The header keeps its truncated "— <error>" suffix row in EVERY mode. The
  // body's full-error / description copies render ONLY while a search is
  // active (plain text, search-marked): they exist so a match counted in the
  // clipped suffix / hover-tooltip-only description always has a visible,
  // marked copy once the latch opened the card — without a search they are
  // duplicated chrome.

  const ERROR_TEXT = 'boom: the full failure line that the header suffix truncates away'

  /** Seed an active match, like a completed search run (search mode on —
   *  the mode the panel navigates matches in). */
  const seedActiveMatch = (fieldId: string): void => {
    useInputModeStore.setState({ mode: 'search' })
    useSearchStore.setState({
      query: 'boom',
      results: [{ itemKey: 'step-1', fieldId, start: 0, end: 4 }],
      countsByItem: new Map([['step-1', 1]]),
      activeIndex: 0,
    })
  }
  const searchState = (fieldId: string): SearchRenderState => ({
    query: 'boom',
    caseSensitive: false,
    regex: false,
    results: [{ itemKey: 'step-1', fieldId, start: 0, end: 4 }],
    activeIndex: 0,
  })
  const renderWithSearch = (item: PlanStepItem, state: SearchRenderState) =>
    act(() => {
      root.render(
        <TooltipProvider>
          <BookmarkableContext.Provider value={false}>
            <SearchHighlightContext.Provider value={state}>
              <PlanStepBlock item={item} />
            </SearchHighlightContext.Provider>
          </BookmarkableContext.Provider>
        </TooltipProvider>,
      )
    })
  const content = (): HTMLElement =>
    container.querySelector('[data-slot="collapsible-content"]') as HTMLElement

  it('latches open when the active match targets this step and mounts the mark in the body', () => {
    seedActiveMatch('error')
    renderWithSearch(makeStep({ status: 'failed', error: ERROR_TEXT }), searchState('error'))
    // The latch opened the card before the scroll looked for the mark.
    expect(state()).toBe('open')
    // The FULL error text is in the body and carries the search mark (the
    // 'error' corpus field is raw text → plain-text SearchMarkText marks).
    expect(content().textContent).toContain(ERROR_TEXT)
    expect(content().querySelector('mark[data-search-mark]')).not.toBeNull()
    // The truncated suffix row is still in the header, as before.
    expect(trigger().textContent).toContain('—')
    expect(trigger().querySelector('[title="' + ERROR_TEXT + '"]')).not.toBeNull()
    // While the body copy is mounted the header suffix stays UNMARKED: both
    // copies share the 'error' field's token, so an unmuted suffix would
    // light two active marks per match (the body copy is the landing
    // surface).
    expect(trigger().querySelector('mark[data-search-mark]')).toBeNull()
  })

  it('keeps the failed error out of the body without a search (the header suffix is the surface)', () => {
    render(makeStep({ status: 'failed', error: ERROR_TEXT }))
    act(() => {
      trigger().dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(state()).toBe('open')
    // No search → no body copy: the inline copy exists only so a counted
    // match has a markable surface while a search is active; the expanded
    // body stays the pre-search render (children only).
    expect(content().textContent).not.toContain(ERROR_TEXT)
    // The header suffix row still renders the error.
    expect(trigger().textContent).toContain(ERROR_TEXT)
  })

  it('does not render the error body for a non-failed status', () => {
    render(makeStep({ status: 'completed', error: ERROR_TEXT, children: [CHILD] }))
    act(() => {
      trigger().dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(content().textContent).not.toContain(ERROR_TEXT)
  })

  it('does not auto-open a content-less step whose only match is the header title (hasDetails-aware latch)', () => {
    seedActiveMatch('title')
    renderWithSearch(
      makeStep({ status: 'completed', description: '', children: [] }),
      searchState('title'),
    )
    // Nothing to reveal — the body has no description, no error, no children.
    expect(state()).toBe('closed')
  })

  it('still auto-opens a step with body content when the active match targets it', () => {
    seedActiveMatch('title')
    renderWithSearch(
      makeStep({ status: 'completed', description: 'Has a description', children: [] }),
      searchState('title'),
    )
    expect(state()).toBe('open')
  })
})
