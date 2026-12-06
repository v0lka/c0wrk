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
import { useSearchStore } from '@/stores/searchStore'
import { useChatStore, useSessionMessages, useSessionWorkUnits } from '@/stores/chatStore'
import { groupMessages } from '@/lib/chatUtils'
import type { ChatMessageUI } from '@/types/messages'
import type { SearchRenderState } from '@/components/chat/SearchHighlightContext'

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
  useSearchStore.getState().clear()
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

    // Before the mount timer fires: replace the categories set with a NEW
    // instance holding the SAME members (the checkbox row rebuilds sets on
    // every toggle). The recorded signature must still match BY VALUE, so
    // the timer's re-scan is skipped and the navigation is not yanked to 0.
    act(() => {
      useSearchStore.getState().set({ categories: new Set(['messages', 'reasoning', 'tools', 'plans', 'system']) })
    })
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
