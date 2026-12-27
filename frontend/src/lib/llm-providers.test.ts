import { describe, expect, it } from 'vitest'

import {
  FIXED_PROVIDERS,
  PROVIDER_LABELS,
  PROVIDERS,
  PROVIDER_SECTIONS,
  compatibleTransport,
  instanceNamesOfSection,
  isCompatibleSection,
  type ProviderSection,
} from './llm-providers'

describe('sections', () => {
  it('treats only the two compatible sections as compatible', () => {
    expect(isCompatibleSection('openai_compatible')).toBe(true)
    expect(isCompatibleSection('anthropic_compatible')).toBe(true)
    for (const fixed of FIXED_PROVIDERS) {
      expect(isCompatibleSection(fixed)).toBe(false)
    }
    expect(isCompatibleSection(undefined)).toBe(false)
  })

  it('derives the transport from the compatible section, none for typed families', () => {
    expect(compatibleTransport('openai_compatible')).toBe('openai')
    expect(compatibleTransport('anthropic_compatible')).toBe('anthropic')
    for (const fixed of FIXED_PROVIDERS) {
      expect(compatibleTransport(fixed)).toBeUndefined()
    }
    expect(compatibleTransport(undefined)).toBeUndefined()
  })

  it('exposes every fixed provider with a label and a section slot', () => {
    expect([...PROVIDERS]).toEqual([...FIXED_PROVIDERS])
    expect(Object.keys(PROVIDER_LABELS).sort()).toEqual([...FIXED_PROVIDERS].sort())
    expect([...PROVIDER_SECTIONS]).toEqual<ProviderSection[]>([
      'anthropic',
      'chatgpt',
      'kimi',
      'openai_compatible',
      'anthropic_compatible',
    ])
  })
})

describe('instanceNamesOfSection', () => {
  it('collects the instances of one section out of the flat draft, sorted', () => {
    const configs = {
      work: { section: 'chatgpt' as ProviderSection },
      chatgpt: { section: 'chatgpt' as ProviderSection },
      lmstudio: { section: 'openai_compatible' as ProviderSection },
      anthropic: { section: 'anthropic' as ProviderSection },
      untagged: {},
    }
    expect(instanceNamesOfSection(configs, 'chatgpt')).toEqual(['chatgpt', 'work'])
    expect(instanceNamesOfSection(configs, 'openai_compatible')).toEqual(['lmstudio'])
    expect(instanceNamesOfSection(configs, 'anthropic')).toEqual(['anthropic'])
    expect(instanceNamesOfSection(configs, 'kimi')).toEqual([])
    expect(instanceNamesOfSection(configs, 'anthropic_compatible')).toEqual([])
  })
})
