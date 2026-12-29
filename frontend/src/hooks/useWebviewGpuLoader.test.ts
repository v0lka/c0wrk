// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// --- Mock the backend boundary so tests never touch the Wails runtime ---
const { getPolicyMock, setPolicyMock, onGlobalEventMock } = vi.hoisted(() => ({
  getPolicyMock: vi.fn<() => Promise<unknown>>(),
  // The module's full runtime surface: applySetting (the store's write path)
  // would otherwise hit an undefined export through this mock factory.
  setPolicyMock: vi.fn<(setting: string) => Promise<unknown>>(),
  // Typed to the real onGlobalEvent() signature (event name + handler).
  onGlobalEventMock: vi.fn((_name: string, _handler: () => void) => () => {}),
}))

vi.mock('@/api/webview', () => ({
  getWebviewGpuPolicy: getPolicyMock,
  setWebviewGpuPolicy: setPolicyMock,
}))
vi.mock('@/api/runtime', () => ({ onGlobalEvent: onGlobalEventMock }))
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { logger } from '@/lib/logger'
import { useWebviewGpuLoader } from './useWebviewGpuLoader'
import { useWebviewGpuStore } from '@/stores/webviewGpuStore'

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

let root: Root | null = null
let container: HTMLDivElement | null = null

const capturedHandlers = new Map<string, () => void>()
onGlobalEventMock.mockImplementation((name: string, handler: () => void) => {
  capturedHandlers.set(name, handler)
  return () => {}
})

function Harness(): null {
  useWebviewGpuLoader()
  return null
}

function renderHook(): void {
  capturedHandlers.clear()
  container = document.createElement('div')
  document.body.appendChild(container)
  const r = createRoot(container)
  root = r
  act(() => {
    r.render(createElement(Harness))
  })
}

/** Let the fire-and-forget promise chain settle past the store writes. */
async function flush(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve()
  })
}

beforeEach(() => {
  getPolicyMock.mockReset()
  useWebviewGpuStore.setState({ info: null, loaded: false })
  vi.mocked(logger.error).mockClear()
})

afterEach(() => {
  if (root) {
    act(() => {
      root?.unmount()
    })
  }
  root = null
  container?.remove()
  container = null
})

describe('useWebviewGpuLoader', () => {
  it('hydrates the store from GetWebviewGpuPolicy on mount', async () => {
    getPolicyMock.mockResolvedValue(makeInfo())
    renderHook()
    await flush()

    const s = useWebviewGpuStore.getState()
    expect(s.loaded).toBe(true)
    expect(s.info?.available).toBe(true)
    expect(s.info?.binary_only).toBe(false)
  })

  it('subscribes to backend:ready for the post-startup retry', () => {
    renderHook()
    expect(capturedHandlers.has('backend:ready')).toBe(true)
  })

  it('retries through backend:ready after a failed mount read', async () => {
    getPolicyMock.mockRejectedValueOnce(new Error('bridge not up yet'))
    renderHook()
    await flush()

    // Fail closed: the store stays unknown (loaded=false), one diagnostic.
    const s = useWebviewGpuStore.getState()
    expect(s.loaded).toBe(false)
    expect(s.info).toBeNull()
    expect(vi.mocked(logger.error)).toHaveBeenCalledTimes(1)

    // The one-shot startup event re-runs the read once the RPC surface is up.
    getPolicyMock.mockResolvedValue(makeInfo({ available: false, linux_only: false }))
    await act(async () => {
      capturedHandlers.get('backend:ready')?.()
    })
    await flush()

    const recovered = useWebviewGpuStore.getState()
    expect(recovered.loaded).toBe(true)
    expect(recovered.info?.available).toBe(false)
  })

  it('does not re-read after unmount', async () => {
    getPolicyMock.mockResolvedValue(makeInfo())
    renderHook()
    await flush()
    const reads = getPolicyMock.mock.calls.length

    act(() => {
      root?.unmount()
    })
    root = null
    await act(async () => {
      capturedHandlers.get('backend:ready')?.()
    })
    await flush()

    expect(getPolicyMock.mock.calls.length).toBe(reads)
  })
})
