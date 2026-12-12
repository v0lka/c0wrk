// Unit tests for the plain-text markdown projection
// (lib/markdownPlainText.ts): the projection is EXACTLY the concatenation of
// the DOM text nodes the mark plugin walks (hast parity) — no synthetic
// separators, and nodes that render no text (break, mermaid handoff, raw
// HTML) contribute nothing. Pinned regressions: a regex '\n' query counts
// nothing a mark surface couldn't highlight (synthetic separators once made
// it match block boundaries), real code newlines keep matching, and mermaid
// source never enters the corpus.
import { describe, it, expect } from 'vitest'
import { projectMarkdownText } from './markdownPlainText'
import { compileQuery } from './searchMatcher'

/** Match count of `query` over the projection of `markdown` (regex mode
 *  when `regex` is set — the '\n' pins need it: in literal mode the query
 *  would be a backslash+n pair, not a newline). */
function matchesIn(markdown: string, query: string, regex = false): number {
  const outcome = compileQuery(query, { regex })
  if (!outcome.ok) throw new Error(`query failed to compile: ${outcome.error.message}`)
  const scanner = outcome.compiled.scanner(projectMarkdownText(markdown))
  let n = 0
  while (scanner.next() !== null) n++
  return n
}

describe('projectMarkdownText hast parity', () => {
  it('a soft line break contributes no character (break renders <br>)', () => {
    const BROKEN = 'line one\nline two'
    expect(projectMarkdownText(BROKEN)).toBe('line oneline two')
    // The pinned regression: a regex '\n' query counts nothing on break
    // boundaries — the mark plugin can never highlight there.
    expect(matchesIn(BROKEN, '\\n', true)).toBe(0)
    expect(matchesIn(BROKEN, 'line one')).toBe(1)
    expect(matchesIn(BROKEN, 'line two')).toBe(1)
  })

  it('adjacent blocks concatenate exactly like the DOM textContent', () => {
    const NESTED_LIST = '- item text\n  - nested one'
    expect(projectMarkdownText(NESTED_LIST)).toBe('item textnested one')
    expect(matchesIn(NESTED_LIST, '\\n', true)).toBe(0)
    expect(matchesIn(NESTED_LIST, 'item text')).toBe(1)
    expect(matchesIn(NESTED_LIST, 'nested one')).toBe(1)
    // Accepted residual edge (module docstring): a literal spanning two
    // blocks bridges in the projection exactly like it would in the DOM's
    // own textContent — the same false-positive class as adjacent inline
    // nodes, which the per-text-node mark scan cannot light.
    expect(matchesIn(NESTED_LIST, 'textnested')).toBe(1)
  })

  it('paragraph and table boundaries contribute no character either', () => {
    const TABLE = '| alpha | beta |\n| ----- | ---- |\n| one two | three |'
    expect(projectMarkdownText(TABLE)).toBe('alphabetaone twothree')
    expect(projectMarkdownText('first block\n\nsecond block')).toBe('first blocksecond block')
    expect(matchesIn(TABLE, '\\n', true)).toBe(0)
    expect(matchesIn(TABLE, 'alpha')).toBe(1)
    expect(matchesIn(TABLE, 'one two')).toBe(1)
  })

  it('REAL newlines inside a code block keep matching (they are DOM text)', () => {
    const CODE = '```text\nalpha\nbeta\n```'
    expect(projectMarkdownText(CODE)).toBe('alpha\nbeta')
    // Positive control for the break/block pins: code value newlines are
    // real text-node content, so a regex '\n' query counts them — and the
    // mark plugin can highlight there.
    expect(matchesIn(CODE, '\\n', true)).toBe(1)
    expect(matchesIn(CODE, 'alpha')).toBe(1)
  })

  it('a mermaid fence never enters the corpus (MermaidBlock collapses marks)', () => {
    const MERMAID = '```mermaid\ngraph TD\nA-->B\n```'
    expect(projectMarkdownText(MERMAID)).toBe('')
    expect(matchesIn(MERMAID, 'graph')).toBe(0)
    // The same body under any other language stays corpus (exclusion is
    // mermaid-specific, not a fence-wide change).
    expect(projectMarkdownText('```text\ngraph TD\nA-->B\n```')).toBe('graph TD\nA-->B')
    // Language case is normalized.
    expect(projectMarkdownText('```Mermaid\nA-->B\n```')).toBe('')
  })
})
