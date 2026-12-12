// @vitest-environment jsdom
//
// Tests for the StatusBar composition contract: the live process-memory
// indicator is the last right-hand block, separated from the vector-index
// block, and stays visible in No Project mode while the index block is
// hidden — as does the embedded-model block, which sits between the two. When
// the indicator has no sample it renders nothing at all — in particular no
// stray separator is left after the last visible block.

import { describe, it, expect, beforeEach, vi } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// --- Store mocks (plain selector-invoking doubles; state objects are
// referenced lazily from closures so vi.mock hoisting is safe) ---

const sessionStoreState = { activeSessionId: 's1' }
vi.mock('@/stores/sessionStore', () => ({
  useSessionStore: (selector: (s: typeof sessionStoreState) => unknown) =>
    selector(sessionStoreState),
}))

// No sessionTokens entry for the active session: the token/context-fill
// blocks stay hidden so the separators under test are exactly the two
// right-hand ones.
const chatStoreState = { sessionTokens: {} }
vi.mock('@/stores/chatStore', () => ({
  useChatStore: (selector: (s: typeof chatStoreState) => unknown) =>
    selector(chatStoreState),
}))

interface ProjectEntry {
  id: string
  is_no_project?: boolean
}
const projectStoreState: { projects: ProjectEntry[]; activeProjectId: string | null } = {
  projects: [],
  activeProjectId: null,
}
vi.mock('@/stores/projectStore', () => ({
  useProjectStore: (
    selector: (s: { projects: ProjectEntry[]; activeProjectId: string | null }) => unknown,
  ) => selector(projectStoreState),
}))

const uiStoreState = { sidebarCollapsed: false }
vi.mock('@/stores/uiStore', () => ({
  useUIStore: (selector: (s: typeof uiStoreState) => unknown) => selector(uiStoreState),
}))

const fileViewerStoreState = { collapsed: false }
vi.mock('@/stores/fileViewerStore', () => ({
  useFileViewerStore: (selector: (s: typeof fileViewerStoreState) => unknown) =>
    selector(fileViewerStoreState),
}))

// The real ProcessMemoryStatus is rendered; only its data source is stubbed
// so the composition (indicator + its leading separator) is exercised for
// real. `rss` is mutated per test to cover the hidden case.
const processMemoryState: { rss: number | null } = { rss: 1_234_567_896 }
vi.mock('@/hooks/useProcessMemory', () => ({
  useProcessMemory: () => processMemoryState.rss,
}))

// --- Child-component mocks (text markers; Separator as a countable stub) ---

vi.mock('@/components/ui/separator', () => ({
  Separator: () => <span data-testid="sep" />,
}))
vi.mock('./IndexingStatus', () => ({ IndexingStatus: () => <span>IDX</span> }))
vi.mock('./ContextFillStatus', () => ({ ContextFillStatus: () => <span>FILL</span> }))
vi.mock('./CompactContextButton', () => ({ CompactContextButton: () => <span>COMPACT</span> }))
vi.mock('./GoalStatusIndicator', () => ({ GoalStatusIndicator: () => null }))
// The embedded-model block is mounted for real in its own test; here it is a
// text marker (no separator of its own) so the composition order is observable
// without an embedded-LLM status read.
vi.mock('./EmbeddedModelStatus', () => ({ EmbeddedModelStatus: () => <span>EMB</span> }))

// Indexing master switch double — driven directly per test; the real hook
// (GetConfig hydration + retries) is covered by useIndexingSettings.test.ts.
const indexingGate = vi.hoisted(() => ({ enabled: true }))
vi.mock('@/hooks/useIndexingSettings', () => ({
  useIndexingSettings: () => indexingGate.enabled,
}))

import { StatusBar } from './StatusBar'
import { useKeyboardHelpStore } from '@/stores/keyboardHelpStore'

let container: HTMLElement
let root: Root

const render = () =>
  act(() => {
    root.render(<StatusBar />)
  })

beforeEach(() => {
  indexingGate.enabled = true
  projectStoreState.projects = [{ id: 'p1', is_no_project: false }]
  projectStoreState.activeProjectId = 'p1'
  processMemoryState.rss = 1_234_567_896
  useKeyboardHelpStore.setState({ open: false })
  container = document.createElement('div')
  document.body.replaceChildren(container)
  root = createRoot(container)
})

describe('StatusBar process-memory placement', () => {
  it('renders the process-memory indicator after the index block, separated by a Sep', () => {
    render()

    const text = container.textContent ?? ''
    const idxPos = text.indexOf('IDX')
    const embPos = text.indexOf('EMB')
    const memPos = text.indexOf('MiB')
    expect(idxPos).toBeGreaterThanOrEqual(0)
    expect(memPos).toBeGreaterThan(idxPos)
    // The embedded-model block sits between the index block and the memory
    // indicator, i.e. on the right-hand side of the spacer.
    expect(embPos).toBeGreaterThan(idxPos)
    expect(memPos).toBeGreaterThan(embPos)

    // Token/context blocks are hidden (no session tokens) so exactly two
    // separators exist: the one before the index block and the one before
    // the process-memory block. The embedded block's own separator is part of
    // its mock-free implementation and is asserted in EmbeddedModelStatus.test.
    expect(container.querySelectorAll('[data-testid="sep"]')).toHaveLength(2)
  })

  it('hides the index block but keeps the process-memory indicator in No Project mode', () => {
    projectStoreState.projects = [{ id: 'np', is_no_project: true }]
    projectStoreState.activeProjectId = 'np'

    render()

    const text = container.textContent ?? ''
    expect(text).not.toContain('IDX')
    expect(text).toContain('MiB')
    // The embedded model is process-wide, not per-project: like the memory
    // indicator it stays in No Project mode.
    expect(text).toContain('EMB')
    // Only the process-memory indicator's separator remains.
    expect(container.querySelectorAll('[data-testid="sep"]')).toHaveLength(1)
  })

  it('renders no stray separator when the memory sample is unavailable', () => {
    processMemoryState.rss = null

    render()

    const text = container.textContent ?? ''
    expect(text).toContain('IDX')
    expect(text).not.toContain('MiB')
    // Only the index block's separator remains, and nothing trails it except
    // the blocks that own their (here: mocked-away) separator.
    expect(container.querySelectorAll('[data-testid="sep"]')).toHaveLength(1)
    const bar = container.firstElementChild as HTMLElement
    // The keyboard-shortcuts help button is the rightmost element; with the
    // memory indicator hidden, the embedded-model block is the element
    // before it.
    const help = bar.lastElementChild as HTMLElement
    expect(help.getAttribute('data-testid')).toBe('status-bar-help')
    expect(help.previousElementSibling?.textContent).toBe('EMB')
  })

  it('the keyboard button opens the shortcuts help modal store', () => {
    render()

    const help = container.querySelector('[data-testid="status-bar-help"]') as HTMLButtonElement
    // Icon-only: the native title is the hover name (button-tooltips R1).
    expect(help.title).toBe('Keyboard shortcuts (F1)')
    expect(useKeyboardHelpStore.getState().open).toBe(false)

    act(() => {
      help.click()
    })

    expect(useKeyboardHelpStore.getState().open).toBe(true)
  })

  it('hides the whole index block — separator included — while indexing is disabled', () => {
    indexingGate.enabled = false

    render()

    const text = container.textContent ?? ''
    expect(text).not.toContain('IDX')
    expect(text).toContain('MiB')
    expect(text).toContain('EMB')
    // Only the process-memory indicator's separator remains: the index
    // block's leading separator hides WITH the indicator, leaving no stray
    // separator at the right edge.
    expect(container.querySelectorAll('[data-testid="sep"]')).toHaveLength(1)
  })

  it('shows the index block again once indexing is (re-)enabled', () => {
    indexingGate.enabled = false
    render()
    expect(container.textContent ?? '').not.toContain('IDX')

    indexingGate.enabled = true
    render()

    expect(container.textContent ?? '').toContain('IDX')
    expect(container.querySelectorAll('[data-testid="sep"]')).toHaveLength(2)
  })
})
