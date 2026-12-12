// @vitest-environment jsdom
//
// F1 toggles the keyboard-shortcuts help modal: plain F1 only (every
// modifier chord belongs to the OS/app), one toggle per press (auto-repeat
// ignored), and the embedded terminal yields — F1 is the classic TUI help
// key (mc, htop), so the PTY owns the keystroke while xterm holds focus.

import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { useKeyboardHelpHotkey } from './useKeyboardHelpHotkey'
import { useKeyboardHelpStore } from '@/stores/keyboardHelpStore'

let container: HTMLDivElement
let root: Root

function mount(): void {
  function Probe(): null {
    useKeyboardHelpHotkey()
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
  useKeyboardHelpStore.setState({ open: false })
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

describe('useKeyboardHelpHotkey', () => {
  it('plain F1 opens the help modal and consumes the key', () => {
    expect(press('F1')).toBe(true)
    expect(useKeyboardHelpStore.getState().open).toBe(true)
  })

  it('F1 toggles: a second press closes the modal again', () => {
    press('F1')
    expect(press('F1')).toBe(true)
    expect(useKeyboardHelpStore.getState().open).toBe(false)
  })

  it('yields to a focused terminal (F1 is the TUI help key)', () => {
    const term = document.createElement('div')
    term.setAttribute('data-terminal-root', '')
    const textarea = document.createElement('textarea')
    term.appendChild(textarea)
    document.body.appendChild(term)
    expect(press('F1', {}, textarea)).toBe(false)
    expect(useKeyboardHelpStore.getState().open).toBe(false)
    term.remove()
  })

  it('any modifier turns the key away (Ctrl/Cmd/Alt/Shift + F1 are not help)', () => {
    const modifierChords: KeyboardEventInit[] = [
      { ctrlKey: true },
      { metaKey: true },
      { altKey: true },
      { shiftKey: true },
    ]
    for (const mods of modifierChords) {
      expect(press('F1', mods)).toBe(false)
    }
    expect(useKeyboardHelpStore.getState().open).toBe(false)
  })

  it('auto-repeat is one toggle, not a burst', () => {
    expect(press('F1')).toBe(true)
    expect(press('F1', { repeat: true })).toBe(false)
    expect(useKeyboardHelpStore.getState().open).toBe(true)
  })

  it('other function keys are untouched', () => {
    expect(press('F2')).toBe(false)
    expect(press('F11')).toBe(false)
    expect(useKeyboardHelpStore.getState().open).toBe(false)
  })

  it('a Cyrillic layout cannot matter for F1 — the named key is the matcher', () => {
    // F1 is a named key: no layout prints a character onto it, so there is
    // no printed-character/code pair — only the exact key identity. A
    // lowercase 'f1' is not a real function-key value (browsers emit 'F1'),
    // while a bogus physical code cannot disguise the named key.
    expect(press('f1')).toBe(false)
    expect(press('F1', { code: 'KeyF' })).toBe(true)
    expect(useKeyboardHelpStore.getState().open).toBe(true)
  })
})
