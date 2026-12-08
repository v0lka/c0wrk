// The write/edit tool cards' diff preview — the single source of truth
// shared by the tool-card body (FileChangeBody) and the chat-search corpus
// (lib/chatSearch.ts), mirroring lib/compactToolCards.ts's role for the
// no-body cards.
//
// A write_file/edit_file result is a unified diff; the card renders a
// FILTERED PREVIEW of it — only the +/-/@@ lines, capped at
// DIFF_PREVIEW_MAX_LINES — and never the raw payload (context lines and
// everything past the cap stay invisible; the args JSON renders only as the
// header-title path). The corpus counts exactly this displayed subset: a
// match in a text the card never displays must not exist by construction
// (specs/domains/frontend/chat-search.md, "Honest fields"). The status-aware
// branch that applies the subset lives in the corpus extractor; this module
// owns the set of tools and the slice itself so the two can never drift.
//
// Kept as a pure lib module (no component imports) so both the corpus and
// the registry's sync test can consume it without a layering violation; the
// registry test pins DIFF_PREVIEW_TOOLS to the configs rendering
// FileChangeBody.
//
// Bound (like SearchBody's link-chip strip): the preview rows are a mark-less
// surface — the card draws no inline marks, matches navigate card-level
// (scroll to the card + hit/active row telemetry). Every counted match is
// still text the card displays.

/** Tool names whose cards render the filtered diff preview body. */
export const DIFF_PREVIEW_TOOLS: ReadonlySet<string> = new Set([
  'write_file',
  'edit_file',
])

/** Hard cap on previewed diff lines (the card's "...N more lines" note). */
export const DIFF_PREVIEW_MAX_LINES = 30

/** The card's hasDiff gate: only results carrying hunk headers render the
 *  preview; anything else collapses to the "File updated" chrome row. */
export function hasDiffMarkers(result: string): boolean {
  return result.includes('@@')
}

/** The EXACT lines the card renders: +/-/@@ lines only (context lines stay
 *  out), capped at DIFF_PREVIEW_MAX_LINES. */
export function diffPreviewLines(result: string): string[] {
  return result
    .split('\n')
    .filter((l) => l.startsWith('+') || l.startsWith('-') || l.startsWith('@@'))
    .slice(0, DIFF_PREVIEW_MAX_LINES)
}
