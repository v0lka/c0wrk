// useLineMarkOffsets — the cumulative pre-line match counts for a
// line-partitioned corpus field rendered as one SearchMarkText node per line
// (the tool-card diff/listing bodies). The splitter numbers occurrences per
// call, so each line's node needs the count of the preceding lines' matches
// to translate the field's global activeOccurrence rank into its local rank
// — the same translation UserMessageContent's segmentOffsets performs for a
// /-ref-partitioned user message. The counts run through countMatches with
// the matcher compiled from the SAME token the marks are drawn with.
//
// Hooks only: no component exports, so the file is Fast-Refresh-safe.

import { useMemo } from 'react'
import { compileMatcher, countMatches, parseSearchHighlightToken } from '@/lib/rehypeSearchMark'

export function useLineMarkOffsets(token: string | null | undefined, lines: readonly string[]): readonly number[] {
  return useMemo(() => {
    if (token == null || token.length === 0) return lines.map(() => 0)
    const options = parseSearchHighlightToken(token)
    const matcher = options ? compileMatcher(options) : null
    const offsets: number[] = []
    let acc = 0
    for (const line of lines) {
      offsets.push(acc)
      acc += countMatches(line, matcher)
    }
    return offsets
  }, [token, lines])
}
