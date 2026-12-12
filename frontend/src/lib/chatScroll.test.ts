// @vitest-environment jsdom
// Unit tests for the sticky-aware chat scroll helper. The chat renders each
// turn's user message as an opaque `position: sticky; top: 0` bar INSIDE the
// scroll container; scrollBlockStartIntoView must subtract that bar's height
// so the target block's beginning lands below the overlay instead of hidden
// beneath it.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { scrollBlockStartIntoView, scrollMarkCenterIntoView, stickyBarOverlaying, STICKY_USER_MESSAGE_SELECTOR } from './chatScroll'
import { useUiScaleStore } from '@/stores/uiScaleStore'

interface RectInit {
  top: number
  height: number
}

function withRect(el: Element, { top, height }: RectInit): Element {
  vi.spyOn(el, 'getBoundingClientRect').mockReturnValue({
    top,
    height,
    bottom: top + height,
    left: 0,
    right: 0,
    width: 0,
    x: 0,
    y: top,
    toJSON: () => ({}),
  } as DOMRect)
  return el
}

interface Tree {
  viewport: HTMLElement
  scrollTo: ReturnType<typeof vi.fn>
}

/** Build a scroll viewport with `scrollTop` and a spied `scrollTo`. */
function makeViewport(scrollTop = 0): Tree {
  const viewport = document.createElement('div')
  Object.defineProperty(viewport, 'scrollTop', {
    value: scrollTop,
    writable: true,
    configurable: true,
  })
  const scrollTo = vi.fn()
  viewport.scrollTo = scrollTo as unknown as typeof viewport.scrollTo
  return { viewport, scrollTo }
}

function stickyBar(): HTMLElement {
  const bar = document.createElement('div')
  bar.setAttribute('data-sticky-user-message', '')
  return bar
}

function bookmarkRow(key: string): HTMLElement {
  const row = document.createElement('div')
  row.setAttribute('data-bookmark-id', key)
  return row
}

beforeEach(() => {
  vi.restoreAllMocks()
  useUiScaleStore.setState({ scale: 100 })
})

afterEach(() => {
  // Zoom state is global; leave it identity for any test that follows.
  useUiScaleStore.setState({ scale: 100 })
})

describe('stickyBarOverlaying', () => {
  it('returns the nearest sticky bar preceding the target', () => {
    const { viewport } = makeViewport()
    const bar1 = stickyBar()
    const bar2 = stickyBar()
    const target = bookmarkRow('evt-1')
    const laterBar = stickyBar()
    viewport.append(bar1, bar2, target, laterBar)

    expect(stickyBarOverlaying(viewport, target)).toBe(bar2)
  })

  it('returns null when no sticky bar precedes the target', () => {
    const { viewport } = makeViewport()
    const target = bookmarkRow('evt-1')
    const laterBar = stickyBar()
    viewport.append(target, laterBar)

    expect(stickyBarOverlaying(viewport, target)).toBeNull()
  })

  it('returns null when the target is inside the sticky bar (bookmark on the pinned message)', () => {
    const { viewport } = makeViewport()
    const bar = stickyBar()
    bar.setAttribute('data-bookmark-id', 'user-1')
    // The bookmarked row for a pinned user message IS the sticky bar; render it
    // as the bar itself wrapping its bubble to exercise the contains() check
    // (a node compared with itself never reports DOCUMENT_POSITION_FOLLOWING).
    const target = bookmarkRow('user-1')
    bar.appendChild(target)
    viewport.append(bar)

    expect(stickyBarOverlaying(viewport, bar)).toBeNull()
    expect(stickyBarOverlaying(viewport, target)).toBeNull()
  })

  // Finding [50]: with several sticky bars (one per turn) and the target being
  // a bar itself, the loop's self-comparison broke out early while `nearest`
  // still held the PREVIOUS turn's bar — wrongly returning that sibling.
  it('returns null, not the previous turn\'s bar, when the target is itself a sticky bar among several', () => {
    const { viewport } = makeViewport()
    const bar1 = stickyBar()
    const bar2 = stickyBar()
    // BookmarksPanel navigates to the key UserMessage anchors on its sticky
    // div — the resolved element IS bar2 of the second turn.
    bar2.setAttribute('data-bookmark-id', 'user-2')
    const later = bookmarkRow('evt-2')
    viewport.append(bar1, bar2, later)

    expect(stickyBarOverlaying(viewport, bar2)).toBeNull()
  })

  it('returns the preceding bar for a normal target even in a multi-turn chat', () => {
    const { viewport } = makeViewport()
    const bar1 = stickyBar()
    const bar2 = stickyBar()
    const target = bookmarkRow('evt-2')
    const bar3 = stickyBar()
    viewport.append(bar1, bar2, target, bar3)

    expect(stickyBarOverlaying(viewport, target)).toBe(bar2)
  })

  it('exposes the marker selector used to find floating bars', () => {
    expect(STICKY_USER_MESSAGE_SELECTOR).toBe('[data-sticky-user-message]')
  })
})

describe('scrollBlockStartIntoView', () => {
  it('subtracts the collapsed one-line bar height from the top alignment', () => {
    const { viewport, scrollTo } = makeViewport(500)
    const bar = withRect(stickyBar(), { top: 100, height: 80 })
    const target = withRect(bookmarkRow('evt-1'), { top: 3000, height: 400 })
    withRect(viewport, { top: 100, height: 600 })
    viewport.append(bar, target)

    scrollBlockStartIntoView(viewport, target)

    // Aligning the target top with the viewport top: 500 + (3000 - 100) = 3400;
    // then push down below the overlaying bar: 3400 - 80 = 3320.
    expect(scrollTo).toHaveBeenCalledWith({ top: 3320, behavior: 'smooth' })
  })

  it('subtracts the expanded full-message bar height when the pin is expanded', () => {
    const { viewport, scrollTo } = makeViewport(500)
    const bar = withRect(stickyBar(), { top: 100, height: 320 })
    const target = withRect(bookmarkRow('evt-1'), { top: 3000, height: 400 })
    withRect(viewport, { top: 100, height: 600 })
    viewport.append(bar, target)

    scrollBlockStartIntoView(viewport, target)

    expect(scrollTo).toHaveBeenCalledWith({ top: 500 + 2900 - 320, behavior: 'smooth' })
  })

  it('caps the offset when the expanded bar is taller than the scrollport', () => {
    const { viewport, scrollTo } = makeViewport(500)
    // Expanded pinned message 1500px tall in a 600px-tall scrollport.
    const bar = withRect(stickyBar(), { top: 100, height: 1500 })
    const target = withRect(bookmarkRow('evt-1'), { top: 3000, height: 400 })
    withRect(viewport, { top: 100, height: 600 })
    viewport.append(bar, target)
    Object.defineProperty(viewport, 'clientHeight', { value: 600, configurable: true })

    scrollBlockStartIntoView(viewport, target)

    // Cap: 600 - 80 = 520 subtracted instead of 1500, so an 80px sliver of the
    // target stays visible below the oversized bar.
    expect(scrollTo).toHaveBeenCalledWith({ top: 500 + 2900 - 520, behavior: 'smooth' })
  })

  it('aligns to the scrollport top when no sticky bar precedes the target', () => {
    const { viewport, scrollTo } = makeViewport(120)
    const target = withRect(bookmarkRow('evt-1'), { top: 900, height: 200 })
    withRect(viewport, { top: 80, height: 600 })
    viewport.append(target)

    scrollBlockStartIntoView(viewport, target)

    expect(scrollTo).toHaveBeenCalledWith({ top: 120 + (900 - 80), behavior: 'smooth' })
  })

  it('does not subtract anything when the target is the sticky bar itself', () => {
    const { viewport, scrollTo } = makeViewport(50)
    const bar = withRect(stickyBar(), { top: 150, height: 80 })
    withRect(viewport, { top: 100, height: 600 })
    viewport.append(bar)

    scrollBlockStartIntoView(viewport, bar)

    expect(scrollTo).toHaveBeenCalledWith({ top: 50 + (150 - 100), behavior: 'smooth' })
  })

  it('does not subtract a previous turn\'s bar when scrolling to a sticky bar in a multi-turn chat (finding [50])', () => {
    const { viewport, scrollTo } = makeViewport(500)
    const bar1 = withRect(stickyBar(), { top: 100, height: 80 })
    const bar2 = withRect(stickyBar(), { top: 1500, height: 80 })
    const later = withRect(bookmarkRow('evt-2'), { top: 3000, height: 400 })
    withRect(viewport, { top: 100, height: 600 })
    viewport.append(bar1, bar2, later)

    scrollBlockStartIntoView(viewport, bar2)

    // Plain top alignment only: 500 + (1500 - 100) = 1900 — bar1's height must
    // NOT be subtracted (it is a sibling bar, not an overlay of this target).
    expect(scrollTo).toHaveBeenCalledWith({ top: 1900, behavior: 'smooth' })
  })

  it('clamps the resulting scroll position at zero', () => {
    const { viewport, scrollTo } = makeViewport(10)
    const bar = withRect(stickyBar(), { top: 0, height: 80 })
    const target = withRect(bookmarkRow('evt-1'), { top: 5, height: 40 })
    withRect(viewport, { top: 0, height: 600 })
    viewport.append(bar, target)

    scrollBlockStartIntoView(viewport, target)

    expect(scrollTo).toHaveBeenCalledWith({ top: 0, behavior: 'smooth' })
  })

  it('divides the VISUAL-px rect delta by the zoom factor before adding it to scrollTop (LAYOUT px)', () => {
    // getBoundingClientRect() reports VISUAL px = LAYOUT px × zoom, while
    // scrollTop is LAYOUT px — see specs/domains/frontend/ui-scale.md. At
    // 150% the raw delta must be divided by 1.5 or the scroll overshoots by
    // 50% of the distance.
    useUiScaleStore.setState({ scale: 150 })
    const { viewport, scrollTo } = makeViewport(500)
    const bar = withRect(stickyBar(), { top: 150, height: 120 })
    const target = withRect(bookmarkRow('evt-1'), { top: 4500, height: 600 })
    withRect(viewport, { top: 150, height: 900 })
    viewport.append(bar, target)

    scrollBlockStartIntoView(viewport, target)

    // Raw VISUAL delta: 4500 - 150 = 4350 → LAYOUT: 4350 / 1.5 = 2900.
    // Overlay height (VISUAL 120) → LAYOUT: 120 / 1.5 = 80.
    // scrollTop = 500 + 2900 - 80 = 3320.
    expect(scrollTo).toHaveBeenCalledWith({ top: 3320, behavior: 'smooth' })
  })
})

// --- scrollMarkCenterIntoView (search-mark landing) ---

/** A search mark with a full rect (top/height AND left/width). */
function searchMark(init: { top: number; height: number; left?: number; width?: number }): HTMLElement {
  const mark = document.createElement('mark')
  mark.setAttribute('data-search-mark', 'active')
  vi.spyOn(mark, 'getBoundingClientRect').mockReturnValue({
    top: init.top,
    height: init.height,
    bottom: init.top + init.height,
    left: init.left ?? 0,
    right: (init.left ?? 0) + (init.width ?? 0),
    width: init.width ?? 0,
    x: init.left ?? 0,
    y: init.top,
    toJSON: () => ({}),
  } as DOMRect)
  return mark
}

/** A scrollable container with explicit scroll geometry. */
function scrollableBox(init: { scrollWidth: number; clientWidth: number; scrollLeft?: number }): HTMLElement {
  const el = document.createElement('div')
  Object.defineProperty(el, 'scrollWidth', { value: init.scrollWidth, configurable: true })
  Object.defineProperty(el, 'clientWidth', { value: init.clientWidth, configurable: true })
  Object.defineProperty(el, 'scrollLeft', { value: init.scrollLeft ?? 0, writable: true, configurable: true })
  return el
}

describe('scrollMarkCenterIntoView', () => {
  /** Viewport with a non-zero clientHeight (jsdom defaults it to 0). */
  function makeCenteringViewport(scrollTop = 0, clientHeight = 600): Tree {
    const tree = makeViewport(scrollTop)
    Object.defineProperty(tree.viewport, 'clientHeight', { value: clientHeight, configurable: true })
    return tree
  }

  it('centers the mark vertically in the viewport', () => {
    const { viewport, scrollTo } = makeCenteringViewport(0)
    const mark = searchMark({ top: 500, height: 20 })
    withRect(viewport, { top: 0, height: 600 })
    viewport.append(mark)

    scrollMarkCenterIntoView(viewport, mark)

    // centerOffset = 500 + 10 = 510; top = 0 + 510 - 300 = 210.
    expect(scrollTo).toHaveBeenCalledWith({ top: 210, behavior: 'smooth' })
  })

  it('clamps the centered position at the scroll range start', () => {
    const { viewport, scrollTo } = makeCenteringViewport(0)
    const mark = searchMark({ top: 10, height: 20 })
    withRect(viewport, { top: 0, height: 600 })
    viewport.append(mark)

    scrollMarkCenterIntoView(viewport, mark)

    // top = 20 - 300 = -280 → clamped to 0.
    expect(scrollTo).toHaveBeenCalledWith({ top: 0, behavior: 'smooth' })
  })

  it('skips the vertical landing when the mark sits inside a STUCK sticky bar (match in the pinned message)', () => {
    const { viewport, scrollTo } = makeCenteringViewport(400)
    // The bar is stuck: flush with the scrollport top, the mark inside it is
    // pinned with it — no scrollTop can move either rect.
    const bar = withRect(stickyBar(), { top: 0, height: 80 })
    const mark = searchMark({ top: 10, height: 20 })
    withRect(viewport, { top: 0, height: 600 })
    bar.append(mark)
    viewport.append(bar)

    scrollMarkCenterIntoView(viewport, mark)

    // The mark is already on screen; the rect-based math would have scrolled
    // ~clientHeight/2 AWAY from it (top = 400 + 20 - 300 = 120).
    expect(scrollTo).not.toHaveBeenCalled()
  })

  it('keeps the plain centering when the sticky ancestor is in natural flow (not stuck)', () => {
    const { viewport, scrollTo } = makeCenteringViewport(100)
    const bar = withRect(stickyBar(), { top: 1000, height: 80 }) // below the viewport, unstuck
    const mark = searchMark({ top: 1020, height: 20 })
    withRect(viewport, { top: 100, height: 600 })
    bar.append(mark)
    viewport.append(bar)

    scrollMarkCenterIntoView(viewport, mark)

    // Unstuck bar: its rect moves 1:1 with scrollTop — plain math is exact:
    // centerOffset = (1020 - 100) + 10 = 930; top = 100 + 930 - 300 = 730.
    expect(scrollTo).toHaveBeenCalledWith({ top: 730, behavior: 'smooth' })
  })

  it('divides the VISUAL-px offsets by the zoom factor (LAYOUT px)', () => {
    useUiScaleStore.setState({ scale: 200 })
    const { viewport, scrollTo } = makeCenteringViewport(100)
    const mark = searchMark({ top: 500, height: 20 })
    withRect(viewport, { top: 0, height: 600 })
    viewport.append(mark)

    scrollMarkCenterIntoView(viewport, mark)

    // centerOffset = 500/2 + 20/2/2 = 255; top = 100 + 255 - 300 = 55.
    expect(scrollTo).toHaveBeenCalledWith({ top: 55, behavior: 'smooth' })
  })

  it('reveals a mark clipped by a horizontally scrollable ancestor', () => {
    const { viewport } = makeViewport(0)
    const pre = scrollableBox({ scrollWidth: 1200, clientWidth: 400, scrollLeft: 0 })
    const mark = searchMark({ top: 500, height: 20, left: 1000, width: 60 })
    withRect(viewport, { top: 0, height: 600 })
    vi.spyOn(pre, 'getBoundingClientRect').mockReturnValue({
      top: 0, height: 20, bottom: 20, left: 0, right: 400, width: 400, x: 0, y: 0, toJSON: () => ({}),
    } as DOMRect)
    viewport.append(pre)
    pre.append(mark)

    scrollMarkCenterIntoView(viewport, mark)

    // left = 0 + 1000 = 1000; right = 1060; 1060 + 24 > 0 + 400
    // → scrollLeft = 1060 + 24 - 400 = 684.
    expect(pre.scrollLeft).toBe(684)
  })

  it('leaves ancestors alone when the mark is already fully visible', () => {
    const { viewport } = makeViewport(0)
    const pre = scrollableBox({ scrollWidth: 1200, clientWidth: 400, scrollLeft: 300 })
    // Content-coord band: [300, 700]. Mark at content 630..660 — fully
    // inside with the 24px margins (606 ≥ 300, 684 ≤ 700): no scroll write.
    const mark = searchMark({ top: 500, height: 20, left: 330, width: 30 })
    withRect(viewport, { top: 0, height: 600 })
    vi.spyOn(pre, 'getBoundingClientRect').mockReturnValue({
      top: 0, height: 20, bottom: 20, left: 0, right: 400, width: 400, x: 0, y: 0, toJSON: () => ({}),
    } as DOMRect)
    viewport.append(pre)
    pre.append(mark)

    scrollMarkCenterIntoView(viewport, mark)

    expect(pre.scrollLeft).toBe(300)
  })
})
