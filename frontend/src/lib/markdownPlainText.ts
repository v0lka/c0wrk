// Plain-text projection of a markdown document — the text the rendered DOM
// will actually expose.
//
// The chat-search corpus must count matches the mark surfaces can light up
// (renderer-parity rule, specs/domains/frontend/chat-search.md). Message
// content renders through the Markdown component (react-markdown + the
// shared remark/rehype pipeline), so its corpus field is scanned over THIS
// projection instead of the raw source: matches on markdown SYNTAX that
// never becomes a DOM text node — link URLs, image alt/src, emoji
// shortcodes (the render swaps them for the emoji character), raw HTML,
// fence info strings — were counted by the raw scan yet could never be
// highlighted, promising "N of M" the navigation could not deliver.
//
// Parity contract: the projection parses through the SAME remark extensions
// the renderer uses (`remarkPlugins` from lib/markdownPlugins.ts — the
// identity-pinned single source), then walks the resulting tree collecting
// exactly the nodes that render as DOM text:
//
//   - text / inlineCode → their value; code → its value (highlight.js splits
//     code text into spans but preserves the concatenated string) EXCEPT
//     mermaid fences (the value re-renders through MermaidBlock, whose
//     handoff collapses marks — counting it would promise unmarkable
//     matches),
//   - break → dropped (renders <br>, no DOM text node — a regex '\n' query
//     must not count what no mark surface can highlight),
//   - html / image / imageReference / definition / footnoteReference →
//     dropped (react-markdown renders no raw HTML; alt/src/URLs are
//     attributes; footnote references render as chrome numerals),
//   - containers → children concatenated with NO separator: the projection
//     is EXACTLY the string the DOM's textContent exposes for the same
//     document (adjacent blocks are distinct text nodes with nothing
//     between them).
//
// Known residual edge (documented, accepted): a match spanning two ADJACENT
// nodes (text split by a `**bold**` boundary, or two adjacent blocks) exists
// in the projection but the mark plugin scans per text node — the same class
// of pathological false positive the pre-projection raw scan had everywhere,
// and exactly what the DOM's own textContent would report.
//
// Pure lib module: no React, no stores. Results are memoized in a bounded
// LRU keyed by the raw content (the projection is deterministic in it).
// A parse failure degrades to the raw text (the pre-projection behavior)
// rather than failing a search.

import { unified } from 'unified'
import remarkParse from 'remark-parse'
import { remarkPlugins } from './markdownPlugins'

/** Structural view of the mdast tree — keeps this module free of a direct
 *  `mdast` type dependency; the parser's real output is a strict superset
 *  of this shape. */
interface MdNode {
  type: string
  value?: string
  /** Fenced-code info string's language (`code` nodes only). */
  lang?: string | null
  children?: MdNode[]
}

/** One processor reused for every projection (plugins configure the parser;
 *  content is per-call). runSync (not parse) applies the transformer
 *  plugins — remark-emoji swaps shortcodes in text values and remark-breaks
 *  turns soft line breaks into break nodes, both exactly what the render's
 *  mdast sees before the rehype pass. */
const processor = unified().use(remarkParse).use(remarkPlugins)

function emit(node: MdNode, out: string[]): void {
  switch (node.type) {
    case 'text':
    case 'inlineCode':
      out.push(node.value ?? '')
      return
    case 'code':
      // Mermaid is excluded: its value re-renders through MermaidBlock,
      // whose handoff collapses marks — counting it would promise matches
      // nothing can highlight (see the module docstring).
      if ((node.lang ?? '').toLowerCase() === 'mermaid') return
      out.push(node.value ?? '')
      return
    case 'break':
      // <br> renders no text node: no projection character (a synthetic
      // '\n' would let a regex '\n' query count unmarkable matches).
      return
    // Raw HTML never reaches the DOM as text (react-markdown renders no raw
    // HTML); images put alt/src into attributes; definitions are invisible;
    // footnote references render as numerals.
    case 'html':
    case 'image':
    case 'imageReference':
    case 'definition':
    case 'footnoteReference':
      return
    default: {
      const children = node.children
      if (!children) return
      for (const child of children) emit(child, out)
    }
  }
}

// --- Bounded LRU (same shape as lib/markdownCache.ts) ---

const MAX_ENTRIES = 200
const cache = new Map<string, string>()

/**
 * The plain text `content` renders as — what the mark plugin will find in
 * the DOM text nodes, in document order.
 */
export function projectMarkdownText(content: string): string {
  const cached = cache.get(content)
  if (cached !== undefined) {
    // Map preserves insertion order, so the first key is the LRU victim.
    cache.delete(content)
    cache.set(content, cached)
    return cached
  }
  let text: string
  try {
    const out: string[] = []
    emit(processor.runSync(processor.parse(content)) as unknown as MdNode, out)
    text = out.join('')
  } catch {
    // The projection never fails a search: an unparseable document degrades
    // to its raw text (the pre-projection corpus behavior).
    text = content
  }
  cache.set(content, text)
  if (cache.size > MAX_ENTRIES) {
    const oldest = cache.keys().next().value
    if (oldest !== undefined) cache.delete(oldest)
  }
  return text
}

/** Projection cache size (test observability). */
export function markdownProjectionCacheSize(): number {
  return cache.size
}
