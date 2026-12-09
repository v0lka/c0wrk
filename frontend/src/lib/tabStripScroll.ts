/**
 * Pure scroll geometry for the workspace tab strip: overflow state, the
 * one-tab scroll target that fully reveals a tab clipped at either edge, and
 * the minimal reveal target for one specific tab. No DOM, store, or React
 * dependency — callers measure the strip element and pass numbers in.
 */

/** Distances within this many px of an edge count as "at the edge" (absorbs fractional px widths). */
export const EDGE_EPSILON = 1

/** The strip's scroll geometry as measured on its scroll container element. */
export interface StripMetrics {
  scrollLeft: number
  clientWidth: number
  scrollWidth: number
}

/** A tab's horizontal extent in the strip's scroll coordinate space. */
export interface TabSpan {
  start: number
  end: number
}

/** True when the strip's content is meaningfully (beyond {@link EDGE_EPSILON}) wider than its viewport. */
export function isOverflowing(contentWidth: number, viewportWidth: number): boolean {
  return contentWidth > viewportWidth + EDGE_EPSILON
}

/** True when hidden content remains to the left of the viewport. */
export function canScrollLeft(m: StripMetrics): boolean {
  return m.scrollLeft > EDGE_EPSILON
}

/** True when hidden content remains to the right of the viewport. */
export function canScrollRight(m: StripMetrics): boolean {
  return m.scrollWidth - m.scrollLeft - m.clientWidth > EDGE_EPSILON
}

/**
 * scrollLeft that fully reveals the first tab sticking out past the right
 * edge: the smallest `end` beyond `scrollLeft + clientWidth`, aligned with
 * the viewport's right edge. When no tab is clipped there (including an
 * empty span list), the current scrollLeft is returned unchanged.
 */
export function nextTabLeft(m: StripMetrics, spans: readonly TabSpan[]): number {
  let best: number | undefined
  for (const s of spans) {
    if (s.end > m.scrollLeft + m.clientWidth && (best === undefined || s.end < best)) {
      best = s.end
    }
  }
  if (best === undefined) {
    return clampScrollLeft(m.scrollLeft, m)
  }
  return clampScrollLeft(best - m.clientWidth, m)
}

/**
 * scrollLeft that fully reveals the last tab clipped at the left edge: the
 * largest `start` before `scrollLeft`, aligned with the viewport's left
 * edge. When no tab is clipped there (including an empty span list), the
 * current scrollLeft is returned unchanged.
 */
export function prevTabLeft(m: StripMetrics, spans: readonly TabSpan[]): number {
  let best: number | undefined
  for (const s of spans) {
    if (s.start < m.scrollLeft && (best === undefined || s.start > best)) {
      best = s.start
    }
  }
  if (best === undefined) {
    return clampScrollLeft(m.scrollLeft, m)
  }
  return clampScrollLeft(best, m)
}

/**
 * scrollLeft that fully reveals ONE tab with the smallest delta: its start
 * aligned with the viewport's left edge when it is clipped there, its end
 * aligned with the right edge when it is clipped there, and the current
 * scrollLeft unchanged when it is already fully visible — a strip that
 * follows its active tab must never re-centre or jump on a tab that is
 * already in view.
 *
 * Not clamped: both targets are derived from the span itself, so they are
 * either inside the valid range or past it in the direction the tab lies,
 * where the scroll container clamps on assignment. A span wider than the
 * viewport cannot be fully revealed; it settles on its end edge, the same
 * right-align rule as {@link nextTabLeft}. Callers pass LAYOUT-px numbers —
 * rect-derived spans must be divided by the UI zoom factor first. Reads only
 * `scrollLeft` and `clientWidth`.
 */
export function revealSpanLeft(m: StripMetrics, span: TabSpan): number {
  if (span.start < m.scrollLeft) return span.start
  if (span.end > m.scrollLeft + m.clientWidth) return span.end - m.clientWidth
  return m.scrollLeft
}

/** Clamp a scrollLeft into the strip's valid range `[0, scrollWidth - clientWidth]`. */
export function clampScrollLeft(left: number, m: StripMetrics): number {
  const max = Math.max(0, m.scrollWidth - m.clientWidth)
  return Math.min(Math.max(left, 0), max)
}
