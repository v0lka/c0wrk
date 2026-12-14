// keyboardHelpStore — the open flag of the F1 keyboard-shortcuts help modal
// (KeyboardHelpModal). A store rather than hook-local state so the sidebar
// help button and the hotkey share one source of truth across remounts (the
// settingsStore shape). Cataloged in specs/domains/frontend/stores.md.
import { create } from 'zustand'

interface KeyboardHelpState {
  open: boolean
}

interface KeyboardHelpActions {
  openHelp: () => void
  closeHelp: () => void
}

export const useKeyboardHelpStore = create<KeyboardHelpState & KeyboardHelpActions>((set) => ({
  open: false,
  openHelp: () => set({ open: true }),
  closeHelp: () => set({ open: false }),
}))
