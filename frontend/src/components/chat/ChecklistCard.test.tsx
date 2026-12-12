// @vitest-environment jsdom
// Fix 3a: a match inside a COLLAPSED checklist is counted by the corpus but
// its mark cannot mount (the `<ul>` rows unmount when the card folds). The
// navigation latch must re-open the card when the active match targets it.
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { ChecklistCard } from './ChecklistCard'
import { SearchHighlightContext, type SearchRenderState } from './SearchHighlightContext'
import { collapsibleRegistry } from './collapsibleRegistry'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import type { DisplayItem } from '@/types/messages'

type ChecklistItem = Extract<DisplayItem, { kind: 'checklist' }>

const ITEM: ChecklistItem = {
  kind: 'checklist',
  id: 'cl-1',
  stepId: null,
  active: true,
  items: [
    { text: 'findme needle', checked: false },
    { text: 'other row', checked: false },
  ],
}

/** Active match + counts for one match, like a completed run. */
function seedActive(itemKey: string, fieldId: string): void {
  useSearchStore.setState({
    query: 'findme',
    results: [{ itemKey, fieldId, start: 0, end: 6 }],
    countsByItem: new Map([[itemKey, 1]]),
    activeIndex: 0,
  })
}

/** Highlight provider state mirroring the seeded run (the token mounts marks). */
function renderState(itemKey: string, fieldId: string): SearchRenderState {
  return {
    query: 'findme',
    caseSensitive: false,
    regex: false,
    results: [{ itemKey, fieldId, start: 0, end: 6 }],
    activeIndex: 0,
  }
}

describe('ChecklistCard chat-search latch', () => {
  let container: HTMLElement
  let root: Root | null = null

  const render = (state: SearchRenderState): void => {
    act(() => {
      root!.render(
        <SearchHighlightContext.Provider value={state}>
          <ChecklistCard item={ITEM} />
        </SearchHighlightContext.Provider>,
      )
    })
  }

  const ul = (): HTMLElement | null => container.querySelector('ul')
  const headerButton = (): HTMLElement => container.querySelector('button')!

  beforeEach(() => {
    document.body.replaceChildren()
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    useSearchStore.getState().clear()
    useInputModeStore.setState({ mode: 'search' })
  })

  afterEach(() => {
    act(() => root?.unmount())
    root = null
    document.body.replaceChildren()
    useSearchStore.getState().clear()
    useInputModeStore.setState({ mode: 'chat' })
  })

  it('open by default: rows mount and marks light', () => {
    seedActive('cl-1', 'items.0')
    render(renderState('cl-1', 'items.0'))
    expect(ul()).not.toBeNull()
    expect(container.querySelector('mark[data-search-mark]')).not.toBeNull()
  })

  it('a user-collapsed checklist folds its rows away', () => {
    seedActive('other-item', 'content')
    render(renderState('other-item', 'content'))
    act(() => { headerButton().click() })
    expect(ul()).toBeNull()
  })

  it('latches open when the active match targets the collapsed checklist', () => {
    seedActive('other-item', 'content')
    render(renderState('other-item', 'content'))
    act(() => { headerButton().click() })
    expect(ul()).toBeNull()

    // Navigation lands on the checklist's item row — the card must re-open
    // so the counted match can mount its mark. The highlight provider state
    // moves with the run (the transcript re-renders consumers with the fresh
    // render state on every navigation step).
    act(() => { seedActive('cl-1', 'items.0') })
    render(renderState('cl-1', 'items.0'))
    expect(ul()).not.toBeNull()
    expect(container.querySelector('mark[data-search-mark]')).not.toBeNull()
    expect(container.querySelector('mark[data-search-mark]')!.textContent).toBe('findme')
  })

  it('stays collapsed when the active match lives elsewhere', () => {
    seedActive('other-item', 'content')
    render(renderState('other-item', 'content'))
    act(() => { headerButton().click() })
    act(() => {
      useSearchStore.setState({
        results: [{ itemKey: 'third-item', fieldId: 'content', start: 0, end: 6 }],
        activeIndex: 0,
      })
    })
    expect(ul()).toBeNull()
    expect(container.querySelector('mark[data-search-mark]')).toBeNull()
  })

  it('does not register in collapsibleRegistry (no collapse-all participation)', () => {
    seedActive('other-item', 'content')
    render(renderState('other-item', 'content'))
    // The card owns its open state locally; a registry entry would pull it
    // into the collapse-all sweep, which must only fold CollapsibleBlock
    // cards.
    expect(collapsibleRegistry.get('cl-1')).toBeUndefined()
  })
})
