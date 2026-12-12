// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { useSearchHotkey } from './useSearchHotkey'
import { useInputModeStore } from '@/stores/inputModeStore'

let container: HTMLDivElement
let root: Root

function mount(): void {
  function Probe(): null {
    useSearchHotkey()
    return null
  }
  act(() => {
    root = createRoot(container)
    root.render(<Probe />)
  })
}

/** Dispatch a keydown at `target` and return whether the handler consumed it. */
function press(key: string, mods: KeyboardEventInit = {}, target: EventTarget = window): boolean {
  const event = new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...mods })
  act(() => {
    target.dispatchEvent(event)
  })
  return event.defaultPrevented
}

beforeEach(() => {
  useInputModeStore.setState({ mode: 'chat' })
  container = document.createElement('div')
  document.body.appendChild(container)
  mount()
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
})

describe('useSearchHotkey', () => {
  it('Ctrl/Cmd+F from chat mode enters search mode and consumes the chord', () => {
    expect(press('f', { ctrlKey: true })).toBe(true)
    expect(useInputModeStore.getState().mode).toBe('search')

    useInputModeStore.setState({ mode: 'chat' })
    expect(press('f', { metaKey: true })).toBe(true)
    expect(useInputModeStore.getState().mode).toBe('search')
  })

  it('is a no-op outside chat mode (search mode keeps its own state)', () => {
    useInputModeStore.setState({ mode: 'search' })
    expect(press('f', { ctrlKey: true })).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('search')
  })

  it('yields to a focused terminal (a TUI may bind the chord)', () => {
    const term = document.createElement('div')
    term.setAttribute('data-terminal-root', '')
    const textarea = document.createElement('textarea')
    term.appendChild(textarea)
    document.body.appendChild(term)
    expect(press('f', { ctrlKey: true }, textarea)).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')
  })

  it('yields to the viewer code editor (find-in-file owns the chord there)', () => {
    const editor = document.createElement('div')
    editor.setAttribute('data-code-editor-root', '')
    const content = document.createElement('div')
    editor.appendChild(content)
    document.body.appendChild(editor)
    expect(press('f', { ctrlKey: true }, content)).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')
  })

  it('yields anywhere inside the file viewer surface (markdown preview, Git History)', () => {
    const viewer = document.createElement('div')
    viewer.setAttribute('data-file-viewer-root', '')
    // NOT a code editor: a plain preview/markdown surface inside the viewer.
    const preview = document.createElement('div')
    viewer.appendChild(preview)
    document.body.appendChild(viewer)
    expect(press('f', { ctrlKey: true }, preview)).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')

    // The tab bar inside the same root yields too (closest matches the root).
    const tabBarButton = document.createElement('button')
    viewer.appendChild(tabBarButton)
    expect(press('f', { metaKey: true }, tabBarButton)).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')

    // Outside the viewer the chord still works.
    expect(press('f', { ctrlKey: true })).toBe(true)
    expect(useInputModeStore.getState().mode).toBe('search')
  })

  it('physical KeyF fallback: a Cyrillic layout (key=«а») still enters search mode', () => {
    // Russian ЙЦУКЕН: the physical F slot prints «а», so the chord arrives
    // as key='а' + code='KeyF' — the printed character cannot match, only
    // the physical code layer recognizes it.
    expect(press('а', { ctrlKey: true, code: 'KeyF' })).toBe(true)
    expect(useInputModeStore.getState().mode).toBe('search')

    useInputModeStore.setState({ mode: 'chat' })
    // The same physical slot rides Cmd on macOS.
    expect(press('а', { metaKey: true, code: 'KeyF' })).toBe(true)
    expect(useInputModeStore.getState().mode).toBe('search')
  })

  it('the printed character wins over the physical slot (Dvorak prints f on KeyY)', () => {
    // Dvorak prints 'f' on the physical Y slot: the chord still matches by
    // its printed character alone — the code layer is a fallback, never a
    // filter.
    expect(press('f', { ctrlKey: true, code: 'KeyY' })).toBe(true)
    expect(useInputModeStore.getState().mode).toBe('search')
  })

  it('another Latin letter on the physical F slot is not find (Dvorak Ctrl+u)', () => {
    // Dvorak prints 'u' on the physical F slot: Ctrl+u keeps its own chord
    // identity — the physical fallback serves only layouts that print no
    // Latin letter at all.
    expect(press('u', { ctrlKey: true, code: 'KeyF' })).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')
  })

  it('a non-Latin letter on a different physical slot is not find', () => {
    // Russian ЙЦУКЕН: «ф» prints on the physical A slot — Ctrl+ф is not the
    // chord, whatever the code layer says.
    expect(press('ф', { ctrlKey: true, code: 'KeyA' })).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')
  })

  it('AltGr (ctrl+alt) and IME composition never fire the chord', () => {
    // AltGr arrives as ctrl+alt: a Cyrillic AltGr chord on the F slot must
    // not enter search (the same guard matchChatHistoryKey applies).
    expect(press('а', { ctrlKey: true, altKey: true, code: 'KeyF' })).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')

    // A keydown during IME composition belongs to the IME.
    expect(press('а', { ctrlKey: true, code: 'KeyF', isComposing: true })).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')
  })

  it('plain f without modifiers is untouched', () => {
    expect(press('f')).toBe(false)
    expect(useInputModeStore.getState().mode).toBe('chat')
  })
})
