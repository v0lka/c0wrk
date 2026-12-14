// @vitest-environment jsdom
// Tests for useAnswerPresentationsSync — every refetch trigger of the
// answerPresentationsStore: the once gate read (GetConfig → the own flag,
// fail-closed on error, idempotent across remounts through gateLoaded),
// session switch / null-session teardown through the load effect, and the
// session-scoped `answer_presentation` event → refetch. Malformed payloads
// are dropped at the boundary; the hook never applies the event's raw row.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const getAnswerPresentationsMock = vi.hoisted(() => vi.fn())
const getConfigMock = vi.hoisted(() => vi.fn())
const runtimeHandlers = vi.hoisted(() => new Map<string, Array<(data: unknown) => void>>())
const reportDroppedEventMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/runtime', () => ({
  onSessionEvent: (sessionId: string, event: string, cb: (data: unknown) => void) => {
    const key = `${sessionId}:${event}`
    const list = runtimeHandlers.get(key) ?? []
    list.push(cb)
    runtimeHandlers.set(key, list)
    return () => {
      runtimeHandlers.set(key, (runtimeHandlers.get(key) ?? []).filter(fn => fn !== cb))
    }
  },
  reportDroppedEvent: reportDroppedEventMock,
}))
vi.mock('@/api/answerPresent', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/answerPresent')>()
  return { ...actual, getAnswerPresentations: getAnswerPresentationsMock }
})
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn() },
}))
vi.mock('@/api/config', () => ({
  getConfig: getConfigMock,
}))

import { useAnswerPresentationsSync } from '@/hooks/useAnswerPresentationsSync'
import { useAnswerPresentationsStore } from '@/stores/answerPresentationsStore'
import { logger } from '@/lib/logger'
import type { AnswerPresentationResponse, AnswerPresentationRow } from '@/api/answerPresent'

const SESSION = 'sess-1'
const OTHER = 'sess-2'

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

function makeResponse(overrides: Partial<AnswerPresentationResponse> = {}): AnswerPresentationResponse {
  return {
    session_id: SESSION,
    presentations: [makeRow()],
    presentation: null,
    ...overrides,
  }
}

let container: HTMLDivElement
let root: Root

function Harness({ sessionId }: { sessionId: string | null }): null {
  useAnswerPresentationsSync(sessionId)
  return null
}

function emit(sessionId: string, data: unknown): void {
  act(() => {
    for (const cb of runtimeHandlers.get(`${sessionId}:answer_presentation`) ?? []) {
      cb(data)
    }
  })
}

const flush = async (): Promise<void> => { await act(async () => {}) }

beforeEach(() => {
  getAnswerPresentationsMock.mockReset()
  getAnswerPresentationsMock.mockResolvedValue(makeResponse())
  getConfigMock.mockReset()
  getConfigMock.mockResolvedValue({ answer_presentation: { enabled: true } })
  reportDroppedEventMock.mockClear()
  runtimeHandlers.clear()
  useAnswerPresentationsStore.setState({
    sessionId: null,
    rows: {},
    loading: false,
    generating: {},
    errors: {},
    gateEnabled: false,
    gateLoaded: false,
  })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => { root.unmount() })
  container.remove()
})

describe('useAnswerPresentationsSync', () => {
  it('reads the own gate once and applies it', async () => {
    act(() => { root.render(createElement(Harness, { sessionId: SESSION })) })
    await flush()
    expect(getConfigMock).toHaveBeenCalledTimes(1)
    expect(useAnswerPresentationsStore.getState().gateEnabled).toBe(true)
    expect(useAnswerPresentationsStore.getState().gateLoaded).toBe(true)
  })

  it('fails closed and retries on remount when the gate read fails', async () => {
    getConfigMock.mockRejectedValueOnce(new Error('boom'))
    act(() => { root.render(createElement(Harness, { sessionId: SESSION })) })
    await flush()
    expect(useAnswerPresentationsStore.getState().gateEnabled).toBe(false)
    expect(useAnswerPresentationsStore.getState().gateLoaded).toBe(false)
    expect(logger.error).toHaveBeenCalled()

    act(() => { root.unmount() })
    root = createRoot(container)
    act(() => { root.render(createElement(Harness, { sessionId: SESSION })) })
    await flush()
    expect(getConfigMock).toHaveBeenCalledTimes(2)
    expect(useAnswerPresentationsStore.getState().gateEnabled).toBe(true)
  })

  it('loads the session rows on mount and indexes them by answer id', async () => {
    getAnswerPresentationsMock.mockResolvedValue(
      makeResponse({ presentations: [makeRow({ answer_id: 'a-1' }), makeRow({ answer_id: 'a-2' })] }),
    )
    act(() => { root.render(createElement(Harness, { sessionId: SESSION })) })
    await flush()
    expect(getAnswerPresentationsMock).toHaveBeenCalledWith(SESSION)
    const { sessionId, rows } = useAnswerPresentationsStore.getState()
    expect(sessionId).toBe(SESSION)
    expect(Object.keys(rows).sort()).toEqual(['a-1', 'a-2'])
  })

  it('reloads on session switch and resets on a null session', async () => {
    act(() => { root.render(createElement(Harness, { sessionId: SESSION })) })
    await flush()
    expect(getAnswerPresentationsMock).toHaveBeenLastCalledWith(SESSION)

    act(() => { root.render(createElement(Harness, { sessionId: OTHER })) })
    await flush()
    expect(getAnswerPresentationsMock).toHaveBeenLastCalledWith(OTHER)

    act(() => { root.render(createElement(Harness, { sessionId: null })) })
    expect(useAnswerPresentationsStore.getState().sessionId).toBeNull()
    expect(useAnswerPresentationsStore.getState().rows).toEqual({})
  })

  it('refetches on the session-scoped answer_presentation event', async () => {
    act(() => { root.render(createElement(Harness, { sessionId: SESSION })) })
    await flush()
    getAnswerPresentationsMock.mockClear()
    emit(SESSION, { session_id: SESSION, presentation: makeRow({ answer_id: 'a-9' }) })
    await flush()
    expect(getAnswerPresentationsMock).toHaveBeenCalledWith(SESSION)
  })

  it('drops malformed payloads and ignores events for other sessions', async () => {
    act(() => { root.render(createElement(Harness, { sessionId: SESSION })) })
    await flush()
    getAnswerPresentationsMock.mockClear()

    emit(SESSION, { session_id: 7 })
    await flush()
    expect(reportDroppedEventMock).toHaveBeenCalled()
    expect(getAnswerPresentationsMock).not.toHaveBeenCalled()

    emit(OTHER, { session_id: OTHER, presentation: null })
    await flush()
    expect(getAnswerPresentationsMock).not.toHaveBeenCalled()
  })
})
