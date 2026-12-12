import { describe, it, expect } from 'vitest'
import { unified } from 'unified'
import rehypeParse from 'rehype-parse'
import type { Element, Root } from 'hast'
import {
  rehypeSearchMark,
  buildSearchHighlightToken,
  parseSearchHighlightToken,
  compileMatcher,
  splitAtMatches,
  SEARCH_MARK_PROPERTY,
  SEARCH_MARK_HIT,
  SEARCH_MARK_ACTIVE,
  MAX_SEARCH_MARKS,
  type SearchMarkOptions,
} from './rehypeSearchMark'

// The plugin runs on the hast tree; tests parse HTML fragments with the
// production parser (rehype-parse) and assert on the resulting STRUCTURE
// (node kinds, values, the data attribute) — no serializer dependency.

function pipeline(options?: SearchMarkOptions) {
  return unified().use(rehypeParse, { fragment: true }).use(rehypeSearchMark, options)
}

function mark(html: string, options: SearchMarkOptions): Root {
  const proc = pipeline(options)
  return proc.runSync(proc.parse(html)) as Root
}

/** Flatten the tree into an ordered text/mark stream for sequence asserts. */
type FlatNode =
  | { t: 'text'; v: string }
  | { t: 'mark'; attr: string | undefined; v: string }

function flat(node: Root | Element): FlatNode[] {
  const out: FlatNode[] = []
  for (const child of node.children) {
    if (child.type === 'text') {
      out.push({ t: 'text', v: child.value })
    } else if (child.type === 'element') {
      if (child.tagName === 'mark') {
        out.push({
          t: 'mark',
          attr: child.properties[SEARCH_MARK_PROPERTY] as string | undefined,
          v: textOf(child),
        })
        continue
      }
      out.push(...flat(child))
    }
  }
  return out
}

function textOf(el: Element): string {
  return el.children.map((c) => (c.type === 'text' ? c.value : '')).join('')
}

/** Every mark element in the tree, in document order. */
function allMarks(root: Root): Element[] {
  const out: Element[] = []
  const visit = (node: Root | Element): void => {
    for (const child of node.children) {
      if (child.type === 'element') {
        if (child.tagName === 'mark') out.push(child)
        visit(child)
      }
    }
  }
  visit(root)
  return out
}

describe('rehypeSearchMark splitting', () => {
  it('splits one text node at every occurrence, preserving order and casing', () => {
    const root = mark('<p>hello world hello again</p>', { query: 'hello' })
    const p = root.children[0] as Element
    const stream = flat(p)
    expect(stream).toEqual([
      { t: 'mark', attr: SEARCH_MARK_HIT, v: 'hello' },
      { t: 'text', v: ' world ' },
      { t: 'mark', attr: SEARCH_MARK_HIT, v: 'hello' },
      { t: 'text', v: ' again' },
    ])
  })

  it('marks occurrences across sibling text nodes and nested elements in document order', () => {
    const root = mark('<p>cat &amp; <strong>cat</strong> cats</p>', { query: 'cat' })
    const marks = allMarks(root)
    // The entity decodes to "&" — 'cat' occurs in the first text, inside the
    // strong, and as a prefix of 'cats'.
    expect(marks.map(textOf)).toEqual(['cat', 'cat', 'cat'])
    expect(marks.every((m) => m.properties.dataSearchMark === SEARCH_MARK_HIT)).toBe(true)
  })

  it('marks inside code spans too (highlight runs before, sanitize after)', () => {
    const root = mark('<p>run <code>make test</code> now</p>', { query: 'make' })
    const marks = allMarks(root)
    expect(marks).toHaveLength(1)
    expect(marks[0]!.properties.dataSearchMark).toBe(SEARCH_MARK_HIT)
    expect(textOf(marks[0]!)).toBe('make')
  })

  it('is case-insensitive by default and keeps the original text casing', () => {
    const root = mark('<p>Hello HELLO hello</p>', { query: 'hello' })
    expect(allMarks(root).map(textOf)).toEqual(['Hello', 'HELLO', 'hello'])
  })

  it('respects caseSensitive: true', () => {
    const root = mark('<p>Hello HELLO hello</p>', { query: 'hello', caseSensitive: true })
    const marks = allMarks(root)
    expect(marks).toHaveLength(1)
    expect(textOf(marks[0]!)).toBe('hello')
  })

  it('supports regex mode and does NOT interpret metachars in literal mode', () => {
    const re = mark('<p>abc123 and abc456</p>', { query: String.raw`\d+`, regex: true })
    expect(allMarks(re).map(textOf)).toEqual(['123', '456'])
    const literal = mark('<p>abc123 and abc456</p>', { query: String.raw`\d+` })
    expect(allMarks(literal)).toHaveLength(0)
  })

  it('never re-scans inserted marks (exactly one mark per occurrence)', () => {
    const root = mark('<p>aaaa aa</p>', { query: 'aa' })
    // Non-overlapping scan: 'aaaa' → 2 hits, 'aa' → 1 hit.
    expect(allMarks(root).map(textOf)).toEqual(['aa', 'aa', 'aa'])
  })

  it('skips zero-length regex matches without hanging', () => {
    const root = mark('<p>abab</p>', { query: 'x*', regex: true })
    expect(allMarks(root)).toHaveLength(0)
    expect(flat(root.children[0] as Element)).toEqual([{ t: 'text', v: 'abab' }])
  })
})

describe('rehypeSearchMark active occurrence', () => {
  const html = '<p>go go go</p>'

  it('marks exactly the addressed occurrence as active (document order)', () => {
    const root = mark(html, { query: 'go', activeOccurrence: 1 })
    expect(allMarks(root).map((m) => m.properties.dataSearchMark)).toEqual([
      SEARCH_MARK_HIT,
      SEARCH_MARK_ACTIVE,
      SEARCH_MARK_HIT,
    ])
  })

  it('marks the first occurrence active at index 0', () => {
    const root = mark(html, { query: 'go', activeOccurrence: 0 })
    expect(allMarks(root).map((m) => m.properties.dataSearchMark)).toEqual([
      SEARCH_MARK_ACTIVE,
      SEARCH_MARK_HIT,
      SEARCH_MARK_HIT,
    ])
  })

  it('treats out-of-range and negative indexes as "no active occurrence"', () => {
    for (const activeOccurrence of [-1, 42]) {
      const root = mark(html, { query: 'go', activeOccurrence })
      expect(allMarks(root).every((m) => m.properties.dataSearchMark === SEARCH_MARK_HIT)).toBe(true)
    }
    const omitted = mark(html, { query: 'go' })
    expect(allMarks(omitted).every((m) => m.properties.dataSearchMark === SEARCH_MARK_HIT)).toBe(true)
  })
})

describe('rehypeSearchMark guards', () => {
  const html = '<p>findme here</p>'

  it('is a no-op for an empty query', () => {
    const root = mark(html, { query: '' })
    expect(allMarks(root)).toHaveLength(0)
  })

  it('is a no-op for an overlong query', () => {
    const root = mark(html, { query: 'findme' + 'x'.repeat(200) })
    expect(allMarks(root)).toHaveLength(0)
  })

  it('is a no-op for an invalid regex', () => {
    const root = mark(html, { query: '([bad', regex: true })
    expect(allMarks(root)).toHaveLength(0)
    expect(flat(root.children[0] as Element)).toEqual([
      { t: 'text', v: 'findme here' },
    ])
  })

  it('stops inserting at the per-document cap', () => {
    const occurrences = MAX_SEARCH_MARKS + 10
    const body = 'ab '.repeat(occurrences)
    const root = mark(`<p>${body}</p>`, { query: 'ab' })
    expect(allMarks(root)).toHaveLength(MAX_SEARCH_MARKS)
  })

  it('the per-document cap is exact across many text nodes (no per-node overshoot)', () => {
    // MAX_SEARCH_MARKS % per !== 0, so the cap lands MID-node: the boundary
    // node receives only the REMAINING document budget, and the total stops
    // at exactly the cap — a per-node cap alone would let it add its own
    // full allowance on top (an overshoot past the document total).
    const per = 7
    const paras = Math.ceil((MAX_SEARCH_MARKS + 25) / per)
    const body = Array.from({ length: paras }, () => `<p>${'ab '.repeat(per)}</p>`).join('')
    const root = mark(body, { query: 'ab' })
    expect(allMarks(root)).toHaveLength(MAX_SEARCH_MARKS)
  })

  it('a spent budget (≤ 0) adds no mark — the value returns unsplit', () => {
    const matcher = compileMatcher({ query: 'ab' })
    const unsplit = [{ text: 'ab ab', hit: false, active: false }]
    expect(splitAtMatches('ab ab', matcher, 0, 0)).toEqual(unsplit)
    expect(splitAtMatches('ab ab', matcher, 0, -1)).toEqual(unsplit)
  })

  it('does nothing without options (plugin defaults to a disabled state)', () => {
    const proc = pipeline()
    const root = proc.runSync(proc.parse(html)) as Root
    expect(allMarks(root)).toHaveLength(0)
  })
})

describe('search highlight token', () => {
  it('round-trips through build/parse', () => {
    const options: SearchMarkOptions = {
      query: 'foo( bar',
      caseSensitive: true,
      regex: true,
      activeOccurrence: 3,
    }
    expect(parseSearchHighlightToken(buildSearchHighlightToken(options))).toEqual(options)
  })

  it('fills defaults for omitted flags', () => {
    const parsed = parseSearchHighlightToken(buildSearchHighlightToken({ query: 'q' }))
    expect(parsed).toEqual({ query: 'q', caseSensitive: false, regex: false, activeOccurrence: -1 })
  })

  it('is deterministic per state and distinct across states', () => {
    const a = buildSearchHighlightToken({ query: 'x' })
    expect(buildSearchHighlightToken({ query: 'x' })).toBe(a)
    expect(buildSearchHighlightToken({ query: 'x', activeOccurrence: 1 })).not.toBe(a)
    expect(buildSearchHighlightToken({ query: 'x', caseSensitive: true })).not.toBe(a)
    expect(buildSearchHighlightToken({ query: 'y' })).not.toBe(a)
  })

  it('degrades a non-integer activeOccurrence to -1 ("no active occurrence")', () => {
    const parsed = parseSearchHighlightToken('{"q":"q","a":1.5}')
    expect(parsed).toEqual({ query: 'q', caseSensitive: false, regex: false, activeOccurrence: -1 })
  })

  it('rejects malformed tokens', () => {
    expect(parseSearchHighlightToken('')).toBeNull()
    expect(parseSearchHighlightToken('not json')).toBeNull()
    expect(parseSearchHighlightToken('{"c":true}')).toBeNull()
    expect(parseSearchHighlightToken('{"q":42}')).toBeNull()
    expect(parseSearchHighlightToken('null')).toBeNull()
  })
})
