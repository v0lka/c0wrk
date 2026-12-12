// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import type { DisplayItem } from '@/types/messages'
import { ThoughtBlock } from './ThoughtBlock'
import { SearchHighlightContext, type SearchRenderState } from './SearchHighlightContext'
import { collapsibleRegistry } from './collapsibleRegistry'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'

// ThoughtBlock's reasoning preview truncates at MAX_CHARS (500); a match
// beyond the cut is invisible until "Show more". The navigation latch must
// expand it when the ACTIVE match points at this thought's reasoning field.

const LONG_HEAD = 'a'.repeat(500)
const ITEM: Extract<DisplayItem, { kind: 'thought' }> = {
  kind: 'thought',
  id: 'thought-1-1000',
  stepNum: 1,
  content: '',
  reasoning: `${LONG_HEAD} the findme needle sits beyond the preview cut`,
}

const ACTIVE: SearchRenderState = {
  query: 'findme',
  caseSensitive: false,
  regex: false,
  results: [{ itemKey: 'thought-1-1000', fieldId: 'reasoning', start: 510, end: 516 }],
  activeIndex: 0,
}

const ELSEWHERE: SearchRenderState = {
  query: 'findme',
  caseSensitive: false,
  regex: false,
  results: [{ itemKey: 'thought-9-999', fieldId: 'reasoning', start: 0, end: 6 }],
  activeIndex: 0,
}

let root: Root | null = null

function render(state: SearchRenderState): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(
      <SearchHighlightContext.Provider value={state}>
        <ThoughtBlock item={ITEM} />
      </SearchHighlightContext.Provider>,
    )
  })
  return container
}

describe('ThoughtBlock chat-search truncation latch', () => {
  beforeEach(() => {
    document.body.replaceChildren()
    useInputModeStore.setState({ mode: 'search' })
  })

  afterEach(() => {
    act(() => root?.unmount())
    root = null
    document.body.replaceChildren()
    useInputModeStore.setState({ mode: 'chat' })
    useSearchStore.getState().clear()
  })

  it('latches the full reasoning open when the active match points at this reasoning', () => {
    useSearchStore.setState({
      query: 'findme',
      results: [...ACTIVE.results],
      countsByItem: new Map([['thought-1-1000', 1]]),
      activeIndex: 0,
    })
    const container = render(ACTIVE)

    // Latched open: "Show less" (not "Show more"), and the needle text plus
    // its mark are mounted. The Reasoning FOLD itself is opened by the
    // navigation's reveal latch (the same collapsibleRegistry every block
    // registers with) — ThoughtBlock's latch only lifts the 500-char cut.
    act(() => {
      collapsibleRegistry.get('thought-1-1000')?.(true)
    })
    const toggle = [...container.querySelectorAll('button')].find((b) => b.textContent === 'Show less')
    expect(toggle).not.toBeNull()
    expect(container.textContent).toContain('findme needle')
    expect(container.querySelector('mark[data-search-mark]')).not.toBeNull()
  })

  it('keeps the preview truncated for a thought that is not the active match', () => {
    useSearchStore.setState({
      query: 'findme',
      results: [...ELSEWHERE.results],
      countsByItem: new Map(),
      activeIndex: 0,
    })
    const container = render(ELSEWHERE)

    const showMore = [...container.querySelectorAll('button')].find((b) => b.textContent === 'Show more')
    expect(showMore).not.toBeNull()
    // The needle sits beyond the cut — no mark can mount on the preview.
    expect(container.textContent).not.toContain('findme needle')
    expect(container.querySelector('mark[data-search-mark]')).toBeNull()
  })

  it('an explicit Show less collapses even while the active match sits on this block', () => {
    useSearchStore.setState({
      query: 'findme',
      results: [...ACTIVE.results],
      countsByItem: new Map([['thought-1-1000', 1]]),
      activeIndex: 0,
    })
    const container = render(ACTIVE)
    act(() => {
      collapsibleRegistry.get('thought-1-1000')?.(true)
    })
    expect([...container.querySelectorAll('button')].some((b) => b.textContent === 'Show less')).toBe(true)
    // The user collapses: the latch must dismiss (not win the enabled-flip
    // race and instantly re-expand).
    const showLess = [...container.querySelectorAll('button')].find((b) => b.textContent === 'Show less')!
    act(() => { showLess.dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    const showMore = [...container.querySelectorAll('button')].find((b) => b.textContent === 'Show more')
    expect(showMore).not.toBeNull()
    expect(container.textContent).not.toContain('findme needle')
    // And the button keeps working: Show more expands again.
    act(() => { showMore!.dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(container.textContent).toContain('findme needle')
  })
})
