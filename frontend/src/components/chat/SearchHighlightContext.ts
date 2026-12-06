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
  const { results, activeIndex } = state
  for (let i = 0; i < results.length; i++) {
    const m = results[i]
    if (!m || m.itemKey !== itemKey || m.fieldId !== fieldId) continue
    if (i === activeIndex) activeOccurrence = count
    count++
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
