// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// The hook's backend seam (@/api/runtime) is mocked so the harness never
// touches the Wails bridge; the captured subscription callback stands in
// for the backend's app:open_settings emit (desktop/appmenu.go).
const runtimeMocks = vi.hoisted(() => ({
  onGlobalEvent: vi.fn(),
  reportDroppedEvent: vi.fn(),
}))

vi.mock('@/api/runtime', () => runtimeMocks)

import { useOpenSettings } from './useOpenSettings'
import { useSettingsStore } from '@/stores/settingsStore'

let root: Root
let container: HTMLDivElement

function Harness() {
  useOpenSettings()
  return null
}

function renderHook() {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(<Harness />)
  })
}

/** Fire the captured app:open_settings subscription callback. */
function emitOpenSettings(data: unknown) {
  const calls = runtimeMocks.onGlobalEvent.mock.calls
  const cb = calls[calls.length - 1]?.[1] as ((d: unknown) => void) | undefined
  if (!cb) throw new Error('app:open_settings subscription not registered')
  act(() => {
    cb(data)
  })
}

beforeEach(() => {
  runtimeMocks.onGlobalEvent.mockReset()
  runtimeMocks.reportDroppedEvent.mockReset()
  runtimeMocks.onGlobalEvent.mockImplementation(
    (_event: string, _cb: (d: unknown) => void) => () => {},
  )
  useSettingsStore.setState({ open: false, activeTab: 'general' })
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
})

describe('useOpenSettings — subscription', () => {
  it('subscribes to app:open_settings once', () => {
    renderHook()

    expect(runtimeMocks.onGlobalEvent).toHaveBeenCalledTimes(1)
    expect(runtimeMocks.onGlobalEvent).toHaveBeenCalledWith(
      'app:open_settings',
      expect.any(Function),
    )
  })

  it('keeps the dialog closed before any event arrives', () => {
    renderHook()

    const state = useSettingsStore.getState()
    expect(state.open).toBe(false)
    expect(state.activeTab).toBe('general')
  })
})

describe('useOpenSettings — event handling', () => {
  it('opens the dialog on the requested About tab', () => {
    renderHook()

    emitOpenSettings({ tab: 'about' })

    const state = useSettingsStore.getState()
    expect(state.open).toBe(true)
    expect(state.activeTab).toBe('about')
  })

  it('opens on another requested tab', () => {
    renderHook()

    emitOpenSettings({ tab: 'llm' })

    const state = useSettingsStore.getState()
    expect(state.open).toBe(true)
    expect(state.activeTab).toBe('llm')
  })

  it.each([
    ['non-object payload', 'nope'],
    ['missing tab', {}],
    ['non-string tab', { tab: 42 }],
    ['unknown tab id', { tab: 'plugins' }],
  ])('reports and drops a malformed payload (%s)', (_name, payload) => {
    renderHook()

    emitOpenSettings(payload)

    expect(runtimeMocks.reportDroppedEvent).toHaveBeenCalledTimes(1)
    expect(runtimeMocks.reportDroppedEvent).toHaveBeenCalledWith('app:open_settings', payload)
    // The dialog must stay closed and the tab untouched: an unknown tab
    // has no fallback view, and guessing would fabricate a menu selection.
    const state = useSettingsStore.getState()
    expect(state.open).toBe(false)
    expect(state.activeTab).toBe('general')
  })
})
