// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// playSound is mocked: the real one needs a live AudioContext, and the
// toggle-on preview would otherwise try to synthesize a cue. Only the
// function the component calls is mocked; the rest of the module surface
// stays absent per the project's partial-mock convention.
const mocks = vi.hoisted(() => ({
  playSound: vi.fn(),
}))

vi.mock('@/lib/sound', () => ({
  playSound: mocks.playSound,
}))

import { SoundSettings } from './SoundSettings'
import { useSoundStore } from '@/stores/soundStore'

let container: HTMLDivElement
let root: Root

function render(): void {
  act(() => {
    root.render(<SoundSettings />)
  })
}

/** Click the master toggle's hidden checkbox (the Toggle primitive's input). */
function toggleInput(): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>('input[type="checkbox"]')
  if (!input) throw new Error('toggle input not found')
  return input
}

beforeEach(() => {
  vi.clearAllMocks()
  useSoundStore.setState({ enabled: false })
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

describe('SoundSettings', () => {
  it('renders the toggle reflecting the store state', () => {
    render()
    expect(toggleInput().checked).toBe(false)
    expect(container.textContent).toContain('Sound Notifications')
    expect(container.textContent).toContain('Disabled')
  })

  it('carries the one-line description with the "?" hint affordance', () => {
    render()
    // The visible text is the laconic digest; the full explanation sits in
    // the trailing SettingHint (hover plumbing is covered by its own test).
    expect(container.textContent).toContain(
      'Play a tone when a task finishes, needs your input, or fails',
    )
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })

  it('toggling on flips the store and previews the neutral cue', async () => {
    render()

    await act(async () => {
      toggleInput().click()
    })

    expect(useSoundStore.getState().enabled).toBe(true)
    expect(container.textContent).toContain('Enabled')
    // The toggle-on click doubles as the preview gesture — with the neutral
    // cue, which is the least startling of the three.
    expect(mocks.playSound).toHaveBeenCalledExactlyOnceWith('attention')
  })

  it('toggling off sends no preview', async () => {
    useSoundStore.setState({ enabled: true })
    render()

    await act(async () => {
      toggleInput().click()
    })

    expect(useSoundStore.getState().enabled).toBe(false)
    expect(mocks.playSound).not.toHaveBeenCalled()
  })
})
