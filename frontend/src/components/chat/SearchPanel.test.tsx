// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { SearchPanel } from './SearchPanel'
import { SEARCH_CATEGORIES } from '@/lib/chatSearch'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useChatStore } from '@/stores/chatStore'
import type { ChatMessageUI } from '@/types/messages'

// A tiny transcript with every area class the scope toggle discriminates:
// m1 is a user message (main), m2 a status/service message (turn work →
// collapsed), m3 the final assistant answer (tail → main).
function msg(id: string, type: ChatMessageUI['type'], content: string): ChatMessageUI {
  return { id, sessionId: 's1', type, content, timestamp: 1 }
}

const MESSAGES = {
  m1: msg('m1', 'user', 'alpha one findme'),
  m2: msg('m2', 'status', 'findme service note'),
  m3: msg('m3', 'assistant', 'alpha answer findme final'),
}

function seedTranscript(sessionId: string): void {
  useChatStore.setState({
    messages: { [sessionId]: { m1: MESSAGES.m1, m2: MESSAGES.m2, m3: MESSAGES.m3 } },
    messageOrder: { [sessionId]: ['m1', 'm2', 'm3'] },
  })
}

let container: HTMLDivElement
let root: Root

interface PanelProps {
  sessionId?: string | null
  visible?: boolean
}

function renderPanel(props: PanelProps = {}): void {
  act(() => {
    root.render(
      <SearchPanel sessionId={props.sessionId ?? 's1'} visible={props.visible ?? true} />,
    )
  })
}

function queryInput(): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>('[data-testid="search-input"]')
  expect(input).not.toBeNull()
  return input as HTMLInputElement
}

const NATIVE_VALUE_SETTER = Object.getOwnPropertyDescriptor(
  window.HTMLInputElement.prototype,
  'value',
)?.set

function typeQuery(value: string): void {
  const input = queryInput()
  act(() => {
    // The native prototype setter bypasses React's instance value-tracker
    // patch, so the dispatched `input` event registers as a real change.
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

function checkbox(testId: string): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>(`input[data-testid="${testId}"]`)
  expect(input).not.toBeNull()
  return input as HTMLInputElement
}

function counter(): string {
  const el = container.querySelector('[data-testid="search-results-count"]')
  expect(el).not.toBeNull()
  return el?.textContent ?? ''
}

function pressEnter(mods: KeyboardEventInit = {}): void {
  act(() => {
    queryInput().dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, ...mods }),
    )
  })
}

beforeEach(() => {
  useSearchStore.getState().clear()
  useChatStore.setState({ messages: {}, messageOrder: {} })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
})

describe('SearchPanel controls', () => {
  it('renders every control; idle counter; prev/next disabled; no error row', () => {
    renderPanel()
    expect(queryInput().value).toBe('')
    expect(checkbox('search-match-case').checked).toBe(false)
    expect(checkbox('search-regex').checked).toBe(false)
    expect(container.querySelector('[data-testid="search-types"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="search-run"]')).not.toBeNull()
    expect(counter()).toBe('0 results')
    expect(
      (container.querySelector('[data-testid="search-prev"]') as HTMLButtonElement).disabled,
    ).toBe(true)
    expect(
      (container.querySelector('[data-testid="search-next"]') as HTMLButtonElement).disabled,
    ).toBe(true)
    expect(container.querySelector('[data-testid="search-error"]')).toBeNull()
  })

  it('focuses the query input when it becomes visible', () => {
    renderPanel({ visible: true })
    expect(document.activeElement).toBe(queryInput())
  })
})

describe('SearchPanel search runs', () => {
  it('runs on the Search button over the active session transcript; counter navigates and wraps', () => {
    seedTranscript('s1')
    renderPanel()
    typeQuery('findme')
    clickButton('search-run')

    // 'findme' hits the user message, the service note and the final answer.
    expect(counter()).toBe('1 of 3')
    expect(
      (container.querySelector('[data-testid="search-prev"]') as HTMLButtonElement).disabled,
    ).toBe(false)
    expect(
      (container.querySelector('[data-testid="search-next"]') as HTMLButtonElement).disabled,
    ).toBe(false)

    clickButton('search-next')
    expect(counter()).toBe('2 of 3')
    clickButton('search-prev')
    expect(counter()).toBe('1 of 3')
    // Wrap-around at both ends (browser-find semantics via store.step).
    clickButton('search-prev')
    expect(counter()).toBe('3 of 3')
    clickButton('search-next')
    expect(counter()).toBe('1 of 3')
  })

  it('runs on Enter in the query field without clicking the button', () => {
    seedTranscript('s1')
    renderPanel()
    typeQuery('alpha')
    pressEnter()
    expect(counter()).toBe('1 of 2')
  })

  it('clears results when the emptied query is searched again', () => {
    seedTranscript('s1')
    renderPanel()
    typeQuery('alpha')
    clickButton('search-run')
    expect(counter()).toBe('1 of 2')
    typeQuery('')
    clickButton('search-run')
    expect(counter()).toBe('0 results')
  })

  it('shows the invalid-regex error row and zeroes the results', () => {
    seedTranscript('s1')
    renderPanel()
    act(() => {
      checkbox('search-regex').click()
    })
    expect(useSearchStore.getState().regex).toBe(true)
    typeQuery('(')
    clickButton('search-run')

    const error = container.querySelector('[data-testid="search-error"]')
    expect(error).not.toBeNull()
    expect(error?.getAttribute('role')).toBe('alert')
    expect((error?.textContent ?? '').length).toBeGreaterThan(0)
    expect(counter()).toBe('0 results')
    expect(
      (container.querySelector('[data-testid="search-prev"]') as HTMLButtonElement).disabled,
    ).toBe(true)
    expect(
      (container.querySelector('[data-testid="search-next"]') as HTMLButtonElement).disabled,
    ).toBe(true)
  })

  it('honors Match case and re-runs the search immediately on toggle', () => {
    seedTranscript('s1')
    renderPanel()
    // Case-insensitive default: 'Alpha' matches the lowercase occurrences.
    typeQuery('Alpha')
    clickButton('search-run')
    expect(counter()).toBe('1 of 2')

    act(() => {
      checkbox('search-match-case').click()
    })
    expect(useSearchStore.getState().caseSensitive).toBe(true)
    // The toggle re-runs AT ONCE (a checkbox is a filter, not a deferred
    // parameter): the case-sensitive scan finds nothing without a Search
    // click.
    expect(counter()).toBe('0 results')

    act(() => {
      checkbox('search-match-case').click()
    })
    // Toggling back restores the case-insensitive matches immediately too.
    expect(counter()).toBe('1 of 2')
  })

  it('toggling Regular expression re-runs the search immediately (literal → regex semantics)', () => {
    seedTranscript('s1')
    renderPanel()
    // Literal mode: 'a.ph' is a plain string — no transcript text contains
    // the dot literally, so nothing matches.
    typeQuery('a.ph')
    clickButton('search-run')
    expect(counter()).toBe('0 results')

    act(() => {
      checkbox('search-regex').click()
    })
    expect(useSearchStore.getState().regex).toBe(true)
    // Regex semantics applied at once, without a Search click: '.' now
    // matches any character, so 'a.ph' hits 'alpha' in the user message and
    // the final answer.
    expect(counter()).toBe('1 of 2')
    expect(useSearchStore.getState().error).toBeNull()
  })
})

// Derived from SEARCH_CATEGORIES so a new category is picked up here
// automatically (the panel renders one checkbox per category).
const TYPE_TESTIDS = SEARCH_CATEGORIES.map((c) => `search-type-${c}`)

describe('SearchPanel type checkboxes', () => {
  it('renders one checkbox per category, all checked by default', () => {
    renderPanel()
    for (const testId of TYPE_TESTIDS) {
      const box = checkbox(testId)
      expect(box.checked, testId).toBe(true)
    }
  })

  it('unchecking a category re-runs the search immediately (no Search click)', () => {
    seedTranscript('s1')
    renderPanel()

    // Default: every category included — 'findme' hits user + service + assistant.
    typeQuery('findme')
    clickButton('search-run')
    expect(counter()).toBe('1 of 3')

    // System off: the service note (system) drops out without a Search click.
    act(() => {
      checkbox('search-type-system').click()
    })
    expect(useSearchStore.getState().categories).toEqual(new Set(['messages', 'reasoning', 'tools', 'plans']))
    expect(counter()).toBe('1 of 2')

    // Messages off too: only system/service rows could hold the needle — none left.
    act(() => {
      checkbox('search-type-messages').click()
    })
    expect(counter()).toBe('0 results')
    expect(
      (container.querySelector('[data-testid="search-next"]') as HTMLButtonElement).disabled,
    ).toBe(true)

    // Re-checking messages restores their matches instantly.
    act(() => {
      checkbox('search-type-messages').click()
    })
    expect(counter()).toBe('1 of 2')
  })

  it('unchecking every category yields zero results without an error', () => {
    seedTranscript('s1')
    renderPanel()
    typeQuery('findme')
    clickButton('search-run')
    expect(counter()).toBe('1 of 3')

    for (const testId of TYPE_TESTIDS) {
      act(() => {
        checkbox(testId).click()
      })
    }
    expect(counter()).toBe('0 results')
    expect(useSearchStore.getState().error).toBeNull()
    expect(useSearchStore.getState().results).toHaveLength(0)
  })
})

describe('SearchPanel session handling', () => {
  it('keeps query, flags and results across a session prop change (standalone mount)', () => {
    // Session invalidation is the coordination layer's job
    // (hooks/useSessionSearch.ts drops the matches, keeps the scratch). The
    // standalone panel — mounted outside the SessionSearchContext, as in the
    // placeholder branches — owns no session logic at all, so nothing resets
    // here: the state simply persists until a coordination api says
    // otherwise.
    seedTranscript('s1')
    renderPanel()
    typeQuery('alpha')
    clickButton('search-run')
    expect(counter()).toBe('1 of 2')
    expect(useSearchStore.getState().query).toBe('alpha')

    renderPanel({ sessionId: 's2' })
    expect(useSearchStore.getState().query).toBe('alpha')
    expect(useSearchStore.getState().caseSensitive).toBe(false)
    expect(useSearchStore.getState().results).toHaveLength(2)
    expect(counter()).toBe('1 of 2')
  })

  it('searches an empty transcript (no session) without throwing', () => {
    renderPanel({ sessionId: null })
    typeQuery('anything')
    clickButton('search-run')
    expect(counter()).toBe('0 results')
    expect(container.querySelector('[data-testid="search-error"]')).toBeNull()
  })
})

describe('SearchPanel keyboard', () => {
  it('Escape leaves search mode (find-bar convention); the query survives', () => {
    useInputModeStore.setState({ mode: 'search' })
    renderPanel()
    typeQuery('findme')
    act(() => {
      queryInput().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(useInputModeStore.getState().mode).toBe('chat')
    // The store's retention contract keeps the scratch input for re-entry.
    expect(useSearchStore.getState().query).toBe('findme')
  })

  it('Shift+Enter walks BACKWARDS without re-running the search', () => {
    seedTranscript('s1')
    renderPanel()
    typeQuery('findme')
    pressEnter()
    expect(counter()).toBe('1 of 3')
    pressEnter({ shiftKey: true })
    // step(-1) wrapped to the LAST match — a re-run would have reset the
    // navigation to the first one.
    expect(counter()).toBe('3 of 3')
  })

  it('an IME composition Enter is a no-op (no re-run, no navigation)', () => {
    seedTranscript('s1')
    renderPanel()
    typeQuery('findme')
    pressEnter()
    clickButton('search-next')
    expect(counter()).toBe('2 of 3')
    const composing = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })
    // jsdom may not expose the init key — pin the property on the instance
    // (React reads e.nativeEvent.isComposing, this exact object).
    Object.defineProperty(composing, 'isComposing', { value: true })
    act(() => {
      queryInput().dispatchEvent(composing)
    })
    // A re-run would have reset the navigation to the first match.
    expect(counter()).toBe('2 of 3')
  })
})
