// @vitest-environment jsdom
import { describe, it, expect, beforeEach } from 'vitest'

import { useSettingsStore, SETTINGS_TABS, isSettingsTab } from '@/stores/settingsStore'

// settingsStore is a plain in-memory zustand store (no persistence, no RPC):
// the only behavioral surface is the open flag plus the active tab identity —
// and the tab id is what other components pass to openSettings, so the
// 'capabilities' id (the former 'mcp' tab) is pinned here.

describe('settingsStore', () => {
  beforeEach(() => {
    useSettingsStore.setState({ open: false, activeTab: 'general' })
  })

  it('opens on the requested tab', () => {
    useSettingsStore.getState().openSettings('capabilities')
    expect(useSettingsStore.getState().open).toBe(true)
    expect(useSettingsStore.getState().activeTab).toBe('capabilities')
  })

  it('opens on General when no tab is given', () => {
    useSettingsStore.getState().openSettings()
    expect(useSettingsStore.getState().open).toBe(true)
    expect(useSettingsStore.getState().activeTab).toBe('general')
  })

  it('switches tabs and closes independently', () => {
    useSettingsStore.getState().openSettings('capabilities')
    useSettingsStore.getState().setActiveTab('security')
    expect(useSettingsStore.getState().activeTab).toBe('security')
    useSettingsStore.getState().closeSettings()
    expect(useSettingsStore.getState().open).toBe(false)
    // Closing keeps the last active tab so reopening restores the view.
    expect(useSettingsStore.getState().activeTab).toBe('security')
  })
})

describe('isSettingsTab', () => {
  it('accepts every tab id the nav order declares', () => {
    // SETTINGS_TABS is the single runtime source: every id it lists must
    // pass, so the open_settings boundary can never drop a valid tab.
    for (const tab of SETTINGS_TABS) expect(isSettingsTab(tab)).toBe(true)
  })

  it('rejects unknown and mistyped values', () => {
    expect(isSettingsTab('mcp')).toBe(false) // former tab id, no fallback view
    expect(isSettingsTab('plugins')).toBe(false)
    expect(isSettingsTab(42)).toBe(false)
    expect(isSettingsTab(null)).toBe(false)
    expect(isSettingsTab(undefined)).toBe(false)
  })
})
