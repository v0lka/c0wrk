// Unit tests for the transient chat search store (stores/searchStore.ts):
// set/run/clear/step semantics, typed error surfacing, wrap-around stepping,
// and the referential-stability guarantees of the store shape (stable
// results/counts references across unrelated updates).
import { beforeEach, describe, it, expect } from 'vitest'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'
import { MAX_QUERY_LENGTH, SEARCH_CATEGORIES, type SearchCategory } from '@/lib/chatSearch'
import { EMPTY_COUNTS, EMPTY_RESULTS, useSearchStore } from './searchStore'

let seq = 0
function msg(content: string, type: ChatMessageUI['type'] = 'user'): ChatMessageUI {
  return { id: `m-${++seq}`, sessionId: 's1', type, content, timestamp: seq }
}
const user = (content: string): DisplayItem => ({ kind: 'user', message: msg(content) })
const assistant = (content: string): DisplayItem => ({ kind: 'assistant', message: msg(content, 'assistant') })
const thought = (content: string): DisplayItem => ({ kind: 'thought', id: `t-${++seq}`, stepNum: 1, content })

/** [user, thought(work), assistant(answer)] — one match in main, one in collapsed. */
const transcript = (): DisplayItem[] => [
  user('the answer is forty-two'),
  thought('pondering the answer'),
  assistant('the answer is forty-two, for real'),
]

beforeEach(() => {
  useSearchStore.getState().clear()
})

describe('initial state', () => {
  it('starts with an empty transient search, every category included', () => {
    const s = useSearchStore.getState()
    expect(s.query).toBe('')
    expect(s.caseSensitive).toBe(false)
    expect(s.regex).toBe(false)
    expect(s.categories).toEqual(new Set(SEARCH_CATEGORIES))
    expect(s.results).toEqual([])
    expect(s.countsByItem.size).toBe(0)
    expect(s.activeIndex).toBe(0)
    expect(s.error).toBeNull()
  })
})

describe('set', () => {
  it('patches params and drops the previous run output (it never searches)', () => {
    useSearchStore.getState().set({ query: 'answer' })
    useSearchStore.getState().run(transcript())
    expect(useSearchStore.getState().results.length).toBeGreaterThan(0)
    useSearchStore.getState().set({ query: 'answer', caseSensitive: true, regex: true, categories: new Set<SearchCategory>(['messages']) })
    const s = useSearchStore.getState()
    expect(s.query).toBe('answer')
    expect(s.caseSensitive).toBe(true)
    expect(s.regex).toBe(true)
    expect(s.categories).toEqual(new Set(['messages']))
    // Changed parameters make the previous run stale by definition: results,
    // counts, the navigation index and a recorded error all drop together —
    // the counter and the inline marks go dark until the next run.
    expect(s.results).toEqual([])
    expect(s.countsByItem.size).toBe(0)
    expect(s.activeIndex).toBe(0)
    expect(s.error).toBeNull()
  })

  it('partially patches (unspecified params keep their values)', () => {
    useSearchStore.getState().set({ query: 'x', categories: new Set<SearchCategory>(['reasoning']) })
    useSearchStore.getState().set({ query: 'xy' })
    const s = useSearchStore.getState()
    expect(s.query).toBe('xy')
    expect(s.categories).toEqual(new Set(['reasoning']))
  })
})

describe('run', () => {
  it('fills ordered results and per-item counts, resets activeIndex, clears error', () => {
    useSearchStore.getState().set({ query: 'answer' })
    useSearchStore.getState().run(transcript())
    const s = useSearchStore.getState()
    expect(s.error).toBeNull()
    expect(s.results).toHaveLength(3) // user + thought + assistant
    // tree order: user message first, then the collapsed thought, then the answer
    expect(s.results[0]!.fieldId).toBe('content')
    expect(s.results[0]!.itemKey).not.toBe(s.results[2]!.itemKey)
    expect(s.countsByItem.size).toBe(3)
    for (const [_key, n] of s.countsByItem) expect(n).toBe(1)
    expect(s.activeIndex).toBe(0)
  })

  it('restricts the search to the included categories', () => {
    useSearchStore.getState().set({ query: 'answer', categories: new Set<SearchCategory>(['messages']) })
    useSearchStore.getState().run(transcript())
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(2) // user + final answer, no thought
    useSearchStore.getState().set({ categories: new Set<SearchCategory>(['reasoning']) })
    useSearchStore.getState().run(transcript())
    expect(useSearchStore.getState().results).toHaveLength(1)
  })

  it('surfaces a typed invalid-regex error and clears previous results', () => {
    useSearchStore.getState().set({ query: 'answer' })
    useSearchStore.getState().run(transcript())
    expect(useSearchStore.getState().results.length).toBeGreaterThan(0)

    useSearchStore.getState().set({ query: '([bad', regex: true })
    useSearchStore.getState().run(transcript())
    const s = useSearchStore.getState()
    expect(s.error?.code).toBe('invalid_regex')
    expect(s.error?.message.length).toBeGreaterThan(0)
    expect(s.results).toEqual([])
    expect(s.countsByItem.size).toBe(0)
    expect(s.activeIndex).toBe(0)
  })

  it('surfaces the overlong-query error', () => {
    useSearchStore.getState().set({ query: 'x'.repeat(MAX_QUERY_LENGTH + 1) })
    useSearchStore.getState().run(transcript())
    expect(useSearchStore.getState().error?.code).toBe('query_too_long')
  })

  it('treats an empty query as zero matches without an error', () => {
    useSearchStore.getState().set({ query: '' })
    useSearchStore.getState().run(transcript())
    const s = useSearchStore.getState()
    expect(s.results).toEqual([])
    expect(s.error).toBeNull()
  })

  it('keeps stable references across runs: zero-match runs reuse the shared empty references', () => {
    useSearchStore.getState().set({ query: 'answer' })
    useSearchStore.getState().run(transcript())
    const populated = useSearchStore.getState().results
    expect(populated.length).toBeGreaterThan(0)

    // A param change drops the populated arrays (stale by definition)…
    useSearchStore.getState().set({ query: 'zzz-nothing-matches-this' })
    expect(useSearchStore.getState().results).not.toBe(populated)
    expect(useSearchStore.getState().results).toHaveLength(0)

    // …and a zero-match run repopulates with the SHARED empty references, so
    // an unrelated param patch (or any matchless consumer) keeps comparing
    // identical identities instead of churning the highlight memo.
    useSearchStore.getState().run(transcript())
    const { results, countsByItem } = useSearchStore.getState()
    useSearchStore.getState().set({ query: 'zzz-nothing-matches-this' })
    expect(useSearchStore.getState().results).toBe(results)
    expect(useSearchStore.getState().countsByItem).toBe(countsByItem)
  })

  it('drops a recorded error together with the results on a param change', () => {
    useSearchStore.getState().set({ query: '(', regex: true })
    useSearchStore.getState().run(transcript())
    expect(useSearchStore.getState().error).not.toBeNull()
    useSearchStore.getState().set({ query: '(' }) // regex off — params changed
    const s = useSearchStore.getState()
    expect(s.error).toBeNull()
    expect(s.results).toEqual([])
    expect(s.activeIndex).toBe(0)
  })

  it('preserveActive keeps the navigated position on a same-size re-run', () => {
    useSearchStore.getState().set({ query: 'answer' })
    useSearchStore.getState().run(transcript())
    useSearchStore.getState().step(2) // last of 3
    expect(useSearchStore.getState().activeIndex).toBe(2)

    useSearchStore.getState().run(transcript(), { preserveActive: true })
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(3)
    expect(s.activeIndex).toBe(2)
  })

  it('preserveActive clamps to the new result count (shrunk / empty corpus)', () => {
    useSearchStore.getState().set({ query: 'answer' })
    useSearchStore.getState().run(transcript())
    useSearchStore.getState().step(2)
    expect(useSearchStore.getState().activeIndex).toBe(2)

    // Shrunk corpus (no thought → 2 matches): the index collapses to the
    // last match instead of pointing past the end.
    useSearchStore.getState().run(
      [user('the answer is forty-two'), assistant('the answer is forty-two, for real')],
      { preserveActive: true },
    )
    expect(useSearchStore.getState().activeIndex).toBe(1)

    // Empty corpus: the index collapses to 0 (nothing to point at).
    useSearchStore.getState().run([], { preserveActive: true })
    expect(useSearchStore.getState().activeIndex).toBe(0)
    expect(useSearchStore.getState().results).toBe(EMPTY_RESULTS)
  })
})

describe('step', () => {
  function runTwoMatches(): void {
    useSearchStore.getState().set({ query: 'forty-two' })
    useSearchStore.getState().run(transcript()) // user + assistant → 2 matches
  }

  it('advances and wraps forward', () => {
    runTwoMatches()
    useSearchStore.getState().step(1)
    expect(useSearchStore.getState().activeIndex).toBe(1)
    useSearchStore.getState().step(1)
    expect(useSearchStore.getState().activeIndex).toBe(0) // wrapped
  })

  it('wraps backward from the first match', () => {
    runTwoMatches()
    useSearchStore.getState().step(-1)
    expect(useSearchStore.getState().activeIndex).toBe(1)
  })

  it('jumps by more than the result count without breaking the modulo', () => {
    runTwoMatches()
    useSearchStore.getState().step(5) // 0 + 5 = 5 % 2 = 1
    expect(useSearchStore.getState().activeIndex).toBe(1)
  })

  it('is a no-op with zero matches', () => {
    useSearchStore.getState().set({ query: 'no such text anywhere' })
    useSearchStore.getState().run(transcript())
    useSearchStore.getState().step(1)
    expect(useSearchStore.getState().activeIndex).toBe(0)
  })
})

describe('clear', () => {
  it('resets query, flags, categories, results, counts, activeIndex and error', () => {
    useSearchStore.getState().set({ query: '([bad', regex: true, caseSensitive: true, categories: new Set<SearchCategory>(['messages']) })
    useSearchStore.getState().run(transcript())
    expect(useSearchStore.getState().error).not.toBeNull()

    useSearchStore.getState().clear()
    const s = useSearchStore.getState()
    expect(s.query).toBe('')
    expect(s.caseSensitive).toBe(false)
    expect(s.regex).toBe(false)
    expect(s.categories).toEqual(new Set(SEARCH_CATEGORIES))
    expect(s.results).toEqual([])
    expect(s.countsByItem.size).toBe(0)
    expect(s.activeIndex).toBe(0)
    expect(s.error).toBeNull()
  })
})

describe('stable empty identities', () => {
  it('exports the shared empty references the store itself uses', () => {
    // The exported constants ARE the store's empty state (the single source
    // every drop path must reuse — the session-change reset in
    // useSessionSearch included), so matchless consumers and highlight
    // memos compare identical identities across every reset transition.
    const s = useSearchStore.getState()
    expect(s.results).toBe(EMPTY_RESULTS)
    expect(s.countsByItem).toBe(EMPTY_COUNTS)

    // A populated state drops back onto the SAME shared identities on the
    // next param patch (the set contract) — no fresh allocations anywhere.
    useSearchStore.getState().set({ query: 'answer' })
    useSearchStore.getState().run(transcript())
    expect(useSearchStore.getState().results.length).toBeGreaterThan(0)
    useSearchStore.getState().set({ query: 'answer-next' })
    expect(useSearchStore.getState().results).toBe(EMPTY_RESULTS)
    expect(useSearchStore.getState().countsByItem).toBe(EMPTY_COUNTS)
  })
})
