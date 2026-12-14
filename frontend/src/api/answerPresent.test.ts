// Unit tests for api/answerPresent.ts — the answer-presentation RPC bridge
// (ADR-154, amended by ADR-156). Covers the row/envelope boundary
// validation, the SOFT secondary_categories field check, and the wrapper
// contracts (the fail-open read, the throwing manual trigger).

import { describe, it, expect, vi, beforeEach } from 'vitest'

const mockApp: Record<string, (...args: unknown[]) => Promise<unknown>> = {}

vi.mock('@/api/runtime', () => ({
  getApp: () => mockApp,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn() },
}))

import {
  isAnswerPresentationRow,
  parseAnswerPresentationResponse,
  parseSecondaryCategories,
  getAnswerPresentations,
  generateAnswerPresentation,
  saveAnswerArtifactHTML,
} from '@/api/answerPresent'

function makeRawRow(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    session_id: 'sess-1',
    answer_id: 'answer-1',
    category: 'status_report',
    status: 'generated',
    html: '<p>done</p>',
    language: 'ru',
    input_tokens: 100,
    output_tokens: 20,
    created_at: '2026-12-13T10:00:00Z',
    ...overrides,
  }
}

function makeResponse(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    session_id: 'sess-1',
    presentations: [makeRawRow()],
    presentation: makeRawRow(),
    ...overrides,
  }
}

const SECONDARIES = [
  { category: 'diagram', sections: ['Chart'] },
  { category: 'explainer', sections: null },
]

describe('parseSecondaryCategories', () => {
  it('degrades null, undefined and non-array values to null', () => {
    expect(parseSecondaryCategories(null)).toBeNull()
    expect(parseSecondaryCategories(undefined)).toBeNull()
    expect(parseSecondaryCategories('diagram')).toBeNull()
    expect(parseSecondaryCategories(42)).toBeNull()
  })

  it('accepts a well-formed array by reference', () => {
    const arr = [
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
    ]
    expect(parseSecondaryCategories(arr)).toBe(arr)
  })

  it('normalizes the wire sections:null to an empty array', () => {
    expect(parseSecondaryCategories([{ category: 'explainer', sections: null }])).toEqual([
      { category: 'explainer', sections: [] },
    ])
  })

  it('degrades the whole field to null on any malformed element', () => {
    expect(parseSecondaryCategories([{ category: 'diagram', sections: [] }, 'explainer'])).toBeNull()
    expect(parseSecondaryCategories([{ category: 7, sections: [] }])).toBeNull()
    expect(parseSecondaryCategories([{ category: 'diagram', sections: 'Chart' }])).toBeNull()
  })
})

describe('isAnswerPresentationRow', () => {
  it('accepts a row carrying a well-formed secondary_categories array', () => {
    expect(isAnswerPresentationRow(makeRawRow({ secondary_categories: SECONDARIES }))).toBe(true)
  })

  it('never fails the row on the secondary field', () => {
    expect(isAnswerPresentationRow(makeRawRow())).toBe(true)
    expect(isAnswerPresentationRow(makeRawRow({ secondary_categories: 'garbage' }))).toBe(true)
  })

  it('rejects rows with malformed base fields', () => {
    expect(isAnswerPresentationRow(makeRawRow({ category: 7 }))).toBe(false)
    expect(isAnswerPresentationRow(makeRawRow({ answer_id: null }))).toBe(false)
  })
})

describe('parseAnswerPresentationResponse', () => {
  it('parses a list + single-row envelope', () => {
    const parsed = parseAnswerPresentationResponse(
      makeResponse({
        presentations: [makeRawRow({ answer_id: 'a-1', secondary_categories: SECONDARIES })],
      }),
    )
    expect(parsed?.session_id).toBe('sess-1')
    expect(parsed?.presentations).toHaveLength(1)
    expect(parsed?.presentations[0]?.answer_id).toBe('a-1')
    expect(parsed?.presentations[0]?.secondary_categories).toEqual([
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
    ])
    expect(parsed?.presentation?.answer_id).toBe('answer-1')
  })

  it('treats a null presentation as a valid list read', () => {
    const parsed = parseAnswerPresentationResponse(
      makeResponse({ presentation: null, presentations: [makeRawRow({ answer_id: 'a-1' })] }),
    )
    expect(parsed?.presentation).toBeNull()
    expect(parsed?.presentations).toHaveLength(1)
  })

  it('defaults an absent presentations list to an empty array', () => {
    const parsed = parseAnswerPresentationResponse({ session_id: 'sess-1', presentation: null })
    expect(parsed?.presentations).toEqual([])
  })

  it('rejects malformed envelopes and rows', () => {
    expect(parseAnswerPresentationResponse('envelope')).toBeNull()
    expect(parseAnswerPresentationResponse({ presentation: null })).toBeNull()
    expect(
      parseAnswerPresentationResponse(makeResponse({ presentations: [makeRawRow({ html: 5 })] })),
    ).toBeNull()
    expect(
      parseAnswerPresentationResponse(makeResponse({ presentation: makeRawRow({ html: 5 }) })),
    ).toBeNull()
    expect(parseAnswerPresentationResponse(makeResponse({ presentations: 'nope' }))).toBeNull()
  })
})

describe('getAnswerPresentations', () => {
  beforeEach(() => {
    delete mockApp.GetAnswerPresentations
  })

  it('returns the parsed response with the normalized secondaries', async () => {
    mockApp.GetAnswerPresentations = vi.fn(() =>
      Promise.resolve(
        makeResponse({
          presentations: [makeRawRow({ secondary_categories: SECONDARIES })],
          presentation: null,
        }),
      ),
    )
    const result = await getAnswerPresentations('sess-1')
    expect(mockApp.GetAnswerPresentations).toHaveBeenCalledWith('sess-1')
    expect(result?.presentations[0]?.secondary_categories).toEqual([
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
    ])
  })

  it('fails open on a transport error — returns null instead of throwing', async () => {
    mockApp.GetAnswerPresentations = vi.fn(() => Promise.reject(new Error('bindings gone')))
    await expect(getAnswerPresentations('sess-1')).resolves.toBeNull()
  })
})

describe('generateAnswerPresentation', () => {
  beforeEach(() => {
    delete mockApp.GenerateAnswerPresentation
  })

  it('resolves the parsed response with the normalized secondaries', async () => {
    mockApp.GenerateAnswerPresentation = vi.fn(() =>
      Promise.resolve(makeResponse({ presentation: makeRawRow({ secondary_categories: SECONDARIES }) })),
    )
    const result = await generateAnswerPresentation('sess-1', 'answer-1')
    expect(mockApp.GenerateAnswerPresentation).toHaveBeenCalledWith('sess-1', 'answer-1')
    expect(result.presentation?.secondary_categories).toEqual([
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
    ])
  })

  it('throws on an unexpected response shape (the manual pass must surface it)', async () => {
    mockApp.GenerateAnswerPresentation = vi.fn(() => Promise.resolve({ broken: true }))
    await expect(generateAnswerPresentation('sess-1', 'answer-1')).rejects.toThrow(/invalid data/)
  })
})

describe('saveAnswerArtifactHTML', () => {
  beforeEach(() => {
    delete mockApp.SaveAnswerArtifactHTML
  })

  it('returns the saved path, or null on cancel', async () => {
    mockApp.SaveAnswerArtifactHTML = vi.fn(() => Promise.resolve('/tmp/answer.html'))
    await expect(saveAnswerArtifactHTML('answer-1', 'default-dark')).resolves.toBe('/tmp/answer.html')
    expect(mockApp.SaveAnswerArtifactHTML).toHaveBeenCalledWith('answer-1', 'default-dark')

    mockApp.SaveAnswerArtifactHTML = vi.fn(() => Promise.resolve(''))
    await expect(saveAnswerArtifactHTML('answer-1', 'default-dark')).resolves.toBeNull()
  })
})
