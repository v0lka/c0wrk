// @vitest-environment jsdom
// Tests for useAnswerPresentationsSync — every refetch trigger of the
// answerPresentationsStore: the once gate read (GetConfig → the own flag,
// fail-closed on error, idempotent across remounts through gateLoaded),
// session switch / null-session teardown through the load effect, the
// final-assistant-message identity change (a new answer clears the row —
// it belonged to the previous message's task; the mount value is not a
// change), and the session-scoped `answer_presentation` event → refetch.
// Malformed payloads are dropped at the boundary; the hook never applies
// the event's raw row.
//
// Follows the createRoot + jsdom harness pattern (see
// usePromptSuggestionsSync.test.tsx).

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const getAnswerPresentationMock = vi.hoisted(() => vi.fn())
const getConfigMock = vi.hoisted(() => vi.fn())
const getBlackboardStateMock = vi.hoisted(() => vi.fn())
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
  // Keep the REAL boundary guards (isAnswerPresentationRow and friends) —
  // types/events imports them for the answer_presentation payload guard, and
  // only the RPC wrappers are mocked here.
  const actual = await importOriginal<typeof import('@/api/answerPresent')>()
  return { ...actual, getAnswerPresentation: getAnswerPresentationMock }
})
vi.mock('@/api/blackboard', () => ({
  getBlackboardState: getBlackboardStateMock,
}))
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
    task_id: 'task-1',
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
    presentation: makeRow(),
    ...overrides,
  }
}

let container: HTMLDivElement
let root: Root

function Harness({ sessionId, finalAssistantId }: { sessionId: string | null; finalAssistantId?: string | null }): null {
  useAnswerPresentationsSync(sessionId, finalAssistantId ?? null)
  return null
}

function emit(sessionId: string, data: unknown): void {
  act(() => {
    for (const cb of runtimeHandlers.get(`${sessionId}:answer_presentation`) ?? []) {
      cb(data)
    }
  })
}

/** Flush the un-awaited load/refetch promises (act drains microtasks). */
const flush = async (): Promise<void> => { await act(async () => {}) }

beforeEach(() => {
  getAnswerPresentationMock.mockReset()
  getAnswerPresentationMock.mockResolvedValue(makeResponse())
  getConfigMock.mockReset()
  getConfigMock.mockResolvedValue({ answer_presentation: { enabled: true } })
  // The load-path correlation's default blackboard: the final answer's
  // task matches makeRow()'s task-1 (tests override per case).
  getBlackboardStateMock.mockReset()
  getBlackboardStateMock.mockResolvedValue({ task_id: 'task-1' } as never)
  reportDroppedEventMock.mockClear()
  runtimeHandlers.clear()
  useAnswerPresentationsStore.setState({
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

  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => { root.unmount() })
  container.remove()
})

describe('useAnswerPresentationsSync gate read', () => {
  it('reads the own flag from GetConfig once (idempotent across remounts)', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    expect(getConfigMock).toHaveBeenCalledTimes(1)
    expect(useAnswerPresentationsStore.getState().gateEnabled).toBe(true)
    expect(useAnswerPresentationsStore.getState().gateLoaded).toBe(true)

    // A remount (tab switch) must not re-read the config.
    await act(async () => {
      root.render(createElement(Harness, { sessionId: OTHER }))
    })
    expect(getConfigMock).toHaveBeenCalledTimes(1)
  })

  it('treats an absent answer_presentation block as OFF (the plain-bool default)', async () => {
    getConfigMock.mockResolvedValueOnce({})
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    expect(useAnswerPresentationsStore.getState().gateEnabled).toBe(false)
    expect(useAnswerPresentationsStore.getState().gateLoaded).toBe(true)
  })

  it('fails closed on a config read failure and retries on remount', async () => {
    getConfigMock.mockRejectedValueOnce(new Error('rpc down'))
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    expect(useAnswerPresentationsStore.getState().gateEnabled).toBe(false)
    expect(useAnswerPresentationsStore.getState().gateLoaded).toBe(false)

    // A REMOUNT (the hook unmounts and mounts again — a tab switch remounts
    // ChatArea): the gateLoaded marker is false, so the read retries.
    act(() => { root.unmount() })
    container.remove()
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    getConfigMock.mockResolvedValueOnce({ answer_presentation: { enabled: true } })
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    expect(getConfigMock).toHaveBeenCalledTimes(2)
    expect(useAnswerPresentationsStore.getState().gateEnabled).toBe(true)
  })
})

describe('useAnswerPresentationsSync session lifecycle', () => {
  it('loads on mount with the active session', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    expect(getAnswerPresentationMock).toHaveBeenCalledWith(SESSION)
    expect(useAnswerPresentationsStore.getState().sessionId).toBe(SESSION)
    expect(useAnswerPresentationsStore.getState().row).not.toBeNull()
  })

  it('refetches on a session switch (and skeletons the outgoing row)', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    expect(useAnswerPresentationsStore.getState().row).not.toBeNull()

    getAnswerPresentationMock.mockResolvedValueOnce(makeResponse({ session_id: OTHER, presentation: null }))
    await act(async () => {
      root.render(createElement(Harness, { sessionId: OTHER }))
    })
    expect(getAnswerPresentationMock).toHaveBeenCalledWith(OTHER)
    expect(useAnswerPresentationsStore.getState().sessionId).toBe(OTHER)
  })

  it('resets the store when the session goes null (switch to none / delete of the active session)', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    expect(useAnswerPresentationsStore.getState().sessionId).toBe(SESSION)

    await act(async () => {
      root.render(createElement(Harness, { sessionId: null }))
    })
    const s = useAnswerPresentationsStore.getState()
    expect(s.sessionId).toBeNull()
    expect(s.row).toBeNull()
    expect(getAnswerPresentationMock).toHaveBeenCalledTimes(1) // no fetch for null
  })

  it('unsubscribes the old session when switching (its events reach no handler)', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    expect((runtimeHandlers.get(`${SESSION}:answer_presentation`) ?? []).length).toBeGreaterThan(0)

    // The default mock answer still echoes sess-1 while the hook loads
    // sess-2 — the store drops it at the identity check. The deliberate
    // failure-path diagnostic is intercepted and asserted at its source.
    vi.mocked(logger.warn).mockClear()
    await act(async () => {
      root.render(createElement(Harness, { sessionId: OTHER }))
    })
    expect(vi.mocked(logger.warn)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(logger.warn).mock.calls[0]?.[0]).toContain('response session mismatch')
    expect((runtimeHandlers.get(`${SESSION}:answer_presentation`) ?? []).length).toBe(0)
    expect((runtimeHandlers.get(`${OTHER}:answer_presentation`) ?? []).length).toBeGreaterThan(0)
  })
})

describe('useAnswerPresentationsSync event', () => {
  it('refetches (never applies the payload) on a valid answer_presentation event', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    const fetches = getAnswerPresentationMock.mock.calls.length

    const fresh = makeResponse({ presentation: makeRow({ created_at: '2026-12-13T11:00:00Z' }) })
    getAnswerPresentationMock.mockResolvedValueOnce(fresh)
    emit(SESSION, { session_id: SESSION, presentation: makeRow({ created_at: '2026-12-13T11:00:00Z' }) })
    await flush()

    // The handler REFETCHED through the RPC instead of applying the event's row.
    expect(getAnswerPresentationMock.mock.calls.length).toBe(fetches + 1)
    expect(useAnswerPresentationsStore.getState().row).toBe(fresh.presentation)
  })

  it('ignores an event whose payload names another session', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    const fetches = getAnswerPresentationMock.mock.calls.length
    emit(SESSION, { session_id: OTHER, presentation: makeRow() })
    await flush()
    expect(getAnswerPresentationMock.mock.calls.length).toBe(fetches)
  })

  it('drops malformed payloads at the boundary (reportDroppedEvent, no refetch)', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION }))
    })
    const fetches = getAnswerPresentationMock.mock.calls.length

    emit(SESSION, null)
    emit(SESSION, 'answer_presentation')
    emit(SESSION, { session_id: SESSION }) // missing presentation
    emit(SESSION, { session_id: SESSION, presentation: null }) // null row: malformed emission
    emit(SESSION, { session_id: SESSION, presentation: { session_id: SESSION, task_id: 42 } }) // non-string field
    await flush()

    expect(getAnswerPresentationMock.mock.calls.length).toBe(fetches)
    expect(reportDroppedEventMock).toHaveBeenCalledTimes(5)
  })

  it('subscribes no event when there is no active session', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: null }))
    })
    expect((runtimeHandlers.get(`${SESSION}:answer_presentation`) ?? []).length).toBe(0)
  })
})

describe('useAnswerPresentationsSync final-message change', () => {
  it('clears the row when the final assistant message identity changes (a new answer landed)', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION, finalAssistantId: 'msg-1' }))
    })
    expect(useAnswerPresentationsStore.getState().row).not.toBeNull()

    // A new final assistant message lands: the row in the slot belongs to
    // the PREVIOUS message's task by construction — cleared, session kept.
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION, finalAssistantId: 'msg-2' }))
    })
    const s = useAnswerPresentationsStore.getState()
    expect(s.row).toBeNull()
    expect(s.sessionId).toBe(SESSION)

    // The slot stays live: the new task's answer_presentation event lands
    // its row through the same session context.
    const fresh = makeResponse({ presentation: makeRow({ task_id: 'task-2', created_at: '2026-12-13T12:00:00Z' }) })
    getAnswerPresentationMock.mockResolvedValueOnce(fresh)
    getBlackboardStateMock.mockResolvedValueOnce({ task_id: 'task-2' } as never)
    emit(SESSION, { session_id: SESSION, presentation: makeRow({ task_id: 'task-2' }) })
    await flush()
    expect(useAnswerPresentationsStore.getState().row?.task_id).toBe('task-2')
  })

  it('does not clear on the initial mount value (a remount keeps the correlated row)', async () => {
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION, finalAssistantId: 'msg-1' }))
    })
    expect(useAnswerPresentationsStore.getState().row).not.toBeNull()

    // Remount with the SAME final message: the mount value is not a change.
    // A fresh root (an unmounted root cannot render again).
    act(() => { root.unmount() })
    container.remove()
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    await act(async () => {
      root.render(createElement(Harness, { sessionId: SESSION, finalAssistantId: 'msg-1' }))
    })
    await flush()
    expect(useAnswerPresentationsStore.getState().row).not.toBeNull()
  })
})
