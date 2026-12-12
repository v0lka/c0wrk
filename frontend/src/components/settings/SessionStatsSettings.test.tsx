// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { SessionStatsSettings } from './SessionStatsSettings'
import { useUIStore } from '@/stores/uiStore'

let container: HTMLDivElement
let root: Root

function render(): void {
  act(() => {
    root.render(<SessionStatsSettings />)
  })
}

/** Click the master toggle's hidden checkbox (the Toggle primitive's input). */
function toggleInput(): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>('input[type="checkbox"]')
  if (!input) throw new Error('toggle input not found')
  return input
}

beforeEach(() => {
  useUIStore.setState({ showSessionStats: false })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
})

describe('SessionStatsSettings', () => {
  it('renders the toggle reflecting the persisted uiStore flag (off by default)', () => {
    render()
    expect(toggleInput().checked).toBe(false)
    expect(container.textContent).toContain('Session Statistics')
    expect(container.textContent).toContain('Hidden')
  })

  it('carries the one-line description with the "?" hint affordance', () => {
    render()
    // The visible text is the laconic digest; the full explanation (the
    // metric list, display-only semantics, off-by-default) sits in the
    // trailing SettingHint.
    expect(container.textContent).toContain('Show the per-run summary row under the chat')
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })

  it('toggling flips the persisted uiStore flag that gates the stats row', async () => {
    render()

    await act(async () => {
      toggleInput().click()
    })

    expect(useUIStore.getState().showSessionStats).toBe(true)
    expect(container.textContent).toContain('Visible')
  })
})
