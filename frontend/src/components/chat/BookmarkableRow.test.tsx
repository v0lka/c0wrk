// @vitest-environment jsdom
// Chat-search annotations on BookmarkableRow: a row with ≥1 match carries
// data-search-hit, the row owning the currently navigated match (the store's
// wrap-around step cursor) additionally carries data-search-active. The
// attributes key off the same bookmarkKey the search corpus uses as itemKey.
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { BookmarkableRow } from './BookmarkableRow'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'

let container: HTMLElement
let root: Root

function msg(id: string, content: string): ChatMessageUI {
  return { id, sessionId: 's1', type: 'assistant', content, timestamp: 0 }
}
// Explicit stable ids: the row's data-bookmark-id (and the corpus itemKey)
// for message-backed items IS the message id.
const assistant = (id: string, content: string): DisplayItem => ({ kind: 'assistant', message: msg(id, content) })

/** Two searchable rows — 'alpha' matches both, so each becomes a hit. */
const transcript = (): DisplayItem[] => [assistant('m1', 'alpha one'), assistant('m2', 'alpha two')]

function renderRows(items: DisplayItem[]): void {
  act(() => {
    root.render(
      <>
        {items.map((item) => (
          <BookmarkableRow key={item.kind === 'assistant' ? item.message.id : item.kind} item={item} content={<div>{'body'}</div>} />
        ))}
      </>,
    )
  })
}

const row = (id: string): Element | null => container.querySelector(`[data-bookmark-id="${id}"]`)

beforeEach(() => {
  container = document.createElement('div')
  document.body.replaceChildren(container)
  root = createRoot(container)
  useSearchStore.getState().clear()
  // Row annotations only render while the input area is in search mode (the
  // same gate ChatArea applies to the highlight context).
  useInputModeStore.setState({ mode: 'search' })
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.replaceChildren()
  useInputModeStore.setState({ mode: 'chat' })
})

describe('BookmarkableRow search annotations', () => {
  it('renders no search annotations before any search ran', () => {
    renderRows(transcript())
    expect(row('m1')?.hasAttribute('data-search-hit')).toBe(false)
    expect(row('m1')?.hasAttribute('data-search-active')).toBe(false)
    expect(row('m2')?.hasAttribute('data-search-hit')).toBe(false)
    expect(row('m2')?.hasAttribute('data-search-active')).toBe(false)
  })

  it('marks matching rows data-search-hit and the navigated one data-search-active', () => {
    renderRows(transcript())
    act(() => {
      useSearchStore.getState().set({ query: 'alpha' })
      useSearchStore.getState().run(transcript())
    })

    // One match per row; the run resets the cursor to the first match (m1).
    expect(row('m1')?.hasAttribute('data-search-hit')).toBe(true)
    expect(row('m2')?.hasAttribute('data-search-hit')).toBe(true)
    expect(row('m1')?.hasAttribute('data-search-active')).toBe(true)
    expect(row('m2')?.hasAttribute('data-search-active')).toBe(false)
  })

  it('moves data-search-active with wrap-around prev/next stepping', () => {
    renderRows(transcript())
    act(() => {
      useSearchStore.getState().set({ query: 'alpha' })
      useSearchStore.getState().run(transcript())
    })

    // next past the last match wraps to the first…
    act(() => useSearchStore.getState().step(1))
    expect(row('m1')?.hasAttribute('data-search-active')).toBe(false)
    expect(row('m2')?.hasAttribute('data-search-active')).toBe(true)
    act(() => useSearchStore.getState().step(1))
    expect(row('m1')?.hasAttribute('data-search-active')).toBe(true)
    expect(row('m2')?.hasAttribute('data-search-active')).toBe(false)

    // …and prev before the first wraps to the last.
    act(() => useSearchStore.getState().step(-1))
    expect(row('m1')?.hasAttribute('data-search-active')).toBe(false)
    expect(row('m2')?.hasAttribute('data-search-active')).toBe(true)
  })

  it('drops both annotations on clear()', () => {
    renderRows(transcript())
    act(() => {
      useSearchStore.getState().set({ query: 'alpha' })
      useSearchStore.getState().run(transcript())
    })
    expect(row('m1')?.hasAttribute('data-search-hit')).toBe(true)

    act(() => useSearchStore.getState().clear())

    expect(row('m1')?.hasAttribute('data-search-hit')).toBe(false)
    expect(row('m1')?.hasAttribute('data-search-active')).toBe(false)
    expect(row('m2')?.hasAttribute('data-search-hit')).toBe(false)
    expect(row('m2')?.hasAttribute('data-search-active')).toBe(false)
  })

  it('keeps a row without matches annotation-free while others are hits', () => {
    renderRows(transcript())
    act(() => {
      useSearchStore.getState().set({ query: 'two' })
      useSearchStore.getState().run(transcript())
    })

    expect(row('m1')?.hasAttribute('data-search-hit')).toBe(false)
    expect(row('m1')?.hasAttribute('data-search-active')).toBe(false)
    expect(row('m2')?.hasAttribute('data-search-hit')).toBe(true)
    expect(row('m2')?.hasAttribute('data-search-active')).toBe(true)
  })
})
