// Chat-search reveal hooks — the shared navigation-wiring primitives for the
// transcript's collapsible/truncating blocks.
//
// Chat search navigates by itemKey (stores/searchStore.ts `results[activeIndex]`,
// moved by the wrap-around `step`). A match that was COUNTED inside a collapsed
// collapsible or a truncation fold has no mounted mark until the block opens,
// so the block owning the match must "latch" open when navigation lands there
// (and stay open like a user click). Rows that carry the hit/active data
// attributes additionally need the two annotation booleans. Before this module
// every block wired those reads by hand — six near-identical copies of the same
// selector trio and effect.
//
// Selector contract (the React 19 useSyncExternalStore stability rule, see
// stores/searchStore.ts): every Zustand selector here returns a PRIMITIVE —
// never a freshly allocated array/object, which would re-render the consumer
// on every store write (React error #185). The one composite value (the
// annotation pair) is derived with useMemo from its primitive inputs.
//
// Hooks only: no component exports, so the file is Fast-Refresh-safe.

import { useCallback, useEffect, useMemo, useRef } from 'react'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'

// --- Row annotations ---------------------------------------------------------

/** The per-row chat-search annotations a transcript row renders as data
 *  attributes (`data-search-hit` / `data-search-active`, painted by
 *  index.css as a left accent line — the inline marks stay the token-level
 *  cue; the accent is the row-level pointer on tall rows). */
export interface SearchRowAnnotations {
  /** In search mode AND the item's key has ≥1 match in the last run. */
  readonly isSearchHit: boolean
  /** In search mode AND the currently navigated match belongs to this item. */
  readonly isSearchActive: boolean
}

/**
 * The hit/active row annotations for one DisplayItem, gated on search-mode
 * visibility (leaving search mode clears the attributes, exactly like the
 * inline marks — the same visibility gate the transcript's
 * SearchHighlightContext provider applies).
 *
 * Primitive selectors + a memoized composite: an unrelated store write
 * re-runs the selectors, gets the same booleans back and re-renders nothing.
 */
export function useSearchRowAnnotations(itemKey: string): SearchRowAnnotations {
  const searchVisible = useInputModeStore((s) => s.mode === 'search')
  const hasHit = useSearchStore((s) => s.countsByItem.has(itemKey))
  const isActiveMatch = useSearchStore((s) => s.results[s.activeIndex]?.itemKey === itemKey)
  return useMemo(
    () => ({ isSearchHit: searchVisible && hasHit, isSearchActive: searchVisible && isActiveMatch }),
    [searchVisible, hasHit, isActiveMatch],
  )
}

// --- Navigation latch --------------------------------------------------------

/** Options narrowing when the latch fires. */
export interface SearchRevealLatchOptions {
  /** Fire only when the active match lives in this corpus field id
   *  (e.g. the thought block's truncation fold latches for the reasoning
   *  field only — its content field is always visible). For a SET of fields
   *  (the reflection Details collapsible hosts several, plus index-shaped
   *  hypotheses.N ids), use `matchesField` instead. */
  fieldId?: string
  /** Predicate form of the field scoping, for folds hosting MANY corpus
   *  fields. Pass a MODULE-CONSTANT function — an inline closure changes
   *  identity every render and re-subscribes the store selector each time. */
  matchesField?: (fieldId: string) => boolean
  /** Gate on search-mode visibility (input area is in search mode). The
   *  searchStore deliberately retains the last run while out of search mode,
   *  so an ungated latch would re-fire on a stale active match — most
   *  visibly on a remount, where it would self-open a freshly collapsed
   *  block without any navigation. Every reveal latch gates. */
  gated?: boolean
  /** Extra enable condition — the latch fires only while true. Carries the
   *  hasDetails-style guard (don't auto-open a block with nothing to reveal)
   *  and the already-open guard (`!showFull` / `!expanded`). */
  enabled?: boolean
}

/**
 * The search navigation latch: fires `reveal` whenever the active match
 * (optionally field-scoped, search-mode-gated, enabled) targets `itemKey`.
 *
 * `reveal` is kept in a ref — call sites pass an inline closure without
 * re-arming the effect, and the callback always reaches the freshest open
 * state (mirroring CollapsibleBlock's stable-registrySetOpen wrapper). The
 * registry lookup for a registry-revealed block happens INSIDE the reveal
 * callback at fire time, so a registration that lands after mount is still
 * picked up.
 *
 * Explicit-collapse contract: the fold the latch opened stays under the
 * USER's control. Call `dismiss` from the collapse handler together with the
 * component's own state flip — a collapse while the match is still active
 * flips `enabled` back to true, and WITHOUT the dismissal the effect would
 * re-fire and instantly re-open the fold (the collapse button welding itself
 * shut while navigation sits on the item — the GenericBody review fix, here
 * for every enabled-gated latch). The dismissal resets when navigation moves
 * (the active match index changes) or the trigger condition turns false, so
 * the next explicit landing re-arms the latch — the highlighted text must be
 * on screen when the user navigates to it.
 *
 * Returns the (optionally gated) active-match state plus the dismiss
 * callback. `active` is the same boolean the effect fires on; call sites
 * that also render it as a row attribute may consume it, others ignore it.
 */
export interface SearchRevealLatchHandle {
  /** The (optionally gated) trigger state: the currently navigated match
   *  targets this item (and this field, when scoped) while search mode is
   *  on for a gated latch. */
  readonly active: boolean
  /** Dismiss the latch from an explicit user collapse (see above). */
  readonly dismiss: () => void
}

export function useSearchRevealLatch(
  itemKey: string,
  reveal: () => void,
  opts?: SearchRevealLatchOptions,
): SearchRevealLatchHandle {
  const fieldId = opts?.fieldId
  const matchesField = opts?.matchesField
  const gated = opts?.gated ?? false
  const enabled = opts?.enabled ?? true
  const revealRef = useRef(reveal)
  revealRef.current = reveal
  // The dismissal is a ref, not state: flipping it must not re-render — the
  // collapse's own enabled flip already re-runs the effect below, and the
  // effect reads the freshest ref value at that point.
  const dismissedRef = useRef(false)
  const active = useSearchStore((s) => {
    const m = s.results[s.activeIndex]
    if (m === undefined || m.itemKey !== itemKey) return false
    if (fieldId !== undefined) return m.fieldId === fieldId
    return matchesField === undefined || matchesField(m.fieldId)
  })
  const searchVisible = useInputModeStore((s) => s.mode === 'search')
  // The same index the results were read at — its CHANGE is what "navigation
  // moved" means (next/prev within the item included), distinguishing an
  // explicit landing from a mere enabled-flip of the fold state.
  const activeIndex = useSearchStore((s) => s.activeIndex)
  const lastNavRef = useRef(activeIndex)
  const effective = gated ? active && searchVisible : active
  useEffect(() => {
    // A navigation step re-arms a dismissal: the landing the user just asked
    // for must reveal, even when the match stays inside this item (the next
    // occurrence of the same field). Initialized to the current index, so a
    // mount mid-navigation doesn't count as a step.
    if (lastNavRef.current !== activeIndex) {
      lastNavRef.current = activeIndex
      dismissedRef.current = false
    }
    // Leaving the trigger condition (match moved away / search mode exited)
    // clears it too.
    if (!effective) dismissedRef.current = false
    if (!effective || !enabled) return
    if (dismissedRef.current) return
    revealRef.current()
  }, [effective, enabled, itemKey, fieldId, activeIndex])
  const dismiss = useCallback(() => { dismissedRef.current = true }, [])
  return { active: effective, dismiss }
}
