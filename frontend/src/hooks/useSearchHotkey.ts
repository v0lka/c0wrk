// useSearchHotkey — the Ctrl/Cmd+F entry into chat-search mode.
//
// Browser-find muscle memory: the chord switches the input area from chat
// mode to search mode; Escape leaves it again (SearchPanel's input handler —
// the find-bar convention). Fires only from chat mode: in search mode the
// panel is already the target, and other input modes own their keys.
// Terminal and file-viewer surfaces always yield before anything else: a
// TUI may bind the chord, and the viewer (its read-only code editor, the
// markdown preview, the Git History page) is the natural find-in-file
// territory — isTerminalKeyEvent / isCodeEditorKeyEvent / isFileViewerKeyEvent
// (the same yield shape useTabHotkeys applies; the editor check stays an
// explicit guard so the editor yields even if it ever mounts outside the
// viewer root).
//
// Hooks only: no component exports, so the file is Fast-Refresh-safe.

import { useEffect } from 'react'
import { useInputModeStore } from '@/stores/inputModeStore'
import { isCodeEditorKeyEvent, isFileViewerKeyEvent, isTerminalKeyEvent } from './useTabHotkeys'

export function useSearchHotkey(): void {
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.key !== 'f' && event.key !== 'F') return
      if (!(event.ctrlKey || event.metaKey)) return
      if (isTerminalKeyEvent(event.target) || isCodeEditorKeyEvent(event.target) || isFileViewerKeyEvent(event.target)) return
      if (useInputModeStore.getState().mode !== 'chat') return
      event.preventDefault()
      useInputModeStore.getState().setMode('search')
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])
}
