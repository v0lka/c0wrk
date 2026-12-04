// @vitest-environment jsdom
import { describe, it, expect, vi, beforeAll, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { RefObject } from 'react'

import { ChatEditorPane } from './ChatEditorPane'
import type { ChatInputController } from '@/hooks/useChatInputController'
import type { InputMode } from '@/stores/inputModeStore'

// The pane-stacking tests exercise the STACKING, not the real terminal: the
// real TerminalPanel would dial the Wails bindings (unavailable in jsdom) the
// moment terminal mode becomes visible and flood the output with expected
// diagnostics. A stub keeps this file about pane visibility only.
vi.mock('@/components/terminal/TerminalPanel', () => ({
  TerminalPanel: () => createElement('div', { 'data-testid': 'terminal-pane-stub' }),
}))

// jsdom lacks matchMedia (consulted inside the stacked panes' subtree) and
// ResizeObserver; the same stubs the sibling ChatInput tests install.
beforeAll(() => {
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    value: (query: string) => ({
      matches: false, media: query, onchange: null,
      addListener: () => {}, removeListener: () => {},
      addEventListener: () => {}, removeEventListener: () => {},
      dispatchEvent: () => false,
    }),
  })
  class RO {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  }
  globalThis.ResizeObserver = RO as unknown as typeof ResizeObserver
})

function makeController(
  mode: InputMode,
  containerRef: RefObject<HTMLDivElement | null>,
): ChatInputController {
  return {
    editor: { containerRef } as unknown as ChatInputController['editor'],
    hasContent: false,
    isOptimizing: false,
    optimizeError: null,
    sendError: null,
    showCancel: false,
    isInputDisabled: false,
    isNoProject: false,
    taskActive: false,
    paused: false,
    pausing: false,
    compacting: false,
    attachmentsUploading: false,
    mode,
    setMode: vi.fn(),
    height: 200,
    setHeight: vi.fn(),
    isExpanded: false,
    toggleExpanded: vi.fn(),
    activeSessionId: 's1',
    handleSend: vi.fn(),
    handleOptimize: vi.fn(),
    handlePause: vi.fn(),
    handleResume: vi.fn(),
    cancel: vi.fn(),
  } as unknown as ChatInputController
}

let container: HTMLDivElement
let root: Root
let editorContainerRef: RefObject<HTMLDivElement | null>

function renderPane(mode: InputMode): void {
  act(() => {
    root.render(<ChatEditorPane controller={makeController(mode, editorContainerRef)} />)
  })
}

/** The chat-editor wrapper (the pane div that carries the visibility classes). */
function editorWrapper(): HTMLElement {
  const editorDiv = editorContainerRef.current
  expect(editorDiv).not.toBeNull()
  return (editorDiv as HTMLDivElement).parentElement as HTMLElement
}

/** The search-mode wrapper: the stacked pane div that owns the visibility classes. */
function searchWrapper(): HTMLElement {
  const wrapper = container.querySelector<HTMLElement>('[data-testid="search-pane"]')
  expect(wrapper).not.toBeNull()
  return wrapper as HTMLElement
}

/** The SearchPanel root (carries aria-hidden for the parked/active state). */
function searchPanelRoot(): HTMLElement {
  const panel = container.querySelector<HTMLElement>('[data-testid="search-panel"]')
  expect(panel).not.toBeNull()
  return panel as HTMLElement
}

function isHidden(el: HTMLElement): boolean {
  return el.classList.contains('opacity-0') && el.classList.contains('pointer-events-none')
}

beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  editorContainerRef = { current: null }
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
})

describe('ChatEditorPane pane stacking', () => {
  it('mounts the CodeMirror container and shows the chat editor in chat mode', () => {
    renderPane('chat')
    expect(editorContainerRef.current).not.toBeNull()
    expect(editorContainerRef.current?.classList.contains('cm-chat-container')).toBe(true)
    expect(isHidden(editorWrapper())).toBe(false)
    // The search plate is present but parked behind the editor.
    expect(searchPanelRoot().getAttribute('aria-hidden')).not.toBe('false')
    expect(isHidden(searchWrapper())).toBe(true)
  })

  it('keeps the SAME CodeMirror container mounted when switching to search mode', () => {
    renderPane('chat')
    const node = editorContainerRef.current
    expect(node).not.toBeNull()

    renderPane('search')
    // Identity, not a remount: the exact DOM node survives the mode flip, so
    // the CodeMirror EditorView keeps its host and its draft state.
    expect(editorContainerRef.current).toBe(node)
    expect(node?.isConnected).toBe(true)
    expect(isHidden(editorWrapper())).toBe(true)
    // The search plate is the active pane.
    expect(searchPanelRoot().getAttribute('aria-hidden')).toBe('false')
    expect(isHidden(searchWrapper())).toBe(false)
  })

  it('keeps the editor mounted through terminal mode and back to chat', () => {
    renderPane('chat')
    const node = editorContainerRef.current

    renderPane('terminal')
    expect(editorContainerRef.current).toBe(node)
    expect(isHidden(editorWrapper())).toBe(true)
    // The terminal pane is the visible sibling under its own wrapper.
    expect(container.querySelector('[data-testid="terminal-pane-stub"]')).not.toBeNull()

    renderPane('chat')
    expect(editorContainerRef.current).toBe(node)
    expect(node?.isConnected).toBe(true)
    expect(isHidden(editorWrapper())).toBe(false)
  })

  it('parks the search plate again when leaving search mode', () => {
    renderPane('search')
    expect(isHidden(searchWrapper())).toBe(false)
    renderPane('terminal')
    expect(searchPanelRoot().getAttribute('aria-hidden')).not.toBe('false')
    expect(isHidden(searchWrapper())).toBe(true)
  })
})
