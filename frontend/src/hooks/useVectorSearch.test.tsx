// Readiness gating for useVectorSearch: Enter in the inputs would bypass the
// (disabled) search button, so handleKeyDown must be a no-op while the vector
// index is not usable — no searchVectorStore call may block on index
// readiness. The usable predicate is `ready` PLUS the ADR-124 suspension (a
// live collection keeps serving queries) PLUS the backend's generation-carrying
// on-demand `idle` (ADR-164 follow-up: the search IS the routed request that
// builds the index), so Enter and the auto-search effect stay open for those
// three and stay gated for every other non-usable state (including the
// generation-less pre-RPC `idle` default).
// Uses the real stores; only the RPC boundary (@/api/vector) is mocked.

// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, type KeyboardEvent as ReactKeyboardEvent } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const searchSpy = vi.hoisted(() => vi.fn())

vi.mock('@/api/vector', () => ({
  searchVectorStore: searchSpy,
}))

import { useVectorSearch } from '@/hooks/useVectorSearch'
import { useVectorIndexStore } from '@/stores/vectorIndexStore'
import { useProjectStore } from '@/stores/projectStore'
import type { VectorIndexStatus, VectorStoreEntry } from '@/types/models'

function deferredSearch() {
  let resolve!: (value: VectorStoreEntry[]) => void
  let reject!: (error: Error) => void
  const promise = new Promise<VectorStoreEntry[]>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

const statusWith = (state: VectorIndexStatus['state']): VectorIndexStatus => ({
  state,
  progress: 0,
  files_indexed: 0,
  total_files: 0,
})

// Harness: capture the latest handleKeyDown so tests can invoke it directly.
let keyDown: ((e: ReactKeyboardEvent) => void) | null = null
let clearSearch: () => void
function Harness() {
  const h = useVectorSearch()
  keyDown = h.handleKeyDown
  clearSearch = h.handleClear
  return null
}

/** Invoke the captured handleKeyDown, failing loudly if never rendered. */
function pressKey(key: string): void {
  if (!keyDown) throw new Error('harness did not capture handleKeyDown')
  // Minimal stand-in event — handleKeyDown only reads `key`.
  keyDown({ key } as unknown as ReactKeyboardEvent)
}

let container: HTMLElement
let root: Root

beforeEach(() => {
  searchSpy.mockReset()
  searchSpy.mockResolvedValue([])
  act(() => {
    useVectorIndexStore.getState().reset()
    useProjectStore.setState({ activeProjectId: null })
  })
  container = document.createElement('div')
  document.body.replaceChildren(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  document.body.replaceChildren()
})

function renderHarness() {
  act(() => {
    root.render(<Harness />)
  })
}

describe('useVectorSearch.handleKeyDown readiness gating', () => {
  it('Enter performs no search while the index is not usable', async () => {
    act(() => {
      useVectorIndexStore.setState({ status: statusWith('indexing'), query: 'handler' })
    })
    renderHarness()
    await act(async () => {
      pressKey('Enter')
    })
    expect(searchSpy).not.toHaveBeenCalled()
  })

  it('Enter performs no search in any non-usable state except the ADR-124 suspension and the generation-carrying idle', async () => {
    // Generation-less statuses only: the backend's generation-carrying `idle`
    // opens the path (its own test below).
    const nonReady = ['idle', 'reindexing', ['unavailable', 'fatal']] as const
    for (const entry of nonReady) {
      const [state, kind] = Array.isArray(entry) ? entry : [entry, undefined]
      searchSpy.mockClear()
      act(() => {
        useVectorIndexStore.setState({ status: { ...statusWith(state), error_kind: kind }, query: 'handler' })
      })
      renderHarness()
      await act(async () => {
        pressKey('Enter')
      })
      expect(searchSpy, kind ?? state).not.toHaveBeenCalled()
    }

    // The suspension keeps the search path open: the breaker stops the
    // UPDATE pipeline only and a live collection keeps serving queries, so
    // an enabled input whose Enter did nothing would be a silent dead end.
    searchSpy.mockClear()
    act(() => {
      useVectorIndexStore.setState({
        status: { ...statusWith('unavailable'), error_kind: 'suspended' },
        query: 'handler',
      })
    })
    renderHarness()
    await act(async () => {
      pressKey('Enter')
    })
    expect(searchSpy).toHaveBeenCalledTimes(1)
    expect(searchSpy).toHaveBeenCalledWith(
      expect.objectContaining({ query: 'handler', mode: 'hybrid' }),
    )
  })

  it('Enter performs the on-demand build search for the backend idle (ADR-164 follow-up)', async () => {
    // A focused, routable root with no manager yet: the search IS the
    // routed request that builds the index, so the path must stay open —
    // the backend snapshot's focus generation is what tells this idle apart
    // from the store's pre-RPC default.
    searchSpy.mockClear()
    act(() => {
      useVectorIndexStore.setState({
        status: { ...statusWith('idle'), focus_generation: 3 },
        query: 'handler',
      })
    })
    renderHarness()
    await act(async () => {
      pressKey('Enter')
    })
    expect(searchSpy).toHaveBeenCalledTimes(1)
    expect(searchSpy).toHaveBeenCalledWith(
      expect.objectContaining({ query: 'handler', mode: 'hybrid' }),
    )
  })

  it('Enter triggers a search with the current filters when the index is ready', async () => {
    act(() => {
      useVectorIndexStore.setState({
        status: statusWith('ready'),
        query: 'handler',
        topK: 10,
        filePattern: '*.go',
      })
    })
    renderHarness()
    await act(async () => {
      pressKey('Enter')
    })
    expect(searchSpy).toHaveBeenCalledTimes(1)
    expect(searchSpy).toHaveBeenCalledWith({
      query: 'handler',
      top_k: 10,
      file_pattern: '*.go',
      must_match: [],
      mode: 'hybrid',
    })
  })

  it('non-Enter keys never trigger a search (unchanged)', async () => {
    act(() => {
      useVectorIndexStore.setState({ status: statusWith('ready'), query: 'handler' })
    })
    renderHarness()
    await act(async () => {
      pressKey('a')
    })
    expect(searchSpy).not.toHaveBeenCalled()
  })

  it('Enter strips +tokens into must_match when ready (unchanged handleSearch behavior)', async () => {
    act(() => {
      useVectorIndexStore.setState({ status: statusWith('ready'), query: 'handler +retry' })
    })
    renderHarness()
    await act(async () => {
      pressKey('Enter')
    })
    expect(searchSpy).toHaveBeenCalledWith({
      query: 'handler',
      top_k: 50,
      file_pattern: '',
      must_match: ['retry'],
      mode: 'hybrid',
    })
    expect(useVectorIndexStore.getState().query).toBe('handler')
    expect(useVectorIndexStore.getState().mustMatch).toEqual(['retry'])
  })
})

describe('useVectorSearch across accepted status snapshots and panel lifetimes', () => {
  function seedSearch() {
    const ready = { ...statusWith('ready'), focus_generation: 1 }
    act(() => {
      useProjectStore.setState({ activeProjectId: 'proj-1' })
      useVectorIndexStore.setState({ status: ready, query: 'handler' })
    })
    return ready
  }

  it('ignores repeated ready snapshots but searches on a ready transition or new focus', async () => {
    const ready = seedSearch()
    await act(async () => root.render(<Harness />))
    const setStatus = useVectorIndexStore.getState().setStatus
    await act(async () => setStatus({ ...ready }))
    expect(searchSpy).toHaveBeenCalledTimes(1)

    await act(async () => setStatus({ ...ready, state: 'reindexing' }))
    await act(async () => setStatus({ ...ready }))
    expect(searchSpy).toHaveBeenCalledTimes(2)
    await act(async () => setStatus({ ...ready, focus_generation: 2 }))
    expect(searchSpy).toHaveBeenCalledTimes(3)

    await act(async () => setStatus({ ...ready, focus_generation: 2, state: 'unavailable', error_kind: 'suspended' }))
    expect(searchSpy).toHaveBeenCalledTimes(3)
    await act(async () => setStatus({ ...ready, focus_generation: 2 }))
    expect(searchSpy).toHaveBeenCalledTimes(4)
  })

  it.each(['clear button', 'empty query'])('invalidates pending results and loading on %s', async (method) => {
    const pending = deferredSearch()
    searchSpy.mockReturnValueOnce(pending.promise)
    seedSearch()
    renderHarness()
    expect(useVectorIndexStore.getState().isLoading).toBe(true)

    act(() => {
      if (method === 'clear button') clearSearch()
      else useVectorIndexStore.getState().setQuery('')
    })
    expect(useVectorIndexStore.getState()).toMatchObject({ entries: [], isLoading: false })
    const cleared = useVectorIndexStore.getState().entries
    await act(async () => pending.resolve([]))
    expect(useVectorIndexStore.getState().entries).toBe(cleared)
  })

  it.each(['resolve', 'reject'] as const)('does not let an old request %s over a remount', async (settlement) => {
    const old = deferredSearch()
    const fresh = deferredSearch()
    searchSpy.mockReturnValueOnce(old.promise).mockReturnValueOnce(fresh.promise)
    seedSearch()
    renderHarness()
    expect(useVectorIndexStore.getState().isLoading).toBe(true)
    act(() => root.render(null))
    expect(useVectorIndexStore.getState().isLoading).toBe(false)

    renderHarness()
    expect(useVectorIndexStore.getState().isLoading).toBe(true)
    const entries = useVectorIndexStore.getState().entries
    await act(async () => {
      if (settlement === 'reject') old.reject(new Error('old search failed'))
      else old.resolve([])
    })
    expect(useVectorIndexStore.getState().isLoading).toBe(true)
    expect(useVectorIndexStore.getState().entries).toBe(entries)
    await act(async () => fresh.resolve([]))
    expect(useVectorIndexStore.getState().isLoading).toBe(false)
  })
})

describe('useVectorSearch auto-search effect gating', () => {
  it('does not auto-search while the index is not usable, even with an active project and query', async () => {
    act(() => {
      useProjectStore.setState({ activeProjectId: 'proj-1' })
      useVectorIndexStore.setState({ status: statusWith('indexing'), query: 'handler' })
    })
    await act(async () => {
      root.render(<Harness />)
    })
    expect(searchSpy).not.toHaveBeenCalled()
  })

  it('auto-searches once on mount when ready with an active project and query', async () => {
    act(() => {
      useProjectStore.setState({ activeProjectId: 'proj-1' })
      useVectorIndexStore.setState({ status: statusWith('ready'), query: 'handler' })
    })
    await act(async () => {
      root.render(<Harness />)
    })
    expect(searchSpy).toHaveBeenCalledTimes(1)
    expect(searchSpy).toHaveBeenCalledWith({
      query: 'handler',
      top_k: 50,
      file_pattern: '',
      must_match: [],
      mode: 'hybrid',
    })
  })

  it('auto-searches while the ADR-124 suspension holds (a live collection keeps serving queries)', async () => {
    act(() => {
      useProjectStore.setState({ activeProjectId: 'proj-1' })
      useVectorIndexStore.setState({
        status: { ...statusWith('unavailable'), error_kind: 'suspended' },
        query: 'handler',
      })
    })
    await act(async () => {
      root.render(<Harness />)
    })
    expect(searchSpy).toHaveBeenCalledTimes(1)
  })

  it('does not auto-search unless a usable gate opens (ready, the suspended pair, or the generation-carrying idle)', async () => {
    // The gate opens on ready, on the (unavailable, suspended) PAIR, and on
    // the generation-carrying idle; a suspended kind in a generation-less
    // state, or an unavailable with another kind, stays gated.
    for (const st of [
      { ...statusWith('idle'), error_kind: 'suspended' as const },
      { ...statusWith('unavailable'), error_kind: 'repairable' as const },
    ]) {
      searchSpy.mockClear()
      act(() => {
        useProjectStore.setState({ activeProjectId: 'proj-1' })
        useVectorIndexStore.setState({ status: st, query: 'handler' })
      })
      await act(async () => {
        root.render(<Harness />)
      })
      expect(searchSpy).not.toHaveBeenCalled()
    }
  })

  it('auto-searches on mount for the backend on-demand idle (ADR-164 follow-up)', async () => {
    // A focused, routable root whose index is not built yet: the search is
    // the routed request that builds it, so the mount-time auto-search must
    // fire — the focus generation tells this idle apart from the store's
    // pre-RPC default.
    act(() => {
      useProjectStore.setState({ activeProjectId: 'proj-1' })
      useVectorIndexStore.setState({
        status: { ...statusWith('idle'), focus_generation: 5 },
        query: 'handler',
      })
    })
    await act(async () => {
      root.render(<Harness />)
    })
    expect(searchSpy).toHaveBeenCalledTimes(1)
  })
})
