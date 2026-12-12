// Search-highlight context — bridges the chat search state
// (stores/searchStore.ts) into the markdown renderers WITHOUT breaking their
// memoization.
//
// The transcript (chat message list) mounts
// `<SearchHighlightContext.Provider value={...}>` with the render-time search
// state (query, flags, ordered results, active index — direct store
// references). Message components read it through
// `useMarkdownSearchHighlight(itemKey, fieldId)`, which derives the
// per-document highlight TOKEN (an opaque string, see
// lib/rehypeSearchMark.ts) and forwards it as a prop to MarkdownViewer /
// Markdown.
//
// Memoization contract: a context value change re-renders every CONSUMER
// (React bypasses memo comparators for context updates), but a consumer whose
// document has no matches derives the SAME token (null) both before and
// after — the element it returns is identical, so the memoized
// MarkdownViewer/Markdown subtree bails out and no markdown is re-parsed.
// Only documents containing matches (or the newly/formerly active one) see a
// token change and re-render.
//
// Pure derivation + context only: no component exports, so this file stays
// Fast-Refresh-safe next to the chat components.

import { createContext, useContext } from 'react'
import type { SearchMatch } from '@/lib/chatSearch'
import { buildSearchHighlightToken, type SearchMarkOptions } from '@/lib/rehypeSearchMark'

/** Render-time search state the transcript provides (direct store
 *  references — the provider re-renders only when the search state itself
 *  changes). */
export interface SearchRenderState {
  query: string
  caseSensitive: boolean
  regex: boolean
  /** Ordered matches of the last run (tree order; already scope-filtered). */
  results: readonly SearchMatch[]
  /** Index into `results` of the currently navigated match. */
  activeIndex: number
  /** Precomputed per-document lookup over `results` (see
   *  buildSearchHighlightIndex): each consumer's token derivation becomes an
   *  O(1) map hit instead of an O(results) scan. Optional — hand-built
   *  states (tests, EMPTY_SEARCH_RENDER_STATE) omit it and
   *  searchHighlightTokenFor falls back to the linear scan with identical
   *  output (parity pinned in SearchHighlightContext.test.tsx). */
  index?: SearchHighlightIndex
}

export const SearchHighlightContext = createContext<SearchRenderState | null>(null)

/**
 * The render state used while the input area is OUT of search mode: every
 * document derives the same token-less state it had before the search, so
 * all inline marks disappear the moment the user leaves the Search panel
 * (and the markdown parse cache serves the original token-less parse — no
 * re-parse). Re-entering search mode restores the live render state, marks
 * included, without re-running the scan. Identity-stable on purpose.
 */
export const EMPTY_SEARCH_RENDER_STATE: SearchRenderState = {
  query: '',
  caseSensitive: false,
  regex: false,
  results: [],
  activeIndex: 0,
}

/** One document's aggregate over the ordered results: the match count and
 *  the rank of the active match WITHIN this document (0-based, -1 when the
 *  active match lives elsewhere). */
export interface SearchHighlightIndexEntry {
  readonly count: number
  readonly activeRank: number
}

/** Per-document lookup built ONCE per {results, activeIndex} change by the
 *  coordination layer (hooks/useSessionSearch) so the render pass — every
 *  queried (itemKey, fieldId) of every block, per navigation step — hits a
 *  Map instead of rescanning all matches. */
export type SearchHighlightIndex = ReadonlyMap<string, SearchHighlightIndexEntry>

/** The document key shared by the index builder and the lookup — one
 *  function so the two can never drift. `\u0000` separates itemKey from
 *  fieldId (message ids and field literals carry no control characters). */
function searchDocKey(itemKey: string, fieldId: string): string {
  return itemKey + '\u0000' + fieldId
}

/** Pure: aggregate the ordered matches per (itemKey, fieldId) document.
 *  Mirrors searchHighlightTokenFor's linear fallback exactly — the parity is
 *  pinned in SearchHighlightContext.test.tsx. */
export function buildSearchHighlightIndex(
  results: readonly SearchMatch[],
  activeIndex: number,
): SearchHighlightIndex {
  const index = new Map<string, SearchHighlightIndexEntry>()
  for (let i = 0; i < results.length; i++) {
    const m = results[i]
    if (!m) continue
    const key = searchDocKey(m.itemKey, m.fieldId)
    const prev = index.get(key)
    if (!prev) {
      index.set(key, { count: 1, activeRank: i === activeIndex ? 0 : -1 })
    } else {
      const count = prev.count + 1
      index.set(key, { count, activeRank: i === activeIndex ? count - 1 : prev.activeRank })
    }
  }
  return index
}

/**
 * Pure: derive the highlight token for ONE document (itemKey + fieldId pair
 * of the search corpus) from the render state. Null when the state carries
 * no matches for that document — the consumer then renders exactly as it
 * would without search.
 *
 * `activeOccurrence` is the rank of the active match WITHIN this document's
 * matches (0-based, -1 when the active match lives elsewhere), matching the
 * plugin's document-order occurrence numbering.
 */
export function searchHighlightTokenFor(
  state: SearchRenderState,
  itemKey: string,
  fieldId: string,
): string | null {
  if (state.query.length === 0) return null
  let count = 0
  let activeOccurrence = -1
  if (state.index) {
    // O(1) precomputed path: the provider built this index for exactly this
    // {results, activeIndex} pair (SearchHighlightContext.test.tsx pins the
    // parity with the linear scan below).
    const entry = state.index.get(searchDocKey(itemKey, fieldId))
    if (!entry) return null
    count = entry.count
    activeOccurrence = entry.activeRank
  } else {
    const { results, activeIndex } = state
    for (let i = 0; i < results.length; i++) {
      const m = results[i]
      if (!m || m.itemKey !== itemKey || m.fieldId !== fieldId) continue
      if (i === activeIndex) activeOccurrence = count
      count++
    }
  }
  if (count === 0) return null
  const options: SearchMarkOptions = {
    query: state.query,
    caseSensitive: state.caseSensitive,
    regex: state.regex,
    activeOccurrence,
  }
  return buildSearchHighlightToken(options)
}

/**
 * The hook message components use. Reads the context (null without a
 * provider — search rendering then stays off entirely) and derives the
 * token for one document. Returns a value-stable STRING so prop-forwarding
 * comparators (MarkdownViewer, Markdown) can bail out by reference.
 */
export function useMarkdownSearchHighlight(
  itemKey: string | null | undefined,
  fieldId: string,
): string | null {
  const state = useContext(SearchHighlightContext)
  if (!state || itemKey == null) return null
  return searchHighlightTokenFor(state, itemKey, fieldId)
}
