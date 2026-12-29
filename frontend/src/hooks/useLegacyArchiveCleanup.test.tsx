// @vitest-environment jsdom
//
// The startup pull of the legacy archive cleanup (ADR-170): the hook fires
// the pure status scan on mount and again on `backend:ready` (the
// raced-start recovery — the splash-phase RPC can fail or predate the
// backend seed, and the one-shot ready event is the guaranteed retry), and
// unsubscribes on unmount. The real store runs underneath; only the RPC
// boundary is mocked, so the assertions cover the full wiring the App root
// mounts.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { apiMocks, loggerSpies } = vi.hoisted(() => ({
  apiMocks: {
    status: vi.fn<() => Promise<{ candidates: number }>>(),
  },
  loggerSpies: { error: vi.fn() },
}))

vi.mock('@/api/legacyArchive', () => ({
  getLegacyArchiveStatus: apiMocks.status,
}))

vi.mock('@/lib/logger', () => ({
  logger: { error: loggerSpies.error, warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

// Captured onGlobalEvent handlers: the tests drive the one-shot
// backend:ready emission exactly as the runtime would.
const runtimeEvents = vi.hoisted(() => {
  const handlers = new Map<string, Set<() => void>>()
  return {
    onGlobalEvent(event: string, handler: () => void): () => void {
      let bucket = handlers.get(event)
      if (bucket === undefined) {
        bucket = new Set()
        handlers.set(event, bucket)
      }
      bucket.add(handler)
      return () => {
        bucket.delete(handler)
      }
    },
    emit(event: string): void {
      handlers.get(event)?.forEach((handler) => handler())
    },
    reset(): void {
      handlers.clear()
    },
  }
})

vi.mock('@/api/runtime', () => ({
  onGlobalEvent: vi.fn(runtimeEvents.onGlobalEvent),
}))

// jsdom in this environment does not expose `window.localStorage`, which
// zustand's `persist` middleware captures at store-creation time. Install
// an in-memory polyfill before the store module is imported.
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>
  const win = (g.window as Record<string, unknown> | undefined) ?? g
  const map = new Map<string, string>()
  win.localStorage = {
    getItem: (k: string) => map.get(k) ?? null,
    setItem: (k: string, v: string) => { map.set(k, v) },
    removeItem: (k: string) => { map.delete(k) },
    clear: () => map.clear(),
    key: (i: number) => Array.from(map.keys())[i] ?? null,
    get length() { return map.size },
  }
})

import { useLegacyArchiveCleanup } from './useLegacyArchiveCleanup'
import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

let root: Root
let container: HTMLDivElement

/** The smallest component that mounts the hook — its host, not under test. */
function HookProbe() {
  useLegacyArchiveCleanup()
  return null
}

function mountHook() {
  act(() => {
    root.render(<HookProbe />)
  })
}

function unmountHook() {
  act(() => {
    root.unmount()
  })
}

beforeEach(() => {
  apiMocks.status.mockReset()
  apiMocks.status.mockResolvedValue({ candidates: 0 })
  loggerSpies.error.mockReset()
  runtimeEvents.reset()
  // Reset the full state (close(false) PRESERVES a dismissal — the store's
  // own contract — so it cannot serve as a test reset).
  useLegacyArchiveCleanupStore.setState({
    dismissed: false,
    phase: 'idle',
    candidates: 0,
    result: null,
    error: null,
  })
  localStorage.clear()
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

describe('useLegacyArchiveCleanup', () => {
  it('pulls the status scan on mount', async () => {
    await act(async () => {
      mountHook()
    })
    expect(apiMocks.status).toHaveBeenCalledTimes(1)
    expect(loggerSpies.error).not.toHaveBeenCalled()
  })

  it('re-pulls on the one-shot backend:ready emission (the startup race retry)', async () => {
    await act(async () => {
      mountHook()
    })
    await act(async () => {
      runtimeEvents.emit('backend:ready')
    })
    expect(apiMocks.status).toHaveBeenCalledTimes(2)
  })

  it('unsubscribes on unmount — a late backend:ready pulls nothing', async () => {
    await act(async () => {
      mountHook()
    })
    unmountHook()
    await act(async () => {
      runtimeEvents.emit('backend:ready')
    })
    expect(apiMocks.status).toHaveBeenCalledTimes(1)
  })

  it('a failing mount pull is fail-soft: one diagnostic, no unhandled rejection', async () => {
    apiMocks.status.mockRejectedValue(new Error('bridge down'))
    // The await proves the rejection is caught inside pullStatus — an
    // unhandled rejection would fail the suite (the test-output contract).
    await act(async () => {
      mountHook()
    })
    expect(loggerSpies.error).toHaveBeenCalledTimes(1)
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')
  })

  it('a candidates answer opens the consent modal through the real store', async () => {
    apiMocks.status.mockResolvedValue({ candidates: 7 })
    await act(async () => {
      mountHook()
    })
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('open')
    expect(s.candidates).toBe(7)
  })
})
