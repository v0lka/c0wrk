import { useEffect, useRef, useState, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { StepTooltip } from '@/components/chat/StepTooltip'

interface EllipsisHintProps {
  /** Full (untruncated) value revealed via the native `title` on hover. */
  fullText: string
  /** Visible content rendered inside the truncating span. */
  children: ReactNode
  /**
   * Classes for the truncating span. Pass `truncate` (and a size like `text-sm`)
   * to enable single-line ellipsis. `min-w-0` is always applied so the span — a
   * flex item in every context — can shrink below its content size and ellipsize.
   */
  className?: string
  /**
   * Reveal the full value on every hover regardless of overflow — e.g. a full
   * file path that is always more informative than the displayed basename.
   * Defaults to `false`, meaning the hint only appears when the visible
   * content actually overflows.
   */
  alwaysShow?: boolean
  /**
   * Markdown source for a CUSTOM tooltip (the project's Radix tooltip via
   * {@link StepTooltip}) that REPLACES the native `title` as the reveal
   * channel. Same overflow gate: the tooltip arms only when the visible
   * content actually overflows (or `alwaysShow` is set); when the gate is off
   * no tooltip is wired at all. Per the button-tooltips convention (R4) the
   * native `title` is never set alongside it — the two channels would stack
   * their popups. `fullText` stays the measurement key (the re-measure effect
   * depends on it) but carries no native title in this mode.
   *
   * Optional companion classes for the tooltip content box (e.g. code-wrap
   * overrides for command tooltips) — appended to the shared content shape.
   */
  tooltip?: string
  tooltipClassName?: string
}

/**
 * Single-line ellipsis container that reveals its full value on hover — via
 * the project's custom ToolTip (Radix, `tooltip` prop) or, without it, a
 * native `title` on the truncating span.
 *
 * - Custom-tooltip mode renders through {@link StepTooltip}: the content is
 *   portaled to `document.body` (the chat column cannot clip it), markdown-
 *   rendered, and collision-aware — nothing the hint reveals is truncated.
 * - The span carries `min-w-0` (plus the caller's `truncate` / size). It
 *   is ALWAYS rendered as a flex item — a direct child of the card's flex row
 *   (body-less cards) or, for collapsible cards, a direct child of the
 *   `CollapsibleBlock` trigger (which renders node labels WITHOUT its own
 *   wrapper span). As a flex item, `min-w-0` lets it shrink below its content
 *   size so `truncate`'s `overflow:hidden` + `text-overflow:ellipsis` clip and
 *   ellipsize the text, and `scrollWidth > clientWidth` reliably reports
 *   overflow so the hint can be gated on it. It must NOT use `inline-block`:
 *   an atomic inline-block child inside a `text-overflow:ellipsis` container is
 *   clipped but never produces the ellipsis glyph (and its `max-width:100%` does
 *   not force the content to reflow), so the visible value runs past the chat
 *   edge, no overflow is detected, and no hint is set.
 * - By default the hint is gated on overflow; pass `alwaysShow` to reveal the
 *   full value on every hover regardless of overflow.
 */
export function EllipsisHint({ fullText, children, className, alwaysShow = false, tooltip, tooltipClassName }: EllipsisHintProps) {
  const ref = useRef<HTMLSpanElement>(null)
  const [overflowing, setOverflowing] = useState(false)

  // Measure on mount, when fullText changes, and on element resize.
  // A deps-less useEffect would read scrollWidth/clientWidth on every render,
  // forcing a layout reflow per instance — with many ToolCards visible this
  // freezes the UI for seconds. ResizeObserver catches container-width changes
  // (panel resize, streaming content growth) without per-render reflow.
  //
  // useEffect (not useLayoutEffect): the ResizeObserver fires asynchronously
  // regardless, so a synchronous post-paint measurement adds an extra forced
  // reflow at mount with no offsetting benefit. The initial paint may show the
  // span without the overflow hint for one frame; the overflow gate settles
  // on the first ResizeObserver callback, which is imperceptible.
  useEffect(() => {
    const el = ref.current
    if (!el) return

    const measure = () => setOverflowing(el.scrollWidth - el.clientWidth > 1)
    measure()

    const observer = new ResizeObserver(measure)
    observer.observe(el)

    return () => observer.disconnect()
  }, [fullText])

  const measure = () => {
    const el = ref.current
    if (el) setOverflowing(el.scrollWidth - el.clientWidth > 1)
  }

  const merged = cn('min-w-0', className)

  // Custom-tooltip mode: the Radix popup replaces the native title entirely
  // (R4 — the two channels would stack). `StepTooltip` renders the bare span
  // while the gate is off, so an unoverflowing hint carries no tooltip at all.
  if (tooltip !== undefined && tooltip !== '') {
    const span = (
      <span
        ref={ref}
        className={merged}
        // Re-measure at hover/focus time (focus may bubble from focusable
        // children) so the gate state behind the tooltip is never stale.
        onMouseEnter={measure}
        onFocus={measure}
      >
        {children}
      </span>
    )
    return (
      <StepTooltip description={tooltip} enabled={alwaysShow || overflowing} contentClassName={tooltipClassName}>
        {span}
      </StepTooltip>
    )
  }

  // Nothing to reveal: render a plain truncating span without a title.
  if (!fullText) {
    return <span className={merged}>{children}</span>
  }

  return (
    <span
      ref={ref}
      className={merged}
      title={(alwaysShow || overflowing) ? fullText : undefined}
      // Re-measure at hover/focus time (focus may bubble from focusable
      // children) so the gate state behind the title is never stale.
      onMouseEnter={measure}
      onFocus={measure}
    >
      {children}
    </span>
  )
}
