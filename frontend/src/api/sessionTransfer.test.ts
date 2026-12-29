// Unit tests for the session transfer RPC wrappers: boundary validation and
// the null-on-cancel contract. The Wails transport shim is mocked.

import { describe, it, expect, vi, beforeEach } from 'vitest'
import { logger } from '@/lib/logger'

const rpcApp = vi.hoisted(() => ({
  ExportSession: vi.fn(),
  PickSessionArchive: vi.fn(),
  InspectSessionArchive: vi.fn(),
  ImportSessionArchive: vi.fn(),
}))
vi.mock('@/api/runtime', () => ({ getApp: () => rpcApp }))

import {
  exportSession, pickSessionArchive,
  inspectSessionArchive, importSessionArchive, defaultExportOptions,
} from './sessionTransfer'

const VALID_INSPECT = {
  schema_version: 1,
  source_project_name: 'P',
  session_name: 'S',
  session_created_at: '2026-01-01T00:00:00Z',
  session_last_active_at: '2026-01-02T00:00:00Z',
  model: 'm',
  family: 'f',
  counts: { messages: 1 },
  options: { ...defaultExportOptions },
}

beforeEach(() => {
  for (const fn of Object.values(rpcApp)) fn.mockReset()
})

describe('exportSession', () => {
  it('resolves the chosen path', async () => {
    rpcApp.ExportSession.mockResolvedValue('/tmp/x.zip')
    await expect(exportSession('s1', defaultExportOptions)).resolves.toBe('/tmp/x.zip')
    expect(rpcApp.ExportSession).toHaveBeenCalledWith('s1', defaultExportOptions)
  })

  it('maps "" to null (dialog cancel), never a path', async () => {
    rpcApp.ExportSession.mockResolvedValue('')
    await expect(exportSession('s1', defaultExportOptions)).resolves.toBeNull()
  })

  it('rejects a non-string response', async () => {
    rpcApp.ExportSession.mockResolvedValue(42)
    await expect(exportSession('s1', defaultExportOptions)).rejects.toThrow('non-string path')
  })
})

describe('pickSessionArchive', () => {
  it('maps "" to null on cancel', async () => {
    rpcApp.PickSessionArchive.mockResolvedValue('')
    await expect(pickSessionArchive()).resolves.toBeNull()
  })
})

describe('inspectSessionArchive', () => {
  it('passes a valid summary through', async () => {
    rpcApp.InspectSessionArchive.mockResolvedValue(VALID_INSPECT)
    await expect(inspectSessionArchive('/tmp/x.zip')).resolves.toMatchObject({ schema_version: 1 })
  })

  it('passes a summary with warnings through', async () => {
    rpcApp.InspectSessionArchive.mockResolvedValue({ ...VALID_INSPECT, warnings: ['unknown entry ignored: junk.bin'] })
    await expect(inspectSessionArchive('/tmp/x.zip')).resolves.toMatchObject({ warnings: ['unknown entry ignored: junk.bin'] })
  })

  it('rejects an invalid summary and logs it', async () => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    try {
      rpcApp.InspectSessionArchive.mockResolvedValue({ schema_version: 'nope' })
      await expect(inspectSessionArchive('/tmp/x.zip')).rejects.toThrow('invalid data')
      expect(logSpy).toHaveBeenCalled()
    } finally {
      logSpy.mockRestore()
    }
  })

  it('rejects string-shaped warnings — the review render maps over them', async () => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    try {
      rpcApp.InspectSessionArchive.mockResolvedValue({ ...VALID_INSPECT, warnings: 'not-an-array' })
      await expect(inspectSessionArchive('/tmp/x.zip')).rejects.toThrow('invalid data')
      expect(logSpy).toHaveBeenCalled()
    } finally {
      logSpy.mockRestore()
    }
  })

  it('rejects warnings carrying non-string entries', async () => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    try {
      rpcApp.InspectSessionArchive.mockResolvedValue({ ...VALID_INSPECT, warnings: ['fine', 42] })
      await expect(inspectSessionArchive('/tmp/x.zip')).rejects.toThrow('invalid data')
      expect(logSpy).toHaveBeenCalled()
    } finally {
      logSpy.mockRestore()
    }
  })

  it('rejects an options block missing a v1.1 subtree flag', async () => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    try {
      const legacyOptions = { ...defaultExportOptions }
      delete (legacyOptions as Record<string, unknown>).include_temp
      rpcApp.InspectSessionArchive.mockResolvedValue({ ...VALID_INSPECT, options: legacyOptions })
      await expect(inspectSessionArchive('/tmp/x.zip')).rejects.toThrow('invalid data')
      expect(logSpy).toHaveBeenCalled()
    } finally {
      logSpy.mockRestore()
    }
  })
})

describe('importSessionArchive', () => {
  it('passes a valid result through with warnings', async () => {
    rpcApp.ImportSessionArchive.mockResolvedValue({ session_id: 's-new', warnings: ['w1'] })
    await expect(importSessionArchive('/tmp/x.zip', 'p1', defaultExportOptions)).resolves.toEqual({ session_id: 's-new', warnings: ['w1'] })
    expect(rpcApp.ImportSessionArchive).toHaveBeenCalledWith('/tmp/x.zip', 'p1', defaultExportOptions)
  })

  it('passes a result with a well-formed rename report through', async () => {
    const result = {
      session_id: 's-new',
      renamed_files: [
        { original: 'workspace/NUL.txt', restored: 'workspace/_NUL.txt', reason: 'Windows reserved device name' },
      ],
    }
    rpcApp.ImportSessionArchive.mockResolvedValue(result)
    await expect(importSessionArchive('/tmp/x.zip', 'p1', defaultExportOptions)).resolves.toEqual(result)
  })

  it('rejects a rename report row missing a field — the done phase renders pairs from it', async () => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    try {
      rpcApp.ImportSessionArchive.mockResolvedValue({
        session_id: 's-new',
        renamed_files: [{ original: 'workspace/NUL.txt', restored: 'workspace/_NUL.txt' }],
      })
      await expect(importSessionArchive('/tmp/x.zip', 'p1', defaultExportOptions)).rejects.toThrow('invalid data')
      expect(logSpy).toHaveBeenCalled()
    } finally {
      logSpy.mockRestore()
    }
  })

  it('rejects a non-array rename report', async () => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    try {
      rpcApp.ImportSessionArchive.mockResolvedValue({ session_id: 's-new', renamed_files: 'not-an-array' })
      await expect(importSessionArchive('/tmp/x.zip', 'p1', defaultExportOptions)).rejects.toThrow('invalid data')
      expect(logSpy).toHaveBeenCalled()
    } finally {
      logSpy.mockRestore()
    }
  })

  it('rejects a result without a session id', async () => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    try {
      rpcApp.ImportSessionArchive.mockResolvedValue({ session_id: '' })
      await expect(importSessionArchive('/tmp/x.zip', 'p1', defaultExportOptions)).rejects.toThrow('invalid data')
      expect(logSpy).toHaveBeenCalled()
    } finally {
      logSpy.mockRestore()
    }
  })

  it('refuses a selection missing an optional-part flag before any RPC', async () => {
    const incomplete = { ...defaultExportOptions }
    delete (incomplete as Record<string, unknown>).include_bookmarks
    await expect(importSessionArchive('/tmp/x.zip', 'p1', incomplete)).rejects.toThrow('every optional-part flag')
    expect(rpcApp.ImportSessionArchive).not.toHaveBeenCalled()
  })
})
