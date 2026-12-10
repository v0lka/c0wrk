// @vitest-environment jsdom
// Integration tests: the bookmark/step navigation callbacks registered by
// ChatScrollManager must land the target block BELOW the floating sticky
// user-message bar (which covers the scrollport top while its turn is in
// view), not at the geometric top where the bar hides the block's beginning.
import { act, useEffect, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ChatScrollManager } from './ChatScrollManager'
import { ScrollProvider, useScrollContext } from './ScrollContext'
import { collapsibleRegistry } from './collapsibleRegistry'
import { turnWorkOwners } from './turnWorkOwners'
import { useChatStore } from '@/stores/chatStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useSearchStore } from '@/stores/searchStore'
import type { ChatMessageUI } from '@/types/messages'

let root: Root | null = null

// Context callbacks captured by the probe so tests can trigger navigation the
// same way BookmarksPanel / plan panels / the chat search do.
let navigateBookmark: ((key: string) => void) | null = null
let navigateStep: ((stepId: string) => void) | null = null
let navigateMatch: ((key: string) => void) | null = null

function Probe() {
  const ctx = useScrollContext()
  navigateBookmark = ctx.scrollToBookmark
  navigateStep = ctx.scrollToStep
  navigateMatch = ctx.scrollToMatch
  return null
}

function rect({ top, height }: { top: number; height: number }): DOMRect {
  return {
    top,
    height,
    bottom: top + height,
    left: 0,
    right: 0,
    width: 0,
    x: 0,
    y: top,
    toJSON: () => ({}),
  } as DOMRect
}

interface Geometry {
  viewportTop: number
  barHeight: number
  targetTop: number
  scrollTop: number
}

/** Render the scroll manager with a floating user-message bar followed by a
 *  bookmarkable block, then mock the geometry jsdom cannot compute. */
function renderWithChatStream({ viewportTop, barHeight, targetTop, scrollTop }: Geometry) {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
  root = createRoot(container)
  act(() => {
    root!.render(
      <ScrollProvider>
        <Probe />
        <ChatScrollManager sessionId={null} messages={[]} streamingText={undefined} scrollRef={scrollRef}>
          <div>
            {/* Floating pinned user message of the current turn. */}
            <div data-sticky-user-message data-bookmark-id="user-1" />
            {/* The bookmarked event later in the same turn. */}
            <div data-bookmark-id="evt-1" data-step-id="step-9" />
          </div>
        </ChatScrollManager>
      </ScrollProvider>,
    )
  })

  const viewport = scrollRef.current!
  const [bar, target] = Array.from(viewport.querySelectorAll('[data-bookmark-id]'))
  if (!bar || !target) throw new Error('sticky bar and bookmarked block must render for geometry mocking')
  vi.spyOn(bar, 'getBoundingClientRect').mockReturnValue(rect({ top: viewportTop + 20, height: barHeight }))
  vi.spyOn(target, 'getBoundingClientRect').mockReturnValue(rect({ top: targetTop, height: 400 }))
  vi.spyOn(viewport, 'getBoundingClientRect').mockReturnValue(rect({ top: viewportTop, height: 600 }))
  Object.defineProperty(viewport, 'scrollTop', { value: scrollTop, writable: true, configurable: true })
  const scrollTo = vi.fn()
  viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
  return { viewport, scrollTo, target }
}

beforeEach(() => {
  document.body.replaceChildren()
  vi.restoreAllMocks()
  navigateBookmark = null
  navigateStep = null
  navigateMatch = null
  // The search-path navigation (navigateMatch → scrollToMatch) is gated on
  // the input mode in production — the panel only steps matches while the
  // search UI is up, and the mark-wait poll / reveal chain exit silently
  // once it closes. Seed the mode for every test here (inert for the
  // bookmark/step paths, which pass no gate).
  useInputModeStore.setState({ mode: 'search' })
})

afterEach(() => {
  act(() => root?.unmount())
  root = null
  useInputModeStore.setState({ mode: 'chat' })
})

describe('ChatScrollManager bookmark/step navigation under the floating bar', () => {
  it('lands the bookmarked block below the collapsed one-line bar', () => {
    const { scrollTo } = renderWithChatStream({ viewportTop: 100, barHeight: 80, targetTop: 3000, scrollTop: 500 })

    navigateBookmark!('evt-1')

    // Plain top alignment would be 500 + (3000 - 100) = 3400; the bar's 80px
    // are subtracted so the block's beginning is not hidden underneath it.
    expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
  })

  it('lands the bookmarked block below the expanded full-message bar', () => {
    const { scrollTo } = renderWithChatStream({ viewportTop: 100, barHeight: 320, targetTop: 3000, scrollTop: 500 })

    navigateBookmark!('evt-1')

    expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 320, behavior: 'smooth' })
  })

  it('applies the same offset when navigating to a plan step', () => {
    const { scrollTo } = renderWithChatStream({ viewportTop: 100, barHeight: 80, targetTop: 3000, scrollTop: 500 })

    navigateStep!('step-9')

    expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
  })

  it('navigates to a search match exactly like a bookmark (same key space, same bar offset)', () => {
    // A chat-search match's itemKey is the item's bookmarkKey, so the match
    // contract resolves the same [data-bookmark-id] anchors — and must land
    // below the floating bar identically.
    const { scrollTo } = renderWithChatStream({ viewportTop: 100, barHeight: 80, targetTop: 3000, scrollTop: 500 })

    navigateMatch!('evt-1')

    expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
  })

  it('does not scroll when the bookmarked event is not rendered', () => {
    const { scrollTo } = renderWithChatStream({ viewportTop: 100, barHeight: 80, targetTop: 3000, scrollTop: 500 })

    navigateBookmark!('missing-event')

    expect(scrollTo).not.toHaveBeenCalled()
  })

  it('navigates to a step id containing selector metacharacters (quotes)', () => {
    // Plan step ids are LLM-authored declare_plan payloads and can carry
    // quote characters; the attribute selector must escape them instead of
    // throwing a SyntaxError DOMException inside the click handler (the
    // navigation would silently die with the chat not moving).
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    root = createRoot(container)
    act(() => {
      root!.render(
        <ScrollProvider>
          <Probe />
          <ChatScrollManager sessionId={null} messages={[]} streamingText={undefined} scrollRef={scrollRef}>
            <div data-step-id={'step-"quoted"-9'} />
          </ChatScrollManager>
        </ScrollProvider>,
      )
    })
    const viewport = scrollRef.current!
    const target = viewport.querySelector('[data-step-id]')!
    vi.spyOn(target, 'getBoundingClientRect').mockReturnValue(rect({ top: 3000, height: 400 }))
    vi.spyOn(viewport, 'getBoundingClientRect').mockReturnValue(rect({ top: 100, height: 600 }))
    Object.defineProperty(viewport, 'scrollTop', { value: 500, writable: true, configurable: true })
    const scrollTo = vi.fn()
    viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo

    expect(() => act(() => navigateStep!('step-"quoted"-9'))).not.toThrow()
    // No floating bar in this render → plain top alignment: 500 + (3000 - 100).
    expect(scrollTo).toHaveBeenCalledWith({ top: 3400, behavior: 'smooth' })
  })
})

// Finding [27]: an explicit bookmark/step navigation starts a smooth scroll;
// during its first frames the recorded scroll state still says "at bottom", so
// content growth (assistant_chunk) — or even a fresh review prompt — arriving
// in that window must not yank the viewport back to the bottom.
describe('ChatScrollManager navigation suppresses auto-scroll', () => {
  const message = (id: string): ChatMessageUI => ({
    id,
    sessionId: 's1',
    type: 'assistant',
    content: `content ${id}`,
    metadata: {},
    timestamp: 0,
  })

  /** Render the scroll manager at the bottom of a long chat; record every
   *  programmatic `scrollTop` write (jsdom computes no layout, so the getters
   *  are pinned to at-bottom geometry: 9400 + 600 >= 10000 - 50). */
  function renderAtBottomStream() {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    root = createRoot(container)
    const rerender = (messages: ChatMessageUI[]) =>
      act(() => {
        root!.render(
          <ScrollProvider>
            <Probe />
            <ChatScrollManager sessionId={null} messages={messages} streamingText={undefined} scrollRef={scrollRef}>
              <div>
                <div data-sticky-user-message data-bookmark-id="user-1" />
                <div data-bookmark-id="evt-1" data-step-id="step-9" />
              </div>
            </ChatScrollManager>
          </ScrollProvider>,
        )
      })

    rerender([message('m1')])

    const viewport = scrollRef.current!
    const writes: number[] = []
    const state = { scrollTop: 9400 }
    Object.defineProperty(viewport, 'scrollTop', {
      get: () => state.scrollTop,
      set: (v: number) => {
        state.scrollTop = v
        writes.push(v)
      },
      configurable: true,
    })
    Object.defineProperty(viewport, 'scrollHeight', { get: () => 10_000, configurable: true })
    Object.defineProperty(viewport, 'clientHeight', { get: () => 600, configurable: true })
    const scrollTo = vi.fn()
    viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
    return { rerender, scrollTopWrites: () => [...writes], scrollTo }
  }

  it('content growth within the navigation window does not stick to bottom', () => {
    vi.useFakeTimers()
    const h = renderAtBottomStream()

    act(() => navigateBookmark!('evt-1'))
    expect(h.scrollTo).toHaveBeenCalledTimes(1)

    // assistant_chunk arrives while the smooth scroll is still settling and
    // the recorded baseline still says "was at bottom" — no auto-scroll.
    h.rerender([message('m1'), message('m2')])
    expect(h.scrollTopWrites()).toEqual([])

    // Once the suppression window expires, stick-to-bottom resumes.
    act(() => {
      vi.advanceTimersByTime(600)
    })
    h.rerender([message('m1'), message('m2'), message('m3')])
    expect(h.scrollTopWrites()).toEqual([10_000])

    vi.useRealTimers()
  })

  it('a step navigation holds even when a new decision-type message arrives mid-window', () => {
    vi.useFakeTimers()
    const h = renderAtBottomStream()

    act(() => navigateStep!('step-9'))
    expect(h.scrollTo).toHaveBeenCalledTimes(1)

    // A newly-appearing message mid-navigation must not snap the viewport to
    // the bottom while the smooth scroll is still settling.
    h.rerender([message('m1'), message('m2'), message('m3')])

    expect(h.scrollTopWrites()).toEqual([])

    vi.useRealTimers()
  })

  // Sticky-turn work blocks: an anchor inside a COLLAPSED TurnWorkBlock has
  // no DOM node (Radix unmounts CollapsibleContent). The navigation must
  // resolve the owning block via turnWorkOwners, expand it through
  // collapsibleRegistry, wait for the expansion to mount, then scroll.
  describe('bookmark navigation into a collapsed turn-work block', () => {
    // rAF callbacks are QUEUED, not run synchronously: in production the
    // double-rAF re-scan fires in a LATER frame — after React has committed
    // the expansion. Running them synchronously would scan before the commit
    // and reproduce a race the real browser never has. Tests flush the queue
    // inside act() after the navigation call.
    let frames: FrameRequestCallback[] = []

    beforeEach(() => {
      frames = []
      vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback): number => {
        frames.push(cb)
        return frames.length
      })
      vi.stubGlobal('cancelAnimationFrame', () => {})
    })

    afterEach(() => {
      vi.unstubAllGlobals()
    })

    /** Flush one queued rAF hop inside act (React work included). */
    const flushFrame = () =>
      act(() => {
        const queued = frames
        frames = []
        for (const cb of queued) cb(0)
      })

    /** Stable identities for the manager's effect deps (see Host). */
    const NO_MESSAGES: ChatMessageUI[] = []

    // A stable handle onto a Host state setter; the collapsible registry
    // callback flips it, mimicking TurnWorkBlock's setUserOverride.
    const expandRef: { current: ((open: boolean) => void) | null } = { current: null }

    function Host({ scrollRef }: { scrollRef: React.RefObject<HTMLDivElement | null> }) {
      const [open, setOpen] = useState(false)
      expandRef.current = setOpen
      return (
        <ScrollProvider>
          <Probe />
          {/* Stable messages/streamingText identities: a fresh [] per render
           * would re-run the manager's auto-scroll effect on every expansion
           * re-render and re-pin scrollTop (test-only artifact). */}
          <ChatScrollManager sessionId={null} messages={NO_MESSAGES} streamingText={undefined} scrollRef={scrollRef}>
            <div>
              <div data-sticky-user-message data-bookmark-id="user-1" />
              {/* Radix collapsed content is UNMOUNTED — the anchor exists
               * only while the owning block is open. */}
              {open && <div data-bookmark-id="evt-1" data-step-id="step-9" />}
            </div>
          </ChatScrollManager>
        </ScrollProvider>
      )
    }

    function renderCollapsedWorkBookmark({ viewportTop, barHeight, scrollTop }: Omit<Geometry, 'targetTop'>) {
      const container = document.createElement('div')
      document.body.appendChild(container)
      const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
      root = createRoot(container)
      // The owning block registers itself in turnWorkOwners on mount
      // (TurnWorkBlock does); registered here by hand to keep this test
      // scoped to the scroll manager.
      turnWorkOwners.register('evt-1', 'turn-work:owner-1')
      collapsibleRegistry.register('turn-work:owner-1', (open) => {
        act(() => { expandRef.current?.(open) })
      })

      // jsdom computes no layout, and the freshly-mounted evt-1 element only
      // exists AFTER the fallback expands the block — so the geometry is
      // pinned at the prototype level for the duration of this test
      // (restored by the file-level vi.restoreAllMocks in beforeEach).
      vi.spyOn(window.Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
        if (this.getAttribute('data-bookmark-id') === 'evt-1') return rect({ top: 3000, height: 400 })
        if (this.hasAttribute('data-sticky-user-message')) return rect({ top: viewportTop + 20, height: barHeight })
        return rect({ top: viewportTop, height: 600 })
      })

      act(() => {
        root!.render(<Host scrollRef={scrollRef} />)
      })

      const viewport = scrollRef.current!
      Object.defineProperty(viewport, 'scrollTop', { value: scrollTop, writable: true, configurable: true })
      const scrollTo = vi.fn()
      viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
      // Collapsed: the anchor must be absent from the DOM.
      expect(viewport.querySelector('[data-bookmark-id="evt-1"]')).toBeNull()
      return { scrollTo, viewport }
    }

    it('expands the owning block and scrolls to the freshly-mounted anchor', () => {
      const { scrollTo, viewport } = renderCollapsedWorkBookmark({ viewportTop: 100, barHeight: 80, scrollTop: 500 })

      // The first scan misses (collapsed); the fallback expands the owner and
      // schedules the re-scan two frames ahead.
      act(() => navigateBookmark!('evt-1'))
      expect(scrollTo).not.toHaveBeenCalled() // still collapsed
      expect(viewport.querySelector('[data-bookmark-id="evt-1"]')).not.toBeNull() // expanded

      flushFrame() // first rAF hop
      flushFrame() // second hop → re-scan + scroll

      // The re-scan found the now-mounted anchor and scrolled with the same
      // floating-bar compensation as a direct hit: 500 + (3000 - 100) - 80.
      expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
    })

    it('resolves a plan-step navigation by its stepId registry key (step key space)', () => {
      const { scrollTo, viewport } = renderCollapsedWorkBookmark({ viewportTop: 100, barHeight: 80, scrollTop: 500 })
      // TurnWorkBlock registers plan_step items under BOTH the event id (the
      // bookmark key) and the plan stepId; PlanView's scrollToStep navigates
      // by the stepId key space, so the fallback must resolve it too.
      turnWorkOwners.register('step-9', 'turn-work:owner-1')

      act(() => navigateStep!('step-9'))
      // The DOM scan misses `[data-step-id="step-9"]` while collapsed — the
      // registry fallback must expand the owner and retry, or the click is a
      // silent no-op.
      expect(scrollTo).not.toHaveBeenCalled()
      expect(viewport.querySelector('[data-step-id="step-9"]')).not.toBeNull()

      flushFrame()
      flushFrame()

      expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
    })

    it('is a no-op for a key with no owner and no DOM anchor', () => {
      const { scrollTo } = renderCollapsedWorkBookmark({ viewportTop: 100, barHeight: 80, scrollTop: 500 })

      act(() => navigateBookmark!('no-such-key'))
      flushFrame()
      flushFrame()

      expect(scrollTo).not.toHaveBeenCalled()
    })

    // Chat-search matches navigate the same bookmark-key space: a match on a
    // work item inside a COLLAPSED TurnWorkBlock must reveal the owner via
    // the same registry pair and scroll once the anchor mounts.
    it('expands the owning block for a search match and scrolls to the freshly-mounted anchor', () => {
      const { scrollTo, viewport } = renderCollapsedWorkBookmark({ viewportTop: 100, barHeight: 80, scrollTop: 500 })

      act(() => navigateMatch!('evt-1'))
      expect(scrollTo).not.toHaveBeenCalled() // still collapsed
      expect(viewport.querySelector('[data-bookmark-id="evt-1"]')).not.toBeNull() // expanded

      flushFrame()
      flushFrame()

      expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
    })

    // The reveal is a LOOP spanning rAF frames, so a newer navigation that
    // lands between the hops must KILL it (generation supersede): otherwise
    // the stale loop lands again on the old key after the newest navigation
    // already positioned the viewport.
    it('a newer navigation kills an in-flight reveal loop', () => {
      const { scrollTo, viewport } = renderCollapsedWorkBookmark({ viewportTop: 100, barHeight: 80, scrollTop: 500 })

      // Navigation #1: collapsed → the loop expands the owner and queues its
      // re-scan two frames ahead.
      act(() => navigateMatch!('evt-1'))
      expect(viewport.querySelector('[data-bookmark-id="evt-1"]')).not.toBeNull() // expanded

      // Navigation #2 lands BEFORE loop #1's frames run: the anchor is
      // mounted by now, so #2 lands directly (its landing path exits on the
      // zero corpus count) — and its generation bump must silence loop #1's
      // pending hops.
      act(() => navigateMatch!('evt-1'))
      flushFrame() // loop #1's first hop: generation guard exits silently
      flushFrame() // (loop #1 never re-queues after the guard)

      // Exactly ONE landing — navigation #2's. The stale loop's second
      // landing (the same 3400-80 write) never happens.
      expect(scrollTo).toHaveBeenCalledTimes(1)
      expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
    })

    it('is a no-op for a search match with no owner and no DOM anchor', () => {
      const { scrollTo } = renderCollapsedWorkBookmark({ viewportTop: 100, barHeight: 80, scrollTop: 500 })

      act(() => navigateMatch!('no-such-key'))
      flushFrame()
      flushFrame()

      expect(scrollTo).not.toHaveBeenCalled()
    })

    // The reveal is a LOOP, not a single hop: a child of a plan/subagent card
    // inside a closed fold needs TWO expansions (fold, then the mounting
    // card's own collapsible — the card overwrites the child's owner mapping
    // on mount, the loop re-reads it each hop). Regression: audit-row
    // children of pinned plan-step cards (silent-mode autonomy decisions)
    // had NO owner at all and search navigation silently no-op'd on them —
    // the "first N matches never display" class of bug.
    const cardExpandRef: { current: ((open: boolean) => void) | null } = { current: null }

    function ChainHost({ scrollRef, cardId, brokenCardRegistry }: { scrollRef: React.RefObject<HTMLDivElement | null>; cardId: string; brokenCardRegistry?: boolean }) {
      const [foldOpen, setFoldOpen] = useState(false)
      const [cardOpen, setCardOpen] = useState(false)
      expandRef.current = setFoldOpen
      cardExpandRef.current = setCardOpen
      // Mimic PlanStepBlock's mount effect: once the fold mounts the card,
      // the card overwrites the child's owner mapping with its OWN revealId
      // and registers its collapsible under it (the guarded unregister on
      // fold-close restores the fold's mapping — turnWorkOwners restore
      // chain). `brokenCardRegistry` skips the collapsible registration —
      // a chain whose second layer can never open must terminate bounded.
      useEffect(() => {
        if (!foldOpen) return
        turnWorkOwners.register('audit-1', cardId)
        if (!brokenCardRegistry) {
          collapsibleRegistry.register(cardId, (open) => {
            act(() => { cardExpandRef.current?.(open) })
          })
        }
        return () => turnWorkOwners.unregister('audit-1', cardId)
      }, [foldOpen, cardId, brokenCardRegistry])
      return (
        <ScrollProvider>
          <Probe />
          <ChatScrollManager sessionId={null} messages={NO_MESSAGES} streamingText={undefined} scrollRef={scrollRef}>
            <div>
              <div data-sticky-user-message data-bookmark-id="user-1" />
              {foldOpen && <div data-bookmark-id="card-1" />}
              {foldOpen && cardOpen && <div data-bookmark-id="audit-1" />}
            </div>
          </ChatScrollManager>
        </ScrollProvider>
      )
    }

    function renderCollapsedChain({ viewportTop, barHeight, scrollTop }: Omit<Geometry, 'targetTop'>, opts?: { brokenCardRegistry?: boolean }) {
      const container = document.createElement('div')
      document.body.appendChild(container)
      const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
      root = createRoot(container)
      const cardId = opts?.brokenCardRegistry ? 'plan-step:card-broken' : 'plan-step:card-1'
      turnWorkOwners.register('audit-1', 'turn-work:owner-1')
      collapsibleRegistry.register('turn-work:owner-1', (open) => {
        act(() => { expandRef.current?.(open) })
      })
      vi.spyOn(window.Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
        if (this.getAttribute('data-bookmark-id') === 'audit-1') return rect({ top: 3000, height: 400 })
        if (this.hasAttribute('data-sticky-user-message')) return rect({ top: viewportTop + 20, height: barHeight })
        return rect({ top: viewportTop, height: 600 })
      })
      act(() => {
        root!.render(<ChainHost scrollRef={scrollRef} cardId={cardId} brokenCardRegistry={opts?.brokenCardRegistry} />)
      })
      const viewport = scrollRef.current!
      Object.defineProperty(viewport, 'scrollTop', { value: scrollTop, writable: true, configurable: true })
      const scrollTo = vi.fn()
      viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
      expect(viewport.querySelector('[data-bookmark-id="audit-1"]')).toBeNull()
      return { scrollTo, viewport }
    }

    it('peels a fold → card → child chain over successive hops (bookmark nav)', () => {
      const { scrollTo, viewport } = renderCollapsedChain({ viewportTop: 100, barHeight: 80, scrollTop: 500 })

      act(() => navigateBookmark!('audit-1'))
      // Hop 1 opened the FOLD; the card is mounted but still collapsed.
      expect(viewport.querySelector('[data-bookmark-id="card-1"]')).not.toBeNull()
      expect(viewport.querySelector('[data-bookmark-id="audit-1"]')).toBeNull()
      expect(scrollTo).not.toHaveBeenCalled()

      flushFrame()
      flushFrame()
      // Hop 2 opened the CARD (the loop re-read the overwritten mapping)…
      expect(viewport.querySelector('[data-bookmark-id="audit-1"]')).not.toBeNull()

      flushFrame()
      flushFrame()
      // …and hop 3 landed on the freshly-mounted child.
      expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
    })

    it('peels a fold → card → child chain for a search match too', () => {
      const { scrollTo, viewport } = renderCollapsedChain({ viewportTop: 100, barHeight: 80, scrollTop: 500 })

      act(() => navigateMatch!('audit-1'))
      expect(viewport.querySelector('[data-bookmark-id="audit-1"]')).toBeNull()

      flushFrame()
      flushFrame()
      expect(viewport.querySelector('[data-bookmark-id="audit-1"]')).not.toBeNull()

      flushFrame()
      flushFrame()
      expect(scrollTo).toHaveBeenCalledWith({ top: 3400 - 80, behavior: 'smooth' })
    })

    it('stops bounded: a chain whose second layer never opens gives up after MAX_REVEAL_HOPS', () => {
      const { scrollTo, viewport } = renderCollapsedChain({ viewportTop: 100, barHeight: 80, scrollTop: 500 }, { brokenCardRegistry: true })

      act(() => navigateBookmark!('audit-1'))
      for (let i = 0; i < 16; i++) flushFrame()

      // The fold opened (hop 1 fired) but the card layer is a dead end: the
      // loop must terminate instead of spinning frames forever.
      expect(scrollTo).not.toHaveBeenCalled()
      expect(viewport.querySelector('[data-bookmark-id="card-1"]')).not.toBeNull()
      expect(viewport.querySelector('[data-bookmark-id="audit-1"]')).toBeNull()
    })
  })
})

// Session-switch scroll persistence: the reading position is saved to
// chatStore when a session's viewport unmounts and restored on that session's
// next initial mount; a session with no saved position opens pinned to the
// bottom; content growth (async markdown/highlight layout, images decoding,
// streamed text) re-pins tail-followers to the bottom but
// never jerks a reader who scrolled up.
describe('ChatScrollManager session-switch scroll persistence', () => {
  const message = (id: string): ChatMessageUI => ({
    id,
    sessionId: 's1',
    type: 'assistant',
    content: `content ${id}`,
    metadata: {},
    timestamp: 0,
  })

  // jsdom computes no layout, and the initial-mount layout effect runs DURING
  // the first render — before a test could touch the freshly created element.
  // The geometry the manager reads is therefore pinned at the prototype level
  // (restored by the file-level vi.restoreAllMocks in beforeEach).
  function pinGeometry(scrollHeight: number, clientHeight: number) {
    vi.spyOn(window.Element.prototype, 'scrollHeight', 'get').mockReturnValue(scrollHeight)
    vi.spyOn(window.Element.prototype, 'clientHeight', 'get').mockReturnValue(clientHeight)
  }

  // jsdom lacks ResizeObserver. This stub records instances so a test can
  // deliver synthetic resize notifications at will.
  class ResizeObserverStub {
    static instances: ResizeObserverStub[] = []
    readonly targets: Element[] = []
    private callback: ResizeObserverCallback
    constructor(callback: ResizeObserverCallback) {
      this.callback = callback
      ResizeObserverStub.instances.push(this)
    }
    observe(target: Element): void { this.targets.push(target) }
    unobserve(): void { /* unused in these tests */ }
    disconnect(): void { /* unused in these tests */ }
    fire(): void { this.callback([], this as unknown as ResizeObserver) }
  }

  beforeEach(() => {
    useChatStore.setState({
      scrollPositions: {},
      taskActive: {},
      taskFlagsEventAt: {},
      unfinishedTaskStatus: {},
    })
    ResizeObserverStub.instances = []
    vi.stubGlobal('ResizeObserver', ResizeObserverStub)
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  function renderViewport(sessionId: string | null): HTMLElement {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    root = createRoot(container)
    act(() => {
      root!.render(
        <ScrollProvider>
          <ChatScrollManager
            sessionId={sessionId}
            messages={[message('m1')]}
            streamingText={undefined}
            scrollRef={scrollRef}
          >
            <div data-transcript-content />
          </ChatScrollManager>
        </ScrollProvider>,
      )
    })
    return scrollRef.current!
  }

  it('saves the last tracked scroll state on unmount', () => {
    pinGeometry(10_000, 600)
    const viewport = renderViewport('s1')
    // The user scrolled up mid-transcript and stopped there.
    act(() => {
      viewport.scrollTop = 4_200
      viewport.dispatchEvent(new Event('scroll'))
    })
    act(() => root!.unmount())
    root = null
    expect(useChatStore.getState().scrollPositions['s1']).toEqual({ scrollTop: 4_200, scrollHeight: 10_000 })
  })

  it('restores the saved reading position on the next initial mount', () => {
    pinGeometry(10_000, 600)
    useChatStore.getState().saveScrollPosition('s1', { scrollTop: 4_200, scrollHeight: 9_000 })
    const viewport = renderViewport('s1')
    // jsdom does no clamping; a real browser clamps the restored offset
    // against the freshly mounted content (see the comment in the manager).
    expect(viewport.scrollTop).toBe(4_200)
    // A restored mid-content position is NOT at the bottom, so a later content
    // growth must not jerk it (the reader had scrolled up before switching).
    pinGeometry(12_000, 600)
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(4_200)
  })

  it('pins to the bottom on switch when the session task is running, even with a saved position', () => {
    pinGeometry(10_000, 600)
    useChatStore.getState().saveScrollPosition('s1', { scrollTop: 4_200, scrollHeight: 9_000 })
    act(() => { useChatStore.getState().setTaskActive('s1', true) })
    const viewport = renderViewport('s1')
    // A running session keeps producing output at the bottom: switching to it
    // must reveal the live tail, not the stale reading position.
    expect(viewport.scrollTop).toBe(10_000)
  })

  // Rerender-capable variant of renderViewport for tests that grow the
  // transcript after mount (late history merge, streamed tail).
  function renderViewportWithRerender(sessionId: string | null): {
    viewport: HTMLElement
    rerender: (messages: ChatMessageUI[]) => void
  } {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    root = createRoot(container)
    const rerender = (messages: ChatMessageUI[]) =>
      act(() => {
        root!.render(
          <ScrollProvider>
            <ChatScrollManager
              sessionId={sessionId}
              messages={messages}
              streamingText={undefined}
              scrollRef={scrollRef}
            >
              <div data-transcript-content />
            </ChatScrollManager>
          </ScrollProvider>,
        )
      })
    rerender([message('m1')])
    return { viewport: scrollRef.current!, rerender }
  }

  it('re-pins to the live tail when the task flag is corrected to running after mount', () => {
    pinGeometry(10_000, 600)
    useChatStore.getState().saveScrollPosition('s1', { scrollTop: 4_200, scrollHeight: 9_000 })
    // Stale-false in-memory flag at mount: the mount-time decision restores
    // the saved reading position...
    const { viewport, rerender } = renderViewportWithRerender('s1')
    expect(viewport.scrollTop).toBe(4_200)
    // ...then the asynchronous switch-time corrector (useTaskFlagRestore's
    // status RPC, or reconcileRuntimeStatus after the history merge) flips
    // the flag to running — the viewport must jump to the live tail,
    // mirroring the mount-time running-session pin.
    act(() => { useChatStore.getState().setTaskActive('s1', true) })
    expect(viewport.scrollTop).toBe(10_000)
    // The refreshed baseline keeps later content growth stuck to the bottom
    // instead of raising the "New activity" pill over a pinned viewport.
    pinGeometry(11_000, 600)
    rerender([message('m1'), message('m2')])
    expect(viewport.scrollTop).toBe(11_000)
  })

  it('keeps sticking to the bottom after a banner jump-to-bottom', () => {
    pinGeometry(10_000, 600)
    const { viewport, rerender } = renderViewportWithRerender('s2')
    expect(viewport.scrollTop).toBe(10_000)
    // The user scrolled up to read earlier output.
    act(() => {
      viewport.scrollTop = 3_000
      viewport.dispatchEvent(new Event('scroll'))
    })
    // New output lands while scrolled away: no yank, the pill appears.
    pinGeometry(10_500, 600)
    rerender([message('m1'), message('m2')])
    expect(viewport.scrollTop).toBe(3_000)
    const banner = viewport.querySelector('button[aria-label="Jump to new activity"]')
    expect(banner).not.toBeNull()
    act(() => { banner!.dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(viewport.scrollTop).toBe(10_500)
    // The jump refreshed the wasAt-bottom baseline: the NEXT message keeps
    // sticking (a stale baseline would skip the write and re-raise the pill).
    pinGeometry(11_200, 600)
    rerender([message('m1'), message('m2'), message('m3')])
    expect(viewport.scrollTop).toBe(11_200)
  })

  // Regression (finding 21): a session switch restores a saved mid-transcript
  // position, and ChatArea's load effect then always re-merges the newest
  // page — a fresh messages array with IDENTICAL content. "Not at the
  // bottom" must not be mistaken for "the user scrolled away from new
  // output": an unchanged recognized tail (same last id, same count, same
  // streaming text) must not raise the "New activity" pill.
  it('does not raise the "New activity" pill when a content-identical history re-merge follows a position restore', () => {
    pinGeometry(10_000, 600)
    useChatStore.getState().saveScrollPosition('s1', { scrollTop: 4_200, scrollHeight: 9_000 })
    const { viewport, rerender } = renderViewportWithRerender('s1')
    // The mount branch restored the saved mid-transcript position (not at
    // the bottom) and opened pill-free.
    expect(viewport.scrollTop).toBe(4_200)
    expect(viewport.querySelector('button[aria-label="Jump to new activity"]')).toBeNull()

    // The newest-page history RPC resolves and re-merges the SAME message in
    // a NEW array (mergeHistoryMessages unconditionally writes a fresh
    // messageOrder). Nothing new appeared — still no pill.
    rerender([{ ...message('m1') }])
    expect(viewport.querySelector('button[aria-label="Jump to new activity"]')).toBeNull()

    // A genuinely new tail message still raises the pill.
    rerender([message('m1'), message('m2')])
    expect(viewport.querySelector('button[aria-label="Jump to new activity"]')).not.toBeNull()
  })

  it('pins to the bottom when the session has no saved position', () => {
    pinGeometry(10_000, 600)
    const viewport = renderViewport('s2')
    expect(viewport.scrollTop).toBe(10_000)
  })

  it('re-pins to the bottom when the content grows while following the tail', () => {
    pinGeometry(10_000, 600)
    const viewport = renderViewport('s2')
    expect(viewport.scrollTop).toBe(10_000)
    // The observer watches the transcript content wrapper, not the viewport.
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!
    expect(ro.targets[0]?.hasAttribute('data-transcript-content')).toBe(true)
    // Late async layout grows the content height.
    pinGeometry(12_000, 600)
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(12_000)
  })

  // The settle-collapse of the live turn's work block is the largest single
  // shrink the transcript ever takes (Radix unmounts the collapsed
  // CollapsibleContent). The collapse-reposition gate in CollapsibleBlock
  // deliberately leaves the landing of an at-bottom viewport to THIS writer,
  // so the shrink must re-pin explicitly — a missing re-pin parks the
  // viewport past the shortened content end (an empty chat area the user
  // must scroll out of by hand). The write is a no-op whenever the browser's
  // scrollTop clamp already did the job: it targets the bottom either way.
  it('re-pins to the bottom when the content shrinks while following the tail (settle collapse)', () => {
    pinGeometry(10_000, 600)
    const viewport = renderViewport('s2')
    expect(viewport.scrollTop).toBe(10_000)
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!
    // The settling block collapses: the content height drops far below the
    // followed position.
    pinGeometry(2_400, 600)
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(2_400)
  })

  it('does not move the viewport when the content shrinks after the user scrolled up', () => {
    pinGeometry(10_000, 600)
    const viewport = renderViewport('s2')
    act(() => {
      viewport.scrollTop = 3_000
      viewport.dispatchEvent(new Event('scroll'))
    })
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!
    pinGeometry(2_400, 600)
    act(() => { ro.fire() })
    // Mirrors the growth branch: a shrink must not jerk a user who is reading
    // earlier content (the browser's own scrollTop clamp remains the only
    // actor for that case).
    expect(viewport.scrollTop).toBe(3_000)
  })

  // The browser delivers a programmatic scrollTop write's scroll event
  // asynchronously, at its rendering steps — by which time the content may
  // have grown past the write's target (async markdown/highlight layout, an
  // image decoding).
  // That delivered event must not be mistaken for the user scrolling away:
  // recomputing "at bottom" against the grown content would poison the
  // baseline and permanently disable stick-to-bottom for the rest of the run.
  it('keeps following the tail when content grows between the pin write and its scroll-event delivery', () => {
    pinGeometry(10_000, 600)
    const viewport = renderViewport('s2')
    expect(viewport.scrollTop).toBe(10_000)
    // Growth lands BEFORE the queued scroll event from the mount's pin write
    // is delivered.
    pinGeometry(10_700, 600)
    act(() => { viewport.dispatchEvent(new Event('scroll')) })
    // The own-write event did not poison the at-bottom flag: the next growth
    // still re-pins the viewport to the new bottom.
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!
    pinGeometry(11_400, 600)
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(11_400)
  })

  it('does not jerk the viewport when the content grows after the user scrolled up', () => {
    pinGeometry(10_000, 600)
    const viewport = renderViewport('s2')
    act(() => {
      viewport.scrollTop = 3_000
      viewport.dispatchEvent(new Event('scroll'))
    })
    pinGeometry(12_000, 600)
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(3_000)
  })

  // Finding (chat-search CDP rig, 2026-12-05): an explicit search/bookmark
  // navigation from a bottom-pinned viewport was CANCELLED by the growth pin
  // above — the smooth scroll's first frames still sit within
  // AT_BOTTOM_THRESHOLD_PX of the pre-navigation bottom, so the scroll handler
  // re-engaged stick-to-bottom and the observer's very next growth write (a
  // card expansion, a highlighted markdown re-parse) snapped the viewport back
  // to the bottom mid-animation. Every search next/prev step ended glued to
  // the transcript's bottom with the target row thousands of pixels above.
  // Inside the navigation-suppression window neither the handler nor the
  // observer may (re-)engage the bottom pin; after it, normal behavior resumes.
  it('a growth event inside the navigation window does not cancel a bottom-start navigation', () => {
    vi.useFakeTimers()
    pinGeometry(10_000, 600)
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    const nav: { bookmark: ((key: string) => void) | null } = { bookmark: null }
    function Probe() {
      const ctx = useScrollContext()
      nav.bookmark = ctx.scrollToBookmark
      return null
    }
    root = createRoot(container)
    act(() => {
      root!.render(
        <ScrollProvider>
          <ChatScrollManager
            sessionId="s7"
            messages={[message('m1')]}
            streamingText={undefined}
            scrollRef={scrollRef}
          >
            <div data-transcript-content>
              <div data-bookmark-id="anchor-1" style={{ height: 20 }} />
            </div>
          </ChatScrollManager>
          <Probe />
        </ScrollProvider>,
      )
    })
    const viewport = scrollRef.current!
    // Mount opened pinned to the bottom.
    expect(viewport.scrollTop).toBe(10_000)
    const scrollTo = vi.fn()
    viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!

    act(() => { nav.bookmark!('anchor-1') })
    // The navigation issued exactly one smooth scroll toward the anchor.
    expect(scrollTo).toHaveBeenCalledTimes(1)

    // An early smooth-scroll frame delivered while the viewport still sits
    // within the at-bottom threshold must not re-engage stick-to-bottom...
    act(() => {
      viewport.scrollTop = 9_980
      viewport.dispatchEvent(new Event('scroll'))
    })
    // ...and the growth event that lands mid-window must not pin either —
    // the pre-navigation at-bottom flag must stay disarmed until the window
    // closes.
    pinGeometry(10_700, 600)
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(9_980)
    expect(scrollTo).toHaveBeenCalledTimes(1)

    // After the window closes, normal engagement resumes: the viewport rests
    // at the bottom of the grown content, so the next growth re-pins it.
    act(() => { vi.advanceTimersByTime(30_000) })
    act(() => {
      viewport.scrollTop = 10_100
      viewport.dispatchEvent(new Event('scroll'))
    })
    pinGeometry(11_400, 600)
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(11_400)
    vi.useRealTimers()
  })

  // Finding (review 1a, 2026-12-08): a user who scrolls to the bottom DURING
  // the suppression window and stops there produces no further scroll events
  // — the passive handler recomputes the at-bottom flag only on scroll — so
  // stick-to-bottom stayed silently disengaged forever: stream growth floated
  // above a detached viewport until the user scrolled again. The one-shot
  // recheck timer armed by the navigation takes ONE live reading at expiry
  // and re-engages the flag.
  it('the suppression-window expiry recheck re-engages stick-to-bottom for a user back at the bottom', () => {
    vi.useFakeTimers()
    pinGeometry(10_000, 600)
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    const nav: { bookmark: ((key: string) => void) | null } = { bookmark: null }
    function Probe() {
      const ctx = useScrollContext()
      nav.bookmark = ctx.scrollToBookmark
      return null
    }
    root = createRoot(container)
    act(() => {
      root!.render(
        <ScrollProvider>
          <ChatScrollManager
            sessionId="s8"
            messages={[message('m1')]}
            streamingText={undefined}
            scrollRef={scrollRef}
          >
            <div data-transcript-content>
              <div data-bookmark-id="anchor-1" style={{ height: 20 }} />
            </div>
          </ChatScrollManager>
          <Probe />
        </ScrollProvider>,
      )
    })
    const viewport = scrollRef.current!
    expect(viewport.scrollTop).toBe(10_000)
    const scrollTo = vi.fn()
    viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!

    act(() => { nav.bookmark!('anchor-1') })
    // The smooth scroll carries the viewport away: the mid-flight scroll
    // event lands OUTSIDE the at-bottom threshold and records that baseline.
    act(() => {
      viewport.scrollTop = 2_000
      viewport.dispatchEvent(new Event('scroll'))
    })
    // The user scrolls BACK to the bottom inside the window — silently: no
    // scroll event fires after they stop, so the handler never sees it.
    act(() => { viewport.scrollTop = 10_000 })

    // Window expiry: the recheck takes the live reading and re-engages
    // stick-to-bottom — the very next growth re-pins without any user scroll.
    act(() => { vi.advanceTimersByTime(600) })
    pinGeometry(10_700, 600)
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(10_700)
    vi.useRealTimers()
  })

  it('the expiry recheck leaves the flag alone when the settled position is not the bottom', () => {
    vi.useFakeTimers()
    pinGeometry(10_000, 600)
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    const nav: { bookmark: ((key: string) => void) | null } = { bookmark: null }
    function Probe() {
      const ctx = useScrollContext()
      nav.bookmark = ctx.scrollToBookmark
      return null
    }
    root = createRoot(container)
    act(() => {
      root!.render(
        <ScrollProvider>
          <ChatScrollManager
            sessionId="s9"
            messages={[message('m1')]}
            streamingText={undefined}
            scrollRef={scrollRef}
          >
            <div data-transcript-content>
              <div data-bookmark-id="anchor-1" style={{ height: 20 }} />
            </div>
          </ChatScrollManager>
          <Probe />
        </ScrollProvider>,
      )
    })
    const viewport = scrollRef.current!
    expect(viewport.scrollTop).toBe(10_000)
    const scrollTo = vi.fn()
    viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
    const ro = ResizeObserverStub.instances[ResizeObserverStub.instances.length - 1]!

    act(() => { nav.bookmark!('anchor-1') })
    act(() => {
      viewport.scrollTop = 2_000
      viewport.dispatchEvent(new Event('scroll'))
    })
    // The window expires with the viewport still mid-transcript: no
    // re-engage — later growth must not yank the reading position.
    act(() => { vi.advanceTimersByTime(600) })
    pinGeometry(10_700, 600)
    act(() => { ro.fire() })
    expect(viewport.scrollTop).toBe(2_000)
    vi.useRealTimers()
  })
})

// Search-mark landing (review fixes 1a/2a). Two races around the bounded
// mark-wait poll:
//  1a — the landing must not query the DOM synchronously: the search store's
//       handleNavigate mutates activeIndex and calls scrollToMatch BEFORE
//       React commits the highlighted re-render, so a synchronous query
//       finds the PREVIOUS occurrence's still-mounted active mark and
//       centers the old hit ("1 of N" without a visible hit) whenever
//       prev/next stays inside one long row.
//  2a — a mark-wait poll started by one scrollToMatch call must be
//       invalidated by a newer call: an unguarded poll expires ~2s later and
//       yanks the viewport to its outdated anchor (its row-start fallback).
describe('ChatScrollManager search-mark landing', () => {
  // rAF callbacks are QUEUED, not run synchronously: in production the poll's
  // first frame fires after React has committed the highlighted re-render.
  // Tests flush the queue inside act() after simulating that commit.
  let frames: FrameRequestCallback[] = []

  beforeEach(() => {
    frames = []
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback): number => {
      frames.push(cb)
      return frames.length
    })
    vi.stubGlobal('cancelAnimationFrame', () => {})
    // Baseline the transient search store: the corpus early-out reads
    // countsByItem, and leftover state from another test would silently
    // switch the landing path.
    useSearchStore.setState({ countsByItem: new Map(), results: [], activeIndex: 0, error: null })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    useSearchStore.setState({ countsByItem: new Map(), results: [], activeIndex: 0, error: null })
  })

  /** Flush one queued rAF hop inside act (React work included). */
  const flushFrame = () =>
    act(() => {
      const queued = frames
      frames = []
      for (const cb of queued) cb(0)
    })

  // One long row ([data-bookmark-id="evt-1"]) hosting two occurrences of the
  // search hit. The STALE one is active in the DOM at the synchronous call
  // (the mark the previous navigation left behind); the NEW occurrence's
  // mark mounts only when the test simulates React's commit of the
  // store-mutation-triggered re-render. Geometry is pinned at the prototype
  // level (restored by the file-level vi.restoreAllMocks in beforeEach).
  function renderWithRow({ scrollTop }: { scrollTop: number }) {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    root = createRoot(container)
    act(() => {
      root!.render(
        <ScrollProvider>
          <Probe />
          <ChatScrollManager sessionId={null} messages={[]} streamingText={undefined} scrollRef={scrollRef}>
            <div>
              <div data-sticky-user-message data-bookmark-id="user-1" />
              <div data-bookmark-id="evt-1">
                <mark data-search-mark="active" data-mark-id="old">alpha</mark>
              </div>
            </div>
          </ChatScrollManager>
        </ScrollProvider>,
      )
    })
    const viewport = scrollRef.current!
    Object.defineProperty(viewport, 'scrollTop', { value: scrollTop, writable: true, configurable: true })
    Object.defineProperty(viewport, 'clientHeight', { value: 600, configurable: true })
    vi.spyOn(window.Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
      if (this.getAttribute('data-mark-id') === 'old') return rect({ top: 4000, height: 20 })
      if (this.getAttribute('data-mark-id') === 'new') return rect({ top: 8000, height: 20 })
      if (this.getAttribute('data-bookmark-id') === 'evt-1') return rect({ top: 3000, height: 400 })
      if (this.hasAttribute('data-sticky-user-message')) return rect({ top: 120, height: 80 })
      return rect({ top: 100, height: 600 })
    })
    const scrollTo = vi.fn()
    viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
    const row = viewport.querySelector('[data-bookmark-id="evt-1"]')!
    // Simulate the highlighted re-render's commit: the old occurrence goes
    // back to a plain hit, the NEW occurrence's mark mounts as active.
    const swapToNewMark = () => {
      const old = row.querySelector('[data-mark-id="old"]')
      if (old) old.setAttribute('data-search-mark', 'hit')
      const next = document.createElement('mark')
      next.setAttribute('data-search-mark', 'active')
      next.setAttribute('data-mark-id', 'new')
      row.appendChild(next)
    }
    return { scrollTo, viewport, row, swapToNewMark }
  }

  // Fix 1a: the removed synchronous fast-path centered the STALE mark
  // (500 + (4000-100) + 10 - 300 = 4110) and the user saw "2 of 2" without a
  // visible hit; the landing must wait one frame and center the NEW mark
  // instead (500 + (8000-100) + 10 - 300 = 8110).
  it('same-row prev/next lands on the NEW mark even though the stale active mark is still in the DOM', () => {
    const { scrollTo, row, swapToNewMark } = renderWithRow({ scrollTop: 500 })
    useSearchStore.setState({ countsByItem: new Map([['evt-1', 2]]) })

    act(() => navigateMatch!('evt-1'))
    // No synchronous landing of any kind: the DOM still shows the previous
    // occurrence's active mark and React has not committed the new one yet.
    expect(scrollTo).not.toHaveBeenCalled()

    swapToNewMark()
    flushFrame() // the poll's first frame runs after the commit

    expect(scrollTo).toHaveBeenCalledTimes(1)
    expect(scrollTo).toHaveBeenCalledWith({ top: 8110, behavior: 'smooth' })
    // The landed mark is the NEW occurrence, not the stale one.
    expect(row.querySelector('mark[data-search-mark="active"]')!.getAttribute('data-mark-id')).toBe('new')
  })

  // Fix 2a: navigation #1's mark-wait poll expires ~2s later; navigation #2
  // supersedes it before the expiry frame runs. The expired poll must exit
  // silently — its row-start fallback would yank the viewport to
  // 500 + (3000-100) - 80 = 3320 right after #2 landed.
  it('a newer scrollToMatch invalidates the first mark-wait poll, so its expiry never navigates', () => {
    // Fake Date + the timeout APIs (deadline math, suppression recheck) but
    // keep rAF on the manual frames queue: faked rAF would fire the poll
    // inside advanceTimersByTime, decoupling it from the frame order these
    // tests simulate.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
    const { scrollTo, row, swapToNewMark } = renderWithRow({ scrollTop: 500 })
    useSearchStore.setState({ countsByItem: new Map([['evt-1', 1]]) })
    // Navigation #1 finds no mark anywhere — its poll starts WAITING.
    row.querySelector('[data-mark-id="old"]')!.remove()

    act(() => navigateMatch!('evt-1'))
    flushFrame() // poll #1: no mark yet, deadline far — reschedules
    expect(scrollTo).not.toHaveBeenCalled()

    // Poll #1's deadline passes while its next frame sits queued (frames
    // keep coming in a real browser)...
    act(() => { vi.advanceTimersByTime(2100) })
    // ...and navigation #2 supersedes it BEFORE that frame runs.
    act(() => navigateMatch!('evt-1'))
    flushFrame() // poll #1 dies silently at the generation guard; poll #2 keeps waiting

    // The expired poll never fired its row-start fallback (3320).
    expect(scrollTo).not.toHaveBeenCalled()

    // Navigation #2's highlighted render commits; its own poll lands on it.
    swapToNewMark()
    flushFrame()
    expect(scrollTo).toHaveBeenCalledTimes(1)
    expect(scrollTo).toHaveBeenCalledWith({ top: 8110, behavior: 'smooth' })

    // Well past BOTH polls' budgets, with frames still coming: no further
    // navigation ever appears (poll #1 is dead, poll #2 already landed).
    act(() => { vi.advanceTimersByTime(2500) })
    for (let i = 0; i < 6; i++) flushFrame()
    expect(scrollTo).toHaveBeenCalledTimes(1)
    vi.useRealTimers()
  })

  // Fix 13b: a row that renders one corpus field TWICE (a failed step's
  // error — truncated header suffix + full body copy) carries TWO active
  // marks; the poll must land on the LAST one in DOM order (the body copy),
  // not the first (the clipped header suffix).
  it('prefers the last active mark in the row when one field renders twice', () => {
    const { scrollTo, swapToNewMark } = renderWithRow({ scrollTop: 500 })
    useSearchStore.setState({ countsByItem: new Map([['evt-1', 2]]) })

    // Both copies active BEFORE the navigation: the header suffix mark
    // ("old", rect top 4000) and the body copy ("new", top 8000, mounted
    // later in DOM order).
    swapToNewMark()
    act(() => navigateMatch!('evt-1'))
    flushFrame()

    expect(scrollTo).toHaveBeenCalledTimes(1)
    // The BODY copy's geometry (8110), not the header's (4110).
    expect(scrollTo).toHaveBeenCalledWith({ top: 8110, behavior: 'smooth' })
  })

  // Fix 6a: the `?? anchor` fallback can hand the poll a CAPTURED anchor
  // after its row unmounted mid-poll; a stale active mark inside that
  // detached subtree must NOT be navigated (zeroed rects scroll to the top).
  // The detached pair falls through to the deadline, which abandons.
  it('does not navigate a stale active mark on a detached anchor mid-poll', () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
    const { scrollTo, row, swapToNewMark } = renderWithRow({ scrollTop: 500 })
    useSearchStore.setState({ countsByItem: new Map([['evt-1', 1]]) })

    // The poll starts WAITING: the row's old mark was removed, no mark exists.
    row.querySelector('[data-mark-id="old"]')!.remove()
    act(() => navigateMatch!('evt-1'))
    flushFrame()
    expect(scrollTo).not.toHaveBeenCalled()

    // Mid-poll the highlighted render commits AND the row unmounts with it
    // (the new active mark rides along inside the detached subtree).
    swapToNewMark()
    row.remove()
    flushFrame()
    // Still nothing: the mark exists but its anchor subtree is detached.
    expect(scrollTo).not.toHaveBeenCalled()

    // The deadline expires on the detached anchor: abandon, never navigate.
    act(() => { vi.advanceTimersByTime(2500) })
    flushFrame()
    expect(scrollTo).not.toHaveBeenCalled()
    vi.useRealTimers()
  })

  // A go-to-bottom write (the task-pin edge here; the "New activity" banner
  // click is the other caller of the same scrollToBottom) supersedes an
  // in-flight mark-wait poll: without the supersede bump the poll's eventual
  // mark would land AFTER the jump and yank the viewport off the bottom the
  // user just asked for (re-disengaging stick-to-bottom mid-stream via
  // navigateToMark's flag writes).
  it('a go-to-bottom write supersedes the in-flight mark-wait poll', () => {
    useChatStore.setState({ scrollPositions: {}, taskActive: {}, taskFlagsEventAt: {}, unfinishedTaskStatus: {} })
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    root = createRoot(container)
    const m1: ChatMessageUI = {
      id: 'm1', sessionId: 's1', type: 'assistant', content: 'content m1', metadata: {}, timestamp: 0,
    }
    act(() => {
      root!.render(
        <ScrollProvider>
          <Probe />
          <ChatScrollManager sessionId="s1" messages={[m1]} streamingText={undefined} scrollRef={scrollRef}>
            <div>
              <div data-sticky-user-message data-bookmark-id="user-1" />
              <div data-bookmark-id="evt-1">
                <mark data-search-mark="hit" data-mark-id="old">alpha</mark>
              </div>
            </div>
          </ChatScrollManager>
        </ScrollProvider>,
      )
    })
    const viewport = scrollRef.current!
    // jsdom computes no layout: the bottom-write target is pinned at the
    // prototype level (restored by the file-level vi.restoreAllMocks).
    vi.spyOn(window.Element.prototype, 'scrollHeight', 'get').mockReturnValue(4600)
    vi.spyOn(window.Element.prototype, 'clientHeight', 'get').mockReturnValue(600)
    Object.defineProperty(viewport, 'scrollTop', { value: 500, writable: true, configurable: true })
    vi.spyOn(window.Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
      if (this.getAttribute('data-mark-id') === 'old') return rect({ top: 4000, height: 20 })
      if (this.getAttribute('data-bookmark-id') === 'evt-1') return rect({ top: 3000, height: 400 })
      if (this.hasAttribute('data-sticky-user-message')) return rect({ top: 120, height: 80 })
      return rect({ top: 100, height: 600 })
    })
    const scrollTo = vi.fn()
    viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
    useSearchStore.setState({ countsByItem: new Map([['evt-1', 1]]) })

    // Start a mark-wait poll: NO active mark in the DOM (the row's only mark
    // is a plain hit) — the poll waits for the highlighted re-render.
    act(() => navigateMatch!('evt-1'))
    flushFrame() // poll frame #1: no active mark, deadline far — reschedules
    expect(scrollTo).not.toHaveBeenCalled()

    // A go-to-bottom intent lands mid-wait (the task flag corrected to
    // running — the same scrollToBottom the banner click runs).
    act(() => { useChatStore.getState().setTaskActive('s1', true) })
    expect(viewport.scrollTop).toBe(4600) // pinned to the bottom

    // The awaited mark mounts AFTER the jump: the stale poll must exit at
    // the generation guard instead of yanking the viewport onto its mark.
    const row = viewport.querySelector('[data-bookmark-id="evt-1"]')!
    const next = document.createElement('mark')
    next.setAttribute('data-search-mark', 'active')
    next.setAttribute('data-mark-id', 'new')
    row.appendChild(next)
    flushFrame()
    expect(scrollTo).not.toHaveBeenCalled()
    expect(viewport.scrollTop).toBe(4600)
  })

  // A bookmark/step navigation must supersede an in-flight mark-wait poll at
  // its ENTRY, not just at its landing: the collapsed-reveal path captured
  // the generation WITHOUT an entry bump, so a poll started earlier (same
  // generation) survived until a landing bump — and when the poll's awaited
  // mark mounted first, the poll landed and its own navigateToMark bump
  // killed the reveal loop mid-chain, stranding the bookmark/step click
  // between collapsibles. (navigateStep shares this entry path.)
  it('a bookmark navigation invalidates the in-flight mark-wait poll at its entry', () => {
    useChatStore.setState({ scrollPositions: {}, taskActive: {}, taskFlagsEventAt: {}, unfinishedTaskStatus: {} })
    const container = document.createElement('div')
    document.body.appendChild(container)
    const scrollRef: React.RefObject<HTMLDivElement | null> = { current: null }
    root = createRoot(container)
    const m1: ChatMessageUI = {
      id: 'm1', sessionId: 's1', type: 'assistant', content: 'content m1', metadata: {}, timestamp: 0,
    }
    act(() => {
      root!.render(
        <ScrollProvider>
          <Probe />
          <ChatScrollManager sessionId="s1" messages={[m1]} streamingText={undefined} scrollRef={scrollRef}>
            <div>
              <div data-sticky-user-message data-bookmark-id="user-1" />
              <div data-bookmark-id="evt-1">
                <mark data-search-mark="hit" data-mark-id="old">alpha</mark>
              </div>
            </div>
          </ChatScrollManager>
        </ScrollProvider>,
      )
    })
    const viewport = scrollRef.current!
    Object.defineProperty(viewport, 'scrollTop', { value: 500, writable: true, configurable: true })
    vi.spyOn(window.Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
      if (this.getAttribute('data-mark-id') === 'old') return rect({ top: 4000, height: 20 })
      if (this.getAttribute('data-bookmark-id') === 'evt-1') return rect({ top: 3000, height: 400 })
      if (this.hasAttribute('data-sticky-user-message')) return rect({ top: 120, height: 80 })
      return rect({ top: 100, height: 600 })
    })
    const scrollTo = vi.fn()
    viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
    useSearchStore.setState({ countsByItem: new Map([['evt-1', 1]]) })

    // Start a mark-wait poll: NO active mark in the DOM — the poll waits for
    // the highlighted re-render.
    act(() => navigateMatch!('evt-1'))
    flushFrame() // poll frame #1: no active mark, deadline far — reschedules
    expect(scrollTo).not.toHaveBeenCalled()

    // A bookmark navigation to a key with no anchor and no owner starts
    // mid-wait (a real click into collapsed work resolves the same way over
    // a few hops). Its ENTRY must bump the generation so the poll dies at
    // its next frame instead of landing over the reveal chain.
    act(() => navigateBookmark!('bk-gone'))

    // The awaited mark mounts AFTER the bookmark navigation started: the
    // stale poll must exit at the generation guard — never land on it.
    const row = viewport.querySelector('[data-bookmark-id="evt-1"]')!
    const next = document.createElement('mark')
    next.setAttribute('data-search-mark', 'active')
    next.setAttribute('data-mark-id', 'new')
    row.appendChild(next)
    flushFrame()
    expect(scrollTo).not.toHaveBeenCalled()
  })
})
