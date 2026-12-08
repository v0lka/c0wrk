// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { ReactNode } from 'react'

// Same environment mocks as lib/markdownConfig.test.tsx: Markdown internals
// (theme persistence, mermaid code-split, viewer store, workspace APIs) must
// not reach the Wails runtime or localStorage from a unit test.
vi.mock('@/stores/themeStore', () => ({
  useThemeStore: (selector: (s: { themeId: string; customThemes: { id: string; name: string; type: string }[] }) => unknown) =>
    selector({ themeId: 'default-dark', customThemes: [] }),
  selectActiveThemeType: (s: { themeId: string; customThemes: { id: string; name: string; type: string }[] }) =>
    s.themeId === 'default-light' ? 'light' : 'dark',
}))
vi.mock('mermaid', () => ({
  default: {
    initialize: vi.fn(),
    render: vi.fn().mockResolvedValue({ svg: '<svg id="d" width="10" height="10"/>' }),
  },
}))
const fileViewerMock = vi.hoisted(() => ({
  openFile: vi.fn(),
  openFileAtLine: vi.fn(),
}))
const chatRootMock = vi.hoisted(() => ({
  resolveChatWorkspaceRoot: vi.fn(),
}))
const workspaceApiMock = vi.hoisted(() => ({
  probePathStat: vi.fn(),
  readFileAsDataURL: vi.fn().mockRejectedValue(new Error('no bindings')),
}))
vi.mock('@/stores/fileViewerStore', () => ({
  useFileViewerStore: { getState: () => fileViewerMock },
}))
vi.mock('@/lib/chatWorkspaceRoot', () => ({
  resolveChatWorkspaceRoot: chatRootMock.resolveChatWorkspaceRoot,
}))
vi.mock('@/api/workspace', () => ({
  probePathStat: workspaceApiMock.probePathStat,
  readFileAsDataURL: workspaceApiMock.readFileAsDataURL,
}))

import { AssistantMessage } from './AssistantMessage'
import { UserMessageContent } from './UserMessageContent'
import { ThoughtBlock } from './ThoughtBlock'
import { ThoughtGroupBlock } from './ThoughtGroupBlock'
import { SearchHighlightContext, type SearchRenderState } from './SearchHighlightContext'
import { buildSearchHighlightToken } from '@/lib/rehypeSearchMark'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'

// --- Fixtures ---

const message = (id: string, content: string): ChatMessageUI => ({
  id,
  sessionId: 's1',
  type: 'assistant',
  content,
  timestamp: 1,
})

const assistantItem = (
  id: string,
  content: string,
): Extract<DisplayItem, { kind: 'assistant' }> => ({
  kind: 'assistant',
  message: message(id, content),
})

function renderState(partial: Partial<SearchRenderState>): SearchRenderState {
  return {
    query: 'needle',
    caseSensitive: false,
    regex: false,
    results: [],
    activeIndex: -1,
    ...partial,
  }
}

const match = (itemKey: string, fieldId: string): SearchRenderState['results'][number] => ({
  itemKey,
  fieldId,
  start: 0,
  end: 1,
})

/** Mount children under the search context (or without it when null). */
function Scope({ state, children }: { state: SearchRenderState | null; children: ReactNode }) {
  if (!state) return <>{children}</>
  return <SearchHighlightContext.Provider value={state}>{children}</SearchHighlightContext.Provider>
}

describe('chat search highlight threading', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    document.body.replaceChildren()
  })

  function render(node: ReactNode) {
    return act(async () => {
      root.render(node)
      await Promise.resolve()
      await Promise.resolve()
    })
  }

  const marks = () => container.querySelectorAll('mark[data-search-mark]')
  const hitMarks = () => container.querySelectorAll('mark[data-search-mark="hit"]')
  const activeMarks = () => container.querySelectorAll('mark[data-search-mark="active"]')

  function openCollapsible() {
    return act(async () => {
      // CollapsibleTrigger renders a <button> header; Radix unmounts closed
      // content, so the inner markdown only exists once it is open.
      const trigger = container.querySelector('button')!
      trigger.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
      await Promise.resolve()
    })
  }

  describe('AssistantMessage', () => {
    it('marks the content occurrences of its own message, active one included', async () => {
      const item = assistantItem('m1', 'a needle here, another needle there')
      const state = renderState({
        results: [match('m1', 'content'), match('m1', 'content')],
        activeIndex: 1,
      })
      await render(
        <Scope state={state}>
          <AssistantMessage item={item} />
        </Scope>,
      )
      expect(hitMarks()).toHaveLength(1)
      expect(activeMarks()).toHaveLength(1)
      expect(activeMarks()[0]!.textContent).toBe('needle')
    })

    it('renders no marks when the search context is absent', async () => {
      await render(<AssistantMessage item={assistantItem('m1', 'a needle here')} />)
      expect(marks()).toHaveLength(0)
    })

    it('renders no marks when the matches belong to another message', async () => {
      const state = renderState({ results: [match('other', 'content')], activeIndex: 0 })
      await render(
        <Scope state={state}>
          <AssistantMessage item={assistantItem('m1', 'a needle here')} />
        </Scope>,
      )
      expect(marks()).toHaveLength(0)
    })

    it('never highlights the streaming bubble (no corpus identity yet)', async () => {
      const state = renderState({ results: [match('m1', 'content')], activeIndex: 0 })
      await render(
        <Scope state={state}>
          <AssistantMessage content="streaming needle" isStreaming />
        </Scope>,
      )
      expect(marks()).toHaveLength(0)
    })
  })

  describe('ThoughtBlock', () => {
    it('highlights the content field outside the collapsible', async () => {
      const item: DisplayItem = {
        kind: 'thought',
        id: 't1',
        stepNum: 1,
        content: 'plan mentions needle',
      }
      const state = renderState({ results: [match('t1', 'content')] })
      await render(
        <Scope state={state}>
          <ThoughtBlock item={item} />
        </Scope>,
      )
      expect(hitMarks()).toHaveLength(1)
      expect(hitMarks()[0]!.textContent).toBe('needle')
    })

    it('highlights the reasoning field once the block is open', async () => {
      const item: DisplayItem = {
        kind: 'thought',
        id: 't2',
        stepNum: 1,
        content: '',
        reasoning: 'thinking about the needle',
      }
      const state = renderState({ results: [match('t2', 'reasoning')] })
      await render(
        <Scope state={state}>
          <ThoughtBlock item={item} />
        </Scope>,
      )
      // Closed by default — Radix unmounts the content.
      expect(marks()).toHaveLength(0)
      await openCollapsible()
      expect(hitMarks()).toHaveLength(1)
      expect(hitMarks()[0]!.textContent).toBe('needle')
    })

    it('suppresses highlighting in the TRUNCATED reasoning preview', async () => {
      // Match sits well within the 500-char preview; only the gate keeps the
      // offset-mismatched preview unmarked (the offsets belong to the full
      // corpus text).
      const longReasoning = `needle ${'x'.repeat(600)}`
      const item: DisplayItem = {
        kind: 'thought',
        id: 't3',
        stepNum: 1,
        content: '',
        reasoning: longReasoning,
      }
      const state = renderState({ results: [match('t3', 'reasoning')] })
      await render(
        <Scope state={state}>
          <ThoughtBlock item={item} />
        </Scope>,
      )
      await openCollapsible()
      expect(marks()).toHaveLength(0)
      await act(async () => {
        const showMore = [...container.querySelectorAll('button')].find(
          (b) => b.textContent === 'Show more',
        )!
        showMore.dispatchEvent(new MouseEvent('click', { bubbles: true }))
        await Promise.resolve()
      })
      // Full text shown → the token applies again.
      expect(hitMarks()).toHaveLength(1)
    })
  })

  describe('ThoughtGroupBlock', () => {
    it('highlights per-thought corpus fields (thoughts.<i>)', async () => {
      const item: DisplayItem = {
        kind: 'thought_group',
        id: 'g1',
        thoughts: [
          { content: 'first thought' },
          { content: 'second thought has the needle' },
        ],
      }
      const state = renderState({ results: [match('g1', 'thoughts.1')] })
      await render(
        <Scope state={state}>
          <ThoughtGroupBlock item={item} />
        </Scope>,
      )
      expect(marks()).toHaveLength(0)
      await openCollapsible()
      expect(hitMarks()).toHaveLength(1)
      expect(hitMarks()[0]!.textContent).toBe('needle')
    })

    it('highlights a per-thought reasoning field (thoughts.<i>.reasoning)', async () => {
      const item: DisplayItem = {
        kind: 'thought_group',
        id: 'g2',
        thoughts: [
          { content: 'a', reasoning: 'reasoning with needle inside' },
          { content: 'b' },
        ],
      }
      const token = buildSearchHighlightToken({ query: 'needle', activeOccurrence: 0 })
      const state = renderState({
        query: 'needle',
        results: [match('g2', 'thoughts.0.reasoning')],
        activeIndex: 0,
      })
      // The derived token must equal the direct build for the same state —
      // the context is the only producer of tokens the components see.
      expect(token).toBe(
        buildSearchHighlightToken({ query: 'needle', caseSensitive: false, regex: false, activeOccurrence: 0 }),
      )
      await render(
        <Scope state={state}>
          <ThoughtGroupBlock item={item} />
        </Scope>,
      )
      await openCollapsible()
      expect(marks()).toHaveLength(1)
    })

    it('leaves other thoughts untouched when only one has matches', async () => {
      const item: DisplayItem = {
        kind: 'thought_group',
        id: 'g3',
        thoughts: [{ content: 'no match here' }, { content: 'needle here' }],
      }
      const state = renderState({ results: [match('g3', 'thoughts.1')] })
      await render(
        <Scope state={state}>
          <ThoughtGroupBlock item={item} />
        </Scope>,
      )
      await openCollapsible()
      expect(hitMarks()).toHaveLength(1)
      expect(container.textContent).toContain('no match here')
    })
  })

  describe('partitioned user message (mixed /-ref path)', () => {
    // Qualified refs keep the fixture catalog-free (a plain /name resolves its
    // kind through refCatalogs at display time): the segments are text / chip
    // / text / chip / text. No chip label contains the query, so every match
    // lives in a TEXT segment and the per-node offsets must bridge the chips.
    const MIXED = 'check /mcp: review this and /skill: fix that a bit please'

    it('lights exactly ONE active mark — the field-rank-0 occurrence, not every node\'s first', async () => {
      await render(
        <UserMessageContent
          content={MIXED}
          searchHighlight={buildSearchHighlightToken({ query: 'a', activeOccurrence: 0 })}
        />,
      )
      // 4 matches: 'and' (rank 0) + 'that' / 'a' / 'please' (ranks 1-3).
      expect(marks()).toHaveLength(4)
      expect(activeMarks()).toHaveLength(1)
      // Without the per-node offsets every match-bearing node numbered from
      // zero — THREE active marks at once (each segment's first occurrence).
      expect(activeMarks()[0]!.textContent).toBe('a')
      expect(Array.from(marks()).indexOf(activeMarks()[0]!)).toBe(0)
    })

    it('lights exactly ONE active mark in the RIGHT node (the offset skips earlier segments)', async () => {
      // Global rank 2 = the standalone 'a' of the last segment, whose LOCAL
      // rank is 1 — only the cumulative offset maps one to the other (the
      // buggy local numbering lit that segment's rank 2 = 'please' instead).
      await render(
        <UserMessageContent
          content={MIXED}
          searchHighlight={buildSearchHighlightToken({ query: 'a', activeOccurrence: 2 })}
        />,
      )
      expect(activeMarks()).toHaveLength(1)
      expect(Array.from(marks()).indexOf(activeMarks()[0]!)).toBe(2)
    })

    it('a chip label is its own offset segment: a chip match lights inside the chip', async () => {
      await render(
        <UserMessageContent
          content={MIXED}
          searchHighlight={buildSearchHighlightToken({ query: 'review', activeOccurrence: 0 })}
        />,
      )
      expect(marks()).toHaveLength(1)
      expect(activeMarks()).toHaveLength(1)
      expect(activeMarks()[0]!.textContent).toBe('review')
    })

    it('a rank beyond the field total lights no active mark at all', async () => {
      await render(
        <UserMessageContent
          content={MIXED}
          searchHighlight={buildSearchHighlightToken({ query: 'a', activeOccurrence: 9 })}
        />,
      )
      expect(marks()).toHaveLength(4)
      expect(activeMarks()).toHaveLength(0)
    })
  })
})
