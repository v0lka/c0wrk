// lib/lineResultTools.ts — the shared display-line slice of the
// entry-listing tool bodies, consumed by BOTH sides of the corpus contract
// (the toolCardTitles/diffPreview pattern): the corpus counts exactly the
// lines these bodies render, so a counted match is always displayed text.
//
// SearchBody (glob / ripgrep / semantic_search / web_search) and ListDirBody
// (list_directory) render the result ONE LINE PER NODE — each line carries
// its own search marks through SearchMarkText with the cumulative
// useLineMarkOffsets offset — and DROP blank lines from the display (empty
// separators, the blank line glob walks append before "warning: …" lines).
// The corpus counts exactly those display lines, joined with the chat-search
// SEGMENT separator (chatSearch SEARCH_FIELD_SEPARATOR): runSearch scans a
// partitioned field segment-locally, so a regex (`\n`, `[\s\S]`) cannot
// count a seam-straddling match that no per-line node could ever highlight —
// the same guard the mixed /-ref user message applies to its segments.
//
// Pure data: no React, no stores — the bodies' entries memos and the corpus
// branch both call the same splitter, so the two sides cannot drift.

/** The entry-listing tools whose finished result renders as display lines. */
export const LINE_RESULT_TOOLS: ReadonlySet<string> = new Set([
  'glob',
  'ripgrep',
  'semantic_search',
  'web_search',
  'list_directory',
])

/** The display lines a LINE_RESULT_TOOLS body renders for `result`: the
 *  non-blank lines, in order (blank lines never render — SearchBody and
 *  ListDirBody both filter them out). */
export function lineResultDisplayLines(result: string): string[] {
  return result.split('\n').filter((line) => line.trim())
}
