// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { logger } from '@/lib/logger'
import { createRoot, type Root } from 'react-dom/client'

// Spies created via vi.hoisted so they exist before the vi.mock factories
// run. Only the functions the component (and the useExperimentalFeatures
// hook it mounts) actually calls are mocked; the rest of each module
// surface stays absent per the project's partial-mock convention.
const mocks = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateExperimentalFeatures: vi.fn(),
  onGlobalEvent: vi.fn(),
}))

vi.mock('@/api/config', () => ({
  getConfig: mocks.getConfig,
  updateExperimentalFeatures: mocks.updateExperimentalFeatures,
}))

vi.mock('@/api/runtime', () => ({
  onGlobalEvent: mocks.onGlobalEvent,
}))

import { ExperimentalSettings } from './ExperimentalSettings'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useInputModeStore } from '@/stores/inputModeStore'

let container: HTMLDivElement
let root: Root

function render(): void {
  act(() => {
    root.render(<ExperimentalSettings />)
  })
}

/** Click the master toggle's hidden checkbox (the Toggle primitive's input). */
function toggleInput(): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>('input[type="checkbox"]')
  if (!input) throw new Error('toggle input not found')
  return input
}

async function flush(): Promise<void> {
  await act(async () => {})
}

beforeEach(() => {
  vi.clearAllMocks()
  // The hook's config read answers with the gate off and latched.
  mocks.getConfig.mockResolvedValue({ loaded: true, experimental: { enabled: false } })
  mocks.updateExperimentalFeatures.mockResolvedValue(undefined)
  // Each subscription returns its unsubscribe function (hook cleanup).
  mocks.onGlobalEvent.mockImplementation(() => () => {})
  useExperimentalStore.setState({ enabled: false, loaded: false })
  useInputModeStore.setState({ e2sEnabled: false })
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

describe('ExperimentalSettings', () => {
  it('renders the toggle reflecting the config value (off)', async () => {
    render()
    await flush()
    expect(toggleInput().checked).toBe(false)
    expect(toggleInput().disabled).toBe(false)
    expect(container.textContent).toContain('Experimental Features')
    expect(container.textContent).toContain('Disabled')
    // The visible text is the laconic digest; the gated-feature list, the
    // frontend-only caveat and the E2S disarm live in the trailing hint.
    expect(container.textContent).toContain(
      'Master switch for all features still under active development',
    )
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })

  it('keeps the toggle disabled until the config read answers', () => {
    // getConfig intentionally left pending in this test: a never-resolving
    // promise keeps the read in flight, so the pre-answer disabled state is
    // asserted without any post-render state update escaping act().
    mocks.getConfig.mockReturnValue(new Promise(() => {}))
    render()
    expect(toggleInput().disabled).toBe(true)
    expect(toggleInput().checked).toBe(false)
  })

  it('toggling on writes through the backend RPC and updates the store', async () => {
    render()
    await flush()

    await act(async () => {
      toggleInput().click()
    })
    await flush()

    expect(mocks.updateExperimentalFeatures).toHaveBeenCalledExactlyOnceWith(true)
    expect(useExperimentalStore.getState().enabled).toBe(true)
    expect(container.textContent).toContain('Enabled')
  })

  it('toggling off also disarms the persisted per-message E2S arming', async () => {
    // Latched on, e2sEnabled armed: the disable path must disarm E2S because
    // the per-message control is hidden while the gate is off — re-enabling
    // must not silently re-arm it.
    useExperimentalStore.setState({ enabled: true, loaded: true })
    useInputModeStore.setState({ e2sEnabled: true })
    render()
    await flush()

    await act(async () => {
      toggleInput().click()
    })
    await flush()

    expect(mocks.updateExperimentalFeatures).toHaveBeenCalledExactlyOnceWith(false)
    expect(useExperimentalStore.getState().enabled).toBe(false)
    expect(useInputModeStore.getState().e2sEnabled).toBe(false)
    expect(container.textContent).toContain('Disabled')
  })

  it('a rejected write leaves the store untouched and fails visibly', async ({
    onTestFinished,
  }) => {
    // The failure diagnostic (logger.error at the failure site) is
    // intercepted in the specific test that triggers it.
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    onTestFinished(() => logSpy.mockRestore())
    mocks.updateExperimentalFeatures.mockRejectedValue(new Error('persist failed'))
    render()
    await flush()

    await act(async () => {
      toggleInput().click()
    })
    await flush()

    // setEnabled runs only after the awaited RPC resolves, so a rejected
    // write leaves the previous value authoritative.
    expect(useExperimentalStore.getState().enabled).toBe(false)
    expect(logSpy).toHaveBeenCalledExactlyOnceWith(
      'Failed to toggle experimental features:',
      new Error('persist failed'),
    )
  })
})
