// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { SettingsSearchProvider, useSettingsSearch } from './SettingsSearchContext'
import type { SettingsSearchFlags, SettingsSearchUnit } from '@/lib/settingsSearch'

const UNITS: readonly SettingsSearchUnit[] = [
  { id: 'llm-providers', tab: 'llm', title: 'Providers', description: 'Configure LLM providers' },
  { id: 'appearance', tab: 'general', title: 'Appearance', description: 'Theme and UI scale' },
  {
    id: 'workspace-tabs',
    tab: 'general',
    title: 'Tabs',
    description: 'Workspace tabs',
    gates: { webTransport: false },
  },
]
const DESKTOP_FLAGS: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }
const BROWSER_FLAGS: SettingsSearchFlags = { experimentalEnabled: true, webTransport: true, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }

// Projects the whole hook value into attributes so each test asserts the
// exact context shape, not a rendering derived from it.
function SearchProbe() {
  const value = useSettingsSearch()
  return (
    <div
      data-testid="search-probe"
      data-query={value.query}
      data-searching={String(value.isSearching)}
      data-matched={[...value.matchedIds].join(',')}
      data-matches-providers={String(value.matchesUnit('llm-providers'))}
      data-matches-tabs={String(value.matchesUnit('workspace-tabs'))}
    />
  )
}

describe('SettingsSearchContext', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    document.body.innerHTML = ''
  })

  const render = (el: React.ReactElement) =>
    act(() => {
      root.render(el)
    })

  const probe = () => container.querySelector('[data-testid="search-probe"]') as HTMLElement

  it('defaults to "no query" outside a provider: nothing filtered, not searching', () => {
    render(<SearchProbe />)
    const el = probe()
    expect(el.getAttribute('data-query')).toBe('')
    expect(el.getAttribute('data-searching')).toBe('false')
    expect(el.getAttribute('data-matched')).toBe('')
    // No query filters nothing out — every id, known or not, stays reachable.
    expect(el.getAttribute('data-matches-providers')).toBe('true')
    expect(el.getAttribute('data-matches-tabs')).toBe('true')
  })

  it('projects the live query and turns isSearching on only for non-empty text', () => {
    render(
      <SettingsSearchProvider query="prov" units={UNITS} flags={DESKTOP_FLAGS}>
        <SearchProbe />
      </SettingsSearchProvider>,
    )
    const el = probe()
    expect(el.getAttribute('data-query')).toBe('prov')
    expect(el.getAttribute('data-searching')).toBe('true')
  })

  it('treats an empty or whitespace-only query as not searching', () => {
    for (const query of ['', '   ']) {
      render(
        <SettingsSearchProvider query={query} units={UNITS} flags={DESKTOP_FLAGS}>
          <SearchProbe />
        </SettingsSearchProvider>,
      )
      expect(probe().getAttribute('data-searching')).toBe('false')
    }
  })

  it('matches ids through the pure core, case-insensitively', () => {
    render(
      <SettingsSearchProvider query="PROVIDERS" units={UNITS} flags={DESKTOP_FLAGS}>
        <SearchProbe />
      </SettingsSearchProvider>,
    )
    const el = probe()
    expect(el.getAttribute('data-matched')).toBe('llm-providers')
    expect(el.getAttribute('data-matches-providers')).toBe('true')
    expect(el.getAttribute('data-matches-tabs')).toBe('false')
  })

  it('reaches every available unit when the query is empty', () => {
    render(
      <SettingsSearchProvider query="" units={UNITS} flags={DESKTOP_FLAGS}>
        <SearchProbe />
      </SettingsSearchProvider>,
    )
    const el = probe()
    expect(el.getAttribute('data-matched')).toBe('llm-providers,appearance,workspace-tabs')
    expect(el.getAttribute('data-matches-tabs')).toBe('true')
  })

  it('never matches a unit whose gates disagree with the flags', () => {
    render(
      <SettingsSearchProvider query="" units={UNITS} flags={BROWSER_FLAGS}>
        <SearchProbe />
      </SettingsSearchProvider>,
    )
    const el = probe()
    expect(el.getAttribute('data-matched')).toBe('llm-providers,appearance')
    expect(el.getAttribute('data-matches-tabs')).toBe('false')
  })

  it('recomputes the projection when the query prop changes', () => {
    render(
      <SettingsSearchProvider query="theme" units={UNITS} flags={DESKTOP_FLAGS}>
        <SearchProbe />
      </SettingsSearchProvider>,
    )
    expect(probe().getAttribute('data-matched')).toBe('appearance')

    render(
      <SettingsSearchProvider query="tabs" units={UNITS} flags={DESKTOP_FLAGS}>
        <SearchProbe />
      </SettingsSearchProvider>,
    )
    const el = probe()
    expect(el.getAttribute('data-query')).toBe('tabs')
    expect(el.getAttribute('data-matched')).toBe('workspace-tabs')
  })
})
