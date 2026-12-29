// Unit tests for api/legacyArchive.ts — the legacy archive cleanup RPC
// bridge (ADR-170, amending ADR-169 D7): the result boundary guard (the
// `failures` field is REQUIRED — a stale payload without it is dropped,
// never read as "no failures"), and the per-row reveal wrapper.

import { describe, it, expect, vi, beforeEach, type Mock } from 'vitest'

const mockApp: Record<string, Mock> = {}

vi.mock('@/api/runtime', () => ({
  getApp: () => mockApp,
}))

import {
  isLegacyArchiveCleanupResult,
  getLegacyArchiveStatus,
  runLegacyArchiveCleanup,
  revealLegacyArchiveSessionDir,
} from '@/api/legacyArchive'

const FAILURE = {
  session_id: 'sess-a',
  name: 'Poison',
  path: '/data/projects/p/sess-a',
  error: 'read session dir: not a directory',
}

function validResult(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return { migrated: 1, blocked: 0, failed: 1, failures: [FAILURE], ...overrides }
}

beforeEach(() => {
  for (const method of Object.values(mockApp)) method.mockReset()
})

describe('isLegacyArchiveCleanupResult', () => {
  it('accepts the new payload with failure rows', () => {
    expect(isLegacyArchiveCleanupResult(validResult())).toBe(true)
  })

  it('accepts the new payload with an empty failures array', () => {
    expect(isLegacyArchiveCleanupResult(validResult({ migrated: 2, failed: 0, failures: [] }))).toBe(true)
  })

  it('REJECTS the old payload without failures (never read as "no failures")', () => {
    expect(isLegacyArchiveCleanupResult({ migrated: 2, blocked: 0, failed: 0 })).toBe(false)
  })

  it('rejects a null / non-array failures field', () => {
    expect(isLegacyArchiveCleanupResult(validResult({ failures: null }))).toBe(false)
    expect(isLegacyArchiveCleanupResult(validResult({ failures: 'none' }))).toBe(false)
    expect(isLegacyArchiveCleanupResult(validResult({ failures: 0 }))).toBe(false)
  })

  it('rejects a malformed failure row', () => {
    expect(isLegacyArchiveCleanupResult(validResult({ failures: [{ ...FAILURE, error: 42 }] }))).toBe(false)
    expect(isLegacyArchiveCleanupResult(validResult({ failures: [{ session_id: 'sess-a', name: 'P', path: '/p' }] }))).toBe(false)
    expect(isLegacyArchiveCleanupResult(validResult({ failures: [null] }))).toBe(false)
    expect(isLegacyArchiveCleanupResult(validResult({ failures: [FAILURE, 'garbage'] }))).toBe(false)
  })

  it('rejects non-objects and missing counts', () => {
    expect(isLegacyArchiveCleanupResult(null)).toBe(false)
    expect(isLegacyArchiveCleanupResult(undefined)).toBe(false)
    expect(isLegacyArchiveCleanupResult('ok')).toBe(false)
    expect(isLegacyArchiveCleanupResult({ blocked: 0, failed: 0, failures: [] })).toBe(false)
    expect(isLegacyArchiveCleanupResult(validResult({ migrated: '1' }))).toBe(false)
  })
})

describe('runLegacyArchiveCleanup', () => {
  it('returns the validated payload untouched', async () => {
    const payload = validResult()
    mockApp.RunLegacyArchiveMigration = vi.fn().mockResolvedValue(payload)
    await expect(runLegacyArchiveCleanup()).resolves.toEqual(payload)
    expect(mockApp.RunLegacyArchiveMigration).toHaveBeenCalledTimes(1)
  })

  it('throws the malformed-payload error on a stale answer without failures', async () => {
    mockApp.RunLegacyArchiveMigration = vi.fn().mockResolvedValue({ migrated: 2, blocked: 0, failed: 0 })
    await expect(runLegacyArchiveCleanup()).rejects.toThrow('malformed RunLegacyArchiveMigration payload')
  })
})

describe('getLegacyArchiveStatus', () => {
  it('accepts a well-formed status and rejects a malformed one', async () => {
    mockApp.GetLegacyArchiveMigrationStatus = vi.fn().mockResolvedValue({ candidates: 3 })
    await expect(getLegacyArchiveStatus()).resolves.toEqual({ candidates: 3 })

    mockApp.GetLegacyArchiveMigrationStatus = vi.fn().mockResolvedValue({ candidates: 'three' })
    await expect(getLegacyArchiveStatus()).rejects.toThrow('malformed GetLegacyArchiveMigrationStatus payload')
  })
})

describe('revealLegacyArchiveSessionDir', () => {
  it('calls the backend reveal with the session id', async () => {
    mockApp.RevealLegacyArchiveSessionDir = vi.fn().mockResolvedValue(undefined)
    await expect(revealLegacyArchiveSessionDir('sess-a')).resolves.toBeUndefined()
    expect(mockApp.RevealLegacyArchiveSessionDir).toHaveBeenCalledWith('sess-a')
  })

  it('propagates the refusal untouched (the dialog owns the inline surface)', async () => {
    mockApp.RevealLegacyArchiveSessionDir = vi.fn().mockRejectedValue(new Error('session "sess-a" is not archived'))
    await expect(revealLegacyArchiveSessionDir('sess-a')).rejects.toThrow('is not archived')
  })
})
