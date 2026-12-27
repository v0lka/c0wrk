// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// --- Mock the backend boundary so tests never touch the Wails runtime ---
const { getPolicyMock, setPolicyMock } = vi.hoisted(() => ({
  getPolicyMock: vi.fn<() => Promise<unknown>>(),
  setPolicyMock: vi.fn<(setting: string) => Promise<unknown>>(),
}))
vi.mock('@/api/webview', () => ({
  getWebviewGpuPolicy: getPolicyMock,
  setWebviewGpuPolicy: setPolicyMock,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { logger } from '@/lib/logger'
import { useWebviewGpuStore } from '@/stores/webviewGpuStore'

import { WebviewGpuPolicySettings } from './WebviewGpuPolicySettings'

function makeInfo(overrides: Partial<Record<string, unknown>> = {}): Record<string, unknown> {
  return {
    setting: 'auto',
    running: 'on-demand',
    running_source: 'auto',
    fallback: null,
    restart_required: false,
    linux_only: true,
    available: true,
    binary_only: false,
    ...overrides,
  }
}

describe('WebviewGpuPolicySettings', () => {
  let container: HTMLDivElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    getPolicyMock.mockReset()
    setPolicyMock.mockReset()
    vi.mocked(logger.error).mockClear()
    // The section reads the startup-hydrated store, not component-local
    // state: every test starts from the pre-hydration zero state, and the
    // availability comes from the mocked RPC payload — no platform probing
    // anywhere (jsdom's navigator stays untouched).
    useWebviewGpuStore.setState({ info: null, loaded: false })
  })

  afterEach(() => {
    act(() => root.unmount())
    container.remove()
    vi.restoreAllMocks()
  })

  function render(): void {
    act(() => {
      root.render(<WebviewGpuPolicySettings />)
    })
  }

  function flush(): Promise<void> {
    return act(async () => {
      await Promise.resolve()
    })
  }

  it('renders (null) where the regulator is unavailable', async () => {
    // macOS: the backend RPC answers available=false; the section stays
    // hidden and the mount refresh still happened (the store owns the read).
    getPolicyMock.mockResolvedValue(makeInfo({ available: false, binary_only: false, linux_only: false }))
    render()
    await flush()
    expect(getPolicyMock).toHaveBeenCalledTimes(1)
    expect(container.querySelector('[data-testid="webview-gpu-policy-settings"]')).toBeNull()
  })

  it('stays hidden before the first authoritative read lands (fail-closed)', async () => {
    // The store is not hydrated yet (no loader mounted here, and the load
    // rejects): unknown availability hides the section rather than guessing.
    getPolicyMock.mockRejectedValue(new Error('bridge unavailable'))
    render()
    await flush()
    expect(container.querySelector('[data-testid="webview-gpu-policy-settings"]')).toBeNull()
    expect(vi.mocked(logger.error)).toHaveBeenCalledTimes(1)
  })

  it('loads and renders the current policy when available — on any host', async () => {
    // availability=true comes from the RPC (Linux or Windows host); the
    // component has no host probe of its own, so no platform mocking.
    getPolicyMock.mockResolvedValue(makeInfo())
    render()
    await flush()
    expect(getPolicyMock).toHaveBeenCalledTimes(1)
    const running = container.querySelector('[data-testid="webview-gpu-running"]')
    expect(running?.textContent).toContain('on-demand')
    expect(container.querySelector('[data-testid="webview-gpu-fallback"]')).toBeNull()
  })

  it('renders the four-choice control on Linux (binary_only=false)', async () => {
    getPolicyMock.mockResolvedValue(makeInfo({ binary_only: false, linux_only: true }))
    render()
    await flush()
    const items = container.querySelectorAll('[role="radio"]')
    expect(items.length).toBe(4)
    for (const value of ['auto', 'always', 'on-demand', 'never']) {
      expect(container.querySelector(`[data-testid="webview-gpu-${value}"]`)).not.toBeNull()
    }
  })

  it('renders the binary auto|never control on Windows (binary_only=true)', async () => {
    getPolicyMock.mockResolvedValue(makeInfo({ binary_only: true, linux_only: false }))
    render()
    await flush()
    const items = container.querySelectorAll('[role="radio"]')
    expect(items.length).toBe(2)
    expect(container.querySelector('[data-testid="webview-gpu-auto"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="webview-gpu-never"]')).not.toBeNull()
    // The WebKit degrees have no WebView2 equivalent: no such controls exist.
    expect(container.querySelector('[data-testid="webview-gpu-always"]')).toBeNull()
    expect(container.querySelector('[data-testid="webview-gpu-on-demand"]')).toBeNull()
  })

  it('applies a picked setting and shows the restart hint', async () => {
    getPolicyMock.mockResolvedValue(makeInfo())
    setPolicyMock.mockResolvedValue(makeInfo({ setting: 'never', restart_required: true }))
    render()
    await flush()

    const neverButton = container.querySelector('[data-testid="webview-gpu-never"]') as HTMLButtonElement
    expect(neverButton).not.toBeNull()
    await act(async () => {
      neverButton.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
    })

    expect(setPolicyMock).toHaveBeenCalledWith('never')
    const running = container.querySelector('[data-testid="webview-gpu-running"]')
    expect(running?.textContent).toContain('restart to apply')
  })

  it('applies a binary choice on Windows through the same store write', async () => {
    getPolicyMock.mockResolvedValue(makeInfo({ binary_only: true, linux_only: false }))
    setPolicyMock.mockResolvedValue(makeInfo({ binary_only: true, linux_only: false, setting: 'never', running: 'never', running_source: 'setting' }))
    render()
    await flush()

    const neverButton = container.querySelector('[data-testid="webview-gpu-never"]') as HTMLButtonElement
    await act(async () => {
      neverButton.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
    })

    expect(setPolicyMock).toHaveBeenCalledWith('never')
    const running = container.querySelector('[data-testid="webview-gpu-running"]')
    expect(running?.textContent).toContain('up to date')
  })

  it('surfaces the watchdog fallback with a retry action that re-chooses auto', async () => {
    getPolicyMock.mockResolvedValue(
      makeInfo({
        running: 'never',
        running_source: 'auto-fallback',
        restart_required: false,
        fallback: { policy: 'never', reason: 'dmabuf_render_failure', detected_at: '2026-10-15T00:00:00Z' },
      }),
    )
    setPolicyMock.mockResolvedValue(makeInfo())
    render()
    await flush()

    const fallback = container.querySelector('[data-testid="webview-gpu-fallback"]')
    expect(fallback).not.toBeNull()
    expect(fallback?.textContent).toContain('disabled automatically')

    const retry = container.querySelector('[data-testid="webview-gpu-retry"]') as HTMLButtonElement
    await act(async () => {
      retry.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
    })
    expect(setPolicyMock).toHaveBeenCalledWith('auto')
    // The fallback banner disappears once the refreshed info has none.
    expect(container.querySelector('[data-testid="webview-gpu-fallback"]')).toBeNull()
  })

  it('explains the unobserved demotion — fresh auto without a stderr capture runs never', async () => {
    getPolicyMock.mockResolvedValue(
      makeInfo({
        running: 'never',
        running_source: 'auto-unobserved',
        restart_required: true,
      }),
    )
    render()
    await flush()
    const running = container.querySelector('[data-testid="webview-gpu-running"]')
    expect(running?.textContent).toContain('never')
    expect(running?.textContent).toContain('stderr capture unavailable')
    // No fallback banner: nothing was detected — the run simply started safe.
    expect(container.querySelector('[data-testid="webview-gpu-fallback"]')).toBeNull()
  })

  it('logs a failed set exactly once — the store is the single logging site', async () => {
    getPolicyMock.mockResolvedValue(makeInfo())
    setPolicyMock.mockRejectedValue(new Error('persist failed'))
    render()
    await flush()

    const neverButton = container.querySelector('[data-testid="webview-gpu-never"]') as HTMLButtonElement
    await act(async () => {
      neverButton.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
    })

    // The api layer propagates the rejection without logging it; the store's
    // catch is the one diagnostic a failed choice produces (the component
    // only drives the busy flag around it).
    expect(vi.mocked(logger.error)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(logger.error)).toHaveBeenCalledWith(
      'webviewGpuStore: failed to set webview GPU policy:',
      expect.any(Error),
    )
  })

  it('renders the compact Autonomy-mode track — no fullWidth/flex-1 stretch', async () => {
    getPolicyMock.mockResolvedValue(makeInfo())
    render()
    await flush()

    // Security → Autonomy mode uses the primitive's default track: content
    // width (`inline-flex`) with intrinsically sized segments. `fullWidth` +
    // `itemClassName="flex-1"` stretched both, which was the reported visual
    // mismatch.
    const group = container.querySelector('[role="radiogroup"]')
    expect(group).not.toBeNull()
    expect(group?.className).toContain('inline-flex')
    expect(group?.className).not.toContain('w-full')
    const items = container.querySelectorAll('[role="radio"]')
    expect(items.length).toBe(4)
    for (const item of items) {
      expect(item.className).not.toContain('flex-1')
    }
  })
})
