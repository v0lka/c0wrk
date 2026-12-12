// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// --- Mock the backend boundary so tests never touch the Wails runtime ---
const { getSettingsMock, setMinimizeToTrayMock } = vi.hoisted(() => ({
  getSettingsMock: vi.fn<() => Promise<unknown>>(),
  setMinimizeToTrayMock: vi.fn<(enabled: boolean) => Promise<unknown>>(),
}))
vi.mock('@/api/tray', () => ({
  getTraySettings: getSettingsMock,
  setMinimizeToTray: setMinimizeToTrayMock,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { logger } from '@/lib/logger'

import { TraySettings } from './TraySettings'

let container: HTMLDivElement
let root: Root

function render(): void {
  act(() => {
    root.render(<TraySettings />)
  })
}

/** Click the master toggle's hidden checkbox (the Toggle primitive's input). */
function toggleInput(): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>('input[type="checkbox"]')
  if (!input) throw new Error('toggle input not found')
  return input
}

/** Flush pending microtasks (mocked promises) inside an act boundary. */
function flush(): Promise<void> {
  return act(async () => {})
}

beforeEach(() => {
  getSettingsMock.mockReset()
  setMinimizeToTrayMock.mockReset()
  vi.mocked(logger.error).mockClear()
  // The persisted default: a fresh state file reads as a plain off.
  getSettingsMock.mockResolvedValue({ minimize_to_tray: false })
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

describe('TraySettings', () => {
  it('renders the heading and the toggle reflecting the persisted off state', async () => {
    render()
    await flush()

    expect(getSettingsMock).toHaveBeenCalledTimes(1)
    expect(container.textContent).toContain('Minimize to Tray')
    expect(toggleInput().checked).toBe(false)
    expect(container.textContent).toContain('Disabled')
  })

  it('reflects a persisted on flag', async () => {
    getSettingsMock.mockResolvedValue({ minimize_to_tray: true })
    render()
    await flush()

    expect(toggleInput().checked).toBe(true)
    expect(container.textContent).toContain('Enabled')
  })

  it('carries the one-line description with the "?" hint affordance', async () => {
    render()
    await flush()

    // The visible text is the laconic digest; the full explanation sits in
    // the trailing SettingHint (hover plumbing is covered by its own test).
    expect(container.textContent).toContain(
      'Keep the app running in the system tray instead of exiting when the window closes',
    )
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })

  it('flips optimistically and persists through the RPC', async () => {
    setMinimizeToTrayMock.mockResolvedValue({ minimize_to_tray: true })
    render()
    await flush()

    await act(async () => {
      toggleInput().click()
    })

    expect(setMinimizeToTrayMock).toHaveBeenCalledWith(true)
    expect(toggleInput().checked).toBe(true)
    expect(container.textContent).toContain('Enabled')
    expect(vi.mocked(logger.error)).not.toHaveBeenCalled()
  })

  it('toggling back off persists false', async () => {
    getSettingsMock.mockResolvedValue({ minimize_to_tray: true })
    setMinimizeToTrayMock.mockResolvedValue({ minimize_to_tray: false })
    render()
    await flush()

    await act(async () => {
      toggleInput().click()
    })

    expect(setMinimizeToTrayMock).toHaveBeenCalledWith(false)
    expect(toggleInput().checked).toBe(false)
    expect(container.textContent).toContain('Disabled')
  })

  it('shows the new state before the RPC resolves and locks the control while in flight', async () => {
    let resolveSet!: (value: { minimize_to_tray: boolean }) => void
    setMinimizeToTrayMock.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveSet = resolve
        }),
    )
    render()
    await flush()

    await act(async () => {
      toggleInput().click()
    })

    // Optimistic: checked already, while the write is still in flight — and
    // disabled, so a second flip cannot race the first persist.
    expect(toggleInput().checked).toBe(true)
    expect(toggleInput().disabled).toBe(true)

    await act(async () => {
      resolveSet({ minimize_to_tray: true })
    })

    expect(toggleInput().checked).toBe(true)
    expect(toggleInput().disabled).toBe(false)
  })

  it('rolls back to the persisted state when the RPC fails, logging exactly once', async () => {
    setMinimizeToTrayMock.mockRejectedValue(new Error('persist failed'))
    render()
    await flush()

    await act(async () => {
      toggleInput().click()
    })

    // The rollback: the UI never claims a tray the backend did not arm.
    expect(toggleInput().checked).toBe(false)
    expect(container.textContent).toContain('Disabled')
    // The api layer propagates the rejection without logging it; the
    // component's catch is the one diagnostic a failed flip produces.
    expect(vi.mocked(logger.error)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(logger.error)).toHaveBeenCalledWith(
      'Failed to set minimize to tray:',
      expect.any(Error),
    )
    // The control is unlocked again — the flip is retryable.
    expect(toggleInput().disabled).toBe(false)
  })

  it('keeps the block usable when the load fails', async () => {
    getSettingsMock.mockRejectedValue(new Error('bridge unavailable'))
    render()
    await flush()

    // The default off state still renders (no crash), and the failed read is
    // the single diagnostic the load produces.
    expect(toggleInput().checked).toBe(false)
    expect(vi.mocked(logger.error)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(logger.error)).toHaveBeenCalledWith(
      'Failed to load tray settings:',
      expect.any(Error),
    )
  })

  it('a late-resolving initial load does not clobber a just-toggled value', async () => {
    // The race: the user flips the toggle while the FIRST getTraySettings
    // is still queued on the bridge. The stale persisted answer (false)
    // resolving afterwards must not bounce the control back to off — the
    // backend (and the live tray) already applied the write.
    let resolveGet!: (value: { minimize_to_tray: boolean }) => void
    getSettingsMock.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveGet = resolve
        }),
    )
    setMinimizeToTrayMock.mockResolvedValue({ minimize_to_tray: true })
    render()

    // No await of the load: the toggle happens while it is in flight.
    await act(async () => {
      toggleInput().click()
    })
    expect(setMinimizeToTrayMock).toHaveBeenCalledWith(true)
    expect(toggleInput().checked).toBe(true)

    // The late load lands — with the write-issued guard it is dropped.
    await act(async () => {
      resolveGet({ minimize_to_tray: false })
    })

    expect(toggleInput().checked).toBe(true)
    expect(container.textContent).toContain('Enabled')
    expect(vi.mocked(logger.error)).not.toHaveBeenCalled()
  })
})
