// Unit tests for the plain-text markdown projection
// (lib/markdownPlainText.ts): the chat-search corpus must count only matches
// the mark surfaces can light up (renderer-parity rule), so every FLOW
// container separates its children with '\n' — a literal query must never
// bridge two DOM blocks. The nested-list case is the pinned regression: a
// listItem and its nested list used to concatenate into one corpus string,
// producing bridge-matches no surface could highlight.
import { describe, it, expect } from 'vitest'
import { projectMarkdownText } from './markdownPlainText'
import { compileQuery } from './searchMatcher'

/** Literal-mode match count of `query` over the projection of `markdown`. */
function matchesIn(markdown: string, query: string): number {
  const outcome = compileQuery(query)
  if (!outcome.ok) throw new Error(`query failed to compile: ${outcome.error.message}`)
  const scanner = outcome.compiled.scanner(projectMarkdownText(markdown))
  let n = 0
  while (scanner.next() !== null) n++
  return n
}

describe('projectMarkdownText FLOW separation', () => {
  const NESTED_LIST = '- item text\n  - nested one'

  it('separates a list item from its nested list with a newline', () => {
    // listItem is a FLOW container: its paragraph and its nested list render
    // as distinct DOM blocks, so the projection must join them with '\n' —
    // not concatenate them into "item textnested one".
    expect(projectMarkdownText(NESTED_LIST)).toBe('item text\nnested one')
  })

  it('a query spanning the item text and the nested item no longer matches', () => {
    // The pre-separator concatenation let a literal query bridge the item
    // text and the nested item ("textnested") — a corpus match no mark
    // surface could ever highlight. The '\n' kills it, while each side
    // stays findable on its own.
    expect(matchesIn(NESTED_LIST, 'textnested')).toBe(0)
    expect(matchesIn(NESTED_LIST, 'item text')).toBe(1)
    expect(matchesIn(NESTED_LIST, 'nested one')).toBe(1)
  })

  it('a query spanning two block-level paragraphs no longer matches either', () => {
    // Same FLOW contract at the root container: paragraphs are separate DOM
    // blocks, so a literal query must not bridge them across the '\n'.
    expect(matchesIn('first block\n\nsecond block', 'blocksecond')).toBe(0)
    expect(matchesIn('first block\n\nsecond block', 'first block')).toBe(1)
  })

  it('separates table cells of one row with a newline (tableRow is a FLOW container)', () => {
    // A GFM table renders <td>alpha</td><td>beta</td> — distinct DOM text
    // nodes with nothing between them, so the projection must join the cells
    // of a row with '\n' and keep the inline run INSIDE one cell contiguous
    // (a tableCell is paragraph-like, not a FLOW container).
    const TABLE = '| alpha | beta |\n| ----- | ---- |\n| one two | three |'
    expect(projectMarkdownText(TABLE)).toBe('alpha\nbeta\none two\nthree')
  })

  it('a query spanning two adjacent cells no longer matches; each cell stays findable', () => {
    const TABLE = '| alpha | beta |\n| ----- | ---- |\n| one two | three |'
    expect(matchesIn(TABLE, 'alphabeta')).toBe(0)
    expect(matchesIn(TABLE, 'betaone')).toBe(0)
    expect(matchesIn(TABLE, 'alpha')).toBe(1)
    expect(matchesIn(TABLE, 'one two')).toBe(1)
    expect(matchesIn(TABLE, 'three')).toBe(1)
  })
})
