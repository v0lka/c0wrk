import { Fragment, useMemo } from 'react'

import { useSettingsSearch } from './SettingsSearchContext'

interface HighlightedTextProps {
  /** The text to render; occurrences of the query render highlighted. */
  text: string
}

/** One slice of the split; matched slices render inside a `<mark>`. */
interface HighlightSegment {
  text: string
  matched: boolean
}

/**
 * Splits `text` around every case-insensitive occurrence of `needle`,
 * scanning left to right without overlap (in "aaa" the needle "aa" matches
 * once). An empty needle returns the whole text as one plain segment.
 */
function splitHighlightSegments(text: string, needle: string): HighlightSegment[] {
  if (needle === '') return [{ text, matched: false }]
  const haystack = text.toLowerCase()
  const needleLc = needle.toLowerCase()
  const segments: HighlightSegment[] = []
  let start = 0
  for (;;) {
    const at = haystack.indexOf(needleLc, start)
    if (at === -1) break
    if (at > start) segments.push({ text: text.slice(start, at), matched: false })
    segments.push({ text: text.slice(at, at + needleLc.length), matched: true })
    start = at + needleLc.length
  }
  if (start < text.length) segments.push({ text: text.slice(start), matched: false })
  return segments
}

/**
 * Settings label text with the active query's occurrences highlighted: each
 * case-insensitive occurrence of the (trimmed) query becomes a `<mark>` on a
 * quarter-alpha wash of the theme highlight token, keeping the original
 * casing of the matched text. Without a query — including outside
 * `SettingsSearchProvider`, where `useSettingsSearch` defaults to "no query"
 * — it renders plain text, so settings labels can adopt it unconditionally.
 */
export function HighlightedText({ text }: HighlightedTextProps) {
  const { query } = useSettingsSearch()
  const needle = query.trim()
  const segments = useMemo(() => splitHighlightSegments(text, needle), [text, needle])
  return (
    <>
      {segments.map((segment, i) =>
        segment.matched ? (
          <mark key={i} className="bg-highlight/25 rounded-xs text-inherit">
            {segment.text}
          </mark>
        ) : (
          <Fragment key={i}>{segment.text}</Fragment>
        ),
      )}
    </>
  )
}
