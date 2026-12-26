import { describe, expect, it } from 'vitest'

import {
  FIXED_PROVIDERS,
  PROVIDER_LABELS,
  PROVIDERS,
  PROVIDERS_WITH_BASE_URL,
  isCompatibleProvider,
  isOpenAICompatibleProvider,
} from './llm-providers'

describe('isCompatibleProvider', () => {
  it('treats every fixed provider as non-compatible while it carries no transport type', () => {
    for (const fixed of FIXED_PROVIDERS) {
      expect(isCompatibleProvider(fixed)).toBe(false)
    }
  })

  it('treats a legacy compatible kimi record as compatible once it carries a transport type', () => {
    expect(isCompatibleProvider('kimi', 'openai')).toBe(true)
    expect(isCompatibleProvider('kimi', 'anthropic')).toBe(true)
  })

  it('treats any non-fixed provider as compatible regardless of its transport type', () => {
    expect(isCompatibleProvider('lmstudio')).toBe(true)
    expect(isCompatibleProvider('lmstudio', 'openai')).toBe(true)
    expect(isCompatibleProvider('lmstudio', 'anthropic')).toBe(true)
  })

  it('is the same function as the backwards-compatible alias', () => {
    expect(isOpenAICompatibleProvider).toBe(isCompatibleProvider)
  })
})

describe('PROVIDERS_WITH_BASE_URL', () => {
  it('requires a base URL exactly for compatible providers', () => {
    expect(PROVIDERS_WITH_BASE_URL.has('lmstudio')).toBe(true)
    expect(PROVIDERS_WITH_BASE_URL.has('kimi', 'anthropic')).toBe(true)
    for (const fixed of FIXED_PROVIDERS) {
      expect(PROVIDERS_WITH_BASE_URL.has(fixed)).toBe(false)
    }
  })
})

describe('provider catalogs', () => {
  it('exposes every fixed provider with a label', () => {
    expect([...PROVIDERS]).toEqual([...FIXED_PROVIDERS])
    expect(Object.keys(PROVIDER_LABELS).sort()).toEqual([...FIXED_PROVIDERS].sort())
  })
})
