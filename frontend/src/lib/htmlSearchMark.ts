// HTML search marks — applies the chat-search inline marks to a PRE-RENDERED
// HTML string. The one consumer is the ansi_up-converted `bash_exec` /
// `posh_exec` stdout body (components/chat/toolCards/bodies/BashBody.tsx): the
// only tool surface that arrives as markup instead of plain text or markdown.
//
// The markdown surfaces mark through the rehype plugin (lib/rehypeSearchMark)
// and plain-text surfaces through SearchMarkText; all three share the SAME
// splitter (splitAtMatches) and the SAME mark attributes
// (`mark[data-search-mark="hit|active"]`), so a hit looks identical everywhere
// and the navigation's `[data-search-mark="active"]` scan finds the landing
// target wherever it lives.
//
// Mechanism: parse the HTML into a DETACHED document, walk its TEXT nodes in
// document order, split each at query occurrences, wrap the hits in
// `<mark data-search-mark>` elements and re-serialize. The active occurrence
// is numbered across the WHOLE document (the same document-order occurrence
// counter the rehype walker uses), so the field's `activeOccurrence` rank
// addresses the same occurrence on every surface.
//
// Accepted bound (same as the markdown surfaces, see
// specs/domains/frontend/chat-search.md "Regex-highlight limitations"):
// marking is text-node-local — a match spanning an element boundary (across
// two ANSI-colored spans) stays counted and navigable but carries no single
// inline mark. ANSI escape sequences are STRIPPED by the converter, so
// occurrence ranks are computed on the stripped (displayed) text — the same
// "marks are truthful for what is on screen" bound SearchMarkText documents.
//
// Corpus-parity bound (BashBody's SHORT branch): the corpus counts the
// result text through stripAnsiText, while this walker numbers occurrences
// on the ansi_up CONVERSION. The converter's documented leftovers (colon-
// notation SGR remnants like `[38:2::…m`, orphan digits from two-byte ESC
// sequences, OSC payload fragments) are invisible to the stripper, so a
// query matching one of those artifact bytes can shift the occurrence ranks
// between the two projections — the ACTIVE mark may address one occurrence
// off inside the block. Accepted as cosmetic: navigation still lands
// card-level (the text-node-local bound above), and feeding this walker the
// stripper's projection instead would drop the ANSI colors the short branch
// exists to show.
//
// Safety contract (mirrors BashBody's dangerouslySetInnerHTML posture): the
// input is ONLY ansi_up allowlist output (`<span style="...">` plus text —
// the converter HTML-escapes everything else), so the round-trip introduces
// no foreign content: the only inserted nodes are the self-generated marks,
// and the final innerHTML serialization re-escapes text exactly as the
// browser would render it. No store access, no React — a pure string→string
// transform.

import {
  compileMatcher,
  parseSearchHighlightToken,
  splitAtMatches,
  SEARCH_MARK_ACTIVE,
  SEARCH_MARK_ATTRIBUTE,
  SEARCH_MARK_HIT,
  MAX_SEARCH_MARKS,
} from './rehypeSearchMark'

const ELEMENT_NODE = 1
const TEXT_NODE = 3

/**
 * Apply the chat-search inline marks to an HTML string.
 *
 * `token` is the opaque per-field highlight token (buildSearchHighlightToken)
 * — null/empty/malformed, an unmatchable query (empty/overlong, invalid
 * regex) or an HTML string with zero occurrences returns the input UNCHANGED
 * (same string value) so memoized call sites see a stable value and matchless
 * bodies render exactly as without search.
 */
export function applySearchMarksToHtml(html: string, token: string | null | undefined): string {
  if (html.length === 0) return html
  if (token == null || token.length === 0) return html
  const options = parseSearchHighlightToken(token)
  if (!options) return html
  const re = compileMatcher(options)
  if (!re) return html
  const activeOccurrence = typeof options.activeOccurrence === 'number' ? options.activeOccurrence : -1

  const doc = new DOMParser().parseFromString(html, 'text/html')
  const occurrence = { n: 0 }

  const walk = (parent: ParentNode): void => {
    // Snapshot: replaced text nodes drop out of the tree, so the inserted
    // marks are never re-scanned (their text payloads are fully consumed) —
    // exactly one mark per occurrence.
    const children = Array.from(parent.childNodes)
    for (const child of children) {
      if (child.nodeType === ELEMENT_NODE) {
        const el = child as Element
        // Defensive: never descend into an existing mark (idempotence against
        // double application; ansi_up itself never emits one).
        if (el.tagName.toLowerCase() === 'mark') continue
        walk(el)
        continue
      }
      if (child.nodeType !== TEXT_NODE) continue
      // Document-wide mark cap — the node in flight gets only the REMAINING
      // budget (never its own full allowance on top of the total), the same
      // exact-cap accounting the rehype walker applies.
      if (occurrence.n >= MAX_SEARCH_MARKS) return
      const segments = splitAtMatches(child.textContent ?? '', re, activeOccurrence, MAX_SEARCH_MARKS - occurrence.n)
      if (segments.length === 1 && !segments[0]!.hit) continue
      const frag = doc.createDocumentFragment()
      for (const s of segments) {
        if (!s.hit) {
          frag.appendChild(doc.createTextNode(s.text))
          continue
        }
        // The splitter's per-call active flag only sees its own run — the
        // document-order counter (like the rehype walker's) is what makes the
        // field's activeOccurrence rank address the right occurrence across
        // ANSI spans.
        const isActive = occurrence.n === activeOccurrence
        occurrence.n++
        const mark = doc.createElement('mark')
        mark.setAttribute(SEARCH_MARK_ATTRIBUTE, isActive ? SEARCH_MARK_ACTIVE : SEARCH_MARK_HIT)
        mark.textContent = s.text
        frag.appendChild(mark)
      }
      child.replaceWith(frag)
    }
  }
  walk(doc.body)

  if (occurrence.n === 0) return html
  // Re-serialize through a container of the SAME document: the serializer
  // escapes text nodes and preserves the ansi_up spans verbatim.
  const container = doc.createElement('div')
  while (doc.body.firstChild) container.appendChild(doc.body.firstChild)
  return container.innerHTML
}
