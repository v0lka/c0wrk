import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { ChevronDown, ChevronRight } from 'lucide-react'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { cn } from '@/lib/utils'
import { scrollBlockStartIntoView } from '@/lib/chatScroll'
import { collapsibleRegistry } from './collapsibleRegistry'
import { useChatScrollAtBottom, useChatScrollViewport } from './ScrollContext'
import { useChatHoverChevron } from './chatHoverStore'

interface CollapsibleBlockProps {
  icon?: React.ReactNode
  label: React.ReactNode
  statusIcon?: React.ReactNode
  badge?: React.ReactNode
  open?: boolean
  onOpenChange?: (open: boolean) => void
  className?: string
  children: React.ReactNode
  headerExtra?: React.ReactNode
  /**
   * Interactive header chrome rendered NEXT TO the collapsible trigger, not
   * inside it — the trigger is a <button>, so an action button nested in it
   * would be invalid HTML and every click would toggle the collapse. When
   * present, the trigger is wrapped in a flex row (it keeps its own width
   * contract: min-w-0 lets the label ellipsize under the action's pressure)
   * and the action sits after it as a shrink-0 sibling. Currently only
   * ToolCard's interruptible wait cards use it.
   */
  headerAction?: React.ReactNode
  /**
   * A stable identifier for the chevron, used by {@link chatHoverStore} to
   * match this collapsible's reveal against the pointer's target. When omitted,
   * a `useId()` is used.
   *
   * Prefer passing a value derived from the underlying item's stable key (e.g.
   * `bookmarkKey(item)`) over falling back to `useId()`: `useId()` is bound to
   * the component's tree position, so a remount or a reorder while the pointer
   * is still over the chevron would change the id and silently hide the chevron
   * until the next `mouseover`. A stable item-derived id survives those.
   */
  revealId?: string
}

export function CollapsibleBlock({
  icon,
  label,
  statusIcon,
  badge,
  open: controlledOpen,
  onOpenChange,
  className,
  children,
  headerExtra,
  headerAction,
  revealId,
}: CollapsibleBlockProps) {
  // Uncontrolled fallback — LIVE, not dead code: ToolCard, ThoughtBlock,
  // ThoughtGroupBlock and ReflectionBlock render this component without
  // open/onOpenChange and rely on this state. The block starts COLLAPSED and
  // toggles itself; there is deliberately no `defaultOpen` prop (the controlled
  // callers — PlanStepBlock / SubAgentBlock — own their open state, and the
  // former auto-open on error/running was removed on purpose), so no caller
  // needs a default-open uncontrolled block.
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false)

  const isControlled = controlledOpen !== undefined
  const isOpen = isControlled ? controlledOpen : uncontrolledOpen
  const setOpen = isControlled ? onOpenChange : setUncontrolledOpen

  // The chevron's visibility is driven EXCLUSIVELY, and programmatically, by
  // the {@link chatHoverStore} (a single active chevron across the whole chat).
  // There is deliberately NO CSS `group`/`group-hover`/Tailwind opacity
  // fallback: visibility is an inline style toggled from the store, so nothing
  // is left to the browser's `:hover` cascade (the down-sweep-accumulates /
  // up-sweep-clears symptom) and a hidden chevron is never a live hit-target.
  //
  // `revealId` is preferred (stable item-derived id, resurvives remount/reorder
  // while hovered) over a `useId()` fallback for exactly the same reason the
  // store replaced CSS `:hover` — see the interface doc for {@link revealId}.
  const fallbackId = useId()
  const chevronId = revealId ?? fallbackId
  const activeChevron = useChatHoverChevron()
  const chevronActive = activeChevron === chevronId

  // Register this block's `setOpen` under its chevron id so outside code can
  // programmatically collapse it via {@link collapsibleRegistry}. The
  // registered callback is a stable wrapper that always forwards to the
  // freshest `setOpen` — `setOpen` itself is a different function reference on
  // every render (controlled: an inline `onOpenChange` prop; uncontrolled: a
  // state setter that React re-creates per render), so registering it directly
  // would re-run the effect on every render and, worse, unregister the
  // *current* registration on each cleanup. Keeping the identity stable lets
  // the effect run ONLY when `chevronId` changes: mount registers, id change
  // re-registers (overwriting the old entry), unmount unregisters. Symmetric
  // by construction — no leaks, no stale callbacks.
  const setOpenRef = useRef(setOpen)
  setOpenRef.current = setOpen
  useEffect(() => {
    const registrySetOpen = (open: boolean): void => {
      // `setOpen` is `undefined` only for a controlled caller that omits
      // `onOpenChange` (Radix tolerates that); the registry treats such a
      // block as inert rather than throwing.
      setOpenRef.current?.(open)
    }
    collapsibleRegistry.register(chevronId, registrySetOpen)
    return () => {
      collapsibleRegistry.unregister(chevronId, registrySetOpen)
    }
  }, [chevronId])

  // Collapse repositioning. Radix unmounts closed CollapsibleContent, so a
  // collapse can remove the very content the viewport is sitting in — the
  // block the user was reading collapses to its one-line header somewhere
  // ABOVE the scrollport and the viewport stays parked on whatever followed
  // (often nothing): the collapsed block has "scrolled away" and the chat
  // looks empty until the user manually scrolls. Every collapse path funnels
  // through this component — the block-overflow toolbar's collapse (via
  // `collapsibleRegistry`), the auto-settle of a live TurnWorkBlock, and a
  // direct header click — so the anchor fix lives HERE, once.
  //
  // On an open→closed transition: when the block's header (the root's top —
  // invariant under the collapse itself, since only content BELOW the header
  // shrinks) ends up above the viewport top, scroll its start back into view
  // (sticky-bar-aware, zoom-aware — `scrollBlockStartIntoView`). When the
  // header is still visible — the direct-click case, where the user pressed
  // exactly that header — no scroll: realignment would be a gratuitous jump.
  //
  // This is the SINGLE scroll writer for collapses: the oversized-block
  // toolbar's collapse only reports navigation intent (at-bottom=false +
  // auto-scroll suppression in `useOversizedBlockNav`); it never scrolls.
  // The at-bottom auto-settle case is GATED, not ordered: when
  // ChatScrollManager reports the viewport pinned to the bottom — the user
  // was following a settling turn's live tail — the reposition is skipped.
  // The collapse only shrinks the content, so the browser's scrollTop clamp
  // keeps that user on the committed answer (stick-to-bottom stays engaged
  // and re-pins on any later growth) instead of yanking them up to the
  // header. The toolbar's collapse deliberately reports at-bottom=false
  // BEFORE the transition, so its reposition still fires.
  const rootRef = useRef<HTMLDivElement>(null)
  // `null` = no previous state yet (first run after mount): record only,
  // never scroll — a freshly mounted block must not navigate anywhere.
  const wasOpenRef = useRef<boolean | null>(null)
  const getScrollViewport = useChatScrollViewport()
  const getIsAtBottom = useChatScrollAtBottom()
  useLayoutEffect(() => {
    const wasOpen = wasOpenRef.current
    wasOpenRef.current = isOpen
    if (wasOpen !== true || isOpen) return
    const root = rootRef.current
    if (!root) return
    const viewport = getScrollViewport()
    if (!viewport) return
    // rect-vs-rect: both getBoundingClientRect values are VISUAL px in the
    // same coordinate space (the ui-scale geometry contract — see
    // useOversizedBlockNav), so no zoom conversion for the comparison; the
    // scroll itself is handled zoom-aware inside scrollBlockStartIntoView.
    if (root.getBoundingClientRect().top >= viewport.getBoundingClientRect().top) return
    // At-bottom gate: the user was following the tail — a settling turn's
    // live output, not this block. Stay glued to the bottom (the shrink's
    // scrollTop clamp does it; stick-to-bottom stays engaged) instead of
    // anchoring onto the collapsed header above the fold.
    if (getIsAtBottom()) return
    scrollBlockStartIntoView(viewport, root)
  }, [isOpen, getScrollViewport, getIsAtBottom])

  // The header row. With `headerAction` present the trigger is wrapped in a
  // flex row and the action renders AFTER it as a shrink-0 sibling — OUTSIDE
  // the trigger button (a button nested in the trigger would be invalid HTML
  // and every click would toggle the collapse). The trigger keeps its own
  // width contract (min-w-0), so the label still ellipsizes under the
  // action's pressure.
  const trigger = (
    <CollapsibleTrigger
      className="flex items-center gap-1.5 text-muted-foreground hover:text-foreground transition-colors max-w-full min-w-0"
      title={typeof label === 'string' ? label : undefined}
    >
      <span
        className="inline-flex shrink-0"
        style={{ visibility: chevronActive ? 'visible' : 'hidden' }}
      >
        {isOpen ? (
          <ChevronDown className="h-3.5 w-3.5" />
        ) : (
          <ChevronRight className="h-3.5 w-3.5" />
        )}
      </span>
      {statusIcon}
      {icon}
      {typeof label === 'string'
        ? <span className="text-sm min-w-0 truncate">{label}</span>
        : label}
      {badge}
      {headerExtra}
    </CollapsibleTrigger>
  )

  return (
    <Collapsible
      ref={rootRef}
      open={isOpen}
      onOpenChange={setOpen}
      data-chevron-reveal-id={chevronId}
      className={cn('group min-w-0', className)}
    >
      {/*
       * Width contract for ellipsis in the header row.
       *
       * CollapsibleTrigger renders a <button>. Unlike a block <div>, a <button>
       * shrink-to-fits to its content and does NOT stretch to fill its
       * container — so a long title (e.g. a bash_exec command) makes the button
       * grow to full content width, spilling past the chat edge and forcing a
       * horizontal scrollbar. With no width pressure on its flex children,
       * `min-w-0 truncate` does nothing and no overflow is ever detected.
       *
       * `max-w-full` caps the button at the chat column width (when content
       * exceeds it, the button = column width; when content is short, the button
       * stays content-width — no layout change for short titles). `min-w-0` lets
       * it shrink as a flex item. Together they force the flex children — the
       * label span carrying `min-w-0 truncate` — to actually ellipsize, which in
       * turn makes `scrollWidth > clientWidth` reliable for overflow-gated
       * tooltips.
       *
       * Because the button is now a width-constrained flex row, every icon-like
       * flex child MUST carry `shrink-0`: for SVGs `min-width:auto` resolves to 0
       * (SVG has overflow:hidden), so without `flex-shrink:0` the glyph shrinks
       * toward 0 as the title overflows. The chevron span, the tool `icon`, and
       * the `statusIcon` all carry it.
       */}
      {headerAction === undefined ? trigger : (
        <div className="flex items-center gap-1.5 max-w-full min-w-0">
          {trigger}
          {headerAction}
        </div>
      )}
      <CollapsibleContent>
        {children}
      </CollapsibleContent>
    </Collapsible>
  )
}
