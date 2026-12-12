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
// The chord match is layout-agnostic — the matchChatHistoryKey shape
// (printed character wins, a different printed Latin letter declines,
// physical event.code the fallback for layouts that print no Latin
// letter; AltGr and IME never fire it): specs/domains/frontend/chat-search.md.
//
// Hooks only: no component exports, so the file is Fast-Refresh-safe.

import { useEffect } from 'react'
import { useInputModeStore } from '@/stores/inputModeStore'
import { isCodeEditorKeyEvent, isFileViewerKeyEvent, isTerminalKeyEvent } from './useTabHotkeys'

/** Single ASCII letter a–z (after lowercasing). */
function isLatinLetter(printed: string): boolean {
  return printed.length === 1 && printed >= 'a' && printed <= 'z'
}

/** Does this keydown carry the find chord (Ctrl/Cmd + printed/physical F)? */
function isFindChord(event: KeyboardEvent): boolean {
  if (!(event.ctrlKey || event.metaKey)) return false
  // AltGr arrives as ctrl+alt, and a keydown during IME composition belongs
  // to the IME: neither may enter search mode.
  if (event.altKey || event.isComposing) return false
  // The printed character wins: it keeps the chord consistent with every
  // other handler resolving from event.key (Dvorak prints 'f' on the
  // physical Y slot — it still matches; the code layer is a fallback,
  // never a filter).
  const printed = event.key.toLowerCase()
  if (printed === 'f') return true
  // Any other printed Latin letter keeps its own shortcut: the physical
  // fallback below serves only layouts that print no Latin letter at all.
  if (isLatinLetter(printed)) return false
  // Physical-key fallback for non-Latin layouts (Cyrillic «а», Greek «φ»):
  // the physical F slot still carries code 'KeyF'.
  return event.code === 'KeyF'
}

export function useSearchHotkey(): void {
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent): void => {
      if (!isFindChord(event)) return
      if (isTerminalKeyEvent(event.target) || isCodeEditorKeyEvent(event.target) || isFileViewerKeyEvent(event.target)) return
      if (useInputModeStore.getState().mode !== 'chat') return
      event.preventDefault()
      useInputModeStore.getState().setMode('search')
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])
}
