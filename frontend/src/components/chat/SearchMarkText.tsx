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

interface SearchMarkTextProps {
  text: string
  /** Highlight token for this document (see module docstring); null/undefined
   *  renders plain text. Undefined covers call sites that forward an omitted
   *  optional prop (`searchHighlight?: string | null`). */
  token?: string | null
}

export function SearchMarkText({ text, token }: SearchMarkTextProps) {
  if (token == null || token.length === 0) return <>{text}</>
  const options = parseSearchHighlightToken(token)
  if (!options) return <>{text}</>
  const segments = splitAtMatches(text, compileMatcher(options), options.activeOccurrence ?? -1)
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
