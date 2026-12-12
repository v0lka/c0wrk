// SearchMarkText — renders one PLAIN-TEXT document (a tool card's args/result
// pre, a checklist entry) with the chat-search inline marks.
//
// The markdown surfaces mark through the rehype plugin (lib/rehypeSearchMark
// inside the parse pipeline); plain-text surfaces have no parse pipeline, so
// they render through this component instead. Both share the SAME splitter
// (splitAtMatches) and the SAME mark attributes/CSS
// (`mark[data-search-mark="hit|active"]`), so a hit looks identical on both
// and the navigation's `[data-search-mark="active"]` scan finds the landing
// target wherever it lives.
//
// Token contract (mirrors the markdown path): `token` is the opaque highlight
// token derived per (itemKey, fieldId) by useMarkdownSearchHighlight — null
// when that field holds no matches, so a matchless body renders EXACTLY as it
// would without search (plain text node, no wrapper, memoization-safe).
//
// Known bound: the corpus offsets are computed on the RAW field text while
// bodies may display a TRANSFORMED slice of it (JSON re-formatting,
 // truncation). Marks are computed on the DISPLAYED text with the same
 // query/flags, so every mark is truthful for what is on screen; only the
 // brightened "active" occurrence can land on a different occurrence of the
 // same displayed text when the display was transformed (cosmetic only — the
 // navigation still lands on the right row/card).

import {
  compileMatcher,
  parseSearchHighlightToken,
  splitAtMatches,
  SEARCH_MARK_ACTIVE,
  SEARCH_MARK_HIT,
} from '@/lib/rehypeSearchMark'
import { useMemo } from 'react'
import { useMarkdownSearchHighlight } from './SearchHighlightContext'

interface SearchMarkTextProps {
  text: string
  /** Highlight token for this document (see module docstring); null/undefined
   *  renders plain text. Undefined covers call sites that forward an omitted
   *  optional prop (`searchHighlight?: string | null`). */
  token?: string | null
  /** Cumulative match count of the markable texts rendered BEFORE this node
   *  within ONE corpus field (default 0 — single-node fields). A partitioned
   *  field (a mixed /-ref user message renders its single 'content' document
   *  as several SearchMarkText nodes) hands each node the count of the
   *  preceding nodes' matches, so the field's global activeOccurrence rank
   *  translates into this node's LOCAL rank; without it every partitioned
   *  node would number occurrences from zero — several nodes lighting an
   *  active mark at once, or none. Offsets are computed with the same
   *  compiled matcher (lib/rehypeSearchMark `countMatches`). */
  activeOccurrenceOffset?: number
}

export function SearchMarkText({ text, token, activeOccurrenceOffset = 0 }: SearchMarkTextProps) {
  // The split work is memoized on exactly the inputs that can change it.
  // Every navigation step re-renders every visible marked body (the context
  // value flips with the active rank), so without the memo each step would
  // pay a JSON.parse + linear rescan per body; the matcher compile itself is
  // already LRU-cached in lib/searchMatcher, this memo skips the rest.
  const segments = useMemo(() => {
    if (token == null || token.length === 0) return null
    const options = parseSearchHighlightToken(token)
    if (!options) return null
    // Translate the field's global active rank into this node's coordinates.
    // No active rank at all (-1) stays -1 regardless of the offset.
    const globalActive = options.activeOccurrence ?? -1
    const localActive = globalActive < 0 ? -1 : globalActive - activeOccurrenceOffset
    return splitAtMatches(text, compileMatcher(options), localActive)
  }, [text, token, activeOccurrenceOffset])
  if (segments === null) return <>{text}</>
  if (segments.length === 1 && !segments[0]!.hit) return <>{text}</>
  return (
    <>
      {segments.map((s, i) =>
        s.hit
          ? (
              <mark key={i} data-search-mark={s.active ? SEARCH_MARK_ACTIVE : SEARCH_MARK_HIT}>
                {s.text}
              </mark>
            )
          : (
              <span key={i}>{s.text}</span>
            ),
      )}
    </>
  )
}

interface FieldMarkedTextProps {
  /** Corpus itemKey of the owning item (itemKeyOf). */
  itemKey: string
  /** Corpus field id of THIS text node — must match the id extractFields
   *  emitted for the same text (1 field ↔ 1 markable node keeps the
   *  active-match ranks aligned). */
  fieldId: string
  text: string
}

/**
 * SearchMarkText wired to the search context in one call: derives the
 * (itemKey, fieldId) highlight token itself. Exists for panels that render
 * corpus fields INSIDE a map (questions, args lines) — hooks cannot be called
 * in a loop, but this is a component, so each mapped node owns its token.
 */
export function FieldMarkedText({ itemKey, fieldId, text }: FieldMarkedTextProps) {
  const token = useMarkdownSearchHighlight(itemKey, fieldId)
  return <SearchMarkText text={text} token={token} />
}
