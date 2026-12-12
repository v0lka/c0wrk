// @vitest-environment jsdom
import { describe, it, expect } from 'vitest'
import { AnsiUp } from 'ansi_up'

import { applySearchMarksToHtml } from './htmlSearchMark'
import { buildSearchHighlightToken, MAX_SEARCH_MARKS } from './rehypeSearchMark'

const token = (query: string, extra: { c?: boolean; r?: boolean; a?: number } = {}) =>
  buildSearchHighlightToken({ query, caseSensitive: extra.c === true, regex: extra.r === true, activeOccurrence: extra.a ?? -1 })

describe('applySearchMarksToHtml — degenerate inputs', () => {
  it('returns html unchanged for a null/empty token', () => {
    expect(applySearchMarksToHtml('<span style="color:#a00">npm</span>', null)).toBe('<span style="color:#a00">npm</span>')
    expect(applySearchMarksToHtml('npm install', '')).toBe('npm install')
  })

  it('returns html unchanged for a malformed token', () => {
    expect(applySearchMarksToHtml('npm install', 'not-json')).toBe('npm install')
    expect(applySearchMarksToHtml('npm install', '{"q":42}')).toBe('npm install')
  })

  it('returns html unchanged when the query matches nothing', () => {
    expect(applySearchMarksToHtml('plain stdout', token('npm'))).toBe('plain stdout')
  })

  it('returns html unchanged for an overlong or invalid-regex query', () => {
    expect(applySearchMarksToHtml('npm install', token('x'.repeat(201)))).toBe('npm install')
    expect(applySearchMarksToHtml('npm install', token('(unbalanced', { r: true }))).toBe('npm install')
  })

  it('returns html unchanged for a zero-length regex query (no mark-everything)', () => {
    expect(applySearchMarksToHtml('npm install', token('x*', { r: true }))).toBe('npm install')
  })

  it('returns html unchanged for empty input', () => {
    expect(applySearchMarksToHtml('', token('npm'))).toBe('')
  })
})

describe('applySearchMarksToHtml — marking', () => {
  it('wraps a plain-text match in a hit mark', () => {
    expect(applySearchMarksToHtml('npm install done', token('npm')))
      .toBe('<mark data-search-mark="hit">npm</mark> install done')
  })

  it('wraps every occurrence and brightens only the document-order active one', () => {
    const out = applySearchMarksToHtml('<b>npm a</b> npm b', token('npm', { a: 1 }))
    expect(out).toBe('<b><mark data-search-mark="hit">npm</mark> a</b> <mark data-search-mark="active">npm</mark> b')
  })

  it('marks every occurrence as hit when the active match lives elsewhere (a=-1)', () => {
    const out = applySearchMarksToHtml('npm npm', token('npm'))
    expect(out).toBe('<mark data-search-mark="hit">npm</mark> <mark data-search-mark="hit">npm</mark>')
  })

  it('keeps the ansi_up span and nests the mark inside it', () => {
    const ansi = new AnsiUp()
    ansi.use_classes = false
    const html = ansi.ansi_to_html('\x1b[31mnpm\x1b[0m run build')
    const out = applySearchMarksToHtml(html, token('npm'))
    expect(out).toContain('<span style=')
    expect(out).toContain('<mark data-search-mark="hit">npm</mark>')
    // The mark lives INSIDE the colored span; the trailing text stays outside.
    expect(out).toMatch(/^<span style="[^"]*"><mark data-search-mark="hit">npm<\/mark><\/span> run build$/)
  })

  it('preserves the colored spans around a match that starts inside one', () => {
    const html = '<span style="color:#a00">er</span>ror npm'
    const out = applySearchMarksToHtml(html, token('npm'))
    expect(out).toBe('<span style="color:#a00">er</span>ror <mark data-search-mark="hit">npm</mark>')
  })

  it('is case-insensitive by default and case-sensitive with the flag', () => {
    expect(applySearchMarksToHtml('NPM npm', token('npm')))
      .toBe('<mark data-search-mark="hit">NPM</mark> <mark data-search-mark="hit">npm</mark>')
    expect(applySearchMarksToHtml('NPM npm', token('npm', { c: true })))
      .toBe('NPM <mark data-search-mark="hit">npm</mark>')
  })

  it('honors regex mode', () => {
    expect(applySearchMarksToHtml('npm npm', token('n.m', { r: true, a: 0 })))
      .toBe('<mark data-search-mark="active">npm</mark> <mark data-search-mark="hit">npm</mark>')
  })
})

describe('applySearchMarksToHtml — bounds and safety', () => {
  it('leaves a match spanning an element boundary unmarked (text-node-local)', () => {
    const html = '<span style="color:#a00">foo</span><span style="color:#0a0">bar</span>'
    expect(applySearchMarksToHtml(html, token('foobar'))).toBe(html)
  })

  it('the document cap is exact across many text nodes (no per-node overshoot)', () => {
    // MAX_SEARCH_MARKS % per !== 0, so the cap lands MID-node: the boundary
    // node receives only the REMAINING document budget, and the total stops
    // at exactly the cap — a per-node cap alone would let it add its own
    // full allowance on top (an overshoot past the document total).
    const per = 7
    const paras = Math.ceil((MAX_SEARCH_MARKS + 25) / per)
    const html = Array.from(
      { length: paras },
      () => `<span style="color:#a00">${'ab '.repeat(per)}</span>`,
    ).join('')
    const out = applySearchMarksToHtml(html, token('ab'))
    expect(out.match(/<mark /g)?.length ?? 0).toBe(MAX_SEARCH_MARKS)
  })

  it('never resurrects escaped markup: entities stay escaped through the round-trip', () => {
    // ansi_up escapes `<`/`&` in the raw stream, so the parsed DOM holds TEXT,
    // not elements — the serialized output must keep it that way.
    const html = '&lt;script&gt;alert(1)&lt;/script&gt; npm'
    const out = applySearchMarksToHtml(html, token('npm'))
    expect(out).toBe('&lt;script&gt;alert(1)&lt;/script&gt; <mark data-search-mark="hit">npm</mark>')
    expect(out.toLowerCase()).not.toContain('<script')
  })

  it('keeps surrounding entities intact around a match', () => {
    const out = applySearchMarksToHtml('a &amp; b npm c', token('npm'))
    expect(out).toBe('a &amp; b <mark data-search-mark="hit">npm</mark> c')
  })

  it('does not descend into pre-existing mark elements (double application is a no-op)', () => {
    const once = applySearchMarksToHtml('npm install', token('npm'))
    expect(applySearchMarksToHtml(once, token('npm'))).toBe(once)
  })
})
