// Unit tests for the webviewGpuStore — the app-wide cache of the
// Get/SetWebviewGpuPolicy wire shape and the single source behind both the
// Settings section and the settings-search webviewGpuAvailable flag. Covers
// the read path (load: success latches loaded with the payload; failure keeps
// the state unknown and logs one diagnostic), the write path (applySetting:
// publishes the returned authoritative shape; a failed write keeps the
// previous info and logs one diagnostic) and setInfo.

import { describe, it, expect, beforeEach, vi } from 'vitest'

const api = vi.hoisted(() => ({
  getPolicy: vi.fn<() => Promise<unknown>>(),
  setPolicy: vi.fn<(setting: string) => Promise<unknown>>(),
}))

vi.mock('@/api/webview', () => ({
  getWebviewGpuPolicy: api.getPolicy,
  setWebviewGpuPolicy: api.setPolicy,
}))

// Each failed RPC logs exactly one diagnostic — the assertion target (a
// silent failure would hide a broken read or write behind a stale snapshot).
const loggerSpies = vi.hoisted(() => ({ error: vi.fn() }))
vi.mock('@/lib/logger', () => ({
  logger: { error: loggerSpies.error, warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { useWebviewGpuStore } from './webviewGpuStore'
import type { WebviewGpuPolicyInfo } from '@/api/webview'

function makeInfo(overrides: Partial<WebviewGpuPolicyInfo> = {}): WebviewGpuPolicyInfo {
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

describe('webviewGpuStore', () => {
  beforeEach(() => {
    useWebviewGpuStore.setState({ info: null, loaded: false })
    api.getPolicy.mockReset()
    api.setPolicy.mockReset()
    loggerSpies.error.mockReset()
  })

  describe('load', () => {
    it('publishes the fetched shape and latches loaded', async () => {
      const info = makeInfo()
      api.getPolicy.mockResolvedValue(info)

      await useWebviewGpuStore.getState().load()

      const s = useWebviewGpuStore.getState()
      expect(s.info).toEqual(info)
      expect(s.loaded).toBe(true)
      expect(loggerSpies.error).not.toHaveBeenCalled()
    })

    it('keeps the state unknown and logs one diagnostic on failure (fail-closed)', async () => {
      api.getPolicy.mockRejectedValue(new Error('bridge not up yet'))

      await useWebviewGpuStore.getState().load()

      const s = useWebviewGpuStore.getState()
      expect(s.info).toBeNull()
      expect(s.loaded).toBe(false)
      expect(loggerSpies.error).toHaveBeenCalledTimes(1)
      expect(loggerSpies.error).toHaveBeenCalledWith(
        expect.stringContaining('webviewGpuStore: failed to load webview GPU policy'),
        expect.any(Error),
      )
    })

    it('a failed re-read keeps the already-published snapshot', async () => {
      const info = makeInfo()
      useWebviewGpuStore.setState({ info, loaded: true })
      api.getPolicy.mockRejectedValue(new Error('rpc down'))

      await useWebviewGpuStore.getState().load()

      const s = useWebviewGpuStore.getState()
      expect(s.info).toEqual(info)
      expect(s.loaded).toBe(true)
      expect(loggerSpies.error).toHaveBeenCalledTimes(1)
    })
  })

  describe('applySetting', () => {
    it('persists the setting and publishes the returned authoritative shape', async () => {
      useWebviewGpuStore.setState({ info: makeInfo(), loaded: true })
      const after = makeInfo({
        setting: 'never',
        running: 'never',
        running_source: 'setting',
        restart_required: true,
      })
      api.setPolicy.mockResolvedValue(after)

      await useWebviewGpuStore.getState().applySetting('never')

      expect(api.setPolicy).toHaveBeenCalledWith('never')
      const s = useWebviewGpuStore.getState()
      expect(s.info).toEqual(after)
      expect(s.loaded).toBe(true)
      expect(loggerSpies.error).not.toHaveBeenCalled()
    })

    it('keeps the previous info and logs one diagnostic when the write fails', async () => {
      const before = makeInfo()
      useWebviewGpuStore.setState({ info: before, loaded: true })
      api.setPolicy.mockRejectedValue(new Error('persist failed'))

      await useWebviewGpuStore.getState().applySetting('always')

      const s = useWebviewGpuStore.getState()
      expect(s.info).toEqual(before)
      expect(s.loaded).toBe(true)
      expect(loggerSpies.error).toHaveBeenCalledTimes(1)
      expect(loggerSpies.error).toHaveBeenCalledWith(
        expect.stringContaining('webviewGpuStore: failed to set webview GPU policy'),
        expect.any(Error),
      )
    })
  })

  describe('setInfo', () => {
    it('publishes the payload and latches loaded', () => {
      const info = makeInfo({ available: false, linux_only: false })

      useWebviewGpuStore.getState().setInfo(info)

      const s = useWebviewGpuStore.getState()
      expect(s.info).toBe(info)
      expect(s.loaded).toBe(true)
    })
  })
})
