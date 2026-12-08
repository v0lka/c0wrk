// @vitest-environment jsdom
import { describe, it, expect } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { SearchMatch } from '@/lib/chatSearch'
import {
  SearchHighlightContext,
  buildSearchHighlightIndex,
  searchHighlightTokenFor,
  useMarkdownSearchHighlight,
  type SearchRenderState,
} from './SearchHighlightContext'
import { parseSearchHighlightToken } from '@/lib/rehypeSearchMark'

function renderState(partial: Partial<SearchRenderState>): SearchRenderState {
  return {
    query: 'needle',
    caseSensitive: false,
    regex: false,
    results: [],
    activeIndex: -1,
    ...partial,
  }
}

const match = (itemKey: string, fieldId: string): SearchMatch => ({
  itemKey,
  fieldId,
  start: 0,
  end: 1,
})

describe('searchHighlightTokenFor (pure derivation)', () => {
  it('returns null when the query is empty', () => {
    const state = renderState({
      query: '',
      results: [match('a', 'content')],
      activeIndex: 0,
    })
    expect(searchHighlightTokenFor(state, 'a', 'content')).toBeNull()
  })

  it('returns null when the document has no matches of its own', () => {
    const state = renderState({ results: [match('other', 'content')] })
    expect(searchHighlightTokenFor(state, 'a', 'content')).toBeNull()
    // Matches in ANOTHER field of the same item do not highlight this one.
    const otherField = renderState({ results: [match('a', 'reasoning')] })
    expect(searchHighlightTokenFor(otherField, 'a', 'content')).toBeNull()
  })

  it('encodes query and flags, with no active occurrence by default', () => {
    const state = renderState({
      caseSensitive: true,
      regex: true,
      results: [match('a', 'content')],
    })
    const parsed = parseSearchHighlightToken(searchHighlightTokenFor(state, 'a', 'content')!)
    expect(parsed).toEqual({
      query: 'needle',
      caseSensitive: true,
      regex: true,
      activeOccurrence: -1,
    })
  })

  it('maps the global active index to its rank within THIS document', () => {
    // results: [other item, mine #0, mine #1]; active is mine #1 → rank 1.
    const state = renderState({
      results: [match('other', 'content'), match('a', 'content'), match('a', 'content')],
      activeIndex: 2,
    })
    const parsed = parseSearchHighlightToken(searchHighlightTokenFor(state, 'a', 'content')!)
    expect(parsed?.activeOccurrence).toBe(1)
  })

  it('keeps activeOccurrence -1 when the active match belongs elsewhere', () => {
    const state = renderState({
      results: [match('other', 'content'), match('a', 'content')],
      activeIndex: 0,
    })
    const parsed = parseSearchHighlightToken(searchHighlightTokenFor(state, 'a', 'content')!)
    expect(parsed?.activeOccurrence).toBe(-1)
  })

  it('is value-stable: unchanged state → identical token string', () => {
    const results = [match('a', 'content'), match('a', 'content')]
    const one = searchHighlightTokenFor(renderState({ results }), 'a', 'content')
    const two = searchHighlightTokenFor(renderState({ results }), 'a', 'content')
    expect(one).toBe(two)
    // Navigating elsewhere (activeIndex -2 invalid → still no active) or a
    // different query changes the token.
    const moved = searchHighlightTokenFor(
      renderState({ results, activeIndex: 1 }),
      'a',
      'content',
    )
    expect(moved).not.toBe(one)
    const reQueried = searchHighlightTokenFor(
      renderState({ results, query: 'other' }),
      'a',
      'content',
    )
    expect(reQueried).not.toBe(one)
  })
})

describe('searchHighlightTokenFor (precomputed index path)', () => {
  it('index and linear fallback derive identical tokens across corpora and active indexes', () => {
    const results = [
      match('a', 'content'),
      match('b', 'args'),
      match('a', 'content'),
      match('a', 'reasoning'),
      match('b', 'args'),
    ]
    const documents: Array<[string, string]> = [
      ['a', 'content'],
      ['a', 'reasoning'],
      ['b', 'args'],
      ['zzz', 'content'],
      ['', 'content'],
    ]
    for (const activeIndex of [-1, 0, 1, 2, 3, 4, 99]) {
      const plain = renderState({ results, activeIndex })
      const indexed = renderState({
        results,
        activeIndex,
        index: buildSearchHighlightIndex(results, activeIndex),
      })
      for (const [itemKey, fieldId] of documents) {
        expect(searchHighlightTokenFor(indexed, itemKey, fieldId)).toBe(
          searchHighlightTokenFor(plain, itemKey, fieldId),
        )
      }
    }
  })

  it('an empty index behaves like the empty fallback (null for every document)', () => {
    const indexed = renderState({ results: [], activeIndex: 0, index: buildSearchHighlightIndex([], 0) })
    expect(searchHighlightTokenFor(indexed, 'a', 'content')).toBeNull()
  })
})

describe('useMarkdownSearchHighlight (context consumption)', () => {
  let container: HTMLElement
  let root: Root

  const probeText = () => container.querySelector('[data-testid="probe"]')?.textContent

  function Probe({ itemKey, fieldId }: { itemKey: string; fieldId: string }) {
    const token = useMarkdownSearchHighlight(itemKey, fieldId)
    return <div data-testid="probe">{token === null ? 'null' : token}</div>
  }

  function renderProbe(itemKey: string, fieldId: string, state?: SearchRenderState) {
    return act(async () => {
      root.render(
        state ? (
          <SearchHighlightContext.Provider value={state}>
            <Probe itemKey={itemKey} fieldId={fieldId} />
          </SearchHighlightContext.Provider>
        ) : (
          <Probe itemKey={itemKey} fieldId={fieldId} />
        ),
      )
    })
  }

  const mount = () => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  }
  const unmount = () =>
    act(() => {
      root.unmount()
    })

  it('derives no token without a provider (search stays off)', async () => {
    mount()
    await renderProbe('a', 'content')
    expect(probeText()).toBe('null')
    unmount()
  })

  it('derives no token for a null itemKey (streaming bubbles)', async () => {
    mount()
    await renderProbe('', 'content', renderState({ results: [match('a', 'content')] }))
    // Empty string key has no matches in the corpus → null; the hook also
    // short-circuits null/undefined keys before touching the state.
    expect(probeText()).toBe('null')
    unmount()
  })

  it('derives the document token under a provider', async () => {
    mount()
    const state = renderState({
      results: [match('a', 'content'), match('a', 'reasoning')],
      activeIndex: 1,
    })
    await renderProbe('a', 'content', state)
    const contentToken = probeText()!
    expect(parseSearchHighlightToken(contentToken)?.activeOccurrence).toBe(-1)

    // Same field, different document → null (subtree bails out identically).
    await renderProbe('zzz', 'content', state)
    expect(probeText()).toBe('null')
    unmount()
  })

  it('an indexed provider value yields the same token as the linear state', async () => {
    mount()
    const results = [match('a', 'content'), match('a', 'content'), match('a', 'reasoning')]
    const plain = renderState({ results, activeIndex: 1 })
    const indexed = renderState({ results, activeIndex: 1, index: buildSearchHighlightIndex(results, 1) })
    await renderProbe('a', 'content', plain)
    const linearToken = probeText()
    expect(linearToken).not.toBe('null')
    await renderProbe('a', 'content', indexed)
    expect(probeText()).toBe(linearToken)
    unmount()
  })
})
