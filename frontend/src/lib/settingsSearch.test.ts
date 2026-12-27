import { describe, it, expect } from 'vitest'
import {
  matchedTabs,
  searchUnits,
  type SettingsSearchFlags,
  type SettingsSearchUnit,
} from './settingsSearch'

// The settings search must never surface a block the modal would not render:
// gates are evaluated before the query, so an empty query can still come back
// short, and a query whose text matches a gated-out unit returns nothing for
// it. These tests pin that composition, the plain matching rules
// (case-insensitive substring over title and description, trimmed query), and
// the tab projection's ordering contract.

const units: SettingsSearchUnit[] = [
  { id: 'http-proxy', tab: 'general', title: 'HTTP Proxy', description: 'Outbound proxy for model and tool traffic' },
  {
    id: 'web-access',
    tab: 'general',
    title: 'Web Access',
    description: 'Browser sidecar for web-driven tools',
    gates: { experimentalEnabled: true, webTransport: false },
  },
  { id: 'theme', tab: 'appearance', title: 'Theme', description: 'Dark or light color scheme' },
  {
    id: 'session-stats',
    tab: 'general',
    title: 'Session Statistics',
    description: 'Routing and token counters',
    gates: { experimentalEnabled: true },
  },
  {
    id: 'silent-mode-policies',
    tab: 'security',
    title: 'Silent-mode policies',
    description: 'How a tool-confirmation card resolves',
    gates: { autonomyModeSilent: true },
  },
  {
    id: 'respect-gitignore',
    tab: 'search',
    title: 'Respect .gitignore',
    description: 'Files matched by .gitignore rules stay out of the index walk',
    gates: { indexingEnabled: true },
  },
  {
    id: 'webview-gpu',
    tab: 'general',
    title: 'Webview GPU Acceleration',
    description: '',
    gates: { webviewGpuAvailable: true },
  },
  {
    id: 'active-profile',
    tab: 'model-profiles',
    title: 'Active profile',
    description: 'Predefined profiles are read-only',
    gates: { modelProfilesEnabled: true },
  },
]

// Desktop window with every gate open: every unit above is available, so
// the off-combinations below isolate one gate at a time.
const allOn: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: true }
const experimentalOff: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: true }
const browser: SettingsSearchFlags = { experimentalEnabled: true, webTransport: true, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: true }
const standardAutonomy: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: true }
const indexingOff: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: true, indexingEnabled: false, webviewGpuAvailable: true, modelProfilesEnabled: true }
const gpuUnavailable: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: true }
const profilesOff: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: true, indexingEnabled: true, webviewGpuAvailable: true, modelProfilesEnabled: false }

const ids = (matched: Set<string>): string[] => [...matched].sort()

describe('searchUnits', () => {
  it('matches case-insensitively in either direction', () => {
    expect(ids(searchUnits('HTTP PROXY', units, allOn))).toEqual(['http-proxy'])
    expect(ids(searchUnits('http proxy', units, allOn))).toEqual(['http-proxy'])
    expect(ids(searchUnits('theme', units, allOn))).toEqual(['theme'])
  })

  it('matches by substring, not whole words', () => {
    expect(ids(searchUnits('prox', units, allOn))).toEqual(['http-proxy'])
    expect(ids(searchUnits('scheme', units, allOn))).toEqual(['theme'])
  })

  it('matches in the title and in the description as separate fields', () => {
    // 'sidecar' appears only in web-access's description; 'proxy' only in
    // http-proxy's title; 'counters' only in session-stats's description.
    expect(ids(searchUnits('sidecar', units, allOn))).toEqual(['web-access'])
    expect(ids(searchUnits('proxy', units, allOn))).toEqual(['http-proxy'])
    expect(ids(searchUnits('counters', units, allOn))).toEqual(['session-stats'])
    // A query spanning both fields of one unit still matches that unit once.
    expect(ids(searchUnits('o', units, experimentalOff))).toEqual([
      'active-profile',
      'http-proxy',
      'respect-gitignore',
      'silent-mode-policies',
      'theme',
      'webview-gpu',
    ])
  })

  it('trims the query before matching', () => {
    expect(ids(searchUnits('   proxy   ', units, allOn))).toEqual(['http-proxy'])
    expect(ids(searchUnits('\tproxy\n', units, allOn))).toEqual(['http-proxy'])
  })

  it('matches every available unit on an empty or whitespace-only query', () => {
    const available = ['active-profile', 'http-proxy', 'respect-gitignore', 'session-stats', 'silent-mode-policies', 'theme', 'web-access', 'webview-gpu']
    expect(ids(searchUnits('', units, allOn))).toEqual(available)
    expect(ids(searchUnits('   ', units, allOn))).toEqual(available)
    expect(ids(searchUnits(' \t\n ', units, allOn))).toEqual(available)
  })

  it('returns an empty set when nothing matches', () => {
    expect(searchUnits('zzz-no-such-setting', units, allOn)).toEqual(new Set())
    expect(searchUnits('zzz-no-such-setting', units, allOn).size).toBe(0)
  })

  it('excludes units whose gate disagrees with the flags, even on an empty query', () => {
    // Experimental gate off: both experimental surfaces drop out of the
    // "match all" set while the ungated units stay.
    expect(ids(searchUnits('', units, experimentalOff))).toEqual([
      'active-profile',
      'http-proxy',
      'respect-gitignore',
      'silent-mode-policies',
      'theme',
      'webview-gpu',
    ])
    // Web transport: the desktop-only web-access unit drops out while the
    // experimental-only session-stats (not transport-gated) stays.
    expect(ids(searchUnits('', units, browser))).toEqual([
      'active-profile',
      'http-proxy',
      'respect-gitignore',
      'session-stats',
      'silent-mode-policies',
      'theme',
      'webview-gpu',
    ])
    // Standard autonomy mode: the silent-mode policies unit drops out.
    expect(ids(searchUnits('', units, standardAutonomy))).toEqual([
      'active-profile',
      'http-proxy',
      'respect-gitignore',
      'session-stats',
      'theme',
      'web-access',
      'webview-gpu',
    ])
    // Indexing off: the indexing-gated row drops out.
    expect(ids(searchUnits('', units, indexingOff))).toEqual([
      'active-profile',
      'http-proxy',
      'session-stats',
      'silent-mode-policies',
      'theme',
      'web-access',
      'webview-gpu',
    ])
    // No webview GPU regulator (e.g. macOS): the webview GPU unit drops out.
    expect(ids(searchUnits('', units, gpuUnavailable))).toEqual([
      'active-profile',
      'http-proxy',
      'respect-gitignore',
      'session-stats',
      'silent-mode-policies',
      'theme',
      'web-access',
    ])
    // Model Profiles master switch off: the active-profile picker drops out.
    expect(ids(searchUnits('', units, profilesOff))).toEqual([
      'http-proxy',
      'respect-gitignore',
      'session-stats',
      'silent-mode-policies',
      'theme',
      'web-access',
      'webview-gpu',
    ])
  })

  it('excludes a gated-out unit even when the query text matches it', () => {
    // 'sidecar' matches web-access's description, but the browser transport
    // makes it unreachable — the search must not offer a dead-end result.
    expect(searchUnits('sidecar', units, browser)).toEqual(new Set())
    // 'session' matches session-stats's title, but the experimental switch
    // is off.
    expect(searchUnits('session', units, experimentalOff)).toEqual(new Set())
    // 'silent' matches the silent-mode unit's title, but the standard
    // autonomy mode keeps the card from rendering.
    expect(searchUnits('silent', units, standardAutonomy)).toEqual(new Set())
    // 'gitignore' matches the row's title, but indexing is off.
    expect(searchUnits('gitignore', units, indexingOff)).toEqual(new Set())
    // 'gpu' matches the webview GPU unit's title, but the webview GPU
    // regulator is unavailable on this host.
    expect(searchUnits('gpu', units, gpuUnavailable)).toEqual(new Set())
    // 'predefined' matches the active-profile description, but the Model
    // Profiles master switch is off.
    expect(searchUnits('predefined', units, profilesOff)).toEqual(new Set())
  })

  it('keeps a gated unit available when every required flag value holds', () => {
    expect(ids(searchUnits('web', units, allOn))).toEqual(['web-access', 'webview-gpu'])
    expect(ids(searchUnits('statistics', units, browser))).toEqual(['session-stats'])
    expect(ids(searchUnits('silent', units, allOn))).toEqual(['silent-mode-policies'])
    expect(ids(searchUnits('gitignore', units, allOn))).toEqual(['respect-gitignore'])
    expect(ids(searchUnits('gpu', units, allOn))).toEqual(['webview-gpu'])
    expect(ids(searchUnits('predefined', units, allOn))).toEqual(['active-profile'])
    // The transport and availability gates are orthogonal: 'web' in the
    // browser transport still reaches the webview GPU unit — it renders
    // wherever the platform carries the webview GPU regulator, browser
    // transport included, while web-access does not.
    expect(ids(searchUnits('web', units, browser))).toEqual(['webview-gpu'])
  })

  it('pairs with matchedTabs: matched tabs in declaration order', () => {
    const matched = searchUnits('proxy', units, allOn)
    expect(matchedTabs(units, matched)).toEqual(['general'])
  })
})

describe('matchedTabs', () => {
  it('returns tabs with at least one matched unit, in first-appearance order', () => {
    // theme (appearance) is declared after every general unit, so general
    // leads even though the matched ids interleave.
    expect(matchedTabs(units, new Set(['theme', 'http-proxy']))).toEqual(['general', 'appearance'])
  })

  it('deduplicates a tab holding several matched units', () => {
    expect(matchedTabs(units, new Set(['http-proxy', 'session-stats', 'web-access']))).toEqual(['general'])
  })

  it('returns an empty list for an empty matched set', () => {
    expect(matchedTabs(units, new Set())).toEqual([])
  })

  it('ignores ids that are not present in the units', () => {
    expect(matchedTabs(units, new Set(['ghost-id', 'theme']))).toEqual(['appearance'])
  })
})
