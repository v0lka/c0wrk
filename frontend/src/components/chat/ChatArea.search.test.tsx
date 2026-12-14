// @vitest-environment jsdom
//
// Integration test: the chat search feature end-to-end in the ACTIVE
// session's transcript.
//
// Real ChatArea (useSessionSearch coordination + both providers) + real
// SearchPanel + real ChatScrollManager navigation + real markdown
// highlighting. Only the transport/API layer and the panel siblings are
// stubbed, and ChatInput is swapped for a host that mounts the REAL
// SearchPanel bound to the real session store — the controller behind
// ChatInput is orthogonal to the search feature.
//
// The fixture is two turns, each ending in an assistant answer: both answers
// are TAIL rows (splitTurnWork keeps only the final assistant per turn
// outside the collapsible work block), so both matches own a visible
// BookmarkableRow and a live markdown pipeline — the full chain from the
// Search button to the row annotation, the highlight mark and the scroll.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// --- transport: the history/bookmark RPCs resolve empty ----------------------
vi.mock('@/api/chat', () => ({
  getSessionHistory: vi.fn().mockResolvedValue([]),
  getSessionRuntimeStatus: vi.fn().mockResolvedValue(null),
  getPendingActions: vi.fn().mockResolvedValue(null),
  resolveStalePrompt: vi.fn().mockResolvedValue(undefined),
}))
vi.mock('@/api/bookmarks', () => ({
  listBookmarks: vi.fn().mockResolvedValue([]),
  addBookmark: vi.fn(),
  deleteBookmark: vi.fn(),
  renameBookmark: vi.fn(),
}))

// --- the answer-presentation transport (ADR-154, amended by ADR-156):
// ChatArea mounts its sync hook, so the presentation transport joins the
// stubbed layer above — the gate read and the per-answer list load resolve
// (no block, empty presentations set) instead of hitting the absent Wails
// bindings. The hook, the store and the card wiring stay REAL (the
// subsystem's own suites pin them); importOriginal keeps the wire-row guard
// genuine. ---
vi.mock('@/api/answerPresent', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/answerPresent')>()
  return {
    ...actual,
    getAnswerPresentations: vi.fn((sessionId: string) =>
      Promise.resolve({ session_id: sessionId, presentations: [], presentation: null }),
    ),
  }
})
vi.mock('@/api/config', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/config')>()
  return { ...actual, getConfig: vi.fn().mockResolvedValue({}) }
})

// --- heavy siblings unrelated to the search feature --------------------------
vi.mock('./ExecutionPanels', () => ({ ExecutionPanels: () => null }))
vi.mock('./BlackboardPanel', () => ({ BlackboardPanel: () => null }))

// ChatInput stands in, but the REAL SearchPanel mounts inside it — the same
// wiring ChatEditorPane uses (sessionId from the session store, always
// visible so the test needs no mode switching).
vi.mock('./ChatInput', async () => {
  const { SearchPanel } = await import('./SearchPanel')
  const { useSessionStore } = await import('@/stores/sessionStore')
  return {
    ChatInput: function ChatInputSearchHost() {
      const activeSessionId = useSessionStore((s) => s.activeSessionId)
      return <SearchPanel sessionId={activeSessionId} visible />
    },
  }
})

import { ChatArea } from './ChatArea'
import { useChatStore } from '@/stores/chatStore'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useSessionStore } from '@/stores/sessionStore'
import { SEARCH_CATEGORIES, type SearchCategory } from '@/lib/chatSearch'
import type { ChatMessageUI } from '@/types/messages'

function msg(id: string, type: ChatMessageUI['type'], content: string): ChatMessageUI {
  return { id, sessionId: 's1', type, content, timestamp: 1 }
}

const MESSAGES = [
  msg('u1', 'user', 'first question'),
  msg('a1', 'assistant', 'answer findme one'),
  msg('u2', 'user', 'second question'),
  msg('a2', 'assistant', 'answer findme two'),
  // Third turn: a thought whose REASONING carries 'findme' under the every-
  // category default (thoughts classify 'collapsed', category 'reasoning').
  // Corpus honesty: the former
  // Body-less reflect card is no longer a corpus entry at all — its args
  // never render anywhere — so the hidden-match surface here is real folded
  // work the navigation can reveal and mark.
  msg('u3', 'user', 'third question'),
  {
    ...msg('t1', 'thought', ''),
    metadata: { reasoning: 'quietly scanning findme-helper inside the reasoning', step_num: 1 },
  },
]

let container: HTMLDivElement
let root: Root
let scrollTo: ReturnType<typeof vi.fn>

async function flushEffects(): Promise<void> {
  // Let the mount effects' mocked async continuations (history load, task-flag
  // restore, bookmark load) settle INSIDE act, so no store update lands
  // outside it.
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
    await Promise.resolve()
  })
}

function mountChatArea(): void {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(<ChatArea />)
  })
  // jsdom implements no element scrolling: stub the transcript viewport's
  // scrollTo so the navigation path is observable (and silent).
  const viewport = container.querySelector<HTMLElement>('.custom-scrollbar')
  expect(viewport).not.toBeNull()
  scrollTo = vi.fn()
  const vp = viewport as HTMLElement
  vp.scrollTo = scrollTo as unknown as typeof vp.scrollTo
}

// --- SearchPanel helpers (the native-setter input trick from SearchPanel.test) --

const NATIVE_VALUE_SETTER = Object.getOwnPropertyDescriptor(
  window.HTMLInputElement.prototype,
  'value',
)?.set

function queryInput(): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>('[data-testid="search-input"]')
  expect(input).not.toBeNull()
  return input as HTMLInputElement
}

function typeQuery(value: string): void {
  const input = queryInput()
  act(() => {
    NATIVE_VALUE_SETTER?.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function clickButton(testId: string): void {
  const btn = container.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`)
  expect(btn).not.toBeNull()
  act(() => {
    ;(btn as HTMLButtonElement).dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
}

function counter(): string {
  const el = container.querySelector('[data-testid="search-results-count"]')
  expect(el).not.toBeNull()
  return el?.textContent ?? ''
}

/** The bookmark key of the single row currently annotated as the active match. */
function activeRowKey(): string | null {
  return container.querySelector('[data-search-active]')?.getAttribute('data-bookmark-id') ?? null
}

function row(key: string): HTMLElement {
  const el = container.querySelector<HTMLElement>(`[data-bookmark-id="${key}"]`)
  expect(el).not.toBeNull()
  return el as HTMLElement
}

/** One animation frame (the scroll manager's poll granularity). */
function nextFrame(): Promise<void> {
  return new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
}

beforeEach(async () => {
  // ToolCard titles render EllipsisHint, which sizes itself with
  // ResizeObserver — jsdom provides none (the same stub the sibling chat
  // component tests install). rAF stays real: the navigation poll tests
  // drive it frame by frame.
  vi.stubGlobal('ResizeObserver', class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
  useSearchStore.getState().clear()
  useInputModeStore.setState({ mode: 'search' })
  useSessionStore.setState({ activeSessionId: 's1' })
  useChatStore.setState({
    messages: { s1: Object.fromEntries(MESSAGES.map((m) => [m.id, m])) },
    messageOrder: { s1: MESSAGES.map((m) => m.id) },
  })
  mountChatArea()
  await flushEffects()
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
  useInputModeStore.setState({ mode: 'chat' })
})

describe('ChatArea chat search end-to-end', () => {
  it('query → Search renders the counter, annotates the rows and highlights the active document', () => {
    act(() => {
      useSearchStore.getState().set({ categories: new Set<SearchCategory>(['messages']) })
    })
    typeQuery('findme')
    clickButton('search-run')

    expect(counter()).toBe('1 of 2')

    // Row annotations (BookmarkableRow ↔ searchStore counts/active index):
    // both answer rows carry data-search-hit; the first match's row is active.
    expect(row('a1').hasAttribute('data-search-hit')).toBe(true)
    expect(row('a2').hasAttribute('data-search-hit')).toBe(true)
    expect(activeRowKey()).toBe('a1')

    // Inline markdown highlighting through the real provider: the active
    // match's document marks its occurrence "active", the other document's
    // marks stay plain hits.
    const activeMarks = row('a1').querySelectorAll('mark[data-search-mark="active"]')
    expect(activeMarks).toHaveLength(1)
    expect(row('a2').querySelectorAll('mark[data-search-mark="hit"]').length).toBeGreaterThan(0)
    expect(row('a2').querySelectorAll('mark[data-search-mark="active"]')).toHaveLength(0)
  })

  it('next scrolls to the next match and moves the active row + mark; prev returns', async () => {
    act(() => {
      useSearchStore.getState().set({ categories: new Set<SearchCategory>(['messages']) })
    })
    typeQuery('findme')
    clickButton('search-run')
    expect(counter()).toBe('1 of 2')
    scrollTo.mockClear()

    clickButton('search-next')
    // Landing is now MARK-CENTERED and asynchronous: the step's React commit
    // moves the "active" mark to the target row, and the scroll manager's
    // rAF poll scrolls only once that mark is in the DOM (a row-start write
    // would leave the highlighted token below the fold on a tall row). Two
    // frames cover commit + poll.
    await nextFrame()
    await nextFrame()
    expect(counter()).toBe('2 of 2')
    expect(activeRowKey()).toBe('a2')
    // The navigation scrolled the transcript viewport (jsdom cannot verify
    // pixels; the write is the observable).
    expect(scrollTo).toHaveBeenCalled()
    expect(row('a2').querySelectorAll('mark[data-search-mark="active"]')).toHaveLength(1)
    expect(row('a1').querySelectorAll('mark[data-search-mark="active"]')).toHaveLength(0)

    clickButton('search-prev')
    await nextFrame()
    await nextFrame()
    expect(counter()).toBe('1 of 2')
    expect(activeRowKey()).toBe('a1')
    expect(row('a1').querySelectorAll('mark[data-search-mark="active"]')).toHaveLength(1)
    expect(row('a2').querySelectorAll('mark[data-search-mark="active"]')).toHaveLength(0)
  })

  it('wraparound: prev before the first match lands on the last, next after the last lands on the first', () => {
    act(() => {
      useSearchStore.getState().set({ categories: new Set<SearchCategory>(['messages']) })
    })
    typeQuery('findme')
    clickButton('search-run')
    expect(counter()).toBe('1 of 2')

    clickButton('search-prev')
    expect(counter()).toBe('2 of 2')
    expect(activeRowKey()).toBe('a2')

    clickButton('search-next')
    expect(counter()).toBe('1 of 2')
    expect(activeRowKey()).toBe('a1')
  })

  it('a match inside folded turn work (thought reasoning, every category) reveals the block and lands on the mark', async () => {
    // The thought's reasoning classifies 'collapsed' and renders inside the
    // turn-work block's folded container. The navigation must reveal the
    // owning block, let the mark mount on the freshly rendered reasoning
    // text, and land mark-centered.
    act(() => {
      useSearchStore.getState().set({ categories: new Set(SEARCH_CATEGORIES) })
    })
    typeQuery('findme')
    clickButton('search-run')
    expect(counter()).toBe('1 of 3')

    // Step 1 lands on the marked assistant answer (mark-centered write).
    scrollTo.mockClear()
    clickButton('search-next')
    await act(async () => {
      await nextFrame()
      await nextFrame()
    })
    expect(activeRowKey()).toBe('a2')
    expect(scrollTo).toHaveBeenCalled()

    // Step 2 lands inside the folded thought: the reveal latch opens the
    // turn-work block, the reasoning mark mounts, and the poll scrolls to it.
    // The landing's collapsible expansion fires in the rAF poll continuation —
    // the frame flushes AND the waitFor both run INSIDE act scopes, so the
    // CollapsibleBlock/Presence updates they trigger stay act-wrapped.
    scrollTo.mockClear()
    clickButton('search-next')
    await act(async () => {
      await nextFrame()
      await nextFrame()
    })
    expect(activeRowKey()).toBe('t1')
    await act(async () => {
      await vi.waitFor(() => expect(scrollTo).toHaveBeenCalled())
    })
  })

  it('leaving search mode clears marks and row annotations; re-entering restores them', async () => {
    act(() => {
      useSearchStore.getState().set({ categories: new Set<SearchCategory>(['messages']) })
    })
    typeQuery('findme')
    clickButton('search-run')
    expect(counter()).toBe('1 of 2')
    expect(container.querySelectorAll('mark[data-search-mark]').length).toBeGreaterThan(0)
    expect(container.querySelector('[data-search-hit]')).not.toBeNull()

    // Back to chat mode: the provider value swaps to the shared empty state —
    // every document re-derives its token-less render (original cached parse,
    // no re-parse), and the row annotations gate off with the same visibility flag.
    act(() => {
      useInputModeStore.setState({ mode: 'chat' })
    })
    await nextFrame()
    expect(container.querySelectorAll('mark[data-search-mark]')).toHaveLength(0)
    expect(container.querySelector('[data-search-hit]')).toBeNull()
    expect(container.querySelector('[data-search-active]')).toBeNull()

    // Re-entering search mode restores the live state: marks, annotations, count —
    // without re-running the scan (the store kept its results).
    act(() => {
      useInputModeStore.setState({ mode: 'search' })
    })
    await nextFrame()
    expect(container.querySelectorAll('mark[data-search-mark]').length).toBeGreaterThan(0)
    expect(container.querySelector('[data-search-hit]')).not.toBeNull()
    expect(counter()).toBe('1 of 2')
  })
})
