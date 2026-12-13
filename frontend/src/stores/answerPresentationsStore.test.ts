// @vitest-environment jsdom
// Tests for answerPresentationsStore — the per-session presentation slot
// (the promptSuggestionsStore single-slot pattern applied to ADR-154).
// Covers: load application + the immediate switch skeleton, the sequence
// guard (a stale in-flight response never overwrites a newer load; a
// response in flight across a reset or across the blackboard correlation
// read is discarded), the TASK CORRELATION (the row applies only when it
// belongs to the blackboard's final-answer task — a stale older-task row, a
// failed or absent blackboard read, a mid-read supersession all drop it),
// fail-open degradation (a null/mismatched response keeps the session's
// current row), the per-answer UI-state reset (a NEW task's row re-enters
// the progressive rhythm; a same-task regenerate keeps the view), the
// clearRow final-message reset (row dropped, session context kept, an
// in-flight manual pass superseded), the manual generate action (task-id
// resolution from the row and from the blackboard fallback, view flip on a
// generated pass, the decline contract, failure surfacing, switch/
// supersession guards), and the stable-selector contract (direct references
// or primitives — never a fresh allocation).

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const getAnswerPresentationMock = vi.hoisted(() => vi.fn())
const generateAnswerPresentationMock = vi.hoisted(() => vi.fn())
const getBlackboardStateMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/answerPresent', () => ({
  getAnswerPresentation: getAnswerPresentationMock,
  generateAnswerPresentation: generateAnswerPresentationMock,
}))
vi.mock('@/api/blackboard', () => ({
  getBlackboardState: getBlackboardStateMock,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn() },
}))

import {
  ANSWER_TAB_PREFIX,
  answerCategoryLabel,
  answerSecondaryLabels,
  answerTabPath,
  useAnswerPresentationError,
  useAnswerPresentationGenerating,
  useAnswerPresentationHidden,
  useAnswerPresentationRow,
  useAnswerPresentationView,
  useAnswerPresentationsStore,
} from './answerPresentationsStore'
import type { AnswerPresentationResponse, AnswerPresentationRow } from '@/api/answerPresent'

const SESSION = 'sess-1'
const OTHER = 'sess-2'

function makeRow(overrides: Partial<AnswerPresentationRow> = {}): AnswerPresentationRow {
  return {
    session_id: SESSION,
    task_id: 'task-1',
    category: 'status_report',
    secondary_categories: null,
    status: 'generated',
    html: '<p>done</p>',
    language: 'ru',
    input_tokens: 100,
    output_tokens: 20,
    created_at: '2026-12-13T10:00:00Z',
    ...overrides,
  }
}

function makeResponse(overrides: Partial<AnswerPresentationResponse> = {}): AnswerPresentationResponse {
  return {
    session_id: SESSION,
    presentation: makeRow(),
    ...overrides,
  }
}

const pristine = (): Partial<ReturnType<typeof useAnswerPresentationsStore.getState>> => ({
  sessionId: null,
  row: null,
  loading: false,
  generating: false,
  error: null,
  view: 'original',
  hidden: false,
  gateEnabled: false,
  gateLoaded: false,
})

describe('answerPresentationsStore', () => {
  beforeEach(() => {
    getAnswerPresentationMock.mockReset()
    generateAnswerPresentationMock.mockReset()
    getBlackboardStateMock.mockReset()
    // The load-path correlation's default blackboard: the final answer's
    // task matches makeRow()'s task-1 (tests override per case).
    getBlackboardStateMock.mockResolvedValue({ task_id: 'task-1' } as never)
    useAnswerPresentationsStore.setState(pristine())
  })

  describe('load', () => {
    it('applies a valid response (row, loading cleared)', async () => {
      const resp = makeResponse()
      getAnswerPresentationMock.mockResolvedValue(resp)
      await useAnswerPresentationsStore.getState().load(SESSION)
      const s = useAnswerPresentationsStore.getState()
      expect(getAnswerPresentationMock).toHaveBeenCalledWith(SESSION)
      expect(s.sessionId).toBe(SESSION)
      expect(s.row).toBe(resp.presentation)
      expect(s.loading).toBe(false)
    })

    it('accepts a presentation-less response (null row is a valid state)', async () => {
      getAnswerPresentationMock.mockResolvedValue(makeResponse({ presentation: null }))
      await useAnswerPresentationsStore.getState().load(SESSION)
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(SESSION)
      expect(s.row).toBeNull()
      expect(s.loading).toBe(false)
    })

    it('clears the outgoing session row immediately on a switch (skeleton)', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().load(SESSION)
      expect(useAnswerPresentationsStore.getState().row).not.toBeNull()

      // Switching sets the skeleton synchronously — before the fetch lands.
      const pending = new Promise<AnswerPresentationResponse | null>(() => {})
      getAnswerPresentationMock.mockReturnValueOnce(pending)
      void useAnswerPresentationsStore.getState().load(OTHER)
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(OTHER)
      expect(s.row).toBeNull()
      expect(s.loading).toBe(true)
      expect(s.generating).toBe(false)
      expect(s.error).toBeNull()
      expect(s.view).toBe('original')
      expect(s.hidden).toBe(false)
    })

    it('drops a stale in-flight response (sequence guard: newest load wins)', async () => {
      // The winning load's row (task-b) must correlate against the OTHER
      // session's blackboard task.
      getBlackboardStateMock.mockResolvedValueOnce({ task_id: 'task-b' } as never)
      let resolveA!: (v: AnswerPresentationResponse | null) => void
      getAnswerPresentationMock.mockImplementationOnce(() => new Promise((res) => { resolveA = res }))
      const p1 = useAnswerPresentationsStore.getState().load(SESSION)

      const respB = makeResponse({ session_id: OTHER, presentation: makeRow({ session_id: OTHER, task_id: 'task-b' }) })
      getAnswerPresentationMock.mockResolvedValueOnce(respB)
      const p2 = useAnswerPresentationsStore.getState().load(OTHER)

      resolveA(makeResponse()) // lands AFTER load(OTHER) started — stale
      await p1
      await p2

      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(OTHER)
      expect(s.row).toBe(respB.presentation)
      expect(s.loading).toBe(false)
    })

    it('fails open on a null response after a switch (empty skeleton stands)', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(null)
      await useAnswerPresentationsStore.getState().load(SESSION)
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(SESSION)
      expect(s.row).toBeNull()
      expect(s.loading).toBe(false)
    })

    it('keeps the current row when a same-session refetch fails (no blanking)', async () => {
      const resp = makeResponse()
      getAnswerPresentationMock.mockResolvedValueOnce(resp)
      await useAnswerPresentationsStore.getState().load(SESSION)

      getAnswerPresentationMock.mockResolvedValueOnce(null)
      await useAnswerPresentationsStore.getState().refetch()
      const s = useAnswerPresentationsStore.getState()
      expect(s.row).toBe(resp.presentation)
      expect(s.loading).toBe(false)
    })

    it('drops a response that echoes another session id', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse({ session_id: OTHER }))
      await useAnswerPresentationsStore.getState().load(SESSION)
      const s = useAnswerPresentationsStore.getState()
      expect(s.row).toBeNull()
      expect(s.loading).toBe(false)
    })

    it("resets the per-answer UI state when a NEW task's row lands (progressive rhythm)", async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().load(SESSION)
      useAnswerPresentationsStore.getState().setView('formatted')
      useAnswerPresentationsStore.getState().hide() // hide() also resets view — set it back
      useAnswerPresentationsStore.setState({ hidden: false, view: 'formatted' })

      // A new task's presentation: back to the original half, un-hidden.
      // Its row (task-2) correlates against the new final-answer task.
      getBlackboardStateMock.mockResolvedValueOnce({ task_id: 'task-2' } as never)
      const fresh = makeResponse({ presentation: makeRow({ task_id: 'task-2', created_at: '2026-12-13T11:00:00Z' }) })
      getAnswerPresentationMock.mockResolvedValueOnce(fresh)
      await useAnswerPresentationsStore.getState().refetch()
      const s = useAnswerPresentationsStore.getState()
      expect(s.row).toBe(fresh.presentation)
      expect(s.view).toBe('original')
      expect(s.hidden).toBe(false)
    })

    it('keeps the view when the SAME task row lands again (a regenerate refresh)', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().load(SESSION)
      useAnswerPresentationsStore.getState().setView('formatted')

      const fresh = makeResponse({ presentation: makeRow({ created_at: '2026-12-13T11:30:00Z' }) })
      getAnswerPresentationMock.mockResolvedValueOnce(fresh)
      await useAnswerPresentationsStore.getState().refetch()
      const s = useAnswerPresentationsStore.getState()
      expect(s.row).toBe(fresh.presentation)
      expect(s.view).toBe('formatted')
    })
  })

  describe('task correlation (the row belongs to the final answer\'s task)', () => {
    it('drops a row whose task is not the blackboard\'s final-answer task (a stale older-task row)', async () => {
      // The newest task's pass auto-skipped or failed fail-open: the
      // session's latest row belongs to the PREVIOUS task — it must never
      // render under the new final answer.
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      getBlackboardStateMock.mockResolvedValueOnce({ task_id: 'task-9' } as never)
      await useAnswerPresentationsStore.getState().load(SESSION)
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(SESSION)
      expect(s.row).toBeNull()
      expect(s.loading).toBe(false)
    })

    it('drops the row when the blackboard read fails (the fail-safe direction)', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      getBlackboardStateMock.mockRejectedValueOnce(new Error('manager not ready'))
      await useAnswerPresentationsStore.getState().load(SESSION)
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(SESSION)
      expect(s.row).toBeNull()
      expect(s.loading).toBe(false)
    })

    it('drops the row when the blackboard state is absent', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      getBlackboardStateMock.mockResolvedValueOnce(null)
      await useAnswerPresentationsStore.getState().load(SESSION)
      expect(useAnswerPresentationsStore.getState().row).toBeNull()
    })

    it('drops the apply when a newer load supersedes the correlation read mid-flight', async () => {
      // p1's row response landed and its blackboard correlation read is IN
      // FLIGHT when a second load starts — the first load's apply must be
      // discarded (the seq re-check after the second await).
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      let resolveBB!: (v: unknown) => void
      getBlackboardStateMock.mockImplementationOnce(() => new Promise((res) => { resolveBB = res }))
      const p1 = useAnswerPresentationsStore.getState().load(SESSION)
      // Let p1's row-await continuation run so its correlation read (the
      // pending blackboard promise) actually starts BEFORE the second load.
      await Promise.resolve()
      expect(resolveBB).toBeInstanceOf(Function)

      const respB = makeResponse({ session_id: OTHER, presentation: makeRow({ session_id: OTHER, task_id: 'task-b' }) })
      getAnswerPresentationMock.mockResolvedValueOnce(respB)
      getBlackboardStateMock.mockResolvedValueOnce({ task_id: 'task-b' } as never)
      const p2 = useAnswerPresentationsStore.getState().load(OTHER)

      resolveBB({ task_id: 'task-1' }) // the superseded load's correlation answer
      await p1
      await p2

      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(OTHER)
      expect(s.row).toBe(respB.presentation)
    })
  })

  describe('clearRow (the final-message identity change)', () => {
    it('drops the row but keeps the session context (the event refetch can still land)', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().load(SESSION)
      useAnswerPresentationsStore.getState().setView('formatted')
      useAnswerPresentationsStore.setState({ hidden: true })

      useAnswerPresentationsStore.getState().clearRow()
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(SESSION)
      expect(s.row).toBeNull()
      expect(s.view).toBe('original')
      expect(s.hidden).toBe(false)
      expect(s.loading).toBe(false)
      expect(s.error).toBeNull()

      // The slot stays live for the new task's row: the answer_presentation
      // event refetch lands it through the same session context.
      getAnswerPresentationMock.mockResolvedValueOnce(
        makeResponse({ presentation: makeRow({ task_id: 'task-2' }) }),
      )
      getBlackboardStateMock.mockResolvedValueOnce({ task_id: 'task-2' } as never)
      await useAnswerPresentationsStore.getState().refetch()
      expect(useAnswerPresentationsStore.getState().row?.task_id).toBe('task-2')
    })

    it('supersedes an in-flight manual pass (its row belongs to the OLD task)', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().load(SESSION)

      let resolvePass!: (v: AnswerPresentationResponse) => void
      generateAnswerPresentationMock.mockImplementationOnce(() => new Promise((res) => { resolvePass = res }))
      const pending = useAnswerPresentationsStore.getState().generate()
      expect(useAnswerPresentationsStore.getState().generating).toBe(true)

      // A new final assistant message lands while the pass is in flight.
      useAnswerPresentationsStore.getState().clearRow()
      expect(useAnswerPresentationsStore.getState().generating).toBe(false)

      resolvePass(makeResponse({ presentation: makeRow({ created_at: '2026-12-13T12:00:00Z' }) }))
      await pending
      const s = useAnswerPresentationsStore.getState()
      expect(s.row).toBeNull() // the superseded pass's row never applies
      expect(s.error).toBeNull()
      expect(s.generating).toBe(false)
    })
  })

  describe('refetch', () => {
    it('re-loads the stored session context', async () => {
      useAnswerPresentationsStore.setState({ ...pristine(), sessionId: SESSION })
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().refetch()
      expect(getAnswerPresentationMock).toHaveBeenCalledWith(SESSION)
    })

    it('is a no-op without a loaded session', async () => {
      await useAnswerPresentationsStore.getState().refetch()
      expect(getAnswerPresentationMock).not.toHaveBeenCalled()
    })
  })

  describe('reset', () => {
    it('drops the slot entirely', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().load(SESSION)
      useAnswerPresentationsStore.getState().reset()
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBeNull()
      expect(s.row).toBeNull()
      expect(s.loading).toBe(false)
      expect(s.generating).toBe(false)
      expect(s.error).toBeNull()
      expect(s.view).toBe('original')
      expect(s.hidden).toBe(false)
    })

    it('discards a load response that lands after the reset (loadSeq guard)', async () => {
      let resolveLoad!: (v: AnswerPresentationResponse | null) => void
      getAnswerPresentationMock.mockImplementationOnce(() => new Promise((res) => { resolveLoad = res }))
      const pending = useAnswerPresentationsStore.getState().load(SESSION)
      useAnswerPresentationsStore.getState().reset()
      expect(useAnswerPresentationsStore.getState().sessionId).toBeNull()

      resolveLoad(makeResponse())
      await pending
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBeNull()
      expect(s.row).toBeNull()

      // The unconditional bump must not wedge later loads: a fresh load
      // after the reset applies normally.
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().load(SESSION)
      expect(useAnswerPresentationsStore.getState().row).not.toBeNull()
    })

    it('is a reference-stable no-op when already pristine', () => {
      useAnswerPresentationsStore.setState(pristine())
      const before = useAnswerPresentationsStore.getState()
      useAnswerPresentationsStore.getState().reset()
      expect(useAnswerPresentationsStore.getState()).toBe(before)
    })
  })

  describe('view / hidden', () => {
    it('setView switches the half; unchanged set is a reference-stable no-op', () => {
      useAnswerPresentationsStore.setState({ ...pristine(), sessionId: SESSION })
      useAnswerPresentationsStore.getState().setView('formatted')
      expect(useAnswerPresentationsStore.getState().view).toBe('formatted')

      const before = useAnswerPresentationsStore.getState()
      useAnswerPresentationsStore.getState().setView('formatted')
      expect(useAnswerPresentationsStore.getState()).toBe(before)
    })

    it('hide dismisses the presentation and restores the original half', () => {
      useAnswerPresentationsStore.setState({ ...pristine(), sessionId: SESSION, view: 'formatted' })
      useAnswerPresentationsStore.getState().hide()
      const s = useAnswerPresentationsStore.getState()
      expect(s.hidden).toBe(true)
      expect(s.view).toBe('original')
    })
  })

  describe('generate', () => {
    it('reuses the row task id when a row exists (the regenerate path)', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse())
      await useAnswerPresentationsStore.getState().load(SESSION)
      // The load-path correlation consumed the blackboard read; generate()
      // itself must not consult it again when the row exists.
      getBlackboardStateMock.mockClear()

      const fresh = makeResponse({ presentation: makeRow({ created_at: '2026-12-13T12:00:00Z' }) })
      generateAnswerPresentationMock.mockResolvedValue(fresh)
      await useAnswerPresentationsStore.getState().generate()

      expect(generateAnswerPresentationMock).toHaveBeenCalledWith(SESSION, 'task-1')
      expect(getBlackboardStateMock).not.toHaveBeenCalled()
      const s = useAnswerPresentationsStore.getState()
      expect(s.row).toBe(fresh.presentation)
      expect(s.generating).toBe(false)
      expect(s.error).toBeNull()
      expect(s.view).toBe('formatted') // the user asked for the presentation
    })

    it('resolves the task id from the blackboard state when no row exists', async () => {
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse({ presentation: null }))
      await useAnswerPresentationsStore.getState().load(SESSION)

      getBlackboardStateMock.mockResolvedValue({ task_id: 'task-9' } as never)
      const resp = makeResponse({ presentation: makeRow({ task_id: 'task-9' }) })
      generateAnswerPresentationMock.mockResolvedValue(resp)
      await useAnswerPresentationsStore.getState().generate()

      expect(getBlackboardStateMock).toHaveBeenCalledWith(SESSION)
      expect(generateAnswerPresentationMock).toHaveBeenCalledWith(SESSION, 'task-9')
      expect(useAnswerPresentationsStore.getState().row).toBe(resp.presentation)
    })

    it('keeps the original half on a declined pass (markdown remains the surface)', async () => {
      useAnswerPresentationsStore.setState({ ...pristine(), sessionId: SESSION })
      getBlackboardStateMock.mockResolvedValue({ task_id: 'task-9' } as never)
      generateAnswerPresentationMock.mockResolvedValue(
        makeResponse({ presentation: makeRow({ status: 'declined', category: 'prose', html: '' }) }),
      )
      await useAnswerPresentationsStore.getState().generate()
      const s = useAnswerPresentationsStore.getState()
      expect(s.row?.status).toBe('declined')
      expect(s.view).toBe('original')
    })

    it('surfaces a failure through the error flag (never a throw)', async () => {
      useAnswerPresentationsStore.setState({ ...pristine(), sessionId: SESSION })
      getBlackboardStateMock.mockResolvedValue({ task_id: 'task-9' } as never)
      generateAnswerPresentationMock.mockRejectedValue(new Error('answer presentation is disabled'))
      await useAnswerPresentationsStore.getState().generate()
      const s = useAnswerPresentationsStore.getState()
      expect(s.generating).toBe(false)
      expect(s.error).toBe('answer presentation is disabled')
    })

    it('errors when no finished task can be resolved', async () => {
      useAnswerPresentationsStore.setState({ ...pristine(), sessionId: SESSION })
      getBlackboardStateMock.mockResolvedValue(null)
      await useAnswerPresentationsStore.getState().generate()
      const s = useAnswerPresentationsStore.getState()
      expect(generateAnswerPresentationMock).not.toHaveBeenCalled()
      expect(s.error).toContain('no finished task')
      expect(s.generating).toBe(false)
    })

    it('drops the response when the session switched mid-pass (no cross-session leak)', async () => {
      useAnswerPresentationsStore.setState({ ...pristine(), sessionId: SESSION })
      getBlackboardStateMock.mockResolvedValue({ task_id: 'task-9' } as never)
      let resolveGen!: (v: AnswerPresentationResponse) => void
      generateAnswerPresentationMock.mockImplementationOnce(() => new Promise((res) => { resolveGen = res }))
      const pending = useAnswerPresentationsStore.getState().generate()
      expect(useAnswerPresentationsStore.getState().generating).toBe(true)

      // The user switches sessions while the pass runs.
      getAnswerPresentationMock.mockResolvedValueOnce(makeResponse({ session_id: OTHER, presentation: null }))
      await useAnswerPresentationsStore.getState().load(OTHER)

      resolveGen(makeResponse({ presentation: makeRow({ created_at: '2026-12-13T13:00:00Z' }) }))
      await pending
      const s = useAnswerPresentationsStore.getState()
      expect(s.sessionId).toBe(OTHER)
      expect(s.row).toBeNull() // the old session's row never applied
      expect(s.generating).toBe(false)
    })

    it('drops the response when a newer pass supersedes it', async () => {
      useAnswerPresentationsStore.setState({ ...pristine(), sessionId: SESSION })
      getBlackboardStateMock.mockResolvedValue({ task_id: 'task-9' } as never)
      let resolveFirst!: (v: AnswerPresentationResponse) => void
      generateAnswerPresentationMock.mockImplementationOnce(() => new Promise((res) => { resolveFirst = res }))
      const first = useAnswerPresentationsStore.getState().generate()

      const second = makeResponse({ presentation: makeRow({ task_id: 'task-9', created_at: '2026-12-13T14:00:00Z' }) })
      generateAnswerPresentationMock.mockResolvedValueOnce(second)
      await useAnswerPresentationsStore.getState().generate()

      resolveFirst(makeResponse({ presentation: makeRow({ created_at: '2026-12-13T13:30:00Z' }) }))
      await first
      const s = useAnswerPresentationsStore.getState()
      expect(s.row).toBe(second.presentation)
    })

    it('is a no-op without a loaded session', async () => {
      await useAnswerPresentationsStore.getState().generate()
      expect(generateAnswerPresentationMock).not.toHaveBeenCalled()
    })
  })

  describe('setGate', () => {
    it('records the own flag and the loaded marker', () => {
      useAnswerPresentationsStore.getState().setGate(true, true)
      expect(useAnswerPresentationsStore.getState().gateEnabled).toBe(true)
      expect(useAnswerPresentationsStore.getState().gateLoaded).toBe(true)
    })
  })
})

describe('answerPresentationsStore helpers', () => {
  it('answerTabPath composes the c0wrk:answer:<task_id> path', () => {
    expect(answerTabPath('task-42')).toBe(`${ANSWER_TAB_PREFIX}task-42`)
  })

  it('answerCategoryLabel renders the chip label in the answer language', () => {
    expect(answerCategoryLabel('status_report', 'ru')).toBe('Отчёт')
    expect(answerCategoryLabel('comparison', 'ru')).toBe('Сравнение')
    expect(answerCategoryLabel('diagram', 'ru')).toBe('Диаграмма')
    expect(answerCategoryLabel('status_report', 'en')).toBe('Status report')
    expect(answerCategoryLabel('comparison', 'en')).toBe('Comparison')
    expect(answerCategoryLabel('diagram', 'en')).toBe('Diagram')
    // Unknown language falls to English; unknown category falls to the raw token.
    expect(answerCategoryLabel('plan', 'de')).toBe('Plan')
    expect(answerCategoryLabel('novelty', 'ru')).toBe('novelty')
  })

  it('maps the eight v1 category tokens (diagram in, mixed out)', () => {
    for (const token of [
      'comparison',
      'plan',
      'status_report',
      'explainer',
      'code_findings',
      'data_table',
      'diagram',
      'prose',
    ]) {
      // A mapped token localizes (never falls to the raw token).
      expect(answerCategoryLabel(token, 'ru')).not.toBe(token)
      expect(answerCategoryLabel(token, 'en')).not.toBe(token)
    }
    // mixed was retired from the backend's token set: no label, the raw
    // token stands (honest, never a guess).
    expect(answerCategoryLabel('mixed', 'ru')).toBe('mixed')
    expect(answerCategoryLabel('mixed', 'en')).toBe('mixed')
  })

  it('answerSecondaryLabels renders one label per assignment, in the row language and order', () => {
    const row = makeRow({
      category: 'status_report',
      secondary_categories: [
        { category: 'diagram', sections: ['Chart'] },
        { category: 'explainer', sections: [] },
      ],
    })
    expect(answerSecondaryLabels(row)).toEqual(['Диаграмма', 'Объяснение'])
    // The sections never ride the chip labels — categories only, in order.
  })

  it('answerSecondaryLabels is empty for null secondaries and localizes in English', () => {
    expect(answerSecondaryLabels(makeRow({ secondary_categories: null }))).toEqual([])
    expect(
      answerSecondaryLabels(
        makeRow({
          language: 'en',
          secondary_categories: [{ category: 'diagram', sections: [] }],
        }),
      ),
    ).toEqual(['Diagram'])
    // An unknown secondary token falls to the raw token (the primary's rule).
    expect(
      answerSecondaryLabels(
        makeRow({ secondary_categories: [{ category: 'novelty', sections: [] }] }),
      ),
    ).toEqual(['novelty'])
  })
})

describe('answerPresentationsStore selectors', () => {
  // Harness pattern (see promptSuggestionsStore.test.ts): render the selector
  // hooks through a minimal component and capture their results per render.
  let container: HTMLDivElement
  let root: Root
  const seen: unknown[] = []
  const last = (): unknown => seen[seen.length - 1]

  function renderHarness(id: string | null, hook: (s: string | null) => unknown): void {
    if (root) {
      act(() => { root!.unmount() })
    }
    container.remove()
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    seen.length = 0
    act(() => {
      root.render(createElement(() => {
        seen.push(hook(id))
        return null
      }))
    })
  }

  beforeEach(() => {
    useAnswerPresentationsStore.setState(pristine())
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => { root.unmount() })
    container.remove()
  })

  it('guards every selector on the session identity (a foreign snapshot is neutral)', () => {
    const row = makeRow()
    useAnswerPresentationsStore.setState({
      ...pristine(),
      sessionId: SESSION,
      row,
      view: 'formatted',
      generating: true,
      error: 'boom',
      hidden: true,
    })

    renderHarness(OTHER, useAnswerPresentationRow)
    expect(last()).toBeNull()
    renderHarness(OTHER, useAnswerPresentationView)
    expect(last()).toBe('original')
    renderHarness(OTHER, useAnswerPresentationGenerating)
    expect(last()).toBe(false)
    renderHarness(OTHER, useAnswerPresentationError)
    expect(last()).toBeNull()
    renderHarness(OTHER, useAnswerPresentationHidden)
    expect(last()).toBe(false)

    renderHarness(SESSION, useAnswerPresentationRow)
    expect(last()).toBe(row) // direct reference — no fresh allocation
  })

  it('returns the neutral values for a null session', () => {
    renderHarness(null, useAnswerPresentationRow)
    expect(last()).toBeNull()
    renderHarness(null, useAnswerPresentationView)
    expect(last()).toBe('original')
  })
})
