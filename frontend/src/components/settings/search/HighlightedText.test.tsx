// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { HighlightedText } from './HighlightedText'
import { SettingsSearchProvider } from './SettingsSearchContext'
import type { SettingsSearchFlags, SettingsSearchUnit } from '@/lib/settingsSearch'

// The highlight reads only the query; the unit index is irrelevant here, so
// the provider wraps with an empty one.
const NO_UNITS: readonly SettingsSearchUnit[] = []
const FLAGS: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }

describe('HighlightedText', () => {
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

  const renderWithQuery = (text: string, query: string) =>
    act(() => {
      root.render(
        <SettingsSearchProvider query={query} units={NO_UNITS} flags={FLAGS}>
          <HighlightedText text={text} />
        </SettingsSearchProvider>,
      )
    })

  const renderPlain = (text: string) =>
    act(() => {
      root.render(<HighlightedText text={text} />)
    })

  const marks = () => Array.from(container.querySelectorAll('mark'))

  it('wraps a single occurrence in a mark carrying the highlight classes', () => {
    renderWithQuery('Model profiles', 'model')
    const found = marks()
    expect(found).toHaveLength(1)
    // The matched slice keeps the original casing, not the query's.
    expect(found[0]!.textContent).toBe('Model')
    const classes = found[0]!.getAttribute('class') ?? ''
    expect(classes).toContain('bg-highlight/25')
    expect(classes).toContain('rounded-xs')
    expect(classes).toContain('text-inherit')
    // Plain segments around the mark survive verbatim.
    expect(container.textContent).toBe('Model profiles')
  })

  it('wraps every occurrence, case-insensitively in both directions', () => {
    renderWithQuery('Model profiles tune the model', 'MODEL')
    const found = marks()
    expect(found).toHaveLength(2)
    expect(found.map((m) => m.textContent)).toEqual(['Model', 'model'])
    expect(container.textContent).toBe('Model profiles tune the model')
  })

  it('renders plain text when nothing matches', () => {
    renderWithQuery('Appearance and UI scale', 'proxy')
    expect(marks()).toHaveLength(0)
    expect(container.textContent).toBe('Appearance and UI scale')
  })

  it('renders plain text when the query is empty', () => {
    renderWithQuery('Model profiles', '')
    expect(marks()).toHaveLength(0)
    expect(container.textContent).toBe('Model profiles')
  })

  it('treats a whitespace-only query as empty', () => {
    renderWithQuery('Model profiles', '   ')
    expect(marks()).toHaveLength(0)
    expect(container.textContent).toBe('Model profiles')
  })

  it('highlights with the trimmed query', () => {
    renderWithQuery('model profiles', '  model  ')
    const found = marks()
    expect(found).toHaveLength(1)
    expect(found[0]!.textContent).toBe('model')
  })

  it('scans left to right without overlap', () => {
    renderWithQuery('aaa', 'aa')
    const found = marks()
    expect(found).toHaveLength(1)
    expect(found[0]!.textContent).toBe('aa')
    expect(container.textContent).toBe('aaa')
  })

  it('renders plain text outside a provider (default context, e.g. portals)', () => {
    renderPlain('Model profiles')
    expect(marks()).toHaveLength(0)
    expect(container.textContent).toBe('Model profiles')
  })
})
