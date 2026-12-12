// useKeyboardHelpHotkey — plain F1 toggles the keyboard-shortcuts help modal
// (KeyboardHelpModal): plain means plain (modifier chords belong to the
// OS/app), one toggle per press, and the focused terminal yields (F1 is the
// TUI help key). F1 is a named key, so no layout can disguise it.
// Behavior contract: specs/domains/frontend/keyboard-help.md.
//
// Hooks only: no component exports, so the file is Fast-Refresh-safe.

import { useEffect } from 'react'
import { useKeyboardHelpStore } from '@/stores/keyboardHelpStore'
import { isTerminalKeyEvent } from './useTabHotkeys'

/** Does this keydown carry the plain, unmodified F1? */
function isPlainF1(event: KeyboardEvent): boolean {
  return (
    event.key === 'F1' &&
    !event.ctrlKey &&
    !event.metaKey &&
    !event.altKey &&
    !event.shiftKey
  )
}

export function useKeyboardHelpHotkey(): void {
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent): void => {
      if (!isPlainF1(event)) return
      // The terminal owns its keys while focused — F1 is the TUI help key.
      if (isTerminalKeyEvent(event.target)) return
      // Auto-repeat (key held down) is ignored: one press is one toggle.
      if (event.repeat) return
      // Browsers open their own help on F1 — the modal replaces it.
      event.preventDefault()
      const { open, openHelp, closeHelp } = useKeyboardHelpStore.getState()
      if (open) closeHelp()
      else openHelp()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])
}
