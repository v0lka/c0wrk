import { describe, expect, it } from 'vitest'
import { matchedTabs, searchUnits, type SettingsSearchFlags } from '@/lib/settingsSearch'
import {
  DESCRIPTION_LESS_UNIT_IDS,
  SETTINGS_SEARCH_TAB_IDS,
  SETTINGS_SEARCH_UNITS,
} from './settingsSearchUnits'

// Sanity checks for the static corpus: ids are unique, every tab is covered,
// titles are non-empty, exactly the units listed in DESCRIPTION_LESS_UNIT_IDS
// carry no description, gates use only the known flags, and the units stay
// declared tab-by-tab in the modal's nav order (the order matchedTabs
// projects). The gate-wiring tests below run the corpus through the
// matching core to prove the flags mirror the modal's render guards.

const ALL_ON: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: true }
const EXPERIMENTAL_OFF: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: true }
const BROWSER: SettingsSearchFlags = { experimentalEnabled: true, webTransport: true, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: true }
const STANDARD_AUTONOMY: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: true }
const INDEXING_OFF: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: true, indexingEnabled: false, webviewGpuAvailable: true, modelProfilesEnabled: true }
const GPU_UNAVAILABLE: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: true }
const PROFILES_OFF: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: false }

const ids = (matched: Set<string>): string[] => [...matched].sort()

describe('settingsSearchUnits corpus', () => {
  it('has globally unique unit ids', () => {
    const all = SETTINGS_SEARCH_UNITS.map((u) => u.id)
    expect(new Set(all).size).toBe(all.length)
  })

  it('covers every settings tab with at least one unit', () => {
    for (const tab of SETTINGS_SEARCH_TAB_IDS) {
      expect(SETTINGS_SEARCH_UNITS.some((u) => u.tab === tab)).toBe(true)
    }
  })

  it('declares only real settings tab ids', () => {
    const known = new Set<string>(SETTINGS_SEARCH_TAB_IDS)
    for (const unit of SETTINGS_SEARCH_UNITS) {
      expect(known.has(unit.tab)).toBe(true)
    }
  })

  it('declares units tab-by-tab in the modal nav order', () => {
    // First appearance of each tab must follow SETTINGS_SEARCH_TAB_IDS —
    // matchedTabs derives the result's tab order from this grouping.
    const firstAppearance: string[] = []
    for (const unit of SETTINGS_SEARCH_UNITS) {
      if (!firstAppearance.includes(unit.tab)) firstAppearance.push(unit.tab)
    }
    expect(firstAppearance).toEqual([...SETTINGS_SEARCH_TAB_IDS])
  })

  it('gives every unit a non-empty title', () => {
    for (const unit of SETTINGS_SEARCH_UNITS) {
      expect(unit.title.trim().length).toBeGreaterThan(0)
    }
  })

  it('marks exactly the description-less units', () => {
    // Both directions: a unit is description-less iff it is listed, so an
    // empty description cannot appear silently and the list cannot name a
    // unit that carries prose.
    for (const unit of SETTINGS_SEARCH_UNITS) {
      expect(DESCRIPTION_LESS_UNIT_IDS.has(unit.id)).toBe(unit.description.trim() === '')
    }
  })

  it('gives every described unit non-empty description prose', () => {
    for (const unit of SETTINGS_SEARCH_UNITS) {
      if (!DESCRIPTION_LESS_UNIT_IDS.has(unit.id)) {
        expect(unit.description.trim().length).toBeGreaterThan(0)
      }
    }
  })

  it('lists only existing unit ids as description-less', () => {
    const known = new Set(SETTINGS_SEARCH_UNITS.map((u) => u.id))
    for (const id of DESCRIPTION_LESS_UNIT_IDS) {
      expect(known.has(id)).toBe(true)
    }
  })

  it('uses only the known gate flags with boolean values', () => {
    const knownFlags = new Set(['experimentalEnabled', 'webTransport', 'autonomyModeSilent', 'indexingEnabled', 'webviewGpuAvailable', 'modelProfilesEnabled'])
    for (const unit of SETTINGS_SEARCH_UNITS) {
      if (!unit.gates) continue
      for (const [key, value] of Object.entries(unit.gates)) {
        expect(knownFlags.has(key)).toBe(true)
        expect(typeof value).toBe('boolean')
      }
    }
  })
})

describe('corpus gates through searchUnits', () => {
  const gated = SETTINGS_SEARCH_UNITS.filter((u) => u.gates?.experimentalEnabled === true)
  const desktopOnly = SETTINGS_SEARCH_UNITS.filter((u) => u.gates?.webTransport === false)
  const silentGated = SETTINGS_SEARCH_UNITS.filter((u) => u.gates?.autonomyModeSilent === true)
  const indexingGated = SETTINGS_SEARCH_UNITS.filter((u) => u.gates?.indexingEnabled === true)
  const availabilityGated = SETTINGS_SEARCH_UNITS.filter((u) => u.gates?.webviewGpuAvailable === true)
  const profilesGated = SETTINGS_SEARCH_UNITS.filter((u) => u.gates?.modelProfilesEnabled === true)

  it('matches the whole corpus on an empty query with every gate open', () => {
    expect(searchUnits('', SETTINGS_SEARCH_UNITS, ALL_ON).size).toBe(SETTINGS_SEARCH_UNITS.length)
  })

  it('hides every experimental-gated unit while the master switch is off', () => {
    // Session Statistics, Web Access and Service models ride the experimental
    // gate in the modal; the search must not offer them.
    const matched = searchUnits('', SETTINGS_SEARCH_UNITS, EXPERIMENTAL_OFF)
    expect(matched.size).toBe(SETTINGS_SEARCH_UNITS.length - gated.length)
    for (const unit of gated) {
      expect(matched.has(unit.id)).toBe(false)
    }
  })

  it('hides the desktop-only units in the web transport', () => {
    // Web Access and Tabs are desktop-window controls; in the browser
    // transport their blocks are not rendered and must not be offered.
    const matched = searchUnits('', SETTINGS_SEARCH_UNITS, BROWSER)
    expect(matched.size).toBe(SETTINGS_SEARCH_UNITS.length - desktopOnly.length)
    for (const unit of desktopOnly) {
      expect(matched.has(unit.id)).toBe(false)
    }
  })

  it('hides the silent-mode policies unit outside silent mode', () => {
    // The card renders only while security.autonomy_mode is "silent"; the
    // corpus gate mirrors that render guard.
    const matched = searchUnits('', SETTINGS_SEARCH_UNITS, STANDARD_AUTONOMY)
    expect(matched.size).toBe(SETTINGS_SEARCH_UNITS.length - silentGated.length)
    for (const unit of silentGated) {
      expect(matched.has(unit.id)).toBe(false)
    }
  })

  it('hides the indexing-gated units while the master switch is off', () => {
    // The submodule / .gitignore / .aiignore rows and the Vector Index
    // block live under IndexingSettings' policy.enabled guard; with
    // indexing off the search must not offer them.
    const matched = searchUnits('', SETTINGS_SEARCH_UNITS, INDEXING_OFF)
    expect(matched.size).toBe(SETTINGS_SEARCH_UNITS.length - indexingGated.length)
    for (const unit of indexingGated) {
      expect(matched.has(unit.id)).toBe(false)
    }
  })

  it('hides the webview GPU unit where the regulator is unavailable', () => {
    // WebviewGpuPolicySettings returns null where the backend RPC's
    // `available` is false (macOS carries no webview GPU regulator; Linux
    // and Windows do); the corpus gate mirrors that render gate, so on
    // such hosts the search never offers the block.
    const matched = searchUnits('', SETTINGS_SEARCH_UNITS, GPU_UNAVAILABLE)
    expect(matched.size).toBe(SETTINGS_SEARCH_UNITS.length - availabilityGated.length)
    for (const unit of availabilityGated) {
      expect(matched.has(unit.id)).toBe(false)
    }
  })

  it('hides the active-profile unit while the Model Profiles master switch is off', () => {
    // ModelProfilesSettings renders only the master card and a short note
    // while the switch is off (the default) — the picker below is absent,
    // so the search must not offer it. The master-switch card renders in
    // every branch and stays ungated.
    const matched = searchUnits('', SETTINGS_SEARCH_UNITS, PROFILES_OFF)
    expect(matched.size).toBe(SETTINGS_SEARCH_UNITS.length - profilesGated.length)
    for (const unit of profilesGated) {
      expect(matched.has(unit.id)).toBe(false)
    }
  })

  it('never offers the gated rows or cards on a dead-end query', () => {
    // 'gitignore' textually reaches only the Respect .gitignore row, and
    // 'silent' only the Silent-mode policies card — with their gates closed
    // the queries match nothing at all (the modal shows its empty state
    // instead of switching to a tab where nothing renders).
    expect(searchUnits('gitignore', SETTINGS_SEARCH_UNITS, INDEXING_OFF)).toEqual(new Set())
    expect(searchUnits('silent', SETTINGS_SEARCH_UNITS, STANDARD_AUTONOMY)).toEqual(new Set())
    // 'gpu' / 'webview' / 'acceleration' textually reach only the Webview
    // GPU Acceleration unit; off a Linux host its component renders null,
    // so the queries must match nothing instead of offering that dead end.
    expect(searchUnits('gpu', SETTINGS_SEARCH_UNITS, GPU_UNAVAILABLE)).toEqual(new Set())
    expect(searchUnits('webview', SETTINGS_SEARCH_UNITS, GPU_UNAVAILABLE)).toEqual(new Set())
    expect(searchUnits('acceleration', SETTINGS_SEARCH_UNITS, GPU_UNAVAILABLE)).toEqual(new Set())
    // 'predefined' textually reaches only the Active profile description;
    // with the Model Profiles master switch off the picker cannot render.
    expect(searchUnits('predefined', SETTINGS_SEARCH_UNITS, PROFILES_OFF)).toEqual(new Set())
    // With the gates open the same queries reach exactly their units.
    expect(ids(searchUnits('gitignore', SETTINGS_SEARCH_UNITS, ALL_ON))).toEqual([
      'search:respect-gitignore',
    ])
    expect(ids(searchUnits('silent', SETTINGS_SEARCH_UNITS, ALL_ON))).toEqual([
      'security:silent-mode-policies',
    ])
    expect(ids(searchUnits('gpu', SETTINGS_SEARCH_UNITS, ALL_ON))).toEqual([
      'general:webview-gpu-acceleration',
    ])
    expect(ids(searchUnits('predefined', SETTINGS_SEARCH_UNITS, ALL_ON))).toEqual([
      'model-profiles:active-profile',
    ])
  })

  it('keeps the Model Profiles master switch reachable while the gate is off', () => {
    // 'active profile' textually reaches both the picker unit and the
    // master card's description; with the master switch off only the master
    // unit stays available — the query still lands on the one card the
    // gate-off branch renders, never on an empty tab.
    expect(ids(searchUnits('active profile', SETTINGS_SEARCH_UNITS, PROFILES_OFF))).toEqual([
      'model-profiles:master-switch',
    ])
    expect(ids(searchUnits('active profile', SETTINGS_SEARCH_UNITS, ALL_ON))).toEqual([
      'model-profiles:active-profile',
      'model-profiles:master-switch',
    ])
  })

  it('finds the tray unit by its keywords', () => {
    // 'tray' / 'minimize' / 'exit' textually reach only the Minimize to Tray
    // unit (the description's "exiting" carries the exit stem). The block is
    // ungated — it renders on every host and transport — so the queries land
    // on it under every flag combination, never on an empty tab.
    for (const query of ['tray', 'minimize', 'exit']) {
      expect(ids(searchUnits(query, SETTINGS_SEARCH_UNITS, ALL_ON))).toEqual(['general:tray'])
    }
    const matched = searchUnits('tray', SETTINGS_SEARCH_UNITS, EXPERIMENTAL_OFF)
    expect(matchedTabs(SETTINGS_SEARCH_UNITS, matched)).toEqual(['general'])
  })

  it('finds the proxy family and projects it onto the general tab', () => {
    // 'proxy' hits the three proxy titles and the Bypass List description;
    // the TLS Certificate Directory row carries neither the word nor prose
    // with it, so it stays out.
    const matched = searchUnits('proxy', SETTINGS_SEARCH_UNITS, ALL_ON)
    expect(ids(matched)).toEqual([
      'general:http-proxy',
      'general:proxy-bypass-list',
      'general:proxy-url',
      'general:use-proxy',
    ])
    expect(matchedTabs(SETTINGS_SEARCH_UNITS, matched)).toEqual(['general'])
  })
})
