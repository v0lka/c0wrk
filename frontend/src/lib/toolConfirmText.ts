// toolConfirmText — the ONE formatter for a tool-confirmation card's pretty
// args JSON, shared by the renderer (ToolConfirmation) and the search corpus
// (lib/chatSearch) so a counted match is always computed on the exact text
// the card displays (corpus↔renderer identity, the toolCardTitles contract
// applied to the confirm panel).
//
// The renderer splits the formatted text into lines (one ArgLine per line)
// and the corpus emits one field per line (`args.N`) — a corpus field maps
// 1:1 onto one SearchMarkText instance, which keeps the active-match ranks
// aligned (a field spanning multiple markable text nodes would misnumber
// them).

/**
 * Pretty-prints the confirm card's args JSON for display. Falls back to the
 * raw string when it is not valid JSON (the raw form is what the card shows
 * then, so it is what the corpus must scan). Empty/absent input formats to ''
 * — callers drop empty text on both sides.
 */
export function formatToolConfirmArgs(args: string | undefined): string {
  if (!args) return ''
  try {
    return JSON.stringify(JSON.parse(args), null, 2)
  } catch {
    return args
  }
}
