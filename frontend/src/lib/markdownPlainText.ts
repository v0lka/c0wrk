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
//   - text / inlineCode / code → their value (highlight.js splits code text
//     into spans but preserves the concatenated string),
//   - break → '\n' (renders as <br>, splitting the surrounding text nodes),
//   - html / image / imageReference / definition / footnoteReference →
//     dropped (react-markdown renders no raw HTML; alt/src/URLs are
//     attributes; footnote references render as chrome numerals),
//   - containers → children joined with '\n' between FLOW siblings
//     (paragraph/heading/table-row boundaries are separate DOM text nodes,
//     so a literal query must not bridge them), '' within a paragraph's
//     inline run (adjacent inline text nodes are directly contiguous in the
//     hast tree the mark plugin walks).
//
// Known residual edge (documented, accepted): a match spanning two ADJACENT
// inline nodes (e.g. text split by a `**bold**` boundary) exists in the
// projection but the mark plugin scans per text node — the same class of
// pathological false positive the pre-projection raw scan had everywhere.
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
  children?: MdNode[]
}

/** One processor reused for every projection (plugins configure the parser;
 *  content is per-call). runSync (not parse) applies the transformer
 *  plugins — remark-emoji swaps shortcodes in text values and remark-breaks
 *  turns soft line breaks into break nodes, both exactly what the render's
 *  mdast sees before the rehype pass. */
const processor = unified().use(remarkParse).use(remarkPlugins)

/** Container node types whose children are FLOW content: the rendered
 *  siblings are distinct DOM blocks, so the projection separates them with
 *  '\n' (a literal query bridging two paragraphs must not match, exactly
 *  like it cannot bridge the DOM's text nodes). */
const FLOW_CONTAINERS = new Set([
  'root',
  'blockquote',
  'list',
  'listItem',
  'table',
  'tableRow',
  'footnoteDefinition',
])

function emit(node: MdNode, out: string[]): void {
  switch (node.type) {
    case 'text':
    case 'inlineCode':
    case 'code':
      out.push(node.value ?? '')
      return
    case 'break':
      out.push('\n')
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
      if (!children || children.length === 0) return
      const joiner = FLOW_CONTAINERS.has(node.type) ? '\n' : ''
      for (let i = 0; i < children.length; i++) {
        if (i > 0 && joiner !== '') out.push(joiner)
        emit(children[i]!, out)
      }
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
