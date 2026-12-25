// Unit tests for the legacy archive cleanup store (ADR-170): the consent
// modal's state machine — the status pull opens only for a fresh,
// dismissal-free state, the run RPC drives open → running → done | error
// with an in-place retry, and the "don't show again" checkbox persists
// exactly {dismissed} under the persisted-store convention key.

// @vitest-environment jsdom
import { describe, it, expect, beforeEach, vi } from 'vitest'

// jsdom in this environment does not expose `window.localStorage`, which
// zustand's `persist` middleware captures at store-creation time (via
// createJSONStorage(() => window.localStorage)). Install an in-memory
// polyfill before the store module is imported so the store works.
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

const api = vi.hoisted(() => ({
  status: vi.fn<() => Promise<{ candidates: number }>>(),
  run: vi.fn<() => Promise<{ migrated: number; blocked: number; failed: number }>>(),
}))

vi.mock('@/api/legacyArchive', () => ({
  getLegacyArchiveStatus: api.status,
  runLegacyArchiveCleanup: api.run,
}))

// The pull's fail-soft path logs exactly one diagnostic per failed call —
// the assertion target (a silent failure would hide a broken startup pull).
const loggerSpies = vi.hoisted(() => ({ error: vi.fn() }))
vi.mock('@/lib/logger', () => ({
  logger: { error: loggerSpies.error, warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

function resetStore() {
  useLegacyArchiveCleanupStore.setState({
    dismissed: false,
    phase: 'idle',
    candidates: 0,
    result: null,
    error: null,
  })
}

describe('legacyArchiveCleanupStore', () => {
  beforeEach(() => {
    resetStore()
    localStorage.clear()
    api.status.mockReset()
    api.run.mockReset()
    loggerSpies.error.mockReset()
  })

  it('pullStatus opens the consent modal when the scan reports candidates', async () => {
    api.status.mockResolvedValue({ candidates: 3 })
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('open')
    expect(s.candidates).toBe(3)
  })

  it('pullStatus stays idle on zero candidates (nothing to consent to)', async () => {
    api.status.mockResolvedValue({ candidates: 0 })
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')
  })

  it('pullStatus never re-opens a dismissed modal', async () => {
    api.status.mockResolvedValue({ candidates: 2 })
    useLegacyArchiveCleanupStore.setState({ dismissed: true })
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')
  })

  it('pullStatus does not re-open over a run in flight or a result being read', async () => {
    api.status.mockResolvedValue({ candidates: 5 })
    useLegacyArchiveCleanupStore.setState({ phase: 'running' })
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('running')

    useLegacyArchiveCleanupStore.setState({
      phase: 'done',
      result: { migrated: 1, blocked: 0, failed: 0 },
    })
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('done')
  })

  it('a failed pull logs one diagnostic and keeps the modal closed (fail-soft)', async () => {
    api.status.mockRejectedValue(new Error('wails bridge down'))
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('idle')
    expect(loggerSpies.error).toHaveBeenCalledTimes(1)
    // Assert on the spy, not on an indexed call tuple: noUncheckedIndexedAccess
    // makes calls[0][0] possibly-undefined (TS2532), and the spy assertion also
    // pins that the error object travels with the message.
    expect(loggerSpies.error).toHaveBeenCalledWith(
      expect.stringContaining('legacy archive cleanup status'),
      expect.any(Error),
    )
  })

  it('confirmCleanup runs the sweep and reports the result', async () => {
    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates: 2 })
    api.run.mockResolvedValue({ migrated: 2, blocked: 1, failed: 0 })
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('done')
    expect(s.result).toEqual({ migrated: 2, blocked: 1, failed: 0 })
    expect(s.error).toBeNull()
  })

  it('a refused run surfaces the error in place and stays retryable', async () => {
    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates: 1 })
    api.run.mockRejectedValueOnce(new Error('legacy archive cleanup is already running'))
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    let s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('error')
    expect(s.error).toContain('already running')

    // The retry from the error phase re-issues the RPC.
    api.run.mockResolvedValue({ migrated: 1, blocked: 0, failed: 0 })
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('done')
    expect(api.run).toHaveBeenCalledTimes(2)
  })

  it('confirmCleanup is a no-op outside the open/error phases', async () => {
    useLegacyArchiveCleanupStore.setState({ phase: 'idle' })
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    expect(api.run).not.toHaveBeenCalled()
  })

  it('a plain close resets the transient state without setting the dismissal', () => {
    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates: 4 })
    useLegacyArchiveCleanupStore.getState().close(false)
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('idle')
    expect(s.candidates).toBe(0)
    expect(s.dismissed).toBe(false)
    // zustand's persist writes the partialized payload on every set; the
    // close must leave the dismissal at its default, not flip it.
    const raw = localStorage.getItem('c0wrk-legacy-archive-cleanup-dismissed')
    expect(raw).not.toBeNull()
    const parsed = JSON.parse(raw as string) as { state: Record<string, unknown> }
    expect(parsed.state).toEqual({ dismissed: false })
  })

  it('close(true) persists the dismissal; the next pull never re-opens', async () => {
    api.status.mockResolvedValue({ candidates: 4 })
    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates: 4 })
    useLegacyArchiveCleanupStore.getState().close(true)
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(true)

    const raw = localStorage.getItem('c0wrk-legacy-archive-cleanup-dismissed')
    expect(raw).not.toBeNull()
    // zustand's persist middleware wraps the payload as {state, version};
    // partialize must keep `state` limited to the dismissed field.
    const parsed = JSON.parse(raw as string) as { state: Record<string, unknown>; version: number }
    expect(parsed.state).toEqual({ dismissed: true })
    expect(parsed.version).toBe(1)

    // The dismissal holds against a fresh candidates answer.
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')
  })
})
