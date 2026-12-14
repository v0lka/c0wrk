// Unit tests for api/answerPresent.ts — the answer-presentation RPC bridge
// (ADR-154). Covers the row/envelope boundary validation, the SOFT
// secondary_categories field check (a secondary field never fails the row:
// absent → null, a malformed value or element degrades the whole field to
// null, the wire's `sections: null` — Go's nil slice — normalizes to []),
// and the wrapper contracts (the fail-open read, the throwing manual
// trigger, the secondary normalization riding both paths).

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
  getAnswerPresentation,
  generateAnswerPresentation,
} from '@/api/answerPresent'

/** The WIRE row (untyped on purpose — the boundary sees unknown). */
function makeRawRow(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    session_id: 'sess-1',
    task_id: 'task-1',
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
    presentation: makeRawRow(),
    ...overrides,
  }
}

const SECONDARIES = [
  { category: 'diagram', sections: ['Chart'] },
  { category: 'explainer', sections: null },
]

describe('parseSecondaryCategories', () => {
  it('degrades null, undefined (the absent key) and non-array values to null', () => {
    expect(parseSecondaryCategories(null)).toBeNull()
    expect(parseSecondaryCategories(undefined)).toBeNull()
    expect(parseSecondaryCategories('diagram')).toBeNull()
    expect(parseSecondaryCategories(42)).toBeNull()
    expect(parseSecondaryCategories({ category: 'diagram' })).toBeNull()
  })

  it('accepts a well-formed array by reference (no gratuitous copy)', () => {
    const arr = [
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
    ]
    expect(parseSecondaryCategories(arr)).toBe(arr)
  })

  it('accepts an empty array as an empty array', () => {
    const arr: unknown[] = []
    expect(parseSecondaryCategories(arr)).toBe(arr)
  })

  it('normalizes the wire `sections: null` (Go nil slice) to an empty array', () => {
    const parsed = parseSecondaryCategories([{ category: 'explainer', sections: null }])
    expect(parsed).toEqual([{ category: 'explainer', sections: [] }])
  })

  it('normalizes only the elements that need it, keeping well-formed ones', () => {
    const parsed = parseSecondaryCategories([
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: null },
      { category: 'data_table', sections: ['Files'] },
    ])
    expect(parsed).toEqual([
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
      { category: 'data_table', sections: ['Files'] },
    ])
  })

  it('degrades the WHOLE field to null on any malformed element (strict, no salvage)', () => {
    // Non-object element.
    expect(parseSecondaryCategories([{ category: 'diagram', sections: [] }, 'explainer'])).toBeNull()
    // Non-string category.
    expect(parseSecondaryCategories([{ category: 7, sections: [] }])).toBeNull()
    // Non-array, non-null sections.
    expect(parseSecondaryCategories([{ category: 'diagram', sections: 'Chart' }])).toBeNull()
    expect(parseSecondaryCategories([{ category: 'diagram', sections: [1, 2] }])).toBeNull()
    // One malformed sibling poisons the whole field, valid entries included.
    expect(
      parseSecondaryCategories([
        { category: 'diagram', sections: ['Chart'] },
        { category: null, sections: [] },
      ]),
    ).toBeNull()
  })
})

describe('isAnswerPresentationRow', () => {
  it('accepts a row carrying a well-formed secondary_categories array', () => {
    expect(isAnswerPresentationRow(makeRawRow({ secondary_categories: SECONDARIES }))).toBe(true)
  })

  it('never fails the row on the secondary field (the field is secondary)', () => {
    // Absent (an old record) and garbage alike — the row's base fields stand.
    expect(isAnswerPresentationRow(makeRawRow())).toBe(true)
    expect(isAnswerPresentationRow(makeRawRow({ secondary_categories: 'garbage' }))).toBe(true)
    expect(isAnswerPresentationRow(makeRawRow({ secondary_categories: [null] }))).toBe(true)
  })

  it('still rejects rows with malformed base fields (the strict half)', () => {
    expect(isAnswerPresentationRow(makeRawRow({ category: 7 }))).toBe(false)
    expect(isAnswerPresentationRow(makeRawRow({ task_id: null }))).toBe(false)
  })
})

describe('parseAnswerPresentationResponse', () => {
  it('parses a row with a well-formed secondary array', () => {
    const parsed = parseAnswerPresentationResponse(
      makeResponse({ presentation: makeRawRow({ secondary_categories: SECONDARIES }) }),
    )
    expect(parsed?.session_id).toBe('sess-1')
    expect(parsed?.presentation?.secondary_categories).toEqual([
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
    ])
  })

  it('validates a row WITHOUT secondary_categories (an old record) with null', () => {
    const raw = makeResponse()
    delete (raw.presentation as Record<string, unknown>).secondary_categories
    const parsed = parseAnswerPresentationResponse(raw)
    expect(parsed).not.toBeNull()
    expect(parsed?.presentation?.category).toBe('status_report')
    expect(parsed?.presentation?.secondary_categories).toBeNull()
  })

  it('validates a row whose secondary_categories is the canonical null', () => {
    const parsed = parseAnswerPresentationResponse(
      makeResponse({ presentation: makeRawRow({ secondary_categories: null }) }),
    )
    expect(parsed?.presentation?.secondary_categories).toBeNull()
  })

  it('degrades a garbage secondary field to null without failing the row', () => {
    const parsed = parseAnswerPresentationResponse(
      makeResponse({ presentation: makeRawRow({ secondary_categories: 'garbage' }) }),
    )
    expect(parsed).not.toBeNull()
    expect(parsed?.presentation?.category).toBe('status_report')
    expect(parsed?.presentation?.secondary_categories).toBeNull()
  })

  it('degrades a malformed secondary element to null (the whole field, no salvage)', () => {
    const parsed = parseAnswerPresentationResponse(
      makeResponse({
        presentation: makeRawRow({
          secondary_categories: [
            { category: 'diagram', sections: ['Chart'] },
            { category: 'explainer', sections: 42 },
          ],
        }),
      }),
    )
    expect(parsed?.presentation?.secondary_categories).toBeNull()
  })

  it('normalizes the wire sections:null inside the row parse', () => {
    const parsed = parseAnswerPresentationResponse(
      makeResponse({
        presentation: makeRawRow({ secondary_categories: [{ category: 'explainer', sections: null }] }),
      }),
    )
    expect(parsed?.presentation?.secondary_categories).toEqual([
      { category: 'explainer', sections: [] },
    ])
  })

  it('keeps the envelope strictness (base fields reject, null presentation stands)', () => {
    expect(parseAnswerPresentationResponse(makeResponse({ presentation: null }))?.presentation).toBeNull()
    expect(parseAnswerPresentationResponse({ presentation: makeRawRow() })).toBeNull()
    expect(parseAnswerPresentationResponse('envelope')).toBeNull()
    expect(
      parseAnswerPresentationResponse(makeResponse({ presentation: makeRawRow({ html: 5 }) })),
    ).toBeNull()
  })
})

describe('getAnswerPresentation', () => {
  beforeEach(() => {
    delete mockApp.GetAnswerPresentation
  })

  it('returns the parsed response with the normalized secondaries', async () => {
    mockApp.GetAnswerPresentation = vi.fn(() =>
      Promise.resolve(makeResponse({ presentation: makeRawRow({ secondary_categories: SECONDARIES }) })),
    )
    const result = await getAnswerPresentation('sess-1')
    expect(mockApp.GetAnswerPresentation).toHaveBeenCalledWith('sess-1')
    expect(result?.presentation?.secondary_categories).toEqual([
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
    ])
  })

  it('fails open on a transport error — returns null instead of throwing', async () => {
    mockApp.GetAnswerPresentation = vi.fn(() => Promise.reject(new Error('bindings gone')))
    await expect(getAnswerPresentation('sess-1')).resolves.toBeNull()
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
    const result = await generateAnswerPresentation('sess-1', 'task-1')
    expect(mockApp.GenerateAnswerPresentation).toHaveBeenCalledWith('sess-1', 'task-1')
    expect(result.presentation?.secondary_categories).toEqual([
      { category: 'diagram', sections: ['Chart'] },
      { category: 'explainer', sections: [] },
    ])
  })

  it('throws on an unexpected response shape (the manual pass must surface it)', async () => {
    mockApp.GenerateAnswerPresentation = vi.fn(() => Promise.resolve({ broken: true }))
    await expect(generateAnswerPresentation('sess-1', 'task-1')).rejects.toThrow(/invalid data/)
  })
})
