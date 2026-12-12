// Unit tests for the shared chat-search matcher (lib/searchMatcher.ts),
// focused on the compiled-query memo: repeated identical inputs return the
// SAME outcome object (reference-stable consumers), the memo stays bounded,
// an eviction only falls back to recompiling (never a wrong result), and
// failed compiles are not cached. The RE2 engine is preloaded by the global
// test setup, so every compile below is synchronous.
import { describe, it, expect } from 'vitest'
import {
  compileQuery,
  compiledQueryCacheSize,
  preloadSearchEngine,
  resetSearchEngineForTests,
  searchEngineReady,
  type CompiledQuery,
  type CompileQueryOutcome,
} from './searchMatcher'

function expectCompiled(outcome: CompileQueryOutcome): CompiledQuery {
  if (!outcome.ok) throw new Error(`unexpected compile failure: ${outcome.error.message}`)
  return outcome.compiled
}

/** Match count of `compiled` over one text. */
function countMatches(compiled: CompiledQuery, text: string): number {
  const scanner = compiled.scanner(text)
  let n = 0
  while (scanner.next() !== null) n++
  return n
}

describe('compileQuery memo', () => {
  it('returns the same outcome object for repeated identical inputs', () => {
    const a = compileQuery('findme', { caseSensitive: true, regex: false })
    const b = compileQuery('findme', { caseSensitive: true, regex: false })
    expect(b).toBe(a) // same outcome object…
    expect(b.ok ? b.compiled : null).toBe(a.ok ? a.compiled : null) // …and the same matcher inside

    // Omitted / empty options carry the same coerced flag values, so bare
    // and explicit-default calls share ONE memo entry.
    expect(compileQuery('findme')).toBe(compileQuery('findme', {}))
    // Different flags are a different compiled result → a different entry.
    expect(compileQuery('findme')).not.toBe(a)
  })

  it('keys on every option field that affects the compiled result', () => {
    // regex flips literal-escape vs raw-pattern semantics…
    const literal = expectCompiled(compileQuery('a.b', {}))
    const regex = expectCompiled(compileQuery('a.b', { regex: true }))
    expect(countMatches(literal, 'a.b axb')).toBe(1) // literal: only the real dot
    expect(countMatches(regex, 'a.b axb')).toBe(2) // regex: '.' matches any char
    // …caseSensitive flips folding.
    const cs = expectCompiled(compileQuery('ABC', { caseSensitive: true }))
    const ci = expectCompiled(compileQuery('ABC', {}))
    expect(countMatches(cs, 'abc ABC')).toBe(1)
    expect(countMatches(ci, 'abc ABC')).toBe(2)
    // All four live as distinct memo entries despite sharing the query text.
    expect(literal).not.toBe(regex)
    expect(cs).not.toBe(ci)
  })

  it('stays bounded, and an evicted entry recompiles correctly', () => {
    const first = expectCompiled(compileQuery('evict-me-0', {}))
    // Distinct queries far beyond the bound churn the LRU.
    for (let i = 0; i < 64; i++) {
      expectCompiled(compileQuery(`filler query ${i}`, {}))
    }
    expect(compiledQueryCacheSize()).toBeLessThanOrEqual(48)

    // The evicted first entry is gone from the memo — recompiling yields a
    // fresh, FUNCTIONALLY identical matcher (eviction never breaks
    // correctness)…
    const recompiledOutcome = compileQuery('evict-me-0', {})
    expect(recompiledOutcome.ok).toBe(true)
    const recompiled = recompiledOutcome.ok ? recompiledOutcome.compiled : null
    expect(recompiled).not.toBe(first)
    expect(countMatches(recompiled!, 'evict-me-0 in text')).toBe(1)
    // …and the fresh OUTCOME is what the memo serves again for the repeated
    // input.
    expect(compileQuery('evict-me-0', {})).toBe(recompiledOutcome)
  })

  it('memoizes only ok outcomes (a failed compile stays uncached)', () => {
    const before = compiledQueryCacheSize()
    const bad = compileQuery('([bad', { regex: true })
    expect(bad.ok).toBe(false)
    expect(compiledQueryCacheSize()).toBe(before)
  })
})

describe('resetSearchEngineForTests', () => {
  it('restores the typed engine_loading outcome and never caches it', async () => {
    resetSearchEngineForTests()
    try {
      expect(searchEngineReady()).toBe(false)
      const loading = compileQuery('reset-seam')
      expect(loading.ok).toBe(false)
      if (!loading.ok) expect(loading.error.code).toBe('engine_loading')

      // The load completes and the SAME query compiles: had the loading
      // outcome been memoized, this call would return it forever (the memo
      // is keyed by query+flags alone — it cannot see the engine state).
      await preloadSearchEngine()
      const after = compileQuery('reset-seam')
      expect(after.ok).toBe(true)
      const compiled = expectCompiled(after)
      expect(countMatches(compiled, 'needle reset-seam needle')).toBe(1)
    } finally {
      // Restore the globally preloaded state the rest of the suite assumes.
      await preloadSearchEngine()
      expect(searchEngineReady()).toBe(true)
    }
  })
})
