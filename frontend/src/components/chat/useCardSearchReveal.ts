// Shared chat-search wiring for the work-unit cards (PlanStepBlock /
// SubAgentBlock). The two blocks carried near-identical copies of the same
// wiring — the highlight tokens for their inline-renderable corpus fields,
// the registry-based navigation latch, the collapse-owner registration for
// their children's anchor keys, and the search-mode flag that gates the
// body-only corpus copies — and copies drift. One hook owns them all.
//
// Hooks only: no component exports, so the file is Fast-Refresh-safe.

import { useEffect } from 'react'
import { bookmarkKey } from '@/lib/bookmarks'
import { useSearchRevealLatch } from '@/hooks/useSearchReveal'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useMarkdownSearchHighlight } from './SearchHighlightContext'
import { collapsibleRegistry } from './collapsibleRegistry'
import { turnWorkOwners } from './turnWorkOwners'
import type { DisplayItem } from '@/types/messages'

export type WorkCardItem = Extract<DisplayItem, { kind: 'plan_step' | 'subagent' }>

export interface CardSearchReveal {
  /** The card's bookmark key — also its corpus itemKey and its registry
   *  reveal id (one identity, three roles). */
  readonly itemKey: string
  /** Highlight token of the 'description' corpus field (null when matchless). */
  readonly descriptionHighlight: string | null
  /** Highlight token of the 'error' corpus field (null when matchless). */
  readonly errorHighlight: string | null
  /** True while the input area is in search mode — the gate for the
   *  BODY-ONLY corpus copies. The inline description / full-error renders
   *  exist so a counted match always has a markable copy in the body once
   *  the latch opened it; without an active search they are duplicated
   *  chrome (the description stays hover-tooltip-only and the truncated
   *  header suffix stays the one error surface — the pre-search behavior). */
  readonly searchVisible: boolean
}

export function useCardSearchReveal(item: WorkCardItem): CardSearchReveal {
  const itemKey = bookmarkKey(item)
  const descriptionHighlight = useMarkdownSearchHighlight(itemKey, 'description')
  const errorHighlight = useMarkdownSearchHighlight(itemKey, 'error')
  // Primitive selector — no allocation (the React 19 useSyncExternalStore
  // stability rule).
  const searchVisible = useInputModeStore((s) => s.mode === 'search')

  // Navigation latch: the collapsed card renders no body at all (Radix
  // unmounts the content), so when the active match targets this card the
  // latch opens it through the registry before the scroll looks for the
  // mark. hasDetails-aware: a card with no body content stays collapsed —
  // nothing to reveal. Gated on search mode like every reveal latch: the
  // store retains the last run after Exit, and an ungated registry-open
  // would self-expand a freshly mounted card.
  const hasBodyContent = !!item.description
    || (item.status === 'failed' && !!item.error)
    || item.children.length > 0
  useSearchRevealLatch(itemKey, () => {
    collapsibleRegistry.get(itemKey)?.(true)
  }, { gated: true, enabled: hasBodyContent })

  // Publish this card as the collapse-owner of its CHILDREN's anchor keys:
  // the corpus indexes nested rows (silent-mode autonomy audit rows, delegated
  // tools), and while the card body is collapsed Radix unmounts them — their
  // anchors are absent from the DOM and the scroll manager resolves them
  // through turnWorkOwners, opening this card via the registry under our own
  // revealId (== our bookmark key). The guarded unregister restores whatever
  // outer mapping (the folding TurnWorkBlock) the registration overwrote.
  useEffect(() => {
    const keys: string[] = []
    for (const c of item.children) {
      keys.push(bookmarkKey(c))
      if (c.kind === 'plan_step' || c.kind === 'subagent') keys.push(c.stepId)
    }
    if (keys.length === 0) return
    for (const k of keys) turnWorkOwners.register(k, itemKey)
    return () => {
      for (const k of keys) turnWorkOwners.unregister(k, itemKey)
    }
  }, [item.children, itemKey])

  return { itemKey, descriptionHighlight, errorHighlight, searchVisible }
}
