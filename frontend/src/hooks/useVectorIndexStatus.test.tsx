// The status bar pill and the vector search panel both render off
// `vectorIndexStore.status`. Push events alone left it on its `idle` default at
// startup (nothing emitted for an already-built index), so the bar was empty
// and the search panel claimed "Select a project to search" while a project was
// selected. These tests pin the seed/refresh contract of useVectorIndexStatus.

// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const runtime = vi.hoisted(() => {
  const subs = new Map<string, Array<(data: unknown) => void>>()
  return {
    subs,
    subscribe: (event: string, cb: (data: unknown) => void) => {
      const list = subs.get(event) ?? []
      list.push(cb)
      subs.set(event, list)
      return () => {
        const current = subs.get(event)
        if (!current) return
        const i = current.indexOf(cb)
        if (i >= 0) current.splice(i, 1)
      }
    },
  }
})

const { getStatusSpy, reindexSpy, searchSpy } = vi.hoisted(() => ({
  getStatusSpy: vi.fn(), reindexSpy: vi.fn(), searchSpy: vi.fn(),
}))

vi.mock('@/api/runtime', () => ({ subscribe: runtime.subscribe, emit: vi.fn() }))
vi.mock('@/api/vector', () => ({
  getVectorIndexStatus: getStatusSpy, reindexVectorIndex: reindexSpy, searchVectorStore: searchSpy,
}))

import { useVectorReindex } from '@/hooks/useVectorReindex'

import { useVectorIndexStatus } from '@/hooks/useVectorIndexStatus'
import { useVectorSearch } from '@/hooks/useVectorSearch'
import { useVectorIndexStore } from '@/stores/vectorIndexStore'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import { logger } from '@/lib/logger'
import type { VectorIndexStatus } from '@/types/models'

function statusOf(state: VectorIndexStatus['state']): VectorIndexStatus {
  return { state, progress: 0, files_indexed: 0, total_files: 0 }
}

function emit(event: string, data: unknown): void {
  for (const cb of [...(runtime.subs.get(event) ?? [])]) cb(data)
}

function Harness() {
  useVectorIndexStatus()
  return null
}

let container: HTMLElement
let root: Root

async function render(): Promise<void> {
  await act(async () => {
    root.render(<Harness />)
  })
}

async function flushPush(): Promise<void> {
  await act(async () => { await vi.advanceTimersByTimeAsync(100) })
}

beforeEach(() => {
  vi.useFakeTimers()
  runtime.subs.clear()
  getStatusSpy.mockReset()
  act(() => {
    useVectorIndexStore.getState().reset()
    useProjectStore.setState({ activeProjectId: 'proj-1' })
    useSessionStore.setState({ activeSessionId: 'session-1' })
  })
  container = document.createElement('div')
  document.body.replaceChildren(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  vi.useRealTimers()
  vi.restoreAllMocks()
  document.body.replaceChildren()
})

describe('useVectorIndexStatus — initial seed', () => {
  it('seeds the store from GetVectorIndexStatus on mount, replacing the idle default', async () => {
    getStatusSpy.mockResolvedValue(statusOf('ready'))
    await render()

    expect(getStatusSpy).toHaveBeenCalledTimes(1)
    expect(useVectorIndexStore.getState().status.state).toBe('ready')
  })

  it('re-seeds when the active project changes', async () => {
    getStatusSpy.mockResolvedValue(statusOf('indexing'))
    await render()
    expect(useVectorIndexStore.getState().status.state).toBe('indexing')

    getStatusSpy.mockResolvedValue(statusOf('unavailable'))
    await act(async () => {
      useProjectStore.setState({ activeProjectId: 'proj-2' })
    })

    expect(getStatusSpy).toHaveBeenCalledTimes(2)
    expect(useVectorIndexStore.getState().status.state).toBe('unavailable')
  })

  it('keeps the idle default when the fetch rejects (backend not ready)', async () => {
    const error = new Error('not ready')
    const debug = vi.spyOn(logger, 'debug').mockImplementation(() => {})
    getStatusSpy.mockRejectedValue(error)
    await render()

    expect(useVectorIndexStore.getState().status.state).toBe('idle')
    expect(debug).toHaveBeenCalledExactlyOnceWith('[vector] index status fetch failed:', error)
  })

  it('ignores a malformed getter payload', async () => {
    getStatusSpy.mockResolvedValue({ bogus: true } as unknown as VectorIndexStatus)
    await render()

    expect(useVectorIndexStore.getState().status.state).toBe('idle')
  })
})

function deferredStatus() {
  let resolve!: (value: VectorIndexStatus) => void
  let reject!: (error: Error) => void
  const promise = new Promise<VectorIndexStatus>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

function Controls() {
  const { reindexDisabled, handleReindex } = useVectorReindex()
  return <button disabled={reindexDisabled} onClick={handleReindex}>Reindex</button>
}

describe('useVectorIndexStatus — post-action refresh', () => {
  it.each(['earlier', 'post-action'])('bounds acknowledgement when the %s read hangs', async (when) => {
    const hung = deferredStatus()
    const ready = { ...statusOf('ready'), focus_generation: 1 }
    const next = { ...ready, focus_generation: 2 }
    getStatusSpy.mockResolvedValueOnce(ready).mockReturnValueOnce(hung.promise).mockResolvedValue(next)
    reindexSpy.mockReset().mockResolvedValue(undefined)

    await act(async () => root.render(<><Harness /><Controls /></>))
    const button = container.querySelector('button')!
    if (when === 'earlier') act(() => emit('backend:ready', undefined))
    await act(async () => button.click())
    await act(async () => { await vi.advanceTimersByTimeAsync(1_999) })
    expect(button.disabled).toBe(true)
    expect(getStatusSpy).toHaveBeenCalledTimes(2)

    await act(async () => { await vi.advanceTimersByTimeAsync(1) })
    expect(button.disabled).toBe(false)
    await act(async () => hung.resolve({ ...next, state: 'reindexing' }))
    await flushPush()
    expect(useVectorIndexStore.getState().status).toEqual(ready)
    expect(button.disabled).toBe(false)
    expect(getStatusSpy).toHaveBeenCalledTimes(2)
    expect(reindexSpy).toHaveBeenCalledTimes(1)

    act(() => emit('vector_index:status', { focus_generation: 1 }))
    await flushPush()
    expect(getStatusSpy).toHaveBeenCalledTimes(3)
    expect(useVectorIndexStore.getState().status).toEqual(next)
  })
  it.each([true, false])('keeps the original acknowledgement deadline on focus change (old read settles during debounce: %s)', async (duringDebounce) => {
    const oldFocus = deferredStatus()
    const newFocus = deferredStatus()
    const ready = { ...statusOf('ready'), focus_generation: 1 }
    const busy = { ...statusOf('reindexing'), focus_generation: 2 }
    getStatusSpy.mockResolvedValueOnce(ready).mockReturnValueOnce(oldFocus.promise)
      .mockReturnValueOnce(newFocus.promise)
    reindexSpy.mockReset().mockResolvedValue(undefined)

    await act(async () => root.render(<><Harness /><Controls /></>))
    const button = container.querySelector('button')!
    await act(async () => button.click())
    await act(async () => { await vi.advanceTimersByTimeAsync(1_000) })
    expect(getStatusSpy).toHaveBeenCalledTimes(2)

    act(() => emit('vector_index:status', { focus_generation: 2 }))
    if (duringDebounce) {
      await act(async () => oldFocus.resolve(busy))
      expect(getStatusSpy).toHaveBeenCalledTimes(2)
      expect(useVectorIndexStore.getState().status).toEqual(ready)
      expect(button.disabled).toBe(true)
    }
    await flushPush()
    expect(getStatusSpy).toHaveBeenCalledTimes(3)
    if (!duringDebounce) await act(async () => oldFocus.resolve(busy))
    expect(useVectorIndexStore.getState().status).toEqual(ready)
    expect(button.disabled).toBe(true)

    await act(async () => { await vi.advanceTimersByTimeAsync(899) })
    expect(button.disabled).toBe(true)
    await act(async () => { await vi.advanceTimersByTimeAsync(1) })
    expect(button.disabled).toBe(false)
    await act(async () => newFocus.resolve(busy))
    expect(useVectorIndexStore.getState().status).toEqual(ready)
    expect(getStatusSpy).toHaveBeenCalledTimes(3)
    expect(reindexSpy).toHaveBeenCalledTimes(1)
  })

  it('keeps reindex disabled until the queued post-action snapshot takes over', async () => {
    const before = deferredStatus()
    const after = deferredStatus()
    const ready = statusOf('ready')
    const busy = statusOf('reindexing')
    getStatusSpy.mockResolvedValueOnce(ready).mockReturnValueOnce(before.promise)
      .mockReturnValueOnce(after.promise).mockResolvedValue(ready)
    let completeAction!: () => void
    reindexSpy.mockReset().mockReturnValueOnce(new Promise<void>((resolve) => { completeAction = resolve }))

    await act(async () => root.render(<><Harness /><Controls /></>))
    const button = container.querySelector('button')!
    act(() => button.click())
    act(() => emit('backend:ready', undefined))
    act(() => emit('vector_index:status', busy))
    await act(async () => completeAction())
    await flushPush()
    expect(button.disabled).toBe(true)
    expect(getStatusSpy).toHaveBeenCalledTimes(2)

    await act(async () => before.resolve(ready))
    expect(button.disabled).toBe(true)
    act(() => button.click())
    expect(reindexSpy).toHaveBeenCalledTimes(1)
    await flushPush()
    expect(getStatusSpy).toHaveBeenCalledTimes(3)
    expect(button.disabled).toBe(true)

    await act(async () => after.resolve(busy))
    expect(useVectorIndexStore.getState().status).toEqual(busy)
    expect(button.disabled).toBe(true)
    act(() => emit('vector_index:status', ready))
    await flushPush()
    expect(button.disabled).toBe(false)
  })

  it.each(['rejected', 'malformed', 'stale', 'superseding rejection'])(
    'releases the latch after a %s post-action read without accepting an old snapshot',
    async (failure) => {
      const before = deferredStatus()
      const after = deferredStatus()
      const superseding = deferredStatus()
      const ready = { ...statusOf('ready'), focus_generation: 1 }
      const busy = { ...ready, state: 'reindexing' } as const
      const error = new Error('status unavailable')
      const debug = vi.spyOn(logger, 'debug').mockImplementation(() => {})
      getStatusSpy.mockResolvedValueOnce(ready).mockReturnValueOnce(before.promise)
        .mockReturnValueOnce(after.promise).mockResolvedValue(ready)
      reindexSpy.mockReset().mockResolvedValue(undefined)

      await act(async () => root.render(<><Harness /><Controls /></>))
      const button = container.querySelector('button')!
      act(() => emit('backend:ready', undefined))
      await act(async () => button.click())
      await act(async () => before.resolve(ready))
      expect(button.disabled).toBe(true)
      expect(getStatusSpy).toHaveBeenCalledTimes(2)
      await flushPush()
      expect(button.disabled).toBe(true)
      expect(getStatusSpy).toHaveBeenCalledTimes(3)

      if (failure === 'superseding rejection') {
        getStatusSpy.mockReturnValueOnce(superseding.promise)
        act(() => useProjectStore.setState({ activeProjectId: 'proj-2' }))
        expect(getStatusSpy).toHaveBeenCalledTimes(4)
        await act(async () => after.resolve(busy))
        expect(useVectorIndexStore.getState().status).toEqual(ready)
        expect(button.disabled).toBe(true)
        await act(async () => superseding.reject(error))
      } else if (failure === 'rejected') {
        await act(async () => after.reject(error))
      } else if (failure === 'stale') {
        await act(async () => after.resolve({ ...busy, focus_generation: 0 }))
      } else {
        await act(async () => after.resolve({ ...busy, state: 'bogus' } as unknown as VectorIndexStatus))
      }

      expect(button.disabled).toBe(false)
      expect(useVectorIndexStore.getState().status).toEqual(ready)
      if (failure === 'rejected' || failure === 'superseding rejection') {
        expect(debug).toHaveBeenCalledExactlyOnceWith('[vector] index status fetch failed:', error)
      }
      await flushPush()
      expect(getStatusSpy).toHaveBeenCalledTimes(failure === 'superseding rejection' ? 4 : 3)
      expect(reindexSpy).toHaveBeenCalledTimes(1)
      await act(async () => button.click())
      expect(reindexSpy).toHaveBeenCalledTimes(2)
      await flushPush()
      expect(button.disabled).toBe(false)
    },
  )
})

describe('useVectorIndexStatus — snapshot ordering', () => {
  it('coalesces same-focus pushes and reads current health instead of trusting an old payload', async () => {
    const pending = deferredStatus()
    const ready = { ...statusOf('ready'), focus_generation: 1 }
    const degraded = {
      ...ready,
      legs: {
        OverlayDisabled: false, OverlayReason: '',
        CorpusDisabled: true, CorpusReason: 'damaged corpus',
      },
    }
    getStatusSpy.mockResolvedValueOnce(ready).mockReturnValueOnce(pending.promise)
      .mockResolvedValueOnce(degraded).mockResolvedValue(ready)
    await render()

    act(() => emit('vector_index:status', ready))
    await flushPush()
    act(() => {
      emit('vector_index:status', ready)
      emit('vector_index:status', ready)
      emit('vector_index:status', ready)
    })
    await flushPush()
    expect(getStatusSpy).toHaveBeenCalledTimes(2)
    expect(useVectorIndexStore.getState().status).toEqual(ready)

    await act(async () => pending.resolve(ready))
    await flushPush()
    expect(getStatusSpy).toHaveBeenCalledTimes(3)
    expect(useVectorIndexStore.getState().status).toEqual(degraded)

    act(() => emit('vector_index:status', degraded))
    await flushPush()
    expect(useVectorIndexStore.getState().status).toEqual(ready)
    await flushPush()
    expect(getStatusSpy).toHaveBeenCalledTimes(4)
  })

  it.each(['project A → B', 'session A → B → A'])('keeps the fresh RPC across %s despite stale pushes', async (switchKind) => {
    const aba = switchKind.startsWith('session')
    const old = deferredStatus()
    const fresh = deferredStatus()
    const a1 = { ...statusOf('ready'), focus_generation: 1, branch: 'a' }
    const stalePush = { ...statusOf('reindexing'), focus_generation: 2, branch: 'a' }
    const next = { ...statusOf('ready'), focus_generation: aba ? 4 : 3, branch: aba ? 'a' : 'b' }
    getStatusSpy.mockResolvedValueOnce(a1).mockResolvedValue(next)
    await render()
    getStatusSpy.mockReturnValueOnce(old.promise)
    if (aba) {
      act(() => useSessionStore.setState({ activeSessionId: 'session-2' }))
      getStatusSpy.mockReturnValueOnce(fresh.promise)
      act(() => useSessionStore.setState({ activeSessionId: 'session-1' }))
    } else {
      act(() => emit('backend:ready', undefined))
      getStatusSpy.mockReturnValueOnce(fresh.promise)
      act(() => useProjectStore.setState({ activeProjectId: 'proj-2' }))
    }

    expect(getStatusSpy).toHaveBeenCalledTimes(3)
    expect(useVectorIndexStore.getState().status).toEqual(a1)
    await act(async () => fresh.resolve(next))
    expect(useVectorIndexStore.getState().status).toEqual(next)

    await act(async () => {
      old.resolve({ ...a1, state: 'indexing' })
      emit('vector_index:status', stalePush)
    })
    await flushPush()
    await flushPush()
    expect(useVectorIndexStore.getState().status).toEqual(next)
    expect(getStatusSpy).toHaveBeenCalledTimes(3)
  })

  it('preserves a lifecycle invalidation when discarding a queued older focus push', async () => {
    const pending = deferredStatus()
    const old = { ...statusOf('ready'), focus_generation: 1 }
    const current = { ...statusOf('indexing'), focus_generation: 3 }
    const disabled = { ...statusOf('disabled'), focus_generation: 3 }
    getStatusSpy.mockResolvedValueOnce(old).mockReturnValueOnce(pending.promise)
      .mockResolvedValueOnce(disabled)
    await render()
    act(() => emit('backend:ready', undefined))
    await act(async () => {
      emit('vector_index:status', old)
      emit('vector_index:status', statusOf('disabled'))
      pending.resolve(current)
    })
    expect(useVectorIndexStore.getState().status).toEqual(current)
    await flushPush()
    expect(getStatusSpy).toHaveBeenCalledTimes(3)
    expect(useVectorIndexStore.getState().status).toEqual(disabled)
  })

  it.each(['snapshot', 'invalidation'])('supersedes an unresolved RPC on a newer backend-only %s', async (notification) => {
    const pending = deferredStatus()
    const a = { ...statusOf('ready'), focus_generation: 1, branch: 'a' }
    const b = { ...statusOf('indexing'), focus_generation: 2, branch: 'b' }
    const push = notification === 'snapshot' ? b : { focus_generation: b.focus_generation }
    getStatusSpy.mockResolvedValueOnce(a).mockReturnValueOnce(pending.promise).mockResolvedValue(b)
    await render()
    act(() => emit('backend:ready', undefined))
    act(() => {
      emit('vector_index:status', push)
      emit('vector_index:status', push)
      emit('vector_index:status', push)
    })
    expect(getStatusSpy).toHaveBeenCalledTimes(2)
    expect(useVectorIndexStore.getState().status).toEqual(a)
    await flushPush()
    expect(useVectorIndexStore.getState().status).toEqual(b)
    expect(getStatusSpy).toHaveBeenCalledTimes(3)

    await act(async () => pending.resolve({ ...b, state: 'reindexing' }))
    await flushPush()
    expect(useVectorIndexStore.getState().status).toEqual(b)
    expect(getStatusSpy).toHaveBeenCalledTimes(3)
  })

  it('keeps a newer readiness response when the mount seed resolves last', async () => {
    const pending = deferredStatus()
    getStatusSpy.mockReturnValueOnce(pending.promise).mockResolvedValueOnce(statusOf('reindexing'))
    await render()

    await act(async () => emit('backend:ready', undefined))
    await act(async () => pending.resolve(statusOf('ready')))

    expect(useVectorIndexStore.getState().status.state).toBe('reindexing')
  })

  it('does not publish a readiness seed after the hook unmounts', async () => {
    const pending = deferredStatus()
    getStatusSpy.mockResolvedValueOnce(statusOf('idle')).mockReturnValueOnce(pending.promise)
    await render()
    await act(async () => emit('backend:ready', undefined))

    act(() => root.render(null))
    await act(async () => pending.resolve(statusOf('ready')))

    expect(useVectorIndexStore.getState().status.state).toBe('idle')
  })

  it('invalidates an old readiness seed as soon as the project changes', async () => {
    const old = deferredStatus()
    const next = deferredStatus()
    getStatusSpy.mockResolvedValueOnce(statusOf('idle')).mockReturnValueOnce(old.promise)
      .mockReturnValueOnce(next.promise)
    await render()
    await act(async () => emit('backend:ready', undefined))

    await act(async () => {
      useProjectStore.setState({ activeProjectId: 'proj-2' })
      old.resolve(statusOf('ready'))
    })
    expect(useVectorIndexStore.getState().status.state).toBe('idle')

    await act(async () => next.resolve(statusOf('indexing')))
    expect(useVectorIndexStore.getState().status.state).toBe('indexing')
  })
})

describe('useVectorIndexStatus — push + backend:ready', () => {
  it('reruns the active search when a complete pass fits in one push burst', async () => {
    const ready = { ...statusOf('ready'), focus_generation: 1 }
    getStatusSpy.mockResolvedValue(ready)
    searchSpy.mockReset().mockResolvedValue([])
    function SearchHarness() {
      useVectorIndexStatus()
      useVectorSearch()
      return null
    }
    await act(async () => {
      useVectorIndexStore.getState().setQuery('handler')
      root.render(<SearchHarness />)
    })
    expect(searchSpy).toHaveBeenCalledTimes(1)

    act(() => {
      emit('vector_index:status', { ...ready, state: 'reindexing' })
      emit('vector_index:status', ready)
    })
    expect(searchSpy).toHaveBeenCalledTimes(1)
    await flushPush()
    expect(getStatusSpy).toHaveBeenCalledTimes(2)
    expect(searchSpy).toHaveBeenCalledTimes(2)
  })

  it('re-reads progress on vector_index:status events', async () => {
    const progress = { ...statusOf('reindexing'), files_indexed: 3, total_files: 9 }
    getStatusSpy.mockResolvedValueOnce(statusOf('idle')).mockResolvedValueOnce(progress)
    await render()

    act(() => emit('vector_index:status', progress))
    await flushPush()

    expect(useVectorIndexStore.getState().status.state).toBe('reindexing')
    expect(useVectorIndexStore.getState().status.files_indexed).toBe(3)
  })

  it('reads stalled status and clears it on the resolving snapshot', async () => {
    const stalled = {
      ...statusOf('indexing'), stalled: true, stalled_stage: 'embedding', stalled_seconds: 320,
    }
    const resumed = { ...statusOf('indexing'), progress: 0.6, files_indexed: 6, total_files: 10 }
    getStatusSpy.mockResolvedValueOnce(statusOf('idle')).mockResolvedValueOnce(stalled)
      .mockResolvedValueOnce(resumed)
    await render()

    act(() => emit('vector_index:status', stalled))
    await flushPush()
    expect(useVectorIndexStore.getState().status.stalled).toBe(true)
    expect(useVectorIndexStore.getState().status.stalled_stage).toBe('embedding')
    expect(useVectorIndexStore.getState().status.stalled_seconds).toBe(320)

    act(() => emit('vector_index:status', resumed))
    await flushPush()
    expect(useVectorIndexStore.getState().status.stalled).toBeUndefined()
    expect(useVectorIndexStore.getState().status.stalled_stage).toBeUndefined()
    expect(useVectorIndexStore.getState().status.stalled_seconds).toBeUndefined()
  })

  it('re-seeds once the backend signals readiness', async () => {
    getStatusSpy.mockResolvedValue(statusOf('idle'))
    await render()
    expect(getStatusSpy).toHaveBeenCalledTimes(1)

    getStatusSpy.mockResolvedValue(statusOf('ready'))
    await act(async () => {
      emit('backend:ready', undefined)
    })

    expect(getStatusSpy).toHaveBeenCalledTimes(2)
    expect(useVectorIndexStore.getState().status.state).toBe('ready')
  })

  it('drops a pushed payload that fails the type guard', async () => {
    getStatusSpy.mockResolvedValue(statusOf('ready'))
    await render()

    await act(async () => {
      emit('vector_index:status', { state: 'bogus' })
    })

    expect(useVectorIndexStore.getState().status.state).toBe('ready')
  })

  it('accepts the disabled (ADR-103) status on every ingestion path', async () => {
    // The master switch emits `state: "disabled"`; the guard must let it
    // through or the store keeps a stale pre-disable state and a
    // disable→re-enable cycle runs on a stale `ready`.
    getStatusSpy.mockResolvedValueOnce(statusOf('disabled'))
      .mockResolvedValueOnce(statusOf('ready')).mockResolvedValueOnce(statusOf('disabled'))
    await render()
    expect(useVectorIndexStore.getState().status.state).toBe('disabled')

    act(() => emit('vector_index:status', statusOf('ready')))
    await flushPush()
    expect(useVectorIndexStore.getState().status.state).toBe('ready')

    act(() => emit('vector_index:status', statusOf('disabled')))
    await flushPush()
    expect(useVectorIndexStore.getState().status.state).toBe('disabled')
  })
})
