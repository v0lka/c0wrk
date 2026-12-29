import { create } from 'zustand'

/** The Settings dialog's tab ids in nav order — the `TabsTrigger` values the
 *  SettingsModal renders. Single runtime source of the tab set: `SettingsTab`
 *  derives from this tuple and the settings-search corpus aliases it
 *  (SETTINGS_SEARCH_TAB_IDS), so a new tab cannot be added to one list and
 *  forgotten in the other. */
export const SETTINGS_TABS = [
  'general',
  'appearance',
  'llm',
  'model-profiles',
  'search',
  'capabilities',
  'security',
  'about',
] as const

export type SettingsTab = (typeof SETTINGS_TABS)[number]

/** Runtime guard for a settings tab id. Strict: an unknown id fails so the
 *  `app:open_settings` boundary (useOpenSettings) can report and drop a
 *  malformed menu payload instead of opening the dialog on a blank tab. */
export function isSettingsTab(value: unknown): value is SettingsTab {
  return (SETTINGS_TABS as readonly unknown[]).includes(value)
}

interface SettingsState {
  open: boolean
  activeTab: SettingsTab
}

interface SettingsActions {
  openSettings: (tab?: SettingsTab) => void
  closeSettings: () => void
  setActiveTab: (tab: SettingsTab) => void
}

export const useSettingsStore = create<SettingsState & SettingsActions>((set) => ({
  open: false,
  activeTab: 'general',
  openSettings: (tab) => set({ open: true, activeTab: tab ?? 'general' }),
  closeSettings: () => set({ open: false }),
  setActiveTab: (tab) => set({ activeTab: tab }),
}))
