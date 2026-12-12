/**
 * Sticky-aware chat scrolling.
 *
 * Every user turn's message is rendered as an opaque "floating" bar with
 * `position: sticky; top: 0` INSIDE the chat scroll container (see
 * `UserMessage`). While its turn is in view the bar covers the top
 * ~70-80px of the scrollport (bubble + paddings + gradient fade strip).
 *
 * `Element.scrollIntoView({ block: 'start' })` aligns the target with the
 * scrollport's geometric top and knows nothing about overlays, so the
 * beginning of the target block ends up hidden underneath the floating bar —
 * the chat visibly "lands mid-block". These helpers scroll manually instead,
 * subtracting the height of the floating bar so the block starts right below
 * it.
 */

import { getUiZoomFactor } from '@/stores/uiScaleStore'

/** Selector for the floating sticky user-message bar (see `UserMessage`). */
export const STICKY_USER_MESSAGE_SELECTOR = '[data-sticky-user-message]'

/**
 * The floating bar that will overlay the scrollport top once `target` is
 * scrolled to the top: the nearest sticky bar that precedes the target in
 * document order. Because turns are sequential and each bar sits at the start
 * of its turn, that bar belongs to the target's own turn, and its wrapper
 * still intersects the viewport after the scroll — so it is guaranteed to be
 * stuck at `top: 0`, covering the content beneath it.
 *
 * Returns null when the target itself is (or is inside) a sticky bar — e.g. a
 * bookmark on the pinned user message: aligning it to the top is already
 * fully visible because the bar itself sticks there.
 */
export function stickyBarOverlaying(viewport: HTMLElement, target: Element): Element | null {
  // The target itself being a sticky bar (a bookmark anchored ON a pinned
  // user message — UserMessage puts `data-bookmark-id` on the sticky div)
  // needs no overlay compensation: aligned to the top, the bar is already
  // fully visible. This must be decided BEFORE the loop: comparing a bar with
  // itself yields 0 (neither PRECEDING nor FOLLOWING), so the loop would break
  // out early while `nearest` still holds the PREVIOUS turn's bar — returning
  // that sibling would subtract a foreign bar's height (finding [50]).
  if (target.matches(STICKY_USER_MESSAGE_SELECTOR)) return null
  let nearest: Element | null = null
  const bars = viewport.querySelectorAll(STICKY_USER_MESSAGE_SELECTOR)
  for (const bar of Array.from(bars)) {
    // Node.DOCUMENT_POSITION_FOLLOWING: `target` comes after `bar` in document
    // order, i.e. the bar precedes the target.
    if (bar.compareDocumentPosition(target) & Node.DOCUMENT_POSITION_FOLLOWING) {
      nearest = bar
    } else {
      break // bars arrive in document order; none after this precedes the target
    }
  }
  return nearest && nearest.contains(target) ? null : nearest
}

/**
 * Scroll `viewport` so the target block's top edge lands at the top of the
 * scrollport — or just below the floating sticky user-message bar when one
 * will be stuck over that spot. Smooth-animated; clamped to the scroll range
 * start.
 *
 * The bar's height is measured live at call time, so both states of the
 * floating message are handled: the collapsed one-line preview and the
 * expanded full message (sticky positioning only translates the bar, never
 * resizes it, so the current rect equals the post-scroll height).
 */
export function scrollBlockStartIntoView(viewport: HTMLElement, target: Element): void {
  // getBoundingClientRect() reports VISUAL px (layout × zoom factor) while
  // scrollTop is LAYOUT px, so every measured quantity is divided by the
  // factor before it is combined with scrollTop (see specs/domains/frontend/
  // ui-scale.md — the coordinate model). Identity at zoom 1.
  const zoom = getUiZoomFactor()
  const overlay = stickyBarOverlaying(viewport, target)
  let overlayHeight = overlay ? overlay.getBoundingClientRect().height / zoom : 0
  if (viewport.clientHeight > 0) {
    // An expanded pinned message can be taller than the scrollport itself.
    // Cap the offset so at least a sliver of the target stays visible below
    // the oversized bar instead of being pushed fully below the fold.
    overlayHeight = Math.min(overlayHeight, Math.max(0, viewport.clientHeight - MIN_TARGET_VISIBLE_PX))
  }
  const targetTop = target.getBoundingClientRect().top
  const viewportTop = viewport.getBoundingClientRect().top
  const top = Math.max(0, viewport.scrollTop + (targetTop - viewportTop) / zoom - overlayHeight)
  viewport.scrollTo({ top, behavior: 'smooth' })
}

/** Minimum slice of the target block kept on screen when the floating bar is
 *  taller than the scrollport (see `scrollBlockStartIntoView`). */
const MIN_TARGET_VISIBLE_PX = 80

/** Margin kept around a horizontally revealed mark inside a scrollable
 *  ancestor (see `scrollMarkCenterIntoView`). */
const MARK_REVEAL_MARGIN_PX = 24

/** Visual-px slack for the "sticky bar currently stuck at the scrollport
 *  top" test (a stuck `top: 0` bar sits exactly at the viewport top). */
const STUCK_SLACK_PX = 2

/**
 * Scroll `viewport` so the search mark (`mark[data-search-mark="active"]`)
 * is vertically CENTERED — browser-find landing semantics: a tall tool/plan
 * row scrolled to its start leaves the highlighted token below the fold, so
 * centering the mark itself is what puts the hit on screen. Also reveals the
 * mark horizontally inside every scrollable ancestor between it and the
 * viewport (markdown fenced blocks scroll `pre` independently), since a
 * clipped `overflow-x` container keeps the mark measurable but invisible.
 * A mark pinned inside a STUCK sticky user-message bar is already on screen
 * and no scrollTop can move it — the vertical landing is skipped for it.
 *
 * Smooth-animated; zoom-aware — getBoundingClientRect reports VISUAL px while
 * scrollTop/scrollLeft are LAYOUT px (the ui-scale coordinate model, see
 * specs/domains/frontend/ui-scale.md).
 */
export function scrollMarkCenterIntoView(viewport: HTMLElement, mark: Element): void {
  const zoom = getUiZoomFactor()
  const markRect = mark.getBoundingClientRect()
  const vpRect = viewport.getBoundingClientRect()
  // A mark living INSIDE the sticky user-message bar (a match in the pinned
  // message) cannot be centered by scrolling while the bar is STUCK at the
  // scrollport top: its rect is pinned and no scrollTop moves it, so the
  // centering math below would scroll ~clientHeight/2 AWAY from it. When
  // stuck, the mark is already on screen — skip the vertical landing (the
  // horizontal reveal still runs). An unstuck bar sits in normal flow, its
  // rect moves 1:1 with scrollTop, and the plain math stays correct.
  let pinnedInStuckBar = false
  for (let p: HTMLElement | null = mark.parentElement; p && p !== viewport; p = p.parentElement) {
    if (p.matches(STICKY_USER_MESSAGE_SELECTOR) &&
        p.getBoundingClientRect().top - vpRect.top <= STUCK_SLACK_PX) {
      pinnedInStuckBar = true
      break
    }
  }
  if (!pinnedInStuckBar) {
    const centerOffset = (markRect.top - vpRect.top) / zoom + markRect.height / (2 * zoom)
    const top = Math.max(0, viewport.scrollTop + centerOffset - viewport.clientHeight / 2)
    viewport.scrollTo({ top, behavior: 'smooth' })
  }
  // Horizontal reveal. The mark rect is captured ONCE, before the vertical
  // write AND before any horizontal scrollLeft write below: a mark inside
  // TWO nested horizontal scrollers makes the outer ancestor compute from
  // pre-shift coordinates (stale `left` once the inner scroller moved).
  // Accepted bound — a fenced block's `pre` is in practice the only
  // horizontal scroller in the transcript, so the walk writes at most one
  // ancestor; if a second nested scroller ever appears, re-measure the mark
  // between the iterations instead of trusting this rect.
  for (let p: HTMLElement | null = mark.parentElement; p && p !== viewport; p = p.parentElement) {
    if (p.scrollWidth <= p.clientWidth + 1) continue
    const r = p.getBoundingClientRect()
    const left = p.scrollLeft + (markRect.left - r.left) / zoom
    const right = left + markRect.width / zoom
    if (left - MARK_REVEAL_MARGIN_PX < p.scrollLeft) {
      p.scrollLeft = Math.max(0, left - MARK_REVEAL_MARGIN_PX)
    } else if (right + MARK_REVEAL_MARGIN_PX > p.scrollLeft + p.clientWidth) {
      p.scrollLeft = right + MARK_REVEAL_MARGIN_PX - p.clientWidth
    }
  }
}
