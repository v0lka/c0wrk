// Unit tests for the legacy archive cleanup store (ADR-170): the consent
// modal's state machine — the status pull opens only for a fresh,
// dismissal-free state with no failed run pending, the run RPC drives
// open → running → done | error with an in-place retry, a failed run raises
// the persisted `attention` (the status-bar badge owns the re-entry from then
// on; a clean run or a dismissal lowers it), and the persisted slice is
// exactly {dismissed, attention, result} under the persisted-store
// convention key — validated again on rehydration.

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
  run: vi.fn<() => Promise<{
    migrated: number
    blocked: number
    failed: number
    failures: Array<{ session_id: string; name: string; path: string; error: string }>
  }>>(),
}))

// The store's rehydration boundary reuses the API's result guard, so the
// mock forwards the REAL guard (importOriginal): the rehydration tests
// below exercise the actual validation, not a copy that could drift.
vi.mock('@/api/legacyArchive', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/legacyArchive')>()
  return {
    getLegacyArchiveStatus: api.status,
    runLegacyArchiveCleanup: api.run,
    isLegacyArchiveCleanupResult: actual.isLegacyArchiveCleanupResult,
  }
})

// The pull's fail-soft path logs exactly one diagnostic per failed call —
// the assertion target (a silent failure would hide a broken startup pull).
const loggerSpies = vi.hoisted(() => ({ error: vi.fn() }))
vi.mock('@/lib/logger', () => ({
  logger: { error: loggerSpies.error, warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

const STORAGE_KEY = 'c0wrk-legacy-archive-cleanup-dismissed'

const FAILED_RUN = {
  migrated: 1,
  blocked: 0,
  failed: 2,
  failures: [
    { session_id: 'sess-a', name: 'Poison', path: '/data/p/sess-a', error: 'not a directory' },
    { session_id: 'sess-b', name: 'Locked', path: '/data/p/sess-b', error: 'permission denied' },
  ],
}
const CLEAN_RUN = { migrated: 2, blocked: 0, failed: 0, failures: [] }

function resetStore() {
  useLegacyArchiveCleanupStore.setState({
    dismissed: false,
    attention: false,
    phase: 'idle',
    candidates: 0,
    result: null,
    error: null,
  })
}

function persistedPayload(): { state: Record<string, unknown>; version: number } | null {
  const raw = localStorage.getItem(STORAGE_KEY)
  return raw === null ? null : (JSON.parse(raw) as { state: Record<string, unknown>; version: number })
}

/** Put the store in the state a failed run leaves behind: the report in the
 *  result view, the attention raised. */
function failedRunState() {
  useLegacyArchiveCleanupStore.setState({
    phase: 'done',
    attention: true,
    result: FAILED_RUN,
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

  it('pullStatus never re-opens over a failed run\'s attention — the badge owns the re-entry', async () => {
    api.status.mockResolvedValue({ candidates: 2 })
    failedRunState()
    useLegacyArchiveCleanupStore.getState().close(false)
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')
    expect(api.status).toHaveBeenCalledTimes(1)
  })

  it('pullStatus does not re-open over a run in flight or a result being read', async () => {
    api.status.mockResolvedValue({ candidates: 5 })
    useLegacyArchiveCleanupStore.setState({ phase: 'running' })
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('running')

    useLegacyArchiveCleanupStore.setState({
      phase: 'done',
      result: { migrated: 1, blocked: 0, failed: 0, failures: [] },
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
    api.run.mockResolvedValue(CLEAN_RUN)
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('done')
    expect(s.result).toEqual(CLEAN_RUN)
    expect(s.error).toBeNull()
    expect(s.attention).toBe(false)
  })

  it('a run with failures raises the attention and keeps the report as the badge\'s content', async () => {
    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates: 2 })
    api.run.mockResolvedValue(FAILED_RUN)
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('done')
    expect(s.attention).toBe(true)
    expect(s.result).toEqual(FAILED_RUN)
    // The persisted slice carries the flag AND its report: after a restart
    // the badge opens a dialog with content.
    expect(persistedPayload()?.state).toEqual({ dismissed: false, attention: true, result: FAILED_RUN })
  })

  it('a clean run settles the attention (the badge leaves with it)', async () => {
    failedRunState()
    api.run.mockResolvedValue(CLEAN_RUN)
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.attention).toBe(false)
    expect(s.result).toEqual(CLEAN_RUN)
    expect(persistedPayload()?.state).toEqual({ dismissed: false, attention: false, result: null })
  })

  it('a refused run surfaces the error in place and stays retryable', async () => {
    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates: 1 })
    api.run.mockRejectedValueOnce(new Error('legacy archive cleanup is already running'))
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    let s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('error')
    expect(s.error).toContain('already running')

    // The retry from the error phase re-issues the RPC.
    api.run.mockResolvedValue({ migrated: 1, blocked: 0, failed: 0, failures: [] })
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('done')
    expect(api.run).toHaveBeenCalledTimes(2)
  })

  it('a refused retry from the result view keeps the attention and the report it retried from', async () => {
    failedRunState()
    api.run.mockRejectedValueOnce(new Error('legacy archive cleanup is already running'))
    await useLegacyArchiveCleanupStore.getState().confirmCleanup()
    const s = useLegacyArchiveCleanupStore.getState()
    expect(api.run).toHaveBeenCalledTimes(1)
    expect(s.phase).toBe('error')
    expect(s.attention).toBe(true)
    expect(s.result).toEqual(FAILED_RUN)
  })

  it('confirmCleanup is a no-op outside the open/error/done phases', async () => {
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
    expect(persistedPayload()?.state).toEqual({ dismissed: false, attention: false, result: null })
  })

  it('a plain close of a failed run keeps the attention and its report (the badge stays)', () => {
    failedRunState()
    useLegacyArchiveCleanupStore.getState().close(false)
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('idle')
    expect(s.attention).toBe(true)
    expect(s.result).toEqual(FAILED_RUN)
    expect(s.dismissed).toBe(false)
    expect(persistedPayload()?.state).toEqual({ dismissed: false, attention: true, result: FAILED_RUN })
  })

  it('close(true) persists the dismissal, lowers the attention and drops the report', async () => {
    api.status.mockResolvedValue({ candidates: 4 })
    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates: 4 })
    useLegacyArchiveCleanupStore.getState().close(true)
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(true)

    // zustand's persist middleware wraps the payload as {state, version};
    // partialize must keep `state` limited to the persisted slice.
    const parsed = persistedPayload()
    expect(parsed?.state).toEqual({ dismissed: true, attention: false, result: null })
    expect(parsed?.version).toBe(2)

    // The dismissal holds against a fresh candidates answer.
    await useLegacyArchiveCleanupStore.getState().pullStatus()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')
  })

  it('close(true) from a failed run\'s result view lowers the attention and drops the report', () => {
    failedRunState()
    useLegacyArchiveCleanupStore.getState().close(true)
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.dismissed).toBe(true)
    expect(s.attention).toBe(false)
    expect(s.result).toBeNull()
    expect(persistedPayload()?.state).toEqual({ dismissed: true, attention: false, result: null })
  })

  it('openResult re-opens the last failed run\'s report in the result view', () => {
    failedRunState()
    useLegacyArchiveCleanupStore.getState().close(false)
    useLegacyArchiveCleanupStore.getState().openResult()
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('done')
    expect(s.result).toEqual(FAILED_RUN)
    expect(s.attention).toBe(true)
  })

  it('openResult is a no-op without an attention, without a report, or while the modal is up', () => {
    useLegacyArchiveCleanupStore.setState({ phase: 'idle', attention: false, result: null })
    useLegacyArchiveCleanupStore.getState().openResult()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')

    // Attention without content (an unreachable state by the store's own
    // invariant) must never open an empty report.
    useLegacyArchiveCleanupStore.setState({ attention: true, result: null })
    useLegacyArchiveCleanupStore.getState().openResult()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')

    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates: 2, result: FAILED_RUN })
    useLegacyArchiveCleanupStore.getState().openResult()
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('open')
  })
})

describe('legacyArchiveCleanupStore — rehydration', () => {
  beforeEach(() => {
    localStorage.clear()
    api.status.mockReset()
    api.run.mockReset()
  })

  /** A fresh module instance hydrates from whatever localStorage holds —
   *  the restart path. The sync storage resolves hydration inside the
   *  import (zustand's thenable chain), so the state is settled on return. */
  async function importFreshStore() {
    vi.resetModules()
    const mod = await import('@/stores/legacyArchiveCleanupStore')
    return mod.useLegacyArchiveCleanupStore
  }

  it('a failed run survives a restart: the attention and its report hydrate (the badge has content)', async () => {
    localStorage.setItem(STORAGE_KEY, JSON.stringify({ state: { dismissed: false, attention: true, result: FAILED_RUN }, version: 2 }))
    const store = await importFreshStore()
    const s = store.getState()
    expect(s.attention).toBe(true)
    expect(s.result).toEqual(FAILED_RUN)
    expect(s.dismissed).toBe(false)
    // The startup pull stays out of the badge's way after the restart too.
    api.status.mockResolvedValue({ candidates: 2 })
    await store.getState().pullStatus()
    expect(store.getState().phase).toBe('idle')
    store.getState().openResult()
    expect(store.getState().phase).toBe('done')
  })

  it('a v1 payload (the dismissal only) hydrates with the new fields at their defaults and is rewritten at the current version', async () => {
    localStorage.setItem(STORAGE_KEY, JSON.stringify({ state: { dismissed: true }, version: 1 }))
    const store = await importFreshStore()
    expect(store.getState().dismissed).toBe(true)
    expect(store.getState().attention).toBe(false)
    expect(store.getState().result).toBeNull()
    const parsed = persistedPayload()
    expect(parsed?.version).toBe(2)
    expect(parsed?.state).toEqual({ dismissed: true, attention: false, result: null })
  })

  it('a malformed persisted report drops the attention instead of feeding the result view', async () => {
    localStorage.setItem(STORAGE_KEY, JSON.stringify({
      state: { dismissed: false, attention: true, result: { migrated: 1, blocked: 0, failed: 1 } },
      version: 2,
    }))
    const store = await importFreshStore()
    expect(store.getState().attention).toBe(false)
    expect(store.getState().result).toBeNull()
  })

  it('a dismissal wins over a stale attention flag', async () => {
    localStorage.setItem(STORAGE_KEY, JSON.stringify({
      state: { dismissed: true, attention: true, result: FAILED_RUN },
      version: 2,
    }))
    const store = await importFreshStore()
    expect(store.getState().dismissed).toBe(true)
    expect(store.getState().attention).toBe(false)
  })
})
