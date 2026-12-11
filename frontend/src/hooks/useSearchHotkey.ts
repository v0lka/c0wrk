// useSearchHotkey — the Ctrl/Cmd+F entry into chat-search mode.
//
// Browser-find muscle memory: the chord switches the input area from chat
// mode to search mode; Escape leaves it again (SearchPanel's input handler —
// the find-bar convention). Fires only from chat mode: in search mode the
// panel is already the target, and other input modes own their keys.
// Terminal and viewer-code-editor FOCUS always yield before anything else
// (a TUI may bind the chord; the read-only viewer editor is the natural
// Ctrl/Cmd+F find-in-file target) — the same yield guards useTabHotkeys
// applies.
//
// Hooks only: no component exports, so the file is Fast-Refresh-safe.

import { useEffect } from 'react'
import { useInputModeStore } from '@/stores/inputModeStore'
import { isCodeEditorKeyEvent, isTerminalKeyEvent } from './useTabHotkeys'

export function useSearchHotkey(): void {
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.key !== 'f' && event.key !== 'F') return
      if (!(event.ctrlKey || event.metaKey)) return
      if (isTerminalKeyEvent(event.target) || isCodeEditorKeyEvent(event.target)) return
      if (useInputModeStore.getState().mode !== 'chat') return
      event.preventDefault()
      useInputModeStore.getState().setMode('search')
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])
}
