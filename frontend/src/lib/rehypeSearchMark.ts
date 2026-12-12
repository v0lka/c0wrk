// Rehype plugin that marks every search hit inside the parsed hast tree.
//
// The chat search (stores/searchStore.ts) computes match offsets over the RAW
// message text; the rendered markdown needs its own pass: after the remark →
// rehype pipeline has produced elements, this plugin walks every TEXT node,
// splits it at each query occurrence and wraps the hit in
// `<mark data-search-mark="hit|active">`. The active occurrence (browser-find
// semantics: the match the user navigated to) is marked `active` so the UI can
// style it brighter.
//
// Ordering contract: the plugin MUST run BEFORE rehype-sanitize. Sanitize
// strips unknown elements/attributes, so `customSanitizeSchema`
// (lib/markdownPlugins.ts) explicitly allows `mark` + `dataSearchMark`; the
// before-sanitize order is pinned by tests (markdownConfig.test.tsx).
//
// Pure data transform: no React, no stores. The plugin receives its state via
// unified plugin settings — one parse per distinct highlight state, cached by
// the markdown parse cache (markdownCache.ts).

import type { Plugin } from 'unified'
import type { Element, ElementContent, Root } from 'hast'
import { compileQuery, type CompiledQuery } from './searchMatcher'

// --- Public types ---

/** Plugin settings: what to mark and which occurrence is the active one. */
export interface SearchMarkOptions {
  /** The search query. Empty/overlong/invalid (regex mode) disables marking. */
  query: string
  /** Case-sensitive matching (default false — matches runSearch). */
  caseSensitive?: boolean
  /** Treat `query` as a regular expression (default false). */
  regex?: boolean
  /** 0-based index (document order) of the occurrence to mark `active`;
   *  out-of-range/negative means "no active occurrence here". */
  activeOccurrence?: number
}

/** hast property of the marker attribute (serializes to `data-search-mark`). */
export const SEARCH_MARK_PROPERTY = 'dataSearchMark'

/** HTML attribute written on every inserted mark. */
export const SEARCH_MARK_ATTRIBUTE = 'data-search-mark'

/** Attribute value of a regular hit. */
export const SEARCH_MARK_HIT = 'hit'

/** Attribute value of the currently navigated hit. */
export const SEARCH_MARK_ACTIVE = 'active'

/** Hard cap on marks inserted per document — mirrors MAX_MATCHES of the
 *  search matcher so a pathological document cannot blow up the tree. */
export const MAX_SEARCH_MARKS = 5000

// --- Shared segment splitter ---

/** One slice of a marked text run: plain text, a query hit, or the active
 *  (navigated) hit. Consumers render `hit` slices as `<mark>`; the plain
 *  slices stay verbatim. */
export interface SearchMarkSegment {
  text: string
  hit: boolean
  active: boolean
}

/**
 * Split `value` at every query occurrence of the compiled matcher. Pure and
 * allocation-light: the SAME splitter backs the rehype plugin (hast tree) and
 * the plain-text marker (SearchMarkText) so both surfaces can never drift in
 * which occurrence is the active one.
 *
 * `budget` caps how many marks THIS call may add (default MAX_SEARCH_MARKS).
 * Document-walking callers hand in their REMAINING document budget
 * (`MAX_SEARCH_MARKS - marksSoFar`) so a document that spans many text nodes
 * stops growing entirely at the cap — a per-node cap alone would let every
 * node in flight add up to its own budget after the document total already
 * reached the limit (~2× overshoot on the boundary node). Plain-text
 * SearchMarkText callers keep the default: each call renders one node with
 * the full per-node budget. A spent (≤ 0) budget marks nothing: the value
 * returns unsplit, so a caller passing its remaining budget can never push
 * one mark past an exhausted cap.
 *
 * Null matcher (empty/overlong query, invalid regex — the typed failures
 * runSearch reports, degraded to a silent no-op because the search surface
 * already shows the error) returns the value unsplit.
 */
export function splitAtMatches(
  value: string,
  matcher: CompiledQuery | null,
  activeOccurrence: number,
  budget: number = MAX_SEARCH_MARKS,
): SearchMarkSegment[] {
  if (budget <= 0) return [{ text: value, hit: false, active: false }]
  if (!matcher) return [{ text: value, hit: false, active: false }]
  const segments: SearchMarkSegment[] = []
  let last = 0
  let n = 0
  // The scanner skips zero-length matches itself (shared with runSearch) —
  // `x*` must neither hang nor mark every position.
  const scan = matcher.scanner(value)
  for (let m = scan.next(); m !== null; m = scan.next()) {
    const start = m.start
    if (start > last) segments.push({ text: value.slice(last, start), hit: false, active: false })
    n++
    segments.push({ text: value.slice(start, m.end), hit: true, active: n - 1 === activeOccurrence })
    last = m.end
    if (n >= budget) break
  }
  if (segments.length === 0) return [{ text: value, hit: false, active: false }]
  if (last < value.length) segments.push({ text: value.slice(last), hit: false, active: false })
  return segments
}

/**
 * Count the matcher's occurrences in `value` — the same scan
 * {@link splitAtMatches} runs (zero-length matches skipped by the shared
 * scanner, MAX_SEARCH_MARKS cap) without building the segment list.
 * Partitioned plain-text surfaces use it to translate a field's GLOBAL
 * activeOccurrence rank into per-node local ranks: a mixed /-ref user
 * message renders ONE corpus field ('content') as several SearchMarkText
 * nodes, and the splitter numbers occurrences per call — without the
 * cumulative pre-node counts every partitioned node would see the global
 * rank in its own local numbering (several nodes lighting an "active" mark
 * at once, or none). Exported next to the splitter so the offsets are
 * always computed with the exact matcher the marks are drawn with.
 */
export function countMatches(value: string, matcher: CompiledQuery | null): number {
  if (!matcher) return 0
  let n = 0
  const scan = matcher.scanner(value)
  for (let m = scan.next(); m !== null; m = scan.next()) {
    n++
    if (n >= MAX_SEARCH_MARKS) break
  }
  return n
}

// --- Highlight token (cache-key payload) ---
//
// The `searchHighlight` prop of `Markdown` carries a token STRING encoding the
// full highlight state. A string keeps React memo comparators trivially
// value-stable (no per-render object identity), and the markdownCache key
// appends the token verbatim — so only documents whose highlight state
// actually changed get a new cache entry (re-parse).

interface TokenPayload {
  q: string
  c: boolean
  r: boolean
  a: number
}

/** Serialize highlight state into an opaque, deterministic token string. */
export function buildSearchHighlightToken(options: SearchMarkOptions): string {
  const payload: TokenPayload = {
    q: options.query,
    c: options.caseSensitive === true,
    r: options.regex === true,
    a: typeof options.activeOccurrence === 'number' ? options.activeOccurrence : -1,
  }
  return JSON.stringify(payload)
}

/** Parse a token produced by {@link buildSearchHighlightToken}. Returns null
 *  for malformed input (defensive: a corrupt token degrades to "no mark"
 *  options, never a throw inside the parse factory). A non-integer `a`
 *  degrades to -1 ("no active occurrence"): the producers write occurrence
 *  ranks, which are integers by construction. */
export function parseSearchHighlightToken(token: string): SearchMarkOptions | null {
  if (token.length === 0) return null
  let payload: unknown
  try {
    payload = JSON.parse(token)
  } catch {
    return null
  }
  if (typeof payload !== 'object' || payload === null) return null
  const { q, c, r, a } = payload as Record<string, unknown>
  if (typeof q !== 'string') return null
  return {
    query: q,
    caseSensitive: c === true,
    regex: r === true,
    activeOccurrence: typeof a === 'number' && Number.isInteger(a) ? a : -1,
  }
}

// --- Plugin internals ---

/** Compile the matcher for `options`; null disables marking entirely
 *  (empty/overlong query, invalid regex — the same typed-failure states
 *  runSearch reports, degraded to a silent no-op here because the search
 *  surface already shows the error). Exported for the plain-text marker
 *  (SearchMarkText), which shares the exact matching semantics. Both the
 *  length cap and the compile live in the shared engine
 *  (lib/searchMatcher.ts) so the mark surfaces can never drift from
 *  runSearch's semantics. */
export function compileMatcher(options: SearchMarkOptions): CompiledQuery | null {
  const query = options.query
  if (query.length === 0) return null
  const outcome = compileQuery(query, options)
  return outcome.ok ? outcome.compiled : null
}

/** Split one text node at every match. Returns the replacement node list
 *  (text/element interleaved), or null when the node has no matches.
 *  `occurrence` is a mutable counter over the whole document so the
 *  `activeOccurrence` index addresses matches across nodes/elements.
 *  `budget` is the REMAINING document-wide mark budget (see splitAtMatches)
 *  — the walker derives it from the counter so the document cap is exact. */
function splitTextNode(
  value: string,
  matcher: CompiledQuery,
  activeOccurrence: number,
  occurrence: { n: number },
  budget: number,
): Array<ElementContent> | null {
  const segments = splitAtMatches(value, matcher, activeOccurrence, budget)
  if (segments.length === 1 && !segments[0]!.hit) return null
  const nodes: Array<ElementContent> = []
  for (const s of segments) {
    if (!s.hit) {
      nodes.push({ type: 'text', value: s.text })
      continue
    }
    const isActive = occurrence.n === activeOccurrence
    occurrence.n++
    nodes.push({
      type: 'element',
      tagName: 'mark',
      properties: {
        [SEARCH_MARK_PROPERTY]: isActive ? SEARCH_MARK_ACTIVE : SEARCH_MARK_HIT,
      },
      children: [{ type: 'text', value: s.text }],
    })
  }
  return nodes
}

/**
 * The rehype plugin. Depth-walks the hast tree and splits every text node at
 * query occurrences; inserted marks are never re-scanned (the walker advances
 * past the replacement nodes), so exactly one mark exists per occurrence.
 */
export const rehypeSearchMark: Plugin<[SearchMarkOptions?], Root> = (options) => {
  const opts: SearchMarkOptions = options ?? { query: '' }
  const matcher = compileMatcher(opts)
  const activeOccurrence = typeof opts.activeOccurrence === 'number' ? opts.activeOccurrence : -1
  const occurrence = { n: 0 }

  return (tree) => {
    if (!matcher) return
    const walk = (parent: Root | Element): void => {
      const children = parent.children
      for (let i = 0; i < children.length; i++) {
        const child = children[i]
        if (!child) continue
        if (child.type === 'element') {
          walk(child)
          continue
        }
        if (child.type !== 'text') continue
        // Document-wide mark cap: a doc that already hit the budget stops
        // growing entirely, and the node in flight gets only the REMAINING
        // budget (never its own full allowance on top of the total).
        if (occurrence.n >= MAX_SEARCH_MARKS) return
        const replacement = splitTextNode(child.value, matcher, activeOccurrence, occurrence, MAX_SEARCH_MARKS - occurrence.n)
        if (!replacement) continue
        children.splice(i, 1, ...replacement)
        // Skip past the inserted nodes: their text payloads are already fully
        // consumed (re-scanning would re-find the same matches forever).
        i += replacement.length - 1
      }
    }
    walk(tree)
  }
}
