// Unit tests for stores/answerPresentationsStore — the per-session
// presentation rows keyed by ANSWER id (ADR-154, amended by ADR-156): the
// load/refetch/reset lifecycle, the manual Format/Reformat pass (per-answer
// generating/error state, row replacement), and the selectors/labels.

import { describe, it, expect, vi, beforeEach } from 'vitest'

const getAnswerPresentationsMock = vi.hoisted(() => vi.fn())
const generateAnswerPresentationMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/answerPresent', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/answerPresent')>()
  return {
    ...actual,
    getAnswerPresentations: getAnswerPresentationsMock,
    generateAnswerPresentation: generateAnswerPresentationMock,
  }
})
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn() },
}))

import {
  useAnswerPresentationsStore,
  answerCategoryLabel,
  answerSecondaryLabels,
  answerTabPath,
  answerIdFromPath,
} from '@/stores/answerPresentationsStore'
import type { AnswerPresentationRow } from '@/api/answerPresent'

const SESSION = 'sess-1'

function makeRow(overrides: Partial<AnswerPresentationRow> = {}): AnswerPresentationRow {
  return {
    session_id: SESSION,
    answer_id: 'answer-1',
    category: 'explainer',
    secondary_categories: null,
    status: 'generated',
    html: '<p>hi</p>',
    language: 'ru',
    input_tokens: 100,
    output_tokens: 20,
    created_at: '2026-12-13T10:00:00Z',
    ...overrides,
  }
}

function resetStore(): void {
  useAnswerPresentationsStore.setState({
    sessionId: null,
    rows: {},
    loading: false,
    generating: {},
    errors: {},
    gateEnabled: false,
    gateLoaded: false,
  })
}

beforeEach(() => {
  getAnswerPresentationsMock.mockReset()
  generateAnswerPresentationMock.mockReset()
  resetStore()
})

describe('answerPresentationsStore — load', () => {
  it('loads the session rows keyed by answer id', async () => {
    getAnswerPresentationsMock.mockResolvedValue({
      session_id: SESSION,
      presentations: [makeRow({ answer_id: 'a-1' }), makeRow({ answer_id: 'a-2' })],
      presentation: null,
    })
    await useAnswerPresentationsStore.getState().load(SESSION)
    const s = useAnswerPresentationsStore.getState()
    expect(s.sessionId).toBe(SESSION)
    expect(s.loading).toBe(false)
    expect(Object.keys(s.rows).sort()).toEqual(['a-1', 'a-2'])
  })

  it('clears previous rows immediately on a session switch', async () => {
    useAnswerPresentationsStore.setState({ sessionId: 'old', rows: { x: makeRow({ answer_id: 'x' }) } })
    let resolve!: (v: unknown) => void
    getAnswerPresentationsMock.mockReturnValue(new Promise((r) => { resolve = r }))
    const pending = useAnswerPresentationsStore.getState().load(SESSION)
    expect(useAnswerPresentationsStore.getState().rows).toEqual({})
    resolve({ session_id: SESSION, presentations: [], presentation: null })
    await pending
    expect(useAnswerPresentationsStore.getState().rows).toEqual({})
  })

  it('drops a stale response superseded by a newer load', async () => {
    let resolveFirst!: (v: unknown) => void
    getAnswerPresentationsMock
      .mockReturnValueOnce(new Promise((r) => { resolveFirst = r }))
      .mockResolvedValueOnce({ session_id: 'sess-2', presentations: [makeRow({ session_id: 'sess-2', answer_id: 'b-1' })], presentation: null })
    const p1 = useAnswerPresentationsStore.getState().load(SESSION)
    const p2 = useAnswerPresentationsStore.getState().load('sess-2')
    await p2
    resolveFirst({ session_id: SESSION, presentations: [makeRow()], presentation: null })
    await p1
    const s = useAnswerPresentationsStore.getState()
    expect(s.sessionId).toBe('sess-2')
    expect(Object.keys(s.rows)).toEqual(['b-1'])
  })

  it('fails open (no throw) on a null response', async () => {
    getAnswerPresentationsMock.mockResolvedValue(null)
    await useAnswerPresentationsStore.getState().load(SESSION)
    expect(useAnswerPresentationsStore.getState().loading).toBe(false)
    expect(useAnswerPresentationsStore.getState().rows).toEqual({})
  })
})

describe('answerPresentationsStore — generate', () => {
  it('runs the pass for one answer and applies its row', async () => {
    useAnswerPresentationsStore.setState({ sessionId: SESSION })
    const row = makeRow({ answer_id: 'a-1', created_at: '2026-12-13T12:00:00Z' })
    generateAnswerPresentationMock.mockResolvedValue({
      session_id: SESSION,
      presentations: [],
      presentation: row,
    })
    const applied = await useAnswerPresentationsStore.getState().generate('a-1')
    expect(generateAnswerPresentationMock).toHaveBeenCalledWith(SESSION, 'a-1')
    expect(applied).toEqual(row)
    const s = useAnswerPresentationsStore.getState()
    expect(s.rows['a-1']).toEqual(row)
    expect(s.generating['a-1']).toBeUndefined()
  })

  it('leaves other answers untouched (per-answer independence)', async () => {
    useAnswerPresentationsStore.setState({
      sessionId: SESSION,
      rows: { 'a-1': makeRow({ answer_id: 'a-1', html: '<p>one</p>' }), 'a-2': makeRow({ answer_id: 'a-2', html: '<p>two</p>' }) },
    })
    generateAnswerPresentationMock.mockResolvedValue({
      session_id: SESSION,
      presentations: [],
      presentation: makeRow({ answer_id: 'a-1', html: '<p>one-new</p>' }),
    })
    await useAnswerPresentationsStore.getState().generate('a-1')
    const s = useAnswerPresentationsStore.getState()
    expect(s.rows['a-1']?.html).toBe('<p>one-new</p>')
    expect(s.rows['a-2']?.html).toBe('<p>two</p>')
  })

  it('tracks generating and error state per answer', async () => {
    useAnswerPresentationsStore.setState({ sessionId: SESSION })
    let reject!: (err: Error) => void
    generateAnswerPresentationMock.mockReturnValue(new Promise((_, r) => { reject = r }))
    const pending = useAnswerPresentationsStore.getState().generate('a-1')
    expect(useAnswerPresentationsStore.getState().generating['a-1']).toBe(true)
    expect(useAnswerPresentationsStore.getState().generating['a-2']).toBeUndefined()
    reject(new Error('boom'))
    const applied = await pending
    expect(applied).toBeNull()
    const s = useAnswerPresentationsStore.getState()
    expect(s.generating['a-1']).toBeUndefined()
    expect(s.errors['a-1']).toBe('boom')
  })

  it('ignores a pass whose response lands after a session switch', async () => {
    useAnswerPresentationsStore.setState({ sessionId: SESSION })
    let resolve!: (v: unknown) => void
    generateAnswerPresentationMock.mockReturnValue(new Promise((r) => { resolve = r }))
    const pending = useAnswerPresentationsStore.getState().generate('a-1')
    useAnswerPresentationsStore.getState().reset()
    resolve({ session_id: SESSION, presentations: [], presentation: makeRow() })
    const applied = await pending
    expect(applied).toBeNull()
    expect(useAnswerPresentationsStore.getState().rows).toEqual({})
  })
})

describe('answerPresentationsStore — misc', () => {
  it('reset drops everything', () => {
    useAnswerPresentationsStore.setState({ sessionId: SESSION, rows: { a: makeRow() } })
    useAnswerPresentationsStore.getState().reset()
    const s = useAnswerPresentationsStore.getState()
    expect(s.sessionId).toBeNull()
    expect(s.rows).toEqual({})
  })

  it('maps category labels (always English) and secondary labels', () => {
    expect(answerCategoryLabel('status_report')).toBe('Status report')
    expect(answerCategoryLabel('unknown_token')).toBe('unknown_token')
    const row = makeRow({
      secondary_categories: [
        { category: 'diagram', sections: ['Chart'] },
        { category: 'explainer', sections: [] },
      ],
    })
    expect(answerSecondaryLabels(row)).toEqual(['Diagram', 'Explainer'])
  })

  it('builds and parses the virtual tab path', () => {
    expect(answerTabPath('answer-1')).toBe('c0wrk:answer:answer-1')
    expect(answerIdFromPath('c0wrk:answer:answer-1')).toBe('answer-1')
    expect(answerIdFromPath('elsewhere')).toBe('')
  })
})
