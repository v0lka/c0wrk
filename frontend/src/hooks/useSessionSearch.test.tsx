// @vitest-environment jsdom
//
// Unit tests for useSessionSearch — the chat-search coordination layer
// (immediate runs, debounced content re-runs, session-switch invalidation,
// highlight-provider value). The probe mirrors ChatArea's wiring: the hook
// is called with the grouped items of the active session and its outputs are
// published through the same two contexts ChatArea mounts.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, useMemo } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { SessionSearchContext, useSessionSearch, useSessionSearchApi, type SessionSearchApi } from './useSessionSearch'
import { EMPTY_COUNTS, EMPTY_RESULTS, useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useChatStore, useSessionMessages, useSessionWorkUnits } from '@/stores/chatStore'
import { groupMessages } from '@/lib/chatUtils'
import type { ChatMessageUI } from '@/types/messages'
import { buildSearchHighlightIndex, type SearchRenderState } from '@/components/chat/SearchHighlightContext'

// --- Lazy-chunk gate ---------------------------------------------------------
// The race tests need the DEFERRED run path (the re2js chunk "still loading"):
// the mock swaps only searchEngineReady/preloadSearchEngine for a controllable
// gate — every real matcher function stays. `fail` turns the parked preload
// into a REJECTION (a failed chunk fetch) for the typed engine-error tests.
const engineGate = vi.hoisted(() => {
  const resolvers: Array<() => void> = []
  const rejecters: Array<() => void> = []
  return {
    defer: false,
    fail: false,
    releaseAll(): void {
      for (const resolve of resolvers.splice(0)) resolve()
      for (const reject of rejecters.splice(0)) reject()
    },
    /** Park one preload until releaseAll (or failAll). */
    park(): Promise<void> {
      const gate = engineGate
      if (gate.fail) {
        return new Promise<void>((_resolve, reject) => rejecters.push(() => reject(new Error('chunk fetch failed'))))
      }
      return new Promise<void>((resolve) => resolvers.push(resolve))
    },
    /** Release every parked preload as a FAILURE. */
    failAll(): void {
      engineGate.fail = true
      engineGate.releaseAll()
    },
  }
})

vi.mock('@/lib/searchMatcher', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/lib/searchMatcher')>()
  return {
    ...actual,
    searchEngineReady: () => !engineGate.defer,
    preloadSearchEngine: async () => {
      if (!engineGate.defer) {
        await actual.preloadSearchEngine()
        return
      }
      await engineGate.park()
      await actual.preloadSearchEngine()
    },
  }
})

function msg(sessionId: string, id: string, type: ChatMessageUI['type'], content: string): ChatMessageUI {
  return { id, sessionId, type, content, timestamp: 1 }
}

// Two sessions: 'findme' hits once in s1, twice in s2.
const S1_MESSAGES = [
  msg('s1', 'a1', 'user', 'alpha findme one'),
  msg('s1', 'a2', 'assistant', 'answer without the needle'),
]
const S2_MESSAGES = [
  msg('s2', 'b1', 'user', 'beta findme two'),
  msg('s2', 'b2', 'assistant', 'answer findme again'),
]

function seedTranscripts(): void {
  useChatStore.setState({
    messages: {
      s1: Object.fromEntries(S1_MESSAGES.map((m) => [m.id, m])),
      s2: Object.fromEntries(S2_MESSAGES.map((m) => [m.id, m])),
    },
    messageOrder: { s1: ['a1', 'a2'], s2: ['b1', 'b2'] },
  })
}

// --- Probe: ChatArea's wiring in miniature -----------------------------------

let capturedApi: SessionSearchApi | null = null
let capturedHighlight: SearchRenderState | null = null
let consumerApi: SessionSearchApi | null = null

function ApiConsumer() {
  consumerApi = useSessionSearchApi()
  return null
}

function Probe({ sessionId }: { sessionId: string | null }) {
  const messages = useSessionMessages(sessionId)
  const workUnits = useSessionWorkUnits(sessionId)
  const items = useMemo(() => groupMessages(messages, workUnits).items, [messages, workUnits])
  const { api, highlight } = useSessionSearch(sessionId, items)
  capturedApi = api
  capturedHighlight = highlight
  return (
    <SessionSearchContext.Provider value={api}>
      <ApiConsumer />
    </SessionSearchContext.Provider>
  )
}

let container: HTMLDivElement
let root: Root

function renderProbe(sessionId: string | null): void {
  act(() => {
    root.render(<Probe sessionId={sessionId} />)
  })
}

beforeEach(() => {
  vi.useFakeTimers()
  engineGate.defer = false
  engineGate.fail = false
  engineGate.releaseAll()
  useSearchStore.getState().clear()
  useInputModeStore.setState({ mode: 'search' })
  useChatStore.setState({ messages: {}, messageOrder: {} })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  capturedApi = null
  capturedHighlight = null
  consumerApi = null
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
  useInputModeStore.setState({ mode: 'chat' })
  vi.useRealTimers()
})

describe('useSessionSearch immediate runs', () => {
  it('runNow scans the active transcript immediately and publishes the api through the context', () => {
    seedTranscripts()
    renderProbe('s1')
    expect(consumerApi).toBe(capturedApi)

    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })

    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(1)
    expect(s.results[0]!.itemKey).toBe('a1')
    expect(s.activeIndex).toBe(0)
    expect(s.error).toBeNull()
  })

  it('api identity is stable across store-only re-renders (no context churn)', () => {
    seedTranscripts()
    renderProbe('s1')
    const first = capturedApi
    expect(first).not.toBeNull()

    act(() => {
      useSearchStore.getState().set({ query: 'x' })
    })
    expect(capturedApi).toBe(first)
    // The highlight value DID change with the query — it must, so the
    // markdown renderers see the new parameters.
    expect(capturedHighlight?.query).toBe('x')
  })

  it('api identity survives streaming corpus changes; runNow scans the LATEST items', () => {
    seedTranscripts()
    renderProbe('s1')
    const first = capturedApi
    expect(first).not.toBeNull()
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(1)

    // Streaming: s1 grows a matching message — a NEW items array identity
    // per chunk. The context api must keep its identity (a per-chunk
    // callback would churn SessionSearchContext and re-render every
    // consumer all through the stream)…
    act(() => {
      useChatStore.setState((s) => ({
        messages: {
          ...s.messages,
          s1: { ...s.messages.s1!, a3: msg('s1', 'a3', 'assistant', 'later findme tail') },
        },
        messageOrder: { ...s.messageOrder, s1: ['a1', 'a2', 'a3'] },
      }))
    })
    expect(capturedApi).toBe(first)
    // …while a click still scans the LATEST COMMITTED corpus (the
    // latest-closure ref, not the stale first-render array).
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results.map((m) => m.itemKey)).toEqual(['a1', 'a3'])
  })

  it('api step moves the active match and the highlight value follows the store', () => {
    seedTranscripts()
    renderProbe('s2')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().activeIndex).toBe(0)

    act(() => {
      capturedApi!.step(1)
    })
    expect(useSearchStore.getState().activeIndex).toBe(1)
    expect(capturedHighlight?.activeIndex).toBe(1)
    expect(capturedHighlight?.results).toBe(useSearchStore.getState().results)
  })
})

describe('useSessionSearch deferred chunk-load runs', () => {
  it('a chunk-load continuation does not scan a query edited during the load', async () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    engineGate.defer = true
    act(() => {
      capturedApi!.runNow()
    })
    // Parked behind the chunk load: nothing scanned yet.
    expect(useSearchStore.getState().results).toHaveLength(0)

    // The user edits the query while the chunk loads: the `set` drops the
    // results and deactivates the text (submittedQueryRef still holds the
    // submitted 'findme'). The continuation must NOT scan the edited query —
    // that run belongs to a query the user never activated; the counter
    // stays dark until the edit is activated again (Enter / Search).
    act(() => {
      useSearchStore.getState().set({ query: 'answer without' })
    })
    await act(async () => {
      engineGate.releaseAll()
    })
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(0)
    expect(s.countsByItem.size).toBe(0)
    expect(s.error).toBeNull()
  })

  it('a chunk-load continuation landing outside search mode does not run', async () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    engineGate.defer = true
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(0)

    // The user leaves search mode while the chunk loads (Escape). Executing
    // the parked run then would reset the navigation and flip the ungated
    // registry latches without a user trigger; the refresh-on-enter
    // subscription re-scans at the next mode entry instead.
    act(() => {
      useInputModeStore.setState({ mode: 'chat' })
    })
    await act(async () => {
      engineGate.releaseAll()
    })
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(0)
    expect(s.countsByItem.size).toBe(0)
    expect(s.error).toBeNull()
  })

  it('a chunk-load continuation still scans the submitted query when it is unchanged', async () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    engineGate.defer = true
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(0)
    await act(async () => {
      engineGate.releaseAll()
    })
    const s = useSearchStore.getState()
    expect(s.results.map((m) => m.itemKey)).toEqual(['a1'])
    expect(s.error).toBeNull()
  })

  it('re-typing the submitted query during the load re-activates it for the continuation', async () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    engineGate.defer = true
    act(() => {
      capturedApi!.runNow()
    })
    // Edit away and back to the SUBMITTED text while the chunk loads: the
    // intermediate sets dropped the results, but the store query matches the
    // activated snapshot again — the continuation scans it (the debounced
    // recompute would too).
    act(() => {
      useSearchStore.getState().set({ query: 'typo' })
    })
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    await act(async () => {
      engineGate.releaseAll()
    })
    expect(useSearchStore.getState().results.map((m) => m.itemKey)).toEqual(['a1'])
  })
})

describe('useSessionSearch debounced content re-runs', () => {
  it('re-runs the scan ~300ms after new matching content arrives, not before', () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(1)

    // New content lands in the store: s1 grows a matching assistant answer.
    act(() => {
      useChatStore.setState((s) => ({
        messages: {
          ...s.messages,
          s1: { ...s.messages.s1!, a3: msg('s1', 'a3', 'assistant', 'later findme tail') },
        },
        messageOrder: { ...s.messageOrder, s1: ['a1', 'a2', 'a3'] },
      }))
    })
    expect(useSearchStore.getState().results).toHaveLength(1)

    act(() => {
      vi.advanceTimersByTime(299)
    })
    // Still inside the debounce window: nothing re-ran yet.
    expect(useSearchStore.getState().results).toHaveLength(1)

    act(() => {
      vi.advanceTimersByTime(1)
    })
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(2)
    expect(s.results.map((m) => m.itemKey)).toEqual(['a1', 'a3'])
  })

  it('an explicit run inside the debounce window prevents a redundant re-run', () => {
    seedTranscripts()
    renderProbe('s2')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(2)

    // Content grows AND the user immediately re-runs over the new corpus…
    act(() => {
      useChatStore.setState((s) => ({
        messages: {
          ...s.messages,
          s2: { ...s.messages.s2!, b3: msg('s2', 'b3', 'assistant', 'tail findme three') },
        },
        messageOrder: { ...s.messageOrder, s2: ['b1', 'b2', 'b3'] },
      }))
    })
    act(() => {
      capturedApi!.runNow()
    })
    act(() => {
      useSearchStore.getState().step(1)
    })
    expect(useSearchStore.getState().activeIndex).toBe(1)

    // …then the pending debounced run fires: the signature already covers
    // this exact input, so it must be skipped — the navigation is not yanked
    // back to the first match by a duplicate scan.
    act(() => {
      vi.advanceTimersByTime(300)
    })
    expect(useSearchStore.getState().activeIndex).toBe(1)
    expect(useSearchStore.getState().results).toHaveLength(3)
  })

  it('an empty query never triggers content-driven runs', () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useChatStore.setState((s) => ({
        messages: { ...s.messages, s1: { a9: msg('s1', 'a9', 'user', 'fresh') } },
        messageOrder: { ...s.messageOrder, s1: ['a9'] },
      }))
    })
    act(() => {
      vi.advanceTimersByTime(300)
    })
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(0)
    expect(s.error).toBeNull()
    expect(s.countsByItem.size).toBe(0)
  })

  it('a content-driven re-run preserves the navigated match (no reset to #1)', () => {
    seedTranscripts()
    renderProbe('s2')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    act(() => {
      useSearchStore.getState().step(1)
    })
    expect(useSearchStore.getState().activeIndex).toBe(1)

    // Streaming content settles in-mode: the re-run grows the results but
    // must NOT yank the navigation back to the first match — the sync run
    // passes preserveActive (searchStore RunOptions), unlike an explicit run.
    act(() => {
      useChatStore.setState((s) => ({
        messages: {
          ...s.messages,
          s2: { ...s.messages.s2!, b3: msg('s2', 'b3', 'assistant', 'tail findme three') },
        },
        messageOrder: { ...s.messageOrder, s2: ['b1', 'b2', 'b3'] },
      }))
    })
    act(() => {
      vi.advanceTimersByTime(300)
    })
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(3)
    expect(s.activeIndex).toBe(1)
  })

  it('a half-typed (never activated) query is not scanned by content changes', () => {
    seedTranscripts()
    renderProbe('s1')
    // Type but never submit: the set contract drops the counter, and no
    // content-driven run may scan the half-typed text in the background —
    // the panel would promise results for a run the user never asked for.
    act(() => {
      useSearchStore.getState().set({ query: 'later findme' })
    })
    act(() => {
      useChatStore.setState((s) => ({
        messages: {
          ...s.messages,
          s1: { ...s.messages.s1!, a3: msg('s1', 'a3', 'assistant', 'later findme tail') },
        },
        messageOrder: { ...s.messageOrder, s1: ['a1', 'a2', 'a3'] },
      }))
    })
    act(() => {
      vi.advanceTimersByTime(300)
    })
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(0)
    expect(s.error).toBeNull()

    // Submitting the typed query activates it — from now on content runs apply.
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(1)
    expect(useSearchStore.getState().results[0]!.itemKey).toBe('a3')
  })
})

describe('useSessionSearch search-mode gating', () => {
  it('content settling out of search mode does not run; entering the mode refreshes once', () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(1)

    // Leave search mode; matching content settles. The gated debounce must
    // not scan in chat mode (a full scan over results nobody sees — and the
    // store reset / ungated-latch flips a run would cause without a user
    // trigger).
    act(() => {
      useInputModeStore.setState({ mode: 'chat' })
    })
    act(() => {
      useChatStore.setState((s) => ({
        messages: {
          ...s.messages,
          s1: { ...s.messages.s1!, a3: msg('s1', 'a3', 'assistant', 'later findme tail') },
        },
        messageOrder: { ...s.messageOrder, s1: ['a1', 'a2', 'a3'] },
      }))
    })
    act(() => {
      vi.advanceTimersByTime(300)
    })
    expect(useSearchStore.getState().results).toHaveLength(1)

    // Entering the mode refreshes ONCE: the settled content is scanned now
    // (position preserved — still the first match), and no debounced run is
    // pending afterwards (the re-arm timer would have fired into the gate).
    act(() => {
      useInputModeStore.setState({ mode: 'search' })
    })
    const s = useSearchStore.getState()
    expect(s.results.map((m) => m.itemKey)).toEqual(['a1', 'a3'])
    expect(s.activeIndex).toBe(0)
    act(() => {
      vi.advanceTimersByTime(300)
    })
    expect(useSearchStore.getState().results).toHaveLength(2)
  })

  it('a failed engine chunk load surfaces the typed engine error in the store', async () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    engineGate.defer = true
    engineGate.failAll()
    act(() => {
      capturedApi!.runNow()
    })
    // Deferred behind the chunk load: nothing has run or failed yet.
    expect(useSearchStore.getState().error).toBeNull()
    expect(useSearchStore.getState().results).toHaveLength(0)

    // The chunk fetch fails: the typed error reaches the store (the panel's
    // role="alert" row explains the dead counter), the run signature is
    // cleared so a retry cannot be skipped.
    await act(async () => {
      engineGate.releaseAll()
    })
    const s = useSearchStore.getState()
    expect(s.error?.code).toBe('engine_loading')
    expect(s.error?.message.length).toBeGreaterThan(0)
    expect(s.results).toHaveLength(0)

    // Recovery: the next explicit run over the loaded engine clears the error.
    engineGate.defer = false
    engineGate.fail = false
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().error).toBeNull()
    expect(useSearchStore.getState().results.map((m) => m.itemKey)).toEqual(['a1'])
  })

  it('a failed chunk load drops the stale results alongside the error', async () => {
    seedTranscripts()
    renderProbe('s2')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results.map((m) => m.itemKey)).toEqual(['b1', 'b2'])
    act(() => {
      useSearchStore.getState().step(1)
    })
    expect(useSearchStore.getState().activeIndex).toBe(1)
    // The next run parks behind a re-deferred engine load that then fails:
    // the stale results drop together with the error — an error row over
    // live-looking results would promise matches no navigation can reach.
    engineGate.defer = true
    engineGate.failAll()
    act(() => {
      capturedApi!.runNow()
    })
    await act(async () => {
      engineGate.releaseAll()
    })
    const s = useSearchStore.getState()
    expect(s.error?.code).toBe('engine_loading')
    expect(s.results).toHaveLength(0)
    expect(s.countsByItem.size).toBe(0)
    expect(s.activeIndex).toBe(0)
  })
})

describe('useSessionSearch session switches', () => {
  it('drops the previous session’s matches at once, keeps query + flags, recomputes debounced', () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme', caseSensitive: true, regex: true })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(1)

    act(() => {
      root.render(<Probe sessionId="s2" />)
    })

    // Immediately after the switch the old conversation's matches are gone…
    let s = useSearchStore.getState()
    expect(s.results).toHaveLength(0)
    expect(s.countsByItem.size).toBe(0)
    expect(s.activeIndex).toBe(0)
    // …while the user's scratch input survives…
    expect(s.query).toBe('findme')
    expect(s.caseSensitive).toBe(true)
    expect(s.regex).toBe(true)

    // …and the new corpus is scanned by the debounce.
    act(() => {
      vi.advanceTimersByTime(300)
    })
    s = useSearchStore.getState()
    expect(s.results).toHaveLength(2)
    expect(s.results.map((m) => m.itemKey)).toEqual(['b1', 'b2'])
  })

  it('a session switch to an empty transcript zeroes the results without error', () => {
    seedTranscripts()
    renderProbe('s2')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(2)

    act(() => {
      root.render(<Probe sessionId={null} />)
    })
    act(() => {
      vi.advanceTimersByTime(300)
    })
    const s = useSearchStore.getState()
    expect(s.results).toHaveLength(0)
    expect(s.error).toBeNull()
    expect(s.query).toBe('findme')
  })

  it('the switch reset reuses the shared empty references (no fresh allocations)', () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(1)

    act(() => {
      root.render(<Probe sessionId="s2" />)
    })

    // The reset lands the store back on the EXPORTED stable-empty identities
    // (searchStore's single source): a fresh `[]` / `new Map()` here would
    // break reference stability across every session switch and churn the
    // highlight memos — while the query scratch must survive untouched.
    const s = useSearchStore.getState()
    expect(s.results).toBe(EMPTY_RESULTS)
    expect(s.countsByItem).toBe(EMPTY_COUNTS)
    expect(s.query).toBe('findme')
  })
})

describe('useSessionSearch highlight value', () => {
  it('stays referentially stable while the search state is untouched', () => {
    seedTranscripts()
    renderProbe('s1')
    const first = capturedHighlight
    act(() => {
      useSearchStore.getState().set({ categories: new Set(['messages']) })
    })
    expect(capturedHighlight).toBe(first)
  })

  it('carries query, flags, ordered results and the active index', () => {
    seedTranscripts()
    renderProbe('s2')
    act(() => {
      useSearchStore.getState().set({ query: 'findme', caseSensitive: true })
    })
    act(() => {
      capturedApi!.runNow()
    })
    const s = useSearchStore.getState()
    expect(capturedHighlight).toEqual({
      query: 'findme',
      caseSensitive: true,
      regex: false,
      results: s.results,
      activeIndex: 0,
      // The O(1) per-document lookup for the render pass — built for exactly
      // this {results, activeIndex} pair (SearchHighlightContext.ts).
      index: buildSearchHighlightIndex(s.results, 0),
    })
  })
})

describe('useSessionSearch category signature', () => {
  it('the debounce skip compares category sets BY VALUE (a re-created equal set still skips)', () => {
    seedTranscripts()
    renderProbe('s2') // mounts → arms the 300ms content timer
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    act(() => {
      useSearchStore.getState().step(1)
    })
    expect(useSearchStore.getState().activeIndex).toBe(1)

    // The panel's toggle path: replace the categories set with a NEW instance
    // holding the SAME members (the checkbox row rebuilds sets on every
    // toggle). `set` drops the now-stale results — and the panel immediately
    // re-runs, recording the run signature against the re-created set.
    act(() => {
      useSearchStore.getState().set({ categories: new Set(['messages', 'reasoning', 'tools', 'plans', 'system']) })
    })
    expect(useSearchStore.getState().results).toHaveLength(0)
    act(() => {
      capturedApi!.runNow()
    })
    act(() => {
      useSearchStore.getState().step(1)
    })
    expect(useSearchStore.getState().activeIndex).toBe(1)

    // When the mount timer fires over unchanged items, run #2's signature
    // matches the current parameters BY VALUE — the re-created set counts as
    // the same inclusion set — so the re-scan is skipped and the navigation
    // is not yanked to 0.
    act(() => {
      vi.advanceTimersByTime(300)
    })
    expect(useSearchStore.getState().activeIndex).toBe(1)
    expect(useSearchStore.getState().results).toHaveLength(2)
  })

  it('an actual category change invalidates the signature and re-runs debounced', () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(1)

    // Narrow to messages only: the pending debounce must NOT skip (the
    // inclusion set really changed) and the recomputed scan drops nothing
    // here (single user message), but the run is recorded against the new set.
    act(() => {
      useSearchStore.getState().set({ categories: new Set(['messages']) })
    })
    act(() => {
      useChatStore.setState((s) => ({
        messages: {
          ...s.messages,
          s1: { ...s.messages.s1!, a3: msg('s1', 'a3', 'thought', 'thinking about findme') },
        },
        messageOrder: { ...s.messageOrder, s1: ['a1', 'a2', 'a3'] },
      }))
    })
    act(() => {
      vi.advanceTimersByTime(300)
    })
    const s = useSearchStore.getState()
    // The reasoning-category match from the new thought is EXCLUDED by the set.
    expect(s.results.map((m) => m.itemKey)).toEqual(['a1'])
  })
})

describe('useSessionSearch deferred runs (lazy engine chunk)', () => {
  it('a runNow deferred by the chunk load never lands another session’s results', async () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    engineGate.defer = true
    act(() => {
      capturedApi!.runNow()
    })
    // Deferred behind the chunk load: nothing has run yet.
    expect(useSearchStore.getState().results).toHaveLength(0)

    // The user switches sessions while the chunk is still loading; the switch
    // effect wipes the store. The stale continuation resolves afterwards and
    // must drop itself — s1's corpus never lands in s2's view.
    act(() => {
      root.render(<Probe sessionId="s2" />)
    })
    await act(async () => {
      engineGate.releaseAll()
    })
    expect(useSearchStore.getState().results).toHaveLength(0)

    // The new session's own debounced recompute (also deferred behind the
    // chunk) fills the counter with ITS matches.
    act(() => {
      vi.advanceTimersByTime(300)
    })
    await act(async () => {
      engineGate.releaseAll()
    })
    const s = useSearchStore.getState()
    expect(s.results.map((m) => m.itemKey)).toEqual(['b1', 'b2'])
    expect(s.error).toBeNull()
  })

  it('a same-session deferred runNow still lands (the guard does not over-drop)', async () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    engineGate.defer = true
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(0)
    await act(async () => {
      engineGate.releaseAll()
    })
    expect(useSearchStore.getState().results.map((m) => m.itemKey)).toEqual(['a1'])

    // The landed run's signature still suppresses the redundant debounced
    // re-run — the navigation is not yanked back by a duplicate scan.
    act(() => {
      vi.advanceTimersByTime(300)
    })
    const s = useSearchStore.getState()
    expect(s.results.map((m) => m.itemKey)).toEqual(['a1'])
    expect(s.activeIndex).toBe(0)
  })

  it('a debounced run deferred by the chunk load is dropped when the session switches mid-load', async () => {
    seedTranscripts()
    renderProbe('s1')
    act(() => {
      useSearchStore.getState().set({ query: 'findme' })
    })
    engineGate.defer = true
    // The query is activated by an explicit run whose engine load parks —
    // content runs gate on that activation (submittedQueryRef), and the s1
    // debounce would skip itself as redundant against the parked run's
    // signature anyway. The parked runNow continuation is what races the
    // session switch.
    act(() => {
      capturedApi!.runNow()
    })
    expect(useSearchStore.getState().results).toHaveLength(0)
    // Switch mid-load: the cleanup can no longer cancel the in-flight
    // continuation, so only the session guard can stop the stale landing.
    act(() => {
      root.render(<Probe sessionId="s2" />)
    })
    await act(async () => {
      engineGate.releaseAll()
    })
    expect(useSearchStore.getState().results).toHaveLength(0)

    // s2's own debounced recompute lands once the chunk resolves.
    act(() => {
      vi.advanceTimersByTime(300)
    })
    await act(async () => {
      engineGate.releaseAll()
    })
    expect(useSearchStore.getState().results.map((m) => m.itemKey)).toEqual(['b1', 'b2'])
  })
})
