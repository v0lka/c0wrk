// @vitest-environment jsdom
//
// The flush-status contract the auth seams depend on: beforeSignIn /
// beforeLiveFetch must be able to distinguish "nothing was pending" from
// "the default-validity gate CANCELLED the pending edit" — the second case
// means the persisted config does NOT match the draft, so proceeding
// silently would sign in against a stale instance or fetch against a stale
// region (round-27 review finding).

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { ProviderConfig } from '@/lib/llm-providers'

const mocks = vi.hoisted(() => ({
  updateLLMConfig: vi.fn(),
  getConfig: vi.fn(),
  invalidateConfigCache: vi.fn(),
}))

vi.mock('@/api/config', () => ({
  getConfig: mocks.getConfig,
  updateLLMConfig: mocks.updateLLMConfig,
  MASKED_API_KEY: '***configured***',
}))
vi.mock('@/hooks/useConfigData', () => ({ invalidateConfigCache: mocks.invalidateConfigCache }))
vi.mock('@/lib/logger', () => ({
  logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
}))

import { useLLMConfigSave } from './useLLMConfigSave'

let container: HTMLDivElement
let root: Root
let result!: ReturnType<typeof useLLMConfigSave>

function Harness() {
  result = useLLMConfigSave()
  return null
}

beforeEach(() => {
  vi.clearAllMocks()
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  document.body.innerHTML = ''
})

describe('useLLMConfigSave flush status', () => {
  it("the default gate's cancel makes the next flush report 'held', exactly once", async () => {
    act(() => {
      root.render(<Harness />)
    })

    act(() => {
      result.cancelDebouncedSave(true)
    })
    await act(async () => {
      await expect(result.flushPendingSave()).resolves.toBe('held')
    })
    // The flag is consumed: a gate-less follow-up flush is 'nothing'.
    await act(async () => {
      await expect(result.flushPendingSave()).resolves.toBe('nothing')
    })
  })

  it("a plain cancel reports 'nothing' (not 'held')", async () => {
    act(() => {
      root.render(<Harness />)
    })

    act(() => {
      result.cancelDebouncedSave()
    })
    await act(async () => {
      await expect(result.flushPendingSave()).resolves.toBe('nothing')
    })
  })

  it('an empty hook with no cancel reports "nothing"', async () => {
    act(() => {
      root.render(<Harness />)
    })

    await act(async () => {
      await expect(result.flushPendingSave()).resolves.toBe('nothing')
    })
  })

  it("beginDiscard resets the held flag: a discarded hook's flush is 'nothing', not 'held'", async () => {
    act(() => {
      root.render(<Harness />)
    })

    act(() => {
      result.cancelDebouncedSave(true)
      result.beginDiscard()
    })
    await act(async () => {
      await expect(result.flushPendingSave()).resolves.toBe('nothing')
    })
  })

  it('beginDiscard aborts a save waiting behind an in-flight one (generation guard)', async () => {
    // The first save is already dispatched to the backend and held open by
    // a gate; the second queues behind it. beginDiscard must stop the
    // WAITING one when it resumes — the pre-fix body only checked
    // discardedRef on entry, so it persisted the discarded change after its
    // await. (The dispatched first save cannot be recalled client-side —
    // the guard covers the window the hook actually controls.)
    let releaseFirst!: () => void
    const firstGate = new Promise<void>((resolve) => {
      releaseFirst = resolve
    })
    mocks.updateLLMConfig.mockImplementationOnce(() => firstGate.then(() => ({})))
    mocks.updateLLMConfig.mockResolvedValueOnce({})
    act(() => {
      root.render(<Harness />)
    })
    const entry: ProviderConfig = { api_key: '', base_url: 'http://localhost:9/v1', models: ['m'], section: 'openai_compatible', tls_fingerprint: '' }

    let first!: Promise<void>
    let second!: Promise<void>
    act(() => {
      first = result.saveFullConfig('p/m', { p: { ...entry } }, {})
      second = result.saveFullConfig('p/m2', { p: { ...entry } }, {})
    })
    act(() => {
      result.beginDiscard()
    })
    releaseFirst()
    await act(async () => {
      await first
      await expect(second).resolves.toBeUndefined()
    })
    // Only the already-dispatched first save reached the backend; the
    // waiting one was aborted, not persisted behind the discard.
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
  })

  it('queueing a save clears a stale held flag: the flush runs the save, not a refusal', async () => {
    // Gate cancel first (held), then the user picks a valid default and the
    // debounced save is queued on the gate's valid branch: the persisted
    // config is about to match the draft, so a flush AFTER the debounced
    // save fired must report 'nothing' — the pre-round-29 leak made it
    // refuse with a stale 'held' (the flag survives a completed save). Fake
    // timers let the 300 ms debounce actually fire before the flush, so the
    // assertion exercises the !pending branch where the leak lived (an
    // immediate flush would take the pending branch, which clears the flag
    // itself and would false-pass).
    vi.useFakeTimers()
    try {
      mocks.updateLLMConfig.mockResolvedValue({})
      act(() => {
        root.render(<Harness />)
      })

      act(() => {
        result.cancelDebouncedSave(true)
        result.debouncedSave('p/m', { p: { api_key: '', base_url: 'http://localhost:9/v1', models: ['m'], section: 'openai_compatible', tls_fingerprint: '' } }, {})
      })
      await act(async () => {
        await vi.advanceTimersByTimeAsync(300)
      })
      // The debounce timer ran the save itself.
      expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)

      await act(async () => {
        await expect(result.flushPendingSave()).resolves.toBe('nothing')
      })
      // The flush added no second save.
      expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    } finally {
      vi.useRealTimers()
    }
  })
})
