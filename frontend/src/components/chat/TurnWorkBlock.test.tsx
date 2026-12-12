// @vitest-environment jsdom
// Radix Presence needs requestAnimationFrame; jsdom lacks it. Also stubs
// ResizeObserver for the same reason (see the bookmarks tests).
import { vi, describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { TurnWorkBlock } from './TurnWorkBlock'
import { TooltipProvider, TOOLTIP_DELAY_MS } from '@/components/ui/tooltip'
import { turnWorkOwners } from './turnWorkOwners'
import { bookmarkKey } from '@/lib/bookmarks'
import { BookmarkableContext } from './BookmarkableContext'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'

let seq = 0
function mkMsg(type: ChatMessageUI['type'], content: string, timestamp = 0): ChatMessageUI {
  seq++
  return { id: `msg-${seq}`, sessionId: 's1', type, content, timestamp }
}

const assistant = (content = 'answer', timestamp?: number) =>
  ({ kind: 'assistant', message: mkMsg('assistant', content, timestamp) }) as DisplayItem
const tool = (toolName = 'bash') =>
  ({ kind: 'tool', id: `tool-${++seq}`, toolName, args: 'ls', status: 'success' }) as DisplayItem
const service = () =>
  ({ kind: 'service', id: `svc-${++seq}`, variant: 'status', content: 'Working…' }) as DisplayItem
const errorItem = (timestamp?: number) =>
  ({ kind: 'error', message: mkMsg('error', 'boom', timestamp) }) as DisplayItem
const memoryRead = (content = 'BODY_MARKER') =>
  ({ kind: 'memory_read', id: `mem-${++seq}`, content }) as DisplayItem

describe('TurnWorkBlock', () => {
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

  const render = (
    work: DisplayItem[],
    tail: DisplayItem[],
    tailSlot?: React.ReactNode,
    opts?: { live?: boolean; supersededByTurn?: boolean; cutByStep?: boolean },
  ) =>
    act(() => {
      root.render(
        <TooltipProvider>
          <BookmarkableContext.Provider value={false}>
            <TurnWorkBlock
              live={opts?.live ?? false}
              supersededByTurn={opts?.supersededByTurn ?? false}
              cutByStep={opts?.cutByStep ?? false}
              work={work}
              tail={tail}
              tailSlot={tailSlot}
            />
          </BookmarkableContext.Provider>
        </TooltipProvider>,
      )
    })

  const state = () =>
    container.querySelector('[data-slot="collapsible-content"]')?.getAttribute('data-state')
  const trigger = () => container.querySelector('[data-slot="collapsible-trigger"]') as HTMLElement
  const click = () =>
    act(() => {
      trigger().dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })

  // --- header hint helpers (custom ToolTip contract) ---

  // Floating-ui's updatePositionStrategy="always" (StepTooltip) drives a
  // requestAnimationFrame LOOP while a tooltip is open. The file-wide
  // synchronous rAF stub (below, for Radix Presence) would recurse into that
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
   * so the mount measurement arms every EllipsisHint gate. Returns the
   * restore function (register-descriptor hygiene). */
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

  /** The header's tooltip triggers, keyed by their exact visible text. */
  const hintSpan = (text: string): HTMLElement | undefined =>
    Array.from(trigger().querySelectorAll<HTMLElement>('span[data-slot="tooltip-trigger"]'))
      .find((s) => s.textContent === text)

  // --- auto open state (live-semantics) ---

  it('is open only while the turn is LIVE (empty tail + live=true)', () => {
    render([tool(), memoryRead()], [], undefined, { live: true })
    expect(state()).toBe('open')
    // Same empty tail but the turn is not live (paused / superseded / ended
    // without an answer): the block is settled — collapsed.
    render([tool(), memoryRead()], [], undefined, { live: false })
    expect(state()).toBe('closed')
  })

  it('auto-collapses when the turn stops being live, answer or not', () => {
    render([tool()], [], undefined, { live: true })
    expect(state()).toBe('open')
    // The answer commits while still live (an intermediate answer of a
    // multi-step task): the turn can still produce items — stays open.
    render([tool()], [assistant()], undefined, { live: true })
    expect(state()).toBe('open')
    // The task ends: settled regardless of the tail.
    render([tool()], [assistant()], undefined, { live: false })
    expect(state()).toBe('closed')
  })

  it('renders the body content while open and nothing once settled', () => {
    render([memoryRead()], [], undefined, { live: true })
    // The body renders inside the collapsible content slot (open).
    expect(container.querySelector('[data-slot="collapsible-content"]')!.textContent).toContain('BODY_MARKER')
    render([memoryRead()], [assistant()], undefined, { live: false })
    // Settled: collapsed — Radix keeps the (hidden) content wrapper but
    // unmounts the body; the marker remaining in the header preview is
    // expected.
    const content = container.querySelector('[data-slot="collapsible-content"]')
    expect(content?.getAttribute('data-state')).toBe('closed')
    expect(content?.textContent ?? '').not.toContain('BODY_MARKER')
  })

  // --- manual toggle vs the auto rule ---

  it('manual collapse wins over the auto-open state while still running', () => {
    render([tool()], [], undefined, { live: true })
    click()
    expect(state()).toBe('closed')
    // A re-render while still live (work grew) keeps the user's choice.
    render([tool(), tool()], [], undefined, { live: true })
    expect(state()).toBe('closed')
  })

  it('clears the manual override when the turn settles so the auto rule decides', () => {
    render([tool()], [], undefined, { live: true })
    // Collapse then re-expand: the override is now explicitly `true` while the
    // derived state is still open.
    click()
    click()
    expect(state()).toBe('open')
    // The turn settles (task ended) — the stale override must not keep the
    // block open.
    render([tool()], [], undefined, { live: false })
    expect(state()).toBe('closed')
  })

  it('keeps a manual expansion across unrelated re-renders after the commit', () => {
    render([tool()], [assistant()])
    expect(state()).toBe('closed')
    click()
    expect(state()).toBe('open')
    // New tail items (e.g. a trailing panel) do not fight the user's choice.
    render([tool()], [assistant(), memoryRead('PANEL_MARKER')])
    expect(state()).toBe('open')
  })

  // --- search-anchor ownership (turnWorkOwners) ---

  it('a mounted plan card keeps its child keys; the fold re-claims them once it closes', () => {
    const child = tool('bash')
    const step = {
      kind: 'plan_step', id: 'plan-own-1', stepId: 'plan-own-1', stepNum: 1,
      title: 'Do it', status: 'running', children: [child],
    } as DisplayItem
    const cardId = bookmarkKey(step)
    render([step], [], undefined, { live: true })
    // The card mounts inside the OPEN fold; child effects fire first, so the
    // card owns its child — and the fold's registration must NOT have stolen
    // it (the old steal broke reveal in exactly this state: fold open + card
    // collapsed → the loop "opened" the already-open fold and dead-hopped on
    // the card's unmounted body instead of opening the card).
    expect(turnWorkOwners.get(bookmarkKey(child))).toBe(cardId)
    // Closing the fold unmounts the card (its guarded unregister drops the
    // claim); the fold's registration effect re-runs on the open flip and
    // re-claims the now-ownerless child for the closed state — the reveal
    // loop peels fold → card from there.
    render([step], [], undefined, { live: false })
    expect(turnWorkOwners.get(bookmarkKey(child))).toBe(`turn-work:${cardId}`)
  })

  // --- header: label, duration, preview, title ---

  it('renders "Work steps (N) · duration" from the first/last message timestamps', () => {
    render([assistant('intermediate', 1000), tool(), errorItem(3000)], [])
    expect(trigger().textContent).toContain('Work steps (3) · 2s')
  })

  it('omits the duration when timestamps are absent or inverted', () => {
    // Only timestamp-less items: no span computable.
    render([tool(), service(), memoryRead()], [])
    expect(trigger().textContent).toContain('Work steps (3)')
    expect(trigger().textContent).not.toContain('·')
    // The header carries NO native title at all — the label reveals itself
    // through the overflow-gated custom ToolTip instead (hints section below).
    expect(trigger().hasAttribute('title')).toBe(false)

    // Inverted span (end before start): omitted rather than negative.
    render([assistant('a', 5000), errorItem(1000)], [])
    expect(trigger().textContent).toContain('Work steps (2)')
    expect(trigger().textContent).not.toContain('·')

    // Sub-second span renders in ms.
    render([assistant('a', 1400), errorItem(1450)], [])
    expect(trigger().textContent).toContain('Work steps (2) · 50ms')
  })

  it('previews the last work item as "— <title>" (truncating span, no native title)', () => {
    render([tool(), memoryRead()], [])
    const preview = Array.from(trigger().querySelectorAll('span'))
      .find((s) => s.textContent === '— BODY_MARKER')
    expect(preview).not.toBeUndefined()
    // The reveal channel is the custom ToolTip (asserted below), never a
    // native title on the span.
    expect(preview!.hasAttribute('title')).toBe(false)
  })

  it('carries no native trigger title (the label renders as a node)', () => {
    render([tool(), tool()], [assistant()])
    expect(trigger().textContent).toContain('Work steps (2)')
    expect(trigger().hasAttribute('title')).toBe(false)
  })

  it('renders an empty work block with no preview (interrupted marker only)', () => {
    render([], [])
    expect(trigger().textContent).toBe('Work steps (0)— interrupted')
    // No native titles anywhere, and with nothing overflowing no Radix
    // tooltip trigger is wired at all.
    expect(trigger().hasAttribute('title')).toBe(false)
    expect(trigger().querySelector('span[title]')).toBeNull()
    expect(trigger().querySelector('[data-slot="tooltip-trigger"]')).toBeNull()
  })

  // --- header hints: overflow-gated custom ToolTip (rendered markdown) ---

  it('reveals the preview through the custom ToolTip only when it overflows', async () => {
    // jsdom lays out nothing, so a plain render reports no overflow: no
    // tooltip trigger is wired at all.
    render([tool(), memoryRead()], [])
    expect(trigger().querySelector('[data-slot="tooltip-trigger"]')).toBeNull()
    await hover(trigger())
    expect(document.body.querySelector('[data-slot="tooltip-content"]')).toBeNull()

    // Forced overflow arms the gate: the preview span becomes a Radix trigger
    // (no native title anywhere — R4), and hovering it opens ONE custom
    // tooltip in the body portal with the summary rendered as markdown.
    const restore = forceOverflow()
    try {
      // Fresh mount: the overflow gate is measured on mount, and the
      // fullText-keyed effect would not re-run on a same-text re-render.
      act(() => { root.unmount() })
      container.replaceChildren()
      root = createRoot(container)
      render([tool(), memoryRead()], [])
      expect(trigger().hasAttribute('title')).toBe(false)
      const preview = hintSpan('— BODY_MARKER')
      expect(preview).not.toBeUndefined()
      expect(preview!.hasAttribute('title')).toBe(false)
      await hover(preview!)
      const tip = document.body.querySelector('[data-slot="tooltip-content"]')
      expect(tip).not.toBeNull()
      expect(tip!.textContent).toContain('BODY_MARKER')
      // Markdown-rendered: the text sits in real markup, not a raw string
      // (the content box carries the tooltip slot marker; its child is the
      // markdown wrapper, not a bare text node of the content div).
      expect(tip!.querySelector('div')).not.toBeNull()
    } finally {
      restore()
    }
  })

  it('reveals the label through the custom ToolTip when the label overflows', async () => {
    const restore = forceOverflow()
    try {
      render([tool(), tool()], [assistant()])
      const label = hintSpan('Work steps (2)')
      expect(label).not.toBeUndefined()
      await hover(label!)
      const tip = document.body.querySelector('[data-slot="tooltip-content"]')
      expect(tip).not.toBeNull()
      expect(tip!.textContent).toContain('Work steps (2)')
    } finally {
      restore()
    }
  })

  // --- status icon ---

  it('shows a spinning info icon while the turn is live', () => {
    render([tool()], [], undefined, { live: true })
    const icon = container.querySelector('svg.text-info')
    expect(icon).not.toBeNull()
    expect(icon!.classList.contains('animate-spin')).toBe(true)
    // A committed intermediate answer does not change the live status.
    render([tool()], [assistant()], undefined, { live: true })
    expect(container.querySelector('svg.text-info')).not.toBeNull()
  })

  it('shows a success icon once the turn settled with an answer', () => {
    render([tool()], [assistant()], undefined, { live: false })
    expect(container.querySelector('svg.text-success')).not.toBeNull()
  })

  it('shows the interrupted marker/icon for a turn settled without an answer', () => {
    render([tool()], [], undefined, { live: false })
    expect(container.querySelector('svg.text-muted-foreground')).not.toBeNull()
    expect(trigger().textContent).toContain('— interrupted')
  })

  it('shows the neutral split marker for a turn superseded by a newer user turn', () => {
    // A nudge / follow-up displaced this turn before it answered: the work was
    // taken over, not broken — the neutral `superseded` state, never the
    // alarming `interrupted` CircleSlash.
    render([tool()], [], undefined, { live: false, supersededByTurn: true })
    const icon = container.querySelector('svg.text-muted-foreground')
    expect(icon).not.toBeNull()
    expect(trigger().textContent).toContain('— superseded')
    expect(trigger().textContent).not.toContain('— interrupted')
  })

  it('keeps a committed answer / step-cut segment ahead of the superseded-by-turn state', () => {
    // A newer turn displaced this one AFTER it answered → the answer is the
    // outcome: completed, never superseded.
    render([tool()], [assistant()], undefined, { live: false, supersededByTurn: true })
    expect(container.querySelector('svg.text-success')).not.toBeNull()
    expect(trigger().textContent).not.toContain('— superseded')
    // A segment cut out by its own step is completed regardless of a newer
    // turn superseding the turn.
    render([tool()], [], undefined, { cutByStep: true, supersededByTurn: true })
    expect(container.querySelector('svg.text-success')).not.toBeNull()
    expect(trigger().textContent).not.toContain('— superseded')
    expect(trigger().textContent).not.toContain('— interrupted')
  })

  it('re-renders on the supersededByTurn edge even when work/tail are structurally equal', () => {
    const work = [tool()]
    render(work, [], undefined, { live: false, supersededByTurn: false })
    expect(trigger().textContent).toContain('— interrupted')
    // Only `supersededByTurn` flips (fresh arrays, same structure): the block
    // must re-derive from interrupted to superseded.
    render(work, [], undefined, { live: false, supersededByTurn: true })
    expect(trigger().textContent).toContain('— superseded')
    expect(trigger().textContent).not.toContain('— interrupted')
  })

  it('shows a failure icon when the work contains an error item (live or settled)', () => {
    render([tool(), errorItem()], [], undefined, { live: true })
    expect(container.querySelector('svg.text-destructive')).not.toBeNull()
    render([tool(), errorItem()], [assistant()], undefined, { live: false })
    expect(container.querySelector('svg.text-destructive')).not.toBeNull()
  })

  // --- body rendering and memo stability ---

  it('renders work items through ChatMessageRenderer when expanded', () => {
    const child = memoryRead('NESTED_BODY')
    render([tool('bash_exec'), child], [])
    expect(container.textContent).toContain('NESTED_BODY')
    expect(container.querySelector(`[data-chevron-reveal-id^="turn-work:"]`)).not.toBeNull()
  })

  it('re-renders the header when the work grows (fresh wrappers, structural memo)', () => {
    render([tool()], [])
    expect(trigger().textContent).toContain('Work steps (1)')
    // Fresh but structurally equal: no change demanded, header stays correct.
    render([tool()], [])
    expect(trigger().textContent).toContain('Work steps (1)')
    // A genuinely new item updates the count.
    render([tool(), memoryRead()], [])
    expect(trigger().textContent).toContain('Work steps (2)')
  })

  // --- tail render-slot ---

  it('renders the tailSlot inside the open block while the turn is live', () => {
    render([tool()], [], <div data-testid="stream">partial answer</div>, { live: true })
    const content = container.querySelector('[data-slot="collapsible-content"]')!
    expect(state()).toBe('open')
    expect(content.querySelector('[data-testid="stream"]')).not.toBeNull()
    // The slot renders BELOW the work list (inside the bordered body).
    const text = content.textContent ?? ''
    expect(text.indexOf('BODY')).toBeLessThan(text.indexOf('partial answer'))
  })

  it('drops the tailSlot once the turn settles (block collapsed)', () => {
    const slot = <div data-testid="stream">partial answer</div>
    render([tool()], [], slot, { live: true })
    expect(container.querySelector('[data-testid="stream"]')).not.toBeNull()
    render([tool()], [assistant('final')], slot, { live: false })
    expect(state()).toBe('closed')
    // Radix unmounts collapsed content: the stream is gone from the block.
    // (The settled answer itself is rendered OUTSIDE the block — by the root
    // renderer as a tail row — so it must NOT appear in the block's DOM.)
    expect(container.querySelector('[data-testid="stream"]')).toBeNull()
    expect(container.textContent).not.toContain('partial answer')
  })

  // --- header: checklist progress chip (plan-step parity) ---

  it('renders a checklist progress chip in the header, tinted by the block status accent', () => {
    const mkChecklist = (items: Array<{ text: string; checked: boolean }>): DisplayItem =>
      ({ kind: 'checklist', id: `cl-${++seq}`, stepId: null, items, active: true })
    // Running block: the chip follows the info accent.
    render([tool()], [mkChecklist([
      { text: 'a', checked: true },
      { text: 'b', checked: false },
    ])], undefined, { live: true })
    const chip = trigger().querySelector('[role="progressbar"]')
    expect(chip).not.toBeNull()
    expect(chip!.getAttribute('aria-valuenow')).toBe('1')
    expect(chip!.getAttribute('aria-valuemax')).toBe('2')
    expect(chip!.querySelector('svg.text-info')).not.toBeNull()
    // Settled with an answer: the chip follows the success accent.
    render([tool()], [mkChecklist([{ text: 'a', checked: true }]), assistant()], undefined, { live: false })
    const settledChip = trigger().querySelector('[role="progressbar"]')
    expect(settledChip).not.toBeNull()
    expect(settledChip!.querySelector('svg.text-success')).not.toBeNull()
  })

  it('shows the LAST checklist in the tree when several exist (they supersede each other)', () => {
    const mkChecklist = (items: Array<{ text: string; checked: boolean }>): DisplayItem =>
      ({ kind: 'checklist', id: `cl-${++seq}`, stepId: null, items, active: true })
    render(
      [mkChecklist([{ text: 'old-1', checked: true }, { text: 'old-2', checked: true }])],
      [mkChecklist([{ text: 'new-1', checked: true }, { text: 'new-2', checked: false }, { text: 'new-3', checked: false }])],
      undefined,
      { live: true },
    )
    const chip = trigger().querySelector('[role="progressbar"]')!
    expect(chip.getAttribute('aria-valuenow')).toBe('1')
    expect(chip.getAttribute('aria-valuemax')).toBe('3')
  })

  it('renders no checklist chip without a checklist', () => {
    render([tool()], [assistant()], undefined, { live: false })
    expect(trigger().querySelector('[role="progressbar"]')).toBeNull()
  })

  // --- header preview: in-flight checklist shows its last unchecked entry ---

  it('previews the last UNCHECKED entry of the current checklist (work or tail)', () => {
    const mkChecklist = (id: string, items: Array<{ text: string; checked: boolean }>): DisplayItem =>
      ({ kind: 'checklist', id, stepId: null, items, active: true })
    // Active checklists sink into the tail (grouping rule 7) — the preview
    // must find them there too.
    render(
      [tool()],
      [mkChecklist('cl-1', [
        { text: 'done step', checked: true },
        { text: 'current step marker', checked: false },
        { text: 'pending step', checked: false },
      ])],
      undefined,
      { live: true },
    )
    // The LAST unchecked entry, not the first: the preview text is the
    // pending tail of the current checklist.
    const text = trigger().textContent ?? ''
    expect(text).toContain('— pending step')
    expect(text).not.toContain('— done step')
    expect(text).not.toContain('— current step marker')
  })

  it('falls back to the default preview once the checklist is fully checked', () => {
    const cl: DisplayItem = { kind: 'checklist', id: 'cl-1', stepId: null, items: [{ text: 'done step', checked: true }], active: false }
    render([tool()], [cl, assistant('final')], undefined, { live: false })
    // Default preview: the last WORK item (the tool card "bash"), not the
    // checklist, not the answer.
    const text = trigger().textContent ?? ''
    expect(text).not.toContain('— done step')
    expect(text).toContain('— bash')
  })

  // --- memo reactivity on `live` ---

  it('re-renders on the live edge even when work/tail are structurally equal', () => {
    const work = [tool()]
    const tail: DisplayItem[] = [assistant('final')]
    render(work, tail, undefined, { live: true })
    expect(state()).toBe('open')
    expect(container.querySelector('svg.text-info')).not.toBeNull()
    // Only `live` flips (fresh task_active=false with the same item arrays).
    render(work, tail, undefined, { live: false })
    expect(state()).toBe('closed')
    expect(container.querySelector('svg.text-success')).not.toBeNull()
  })

  // --- turnWorkOwners registration ---

  it('registers every top-level work item under its revealId and unregisters on unmount', () => {
    const t1 = tool()
    const t2 = memoryRead('registered')
    render([t1, t2], [])
    const k1 = bookmarkKey(t1)
    const k2 = bookmarkKey(t2)
    const revealId = turnWorkOwners.get(k1)
    expect(revealId).toBeDefined()
    expect(turnWorkOwners.get(k2)).toBe(revealId) // both → same block

    // The revealId is stable and item-derived: matches the block's chevron id.
    expect(container.querySelector(`[data-chevron-reveal-id="${revealId}"]`)).not.toBeNull()

    act(() => { root.unmount() })
    expect(turnWorkOwners.get(k1)).toBeUndefined()
    expect(turnWorkOwners.get(k2)).toBeUndefined()
    root = createRoot(container) // afterEach unmounts again — tolerate that
  })

  it('re-registers when the block identity changes (different revealId owner)', () => {
    const t1 = tool()
    render([t1], [])
    const id1 = turnWorkOwners.get(bookmarkKey(t1))
    render([t1, memoryRead()], [])
    // Same first item → same revealId; both keys still owned by the block.
    expect(turnWorkOwners.get(bookmarkKey(t1))).toBe(id1)
    expect(id1).toBeDefined()
  })

  it('registers plan_step/subagent items under BOTH their event id and step id', () => {
    const planStep: DisplayItem = {
      kind: 'plan_step', id: 'plan-step-evt-1', stepId: 'step_7', stepNum: 1,
      title: 'Do it', status: 'completed', children: [],
    }
    const subagentItem: DisplayItem = {
      kind: 'subagent', id: 'sub-1', stepId: 'step_8',
      title: 'Agent', status: 'completed', children: [],
    }
    render([planStep, subagentItem], [])
    // Bookmarks navigate by the item's `id` (the plan_step_start EVENT id);
    // PlanView's scrollToStep navigates by the plan `stepId`. Both keys must
    // resolve to the same owning block.
    expect(turnWorkOwners.get('plan-step-evt-1')).toBeDefined()
    expect(turnWorkOwners.get('step_7')).toBe(turnWorkOwners.get('plan-step-evt-1'))
    expect(turnWorkOwners.get('sub-1')).toBeDefined()
    expect(turnWorkOwners.get('step_8')).toBe(turnWorkOwners.get('sub-1'))

    act(() => { root.unmount() })
    // Cleanup is symmetric: both key spaces are evicted.
    expect(turnWorkOwners.get('plan-step-evt-1')).toBeUndefined()
    expect(turnWorkOwners.get('step_7')).toBeUndefined()
    expect(turnWorkOwners.get('step_8')).toBeUndefined()
    root = createRoot(container) // afterEach unmounts again — tolerate that
  })

  // Descendant registration: a plan/subagent card INSIDE the fold mounts its
  // own collapsible only after the fold opens — until then its children
  // (silent-mode autonomy audit rows, delegated tools) must resolve to the
  // FOLD's revealId so the reveal loop can start peeling the chain (search-nav
  // regression: nested audit rows were unowned and search navigation silently
  // no-op'd on them — the "first N matches never display" class of bug).
  it('registers descendant keys of folded plan/subagent cards under the fold revealId', () => {
    const planStep = {
      kind: 'plan_step', id: 'plan-step-evt-2', stepId: 'step_9',
      title: 'Step', status: 'completed',
      children: [
        { kind: 'memory_read', id: 'audit-1', content: 'x' },
        { kind: 'tool', id: 'tool-nested-1', toolName: 'bash', args: 'ls', status: 'success' },
      ],
    } as DisplayItem
    render([planStep], [])
    const revealId = turnWorkOwners.get('plan-step-evt-2')
    expect(revealId).toBeDefined()
    expect(turnWorkOwners.get('audit-1')).toBe(revealId)
    expect(turnWorkOwners.get('tool-nested-1')).toBe(revealId)

    act(() => { root.unmount() })
    expect(turnWorkOwners.get('audit-1')).toBeUndefined()
    expect(turnWorkOwners.get('tool-nested-1')).toBeUndefined()
    root = createRoot(container) // afterEach unmounts again — tolerate that
  })
})
