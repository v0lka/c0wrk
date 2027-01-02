// @vitest-environment jsdom
import { StrictMode } from 'react'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const mocks = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateLLMConfig: vi.fn(),
  invalidateConfigCache: vi.fn(),
  loggerError: vi.fn(),
}))

vi.mock('@/api/config', () => ({
  getConfig: mocks.getConfig,
  updateLLMConfig: mocks.updateLLMConfig,
  MASKED_API_KEY: '***configured***',
}))
vi.mock('@/hooks/useConfigData', () => ({ invalidateConfigCache: mocks.invalidateConfigCache }))
vi.mock('@/lib/logger', () => ({
  logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: mocks.loggerError },
}))

import { useLLMConfig, type ProviderConfig } from './useLLMConfig'
import { useLLMConfigSave } from './useLLMConfigSave'
import { useProxyDraftStore } from '@/stores/proxyDraftStore'

let container: HTMLDivElement
let root: Root
let result!: ReturnType<typeof useLLMConfig>
let hookArgs: Parameters<typeof useLLMConfig> = []

function HookHarness() {
  result = useLLMConfig(...hookArgs)
  return null
}

async function flush(expectedCalls = 1): Promise<void> {
  await act(async () => {
    await vi.waitFor(() => {
      expect(mocks.getConfig.mock.calls.length).toBeGreaterThanOrEqual(expectedCalls)
    })
    const call = mocks.getConfig.mock.results[expectedCalls - 1]
    if (!call || call.type !== 'return') throw new Error('GetConfig did not return a promise')
    await call.value.catch(() => undefined)
  })
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.clearAllMocks()
  mocks.updateLLMConfig.mockResolvedValue(undefined)
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  vi.useRealTimers()
})

describe('useLLMConfig default replacement', () => {
  it('holds provider edits locally until a replacement default produces one complete valid save', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/old-model',
        anthropic: { anthropic: { api_key: '', models: ['old-model'] } },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(result.defaultModel).toBe('anthropic/old-model')
    act(() => result.toggleModel('anthropic', 'old-model'))
    expect(result.defaultModel).toBe('')
    expect(result.providerConfigs.anthropic?.models).toEqual([])

    // Enabling a model while default is empty auto-claims it as the default
    // and persists in one shot (first-run / recovery after clearing default).
    act(() => result.toggleModel('anthropic', 'new-model'))
    expect(result.providerConfigs.anthropic?.models).toEqual(['new-model'])
    expect(result.defaultModel).toBe('anthropic/new-model')
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(mocks.updateLLMConfig).toHaveBeenCalledWith({
      default_model: 'anthropic/new-model',
      anthropic: { anthropic: { api_key: '', models: ['new-model'], proxy_url: null } },
      chatgpt: {},
      kimi: {},
      openai_compatible: {},
      anthropic_compatible: {},
      service_models: {},
    })
  })

  it('auto-sets default_model when enabling the first model with no default', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: '',
        anthropic: { anthropic: { api_key: '', models: [] } },
        openai_compatible: {},
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()
    expect(result.defaultModel).toBe('')

    act(() => result.addProvider('custom', {
      api_key: 'sk-test',
      base_url: 'https://api.example.com/v1',
      models: [],
      section: 'openai_compatible',
      tls_fingerprint: '',
    }))
    act(() => result.toggleModel('custom', 'org/model-a'))

    expect(result.defaultModel).toBe('custom/org/model-a')
    expect(result.providerConfigs.custom?.models).toEqual(['org/model-a'])
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledWith({
      default_model: 'custom/org/model-a',
      // The typed instance carries no tls_fingerprint — only compatible
      // providers store a pin (ADR-054).
      anthropic: { anthropic: { api_key: '', models: [], proxy_url: null } },
      chatgpt: {},
      kimi: {},
      openai_compatible: {
        custom: {
          api_key: 'sk-test',
          base_url: 'https://api.example.com/v1',
          models: ['org/model-a'],
          tls_fingerprint: '',
          proxy_url: null,
        },
      },
      anthropic_compatible: {},
      service_models: {},
    })
  })
})

describe('useLLMConfig multi-instance typed sections', () => {
  it('loads two chatgpt instances side by side under their own names', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: '',
        chatgpt: {
          chatgpt: { api_key: '', models: [], auth_mode: 'api_key' },
          work: { api_key: '', models: ['gpt-5'], auth_mode: 'oauth' },
        },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(Object.keys(result.providerConfigs).sort()).toEqual(['chatgpt', 'work'])
    expect(result.providerConfigs.chatgpt?.section).toBe('chatgpt')
    expect(result.providerConfigs.work?.section).toBe('chatgpt')
    expect(result.providerConfigs.work?.auth_mode).toBe('oauth')
    expect(result.providerConfigs.chatgpt?.auth_mode).toBe('api_key')
    expect(result.providerConfigs.work?.auth_region).toBeUndefined()
    expect(result.providerGroups.chatgpt).toEqual(['chatgpt', 'work'])
    expect(result.providerGroups.openai_compatible).toEqual([])
  })

  it('routes a second kimi instance to the kimi map and carries its region', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'kimi/k3',
        kimi: {
          kimi: { api_key: '', models: ['k3'], auth_mode: 'oauth', auth_region: 'global' },
          cn: { api_key: '', models: [], auth_mode: 'oauth', auth_region: 'mainland_cn' },
        },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(result.providerConfigs.cn?.section).toBe('kimi')
    expect(result.providerConfigs.cn?.auth_region).toBe('mainland_cn')
    expect(result.providerConfigs.kimi?.auth_region).toBe('global')

    act(() => result.addProvider('second', {
      api_key: 'k',
      base_url: '',
      models: [],
      section: 'kimi',
      tls_fingerprint: '',
      auth_mode: 'api_key',
    }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, Record<string, Record<string, unknown>>>
    expect(Object.keys(req.kimi ?? {}).sort()).toEqual(['cn', 'kimi', 'second'])
    expect(req.kimi?.second).not.toHaveProperty('base_url')
    expect(req.kimi?.second).not.toHaveProperty('tls_fingerprint')
    // An explicit api_key mode persists verbatim; the region key stays absent.
    expect(req.kimi?.second).toHaveProperty('auth_mode', 'api_key')
    expect(req.kimi?.second).not.toHaveProperty('auth_region')
  })

  it('deletes exactly one typed instance and keeps its siblings in the replacement map', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'chatgpt/gpt-5',
        chatgpt: {
          chatgpt: { api_key: '', models: ['gpt-5'], auth_mode: 'api_key' },
          work: { api_key: '', models: [], auth_mode: 'api_key' },
        },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    act(() => result.deleteProvider('work'))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, Record<string, unknown>>
    expect(Object.keys(req.chatgpt ?? {})).toEqual(['chatgpt'])
    // The surviving instance round-trips verbatim.
    expect(req.chatgpt?.chatgpt).toEqual({ api_key: '', models: ['gpt-5'], auth_mode: 'api_key', proxy_url: null })
  })

  it('hides a compatible entry shadowed by the typed instance of the same name (typed beats compatible)', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: '',
        chatgpt: {
          chatgpt: { api_key: '', models: ['gpt-5'] },
        },
        openai_compatible: {
          // Hand-edited YAML conflict: stays in the file, hidden from the
          // draft like the backend hides it from provider enumeration; the
          // live warning surfaces through config_errors in the header.
          chatgpt: { api_key: '', base_url: 'http://localhost:1234', models: ['local-gpt'] },
        },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(result.providerConfigs.chatgpt?.section).toBe('chatgpt')
    expect(result.providerGroups.openai_compatible).toEqual([])
    expect(Object.keys(result.providerConfigs)).toEqual(['chatgpt'])
    // The next full-form save drops the shadowed record from the compatible
    // map: the typed instance owns the name.
    act(() => result.toggleModel('chatgpt', 'gpt-5.5'))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })
    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, Record<string, unknown>>
    expect(req.openai_compatible).toEqual({})
  })

  it('enumerates typed instances before compatible maps when resolving a bare default', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'shared-model',
        // The bare name is enabled by both a typed chatgpt instance and a
        // compatible provider; the backend resolves it to the first
        // allProviderEntries hit (typed families first).
        chatgpt: { chatgpt: { api_key: '', models: ['shared-model'] } },
        openai_compatible: {
          local: { api_key: '', base_url: 'http://localhost:1234', models: ['shared-model'] },
        },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(result.defaultModel).toBe('chatgpt/shared-model')
  })
})

describe('useLLMConfig compatible provider deletion', () => {
  it('sends an explicit empty compatible map when the last provider is deleted', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/default-model',
        anthropic: { anthropic: { api_key: '', models: ['default-model'] } },
        openai_compatible: {
          custom: { api_key: '', base_url: 'http://localhost:1234', models: ['custom-model'], tls_fingerprint: '' },
        },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    act(() => result.deleteProvider('custom'))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledWith({
      default_model: 'anthropic/default-model',
      anthropic: { anthropic: { api_key: '', models: ['default-model'], proxy_url: null } },
      chatgpt: {},
      kimi: {},
      openai_compatible: {},
      anthropic_compatible: {},
      service_models: {},
    })
  })
})

describe('useLLMConfig loading errors', () => {
  it('retains custom providers from a successful load when a repeated load errors', async () => {
    let rejectSecondLoad!: (reason?: unknown) => void
    mocks.getConfig
      .mockResolvedValueOnce({
        loaded: true,
        llm: {
          auto_retry_max_seconds: 3600,
          default_model: 'custom/model-a',
          openai_compatible: {
            custom: { api_key: '', base_url: 'http://localhost:1234', models: ['model-a'], tls_fingerprint: '' },
          },
        },
      })
      .mockImplementationOnce(() => new Promise((_, reject) => { rejectSecondLoad = reject }))

    act(() => root.render(<StrictMode><HookHarness /></StrictMode>))
    await flush()
    expect(result.providerGroups.openai_compatible).toEqual(['custom'])

    await act(async () => { rejectSecondLoad(new Error('temporary config error')) })
    await flush(2)

    const custom: ProviderConfig | undefined = result.providerConfigs.custom
    expect(custom).toEqual({
      api_key: '',
      base_url: 'http://localhost:1234',
      models: ['model-a'],
      section: 'openai_compatible',
      tls_fingerprint: '',
      // ADR-180: the loaded record starts untouched (null), with the masked
      // persisted override as display-only seed when the config serves one.
      proxy_url: null,
      persisted_proxy_url_masked: undefined,
    })
    expect(result.providerGroups.openai_compatible).toEqual(['custom'])
  })
})

describe('useLLMConfig structural mutations persist immediately (no unmount drop)', () => {
  // Closing the settings dialog (or switching its tab) unmounts LLMSettings,
  // which CANCELS the 300 ms debounced save. Structural mutations (add /
  // delete provider) must therefore persist immediately — the debounce is
  // reserved for field edits, where a lost trailing edit is recoverable from
  // the still-open form.
  function renderLocalHarness(): { localRoot: Root; localContainer: HTMLDivElement } {
    const localContainer = document.createElement('div')
    document.body.appendChild(localContainer)
    const localRoot = createRoot(localContainer)
    act(() => localRoot.render(<HookHarness />))
    return { localRoot, localContainer }
  }

  it('addProvider saves the full config immediately — unmounting before the debounce cannot drop it', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/default-model',
        anthropic: { anthropic: { api_key: '', models: ['default-model'] } },
      },
    })
    const { localRoot, localContainer } = renderLocalHarness()
    await flush()

    act(() => {
      result.addProvider('custom', {
        api_key: 'k',
        base_url: 'http://localhost:1234',
        models: [],
        section: 'openai_compatible',
        tls_fingerprint: '',
      })
    })

    // Close the dialog BEFORE the old 300 ms debounce window elapses.
    act(() => localRoot.unmount())
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(mocks.updateLLMConfig).toHaveBeenCalledWith({
      default_model: 'anthropic/default-model',
      anthropic: { anthropic: { api_key: '', models: ['default-model'], proxy_url: null } },
      chatgpt: {},
      kimi: {},
      openai_compatible: { custom: { api_key: 'k', base_url: 'http://localhost:1234', models: [], tls_fingerprint: '', proxy_url: null } },
      anthropic_compatible: {},
      service_models: {},
    })
    localContainer.remove()
  })

  it('deleteProvider saves immediately as well — unmounting before the debounce cannot drop it', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/default-model',
        anthropic: { anthropic: { api_key: '', models: ['default-model'] } },
        openai_compatible: {
          custom: { api_key: '', base_url: 'http://localhost:1234', models: ['custom-model'], tls_fingerprint: '' },
        },
      },
    })
    const { localRoot, localContainer } = renderLocalHarness()
    await flush()

    act(() => result.deleteProvider('custom'))

    act(() => localRoot.unmount())
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(mocks.updateLLMConfig).toHaveBeenCalledWith({
      default_model: 'anthropic/default-model',
      anthropic: { anthropic: { api_key: '', models: ['default-model'], proxy_url: null } },
      chatgpt: {},
      kimi: {},
      openai_compatible: {},
      anthropic_compatible: {},
      service_models: {},
    })
    localContainer.remove()
  })

  it('cancels a pending debounced save so its stale snapshot cannot revert a delete', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/default-model',
        anthropic: { anthropic: { api_key: '', models: ['default-model'] } },
        openai_compatible: {
          custom: { api_key: '', base_url: 'http://localhost:1234', models: ['custom-model'], tls_fingerprint: '' },
        },
      },
    })
    const { localRoot, localContainer } = renderLocalHarness()
    await flush()

    // A field edit queues the 300 ms debounced save (its captured snapshot
    // still contains the custom provider).
    act(() => result.toggleModel('custom', 'model-a'))
    // Delete the provider within the debounce window: the immediate save must
    // supersede the queued timer, or the orphaned timer's PRE-mutation
    // snapshot would land afterwards and resurrect the deleted provider.
    act(() => result.deleteProvider('custom'))

    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(mocks.updateLLMConfig).toHaveBeenCalledWith({
      default_model: 'anthropic/default-model',
      anthropic: { anthropic: { api_key: '', models: ['default-model'], proxy_url: null } },
      chatgpt: {},
      kimi: {},
      openai_compatible: {},
      anthropic_compatible: {},
      service_models: {},
    })
    act(() => localRoot.unmount())
    localContainer.remove()
  })

  it('addProvider with an invalid default still holds the change locally (no RPC)', async () => {
    // The default does not resolve to an enabled model, so the save is gated
    // on the timing AND the validity: nothing is sent until the user picks a
    // valid replacement default.
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: '',
        anthropic: { anthropic: { api_key: '', models: ['default-model'] } },
      },
    })
    const { localRoot, localContainer } = renderLocalHarness()
    await flush()

    act(() => {
      result.addProvider('custom', {
        api_key: 'k',
        base_url: 'http://localhost:1234',
        models: [],
        section: 'openai_compatible',
        tls_fingerprint: '',
      })
    })

    act(() => localRoot.unmount())
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).not.toHaveBeenCalled()
    localContainer.remove()
  })
})

// --- Debounced-save flush on unmount ---
describe('useLLMConfigSave debounced save flush', () => {
  let saveResult!: ReturnType<typeof useLLMConfigSave>
  function SaveHarness() {
    saveResult = useLLMConfigSave()
    return null
  }
  function renderSaveHarness(): { localRoot: Root; localContainer: HTMLDivElement } {
    const localContainer = document.createElement('div')
    document.body.appendChild(localContainer)
    const localRoot = createRoot(localContainer)
    act(() => localRoot.render(<SaveHarness />))
    return { localRoot, localContainer }
  }
  const anthropicOnly = (): Record<string, ProviderConfig> => ({
    anthropic: { api_key: 'sk-secret', base_url: '', models: ['claude-3-opus'], section: 'anthropic', tls_fingerprint: '' },
  })

  it('flushes a pending debounced save on unmount instead of discarding it', async () => {
    const { localRoot, localContainer } = renderSaveHarness()
    act(() => saveResult.debouncedSave('anthropic/claude-3-opus', anthropicOnly(), {}))
    // Close the dialog BEFORE the 300 ms debounce window elapses.
    act(() => localRoot.unmount())
    // The unmount flush must carry the queued snapshot by itself.
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(mocks.updateLLMConfig).toHaveBeenCalledWith({
      default_model: 'anthropic/claude-3-opus',
      anthropic: { anthropic: { api_key: 'sk-secret', models: ['claude-3-opus'], proxy_url: null } },
      chatgpt: {},
      kimi: {},
      openai_compatible: {},
      anthropic_compatible: {},
      service_models: {},
    })
    // The abandoned timer must not produce a duplicate save afterwards.
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    localContainer.remove()
  })

  it('cancelDebouncedSave still discards the pending snapshot (no flush on unmount)', async () => {
    const { localRoot, localContainer } = renderSaveHarness()
    act(() => saveResult.debouncedSave('anthropic/claude-3-opus', anthropicOnly(), {}))
    // Structural-change callers cancel first so a stale snapshot cannot
    // land after (or instead of) their own save — that discard semantics
    // must survive the unmount flush.
    act(() => saveResult.cancelDebouncedSave())
    act(() => localRoot.unmount())
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })
    expect(mocks.updateLLMConfig).not.toHaveBeenCalled()
    localContainer.remove()
  })
})

// --- Per-provider TLS pin (ADR-054) ---

describe('useLLMConfig TLS pin round-trip', () => {
  const pin = 'k3J9vQ1Z0mF7hD2xS8pL4wR6tY5uI3oP1aE9cX0bN7g='

  beforeEach(() => {
    useProxyDraftStore.setState({ active: null })
  })

  it('loads the persisted pin and defaults an absent one to an empty string', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'pinned/qwen3',
        anthropic: { anthropic: { api_key: '', models: [] } },
        openai_compatible: {
          pinned: { api_key: 'k', base_url: 'https://llm.lan:8443/v1', models: ['qwen3'], tls_fingerprint: pin },
          plain: { api_key: 'k', base_url: 'http://127.0.0.1:1234/v1', models: ['llama'] },
        },
        anthropic_compatible: {
          gateway: { api_key: 'k', base_url: 'https://claude.lan:8443', models: ['claude'], tls_fingerprint: pin },
        },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(result.providerConfigs.pinned?.tls_fingerprint).toBe(pin)
    expect(result.providerConfigs.gateway?.tls_fingerprint).toBe(pin)
    expect(result.providerConfigs.plain?.tls_fingerprint).toBe('')
    // Typed instances have no pin key; the shape still carries the field.
    expect(result.providerConfigs.anthropic?.tls_fingerprint).toBe('')
  })

  it('sends the pin only for compatible providers on save', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'pinned/qwen3',
        anthropic: { anthropic: { api_key: '', models: [] } },
        openai_compatible: {
          pinned: { api_key: 'k', base_url: 'https://llm.lan:8443/v1', models: ['qwen3'], tls_fingerprint: pin },
        },
        anthropic_compatible: {},
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    act(() => result.updateProviderConfig('pinned', { tls_fingerprint: 'newpin' }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, never>
    const compatible = req.openai_compatible as unknown as Record<string, { tls_fingerprint?: string }>
    expect(compatible.pinned?.tls_fingerprint).toBe('newpin')
    // The typed instance entry must not grow a pin field.
    const typed = req.anthropic as unknown as Record<string, Record<string, unknown>>
    expect(typed.anthropic).not.toHaveProperty('tls_fingerprint')
  })

  // Clearing the field is how the override is switched off: an explicit ''
  // reaches the backend, which treats a present value as authoritative.
  it('sends an explicit empty string when the pin is cleared', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'pinned/qwen3',
        anthropic: { anthropic: { api_key: '', models: [] } },
        openai_compatible: {
          pinned: { api_key: 'k', base_url: 'https://llm.lan:8443/v1', models: ['qwen3'], tls_fingerprint: pin },
        },
        anthropic_compatible: {},
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    act(() => result.updateProviderConfig('pinned', { tls_fingerprint: '' }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, never>
    const compatible = req.openai_compatible as unknown as Record<string, { tls_fingerprint?: string }>
    expect(compatible.pinned?.tls_fingerprint).toBe('')
  })
})

// --- Auto-retry interval ---

describe('useLLMConfig auto-retry interval', () => {
  it.each([
    ['anthropic', 'api_key'], ['chatgpt', 'api_key'], ['chatgpt', 'oauth'],
    ['kimi', 'api_key'], ['kimi', 'oauth'],
  ])('round-trips %s/%s retry interval independently of endpoint fields', async (provider, mode) => {
    mocks.getConfig.mockResolvedValue({ loaded: true, llm: {
      auto_retry_max_seconds: 3600, default_model: `${provider}/model`,
      [provider!]: { [provider!]: { api_key: 'k', models: ['model'], auth_mode: mode, auto_retry_seconds: 30 } },
    } })
    act(() => root.render(<HookHarness />))
    await flush()
    expect(result.providerConfigs[provider!]?.auto_retry_seconds).toBe(30)
    act(() => result.updateProviderConfig(provider!, { auto_retry_seconds: 60 }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })
    let section = mocks.updateLLMConfig.mock.lastCall![0][provider!] as Record<string, Record<string, unknown>>
    let entry = section[provider!]!
    expect(entry.auto_retry_seconds).toBe(60)
    expect(entry).not.toHaveProperty('base_url')
    expect(entry).not.toHaveProperty('tls_fingerprint')
    act(() => result.updateProviderConfig(provider!, { auto_retry_seconds: 0 }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })
    section = mocks.updateLLMConfig.mock.lastCall![0][provider!] as Record<string, Record<string, unknown>>
    entry = section[provider!]!
    expect(entry.auto_retry_seconds).toBe(0)
  })

  beforeEach(() => {
    useProxyDraftStore.setState({ active: null })
  })

  it('loads the persisted interval and defaults an absent one to undefined', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'timed/qwen3',
        anthropic: { anthropic: { api_key: '', models: [] } },
        openai_compatible: {
          timed: { api_key: 'k', base_url: 'https://llm.lan:8443/v1', models: ['qwen3'], auto_retry_seconds: 30 },
          plain: { api_key: 'k', base_url: 'http://127.0.0.1:1234/v1', models: ['llama'] },
        },
        anthropic_compatible: {
          gateway: { api_key: 'k', base_url: 'https://claude.lan:8443', models: ['claude'], auto_retry_seconds: 45 },
        },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(result.providerConfigs.timed?.auto_retry_seconds).toBe(30)
    expect(result.providerConfigs.gateway?.auto_retry_seconds).toBe(45)
    expect(result.providerConfigs.plain?.auto_retry_seconds).toBeUndefined()
    // An absent interval remains undefined, including on typed instances.
    expect(result.providerConfigs.anthropic?.auto_retry_seconds).toBeUndefined()
  })

  it('preserves an omitted typed interval while saving compatible providers', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'timed/qwen3',
        anthropic: { anthropic: { api_key: 'k', models: ['claude'] } },
        openai_compatible: {
          timed: { api_key: 'k', base_url: 'https://llm.lan:8443/v1', models: ['qwen3'], auto_retry_seconds: 30 },
        },
        anthropic_compatible: {},
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    act(() => result.updateProviderConfig('timed', { base_url: 'https://new.lan/v1' }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, never>
    const compatible = req.openai_compatible as unknown as Record<
      string,
      { auto_retry_seconds?: number }
    >
    expect(compatible.timed?.auto_retry_seconds).toBe(30)
    // An omitted interval must not become an explicit zero.
    const typed = req.anthropic as unknown as Record<string, Record<string, unknown>>
    expect(typed.anthropic).not.toHaveProperty('auto_retry_seconds')
  })

  // The debounce must not silently disable a persisted interval: a save
  // triggered by an unrelated field edit carries the loaded interval along.
  it('keeps a loaded interval through a debounced unrelated edit', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'timed/qwen3',
        anthropic: { anthropic: { api_key: '', models: [] } },
        openai_compatible: {
          timed: { api_key: 'k', base_url: 'https://llm.lan:8443/v1', models: ['qwen3'], auto_retry_seconds: 30 },
        },
        anthropic_compatible: {},
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    act(() => result.updateProviderConfig('timed', { api_key: 'k2' }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, never>
    const compatible = req.openai_compatible as unknown as Record<
      string,
      { auto_retry_seconds?: number }
    >
    expect(compatible.timed?.auto_retry_seconds).toBe(30)
  })

  it('sends an explicit 0 when the interval is disabled via the form', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'timed/qwen3',
        anthropic: { anthropic: { api_key: '', models: [] } },
        openai_compatible: {
          timed: { api_key: 'k', base_url: 'https://llm.lan:8443/v1', models: ['qwen3'], auto_retry_seconds: 30 },
        },
        anthropic_compatible: {},
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    act(() => result.updateProviderConfig('timed', { auto_retry_seconds: 0 }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, never>
    const compatible = req.openai_compatible as unknown as Record<
      string,
      { auto_retry_seconds?: number }
    >
    // An EXPLICIT 0 — never undefined, which the backend would read as
    // "keep the persisted 30".
    expect(compatible.timed?.auto_retry_seconds).toBe(0)
    expect(compatible.timed).toHaveProperty('auto_retry_seconds', 0)
  })

  it('omits the field for a compatible provider that never had an interval', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'plain/qwen3',
        anthropic: { anthropic: { api_key: '', models: [] } },
        openai_compatible: {
          plain: { api_key: 'k', base_url: 'http://127.0.0.1:1234/v1', models: ['qwen3'] },
        },
        anthropic_compatible: {},
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    act(() => result.updateProviderConfig('plain', { api_key: 'k2' }))
    await act(async () => { await vi.advanceTimersByTimeAsync(300) })

    const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, never>
    const compatible = req.openai_compatible as unknown as Record<
      string,
      { auto_retry_seconds?: number }
    >
    expect(compatible.plain).not.toHaveProperty('auto_retry_seconds')
  })
})

describe('useLLMConfig proxy gate', () => {
  beforeEach(() => {
    useProxyDraftStore.setState({ active: null })
  })

  function mockConfigWithProxy(proxy: unknown) {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      proxy,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/claude',
        anthropic: { anthropic: { api_key: 'k', models: ['claude'] } },
        openai_compatible: {},
        anthropic_compatible: {},
      },
    })
  }

  it.each([
    { name: 'enabled with a URL', proxy: { enabled: true, url: 'http://proxy.lan:3128' }, want: true },
    { name: 'enabled without a URL', proxy: { enabled: true, url: '' }, want: false },
    { name: 'disabled', proxy: { enabled: false, url: 'http://proxy.lan:3128' }, want: false },
    { name: 'absent', proxy: undefined, want: false },
  ])('seeds the proxy gate from the config payload: $name', async ({ proxy, want }) => {
    mockConfigWithProxy(proxy)

    act(() => root.render(<HookHarness />))
    await flush()

    expect(useProxyDraftStore.getState().active).toBe(want)
  })

  // The General tab writes the store synchronously on every edit, so its
  // draft is fresher than anything getConfig can report. The LLM tab's seed
  // must not overwrite it.
  it('does not overwrite a draft state already published by the General tab', async () => {
    useProxyDraftStore.getState().setActive(true)
    mockConfigWithProxy({ enabled: false, url: '' })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(useProxyDraftStore.getState().active).toBe(true)
  })

  // A proxy toggled in the General tab must reach an already-mounted LLM tab
  // without any config re-read.
  it('reacts to a later store change without re-reading the config', async () => {
    mockConfigWithProxy({ enabled: false, url: '' })

    act(() => root.render(<HookHarness />))
    await flush()
    expect(useProxyDraftStore.getState().active).toBe(false)
    const readsAfterLoad = mocks.getConfig.mock.calls.length

    act(() => useProxyDraftStore.getState().setActive(true))
    expect(useProxyDraftStore.getState().active).toBe(true)
    expect(mocks.getConfig.mock.calls.length).toBe(readsAfterLoad)
  })
})

// --- Server-published auto-retry bound contract (ADR-065) ---

describe('useLLMConfig auto_retry_max_seconds contract', () => {
  // The bound is REQUIRED (no compiled-in fallback): frontend and backend
  // ship in one binary, so a payload without a positive value means the
  // contract is broken — the load must fail LOUDLY instead of silently
  // clamping the interval input against a stale constant.
  it('fails the load loudly when auto_retry_max_seconds is missing or non-positive', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        default_model: 'anthropic/old-model',
        anthropic: { anthropic: { api_key: '', models: ['old-model'] } },
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(mocks.loggerError).toHaveBeenCalledWith(
      'Failed to load LLM config:',
      expect.objectContaining({ message: expect.stringContaining('auto_retry_max_seconds') }),
    )
    // The whole load is rejected: no provider state leaks in from the broken
    // payload, and the bound stays unknown (LLMSettings keeps the forms
    // gated on exactly this).
    expect(result.defaultModel).toBe('')
    expect(Object.keys(result.providerConfigs)).toEqual([])
    expect(result.autoRetryMaxSeconds).toBeUndefined()
  })

  it('publishes the server value verbatim when present', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 600,
        default_model: '',
      },
    })

    act(() => root.render(<HookHarness />))
    await flush()

    expect(result.autoRetryMaxSeconds).toBe(600)
    expect(mocks.loggerError).not.toHaveBeenCalled()
  })

  it('surfaces a failed save in saveError and clears it on the next success', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'claude-3-opus',
        anthropic: { anthropic: { api_key: '', models: ['claude-3-opus'] } },
      },
    })
    act(() => root.render(<HookHarness />))
    await flush()
    expect(result.saveError).toBeNull()

    // A debounced field-edit save whose RPC rejects must surface the
    // backend's message (e.g. the shadowed-record remedy) instead of
    // disappearing into the re-queue.
    mocks.updateLLMConfig.mockRejectedValueOnce(
      new Error('invalid LLM configuration: openai_compatible "x" auto_retry_seconds must be within [0, 3600], got 999999; the record is currently hidden behind the typed instance of the same name — fix or remove it in config.yaml first'),
    )
    act(() => {
      result.updateProviderConfig('anthropic', { api_key: 'sk-new' })
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300)
    })
    expect(result.saveError).toContain('auto_retry_seconds must be within')
    expect(result.saveError).toContain('fix or remove it in config.yaml first')

    // The next successful save clears the surfaced error.
    act(() => {
      result.updateProviderConfig('anthropic', { api_key: 'sk-newer' })
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300)
    })
    expect(result.saveError).toBeNull()
  })
})

describe('useLLMConfigSave save ordering', () => {
  let saveResult!: ReturnType<typeof useLLMConfigSave>
  function SaveHarness() {
    saveResult = useLLMConfigSave()
    return null
  }

  // 501ec5df: every full-form save replaces the whole config, so two
  // overlapping saves must serialize — an older snapshot completing after a
  // newer one would silently resurrect reverted state on the backend.
  it('serializes overlapping full-form saves so the newer payload cannot lose', async () => {
    mocks.getConfig.mockResolvedValue({ loaded: true, llm: { auto_retry_max_seconds: 3600 } })
    act(() => root.render(<SaveHarness />))
    await act(async () => {})

    const cfg = (key: string): Record<string, ProviderConfig> => ({
      anthropic: { api_key: key, base_url: '', models: ['m'], section: 'anthropic', tls_fingerprint: '' },
    })
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    mocks.updateLLMConfig.mockImplementationOnce(() => gate)

    act(() => {
      void saveResult.saveFullConfig('m', cfg('older'), {})
    })
    act(() => {
      void saveResult.saveFullConfig('m', cfg('newer'), {})
    })
    // While the first save is in flight the second is chained behind it:
    // no second RPC may be issued yet.
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(mocks.updateLLMConfig.mock.calls[0]![0].anthropic!.anthropic!.api_key).toBe('older')

    await act(async () => {
      release()
      await gate
    })
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(2)
    expect(mocks.updateLLMConfig.mock.calls[1]![0].anthropic!.anthropic!.api_key).toBe('newer')
  })
})

describe('useLLMConfigSave unmount-flush failure reporting', () => {
  it('reports a failed unmount flush through onSaveError', async () => {
    const hostErrors: string[] = []
    let saveResult2!: ReturnType<typeof useLLMConfigSave>
    function HostHarness() {
      saveResult2 = useLLMConfigSave(undefined, (message) => {
        hostErrors.push(message)
      })
      return null
    }

    act(() => root.render(<HostHarness />))
    await act(async () => {})
    mocks.updateLLMConfig.mockRejectedValue(new Error('unmount flush rejected'))
    act(() => {
      void saveResult2.saveFullConfig('m', {
        anthropic: { api_key: 'x', base_url: '', models: ['m'], section: 'anthropic', tls_fingerprint: '' },
      }, {})
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    // The choke point surfaces the initial rejection.
    expect(hostErrors).toContain('unmount flush rejected')

    // Unmount (render nothing): the cleanup flush retries the retained
    // snapshot, the retry rejects, and the host channel reports it again —
    // this is the tab-switch loss-prevention surface.
    act(() => {
      root.render(null)
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(hostErrors.filter((m) => m === 'unmount flush rejected').length).toBeGreaterThanOrEqual(2)
  })
})

describe('useLLMConfigSave beginDiscard', () => {
  let discardResult!: ReturnType<typeof useLLMConfigSave>
  function DiscardHarness() {
    discardResult = useLLMConfigSave()
    return null
  }

  it('drops the queued snapshot and disables the unmount flush after a discard', async () => {
    act(() => root.render(<DiscardHarness />))
    await act(async () => {})
    mocks.updateLLMConfig.mockRejectedValue(new Error('must never fire'))

    // Queue a debounced save (300 ms window), then the host's explicit
    // discard lands: neither the debounce fire nor the unmount flush may
    // persist anything — the dialog's exit-animation window must not
    // re-persist the change the user just discarded.
    act(() => {
      discardResult.debouncedSave('m', {
        anthropic: { api_key: 'x', base_url: '', models: ['m'], section: 'anthropic', tls_fingerprint: '' },
      }, {})
    })
    act(() => {
      discardResult.beginDiscard()
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400)
    })
    act(() => {
      root.render(null)
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(mocks.updateLLMConfig).not.toHaveBeenCalled()
  })
})

// The host onSettingsSaved chain: a successful save must reach the host
// callback (SettingsModal refreshes the shared config-warning banner and
// resets the defensive close block there). Pins useLLMConfig.ts:212 —
// deleting that call must fail these tests, not pass silently.
describe('useLLMConfig onSettingsSaved chain', () => {
  const loadableConfig = {
    loaded: true,
    llm: {
      auto_retry_max_seconds: 3600,
      default_model: 'claude-3-opus',
      anthropic: { anthropic: { api_key: '', models: ['claude-3-opus'] } },
    },
  }

  it('notifies the host once after a successful debounced save', async () => {
    const onSettingsSaved = vi.fn()
    hookArgs = [onSettingsSaved]
    mocks.getConfig.mockResolvedValue(loadableConfig)
    act(() => root.render(<HookHarness />))
    await flush()
    expect(onSettingsSaved).not.toHaveBeenCalled()

    act(() => {
      result.updateProviderConfig('anthropic', { api_key: 'sk-chain' })
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300)
    })
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(onSettingsSaved).toHaveBeenCalledTimes(1)
  })

  it('notifies the host through the unmount flush after close', async () => {
    const onSettingsSaved = vi.fn()
    hookArgs = [onSettingsSaved]
    mocks.getConfig.mockResolvedValue(loadableConfig)
    act(() => root.render(<HookHarness />))
    await flush()

    // Queue the debounced save and close before it fires: the dialog's
    // unmount flush persists the draft, and the host must still learn the
    // save succeeded (its channel outlives the child).
    act(() => {
      result.updateProviderConfig('anthropic', { api_key: 'sk-flush' })
    })
    act(() => {
      root.render(null)
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
    expect(onSettingsSaved).toHaveBeenCalledTimes(1)
  })

  it('a discarded queue never reaches the host saved callback', async () => {
    const onSaved = vi.fn()
    let saveHookResult!: ReturnType<typeof useLLMConfigSave>
    function SaveArgsHarness() {
      saveHookResult = useLLMConfigSave(onSaved)
      return null
    }
    act(() => root.render(<SaveArgsHarness />))
    await act(async () => {})

    act(() => {
      saveHookResult.debouncedSave('m', {
        anthropic: { api_key: 'x', base_url: '', models: ['m'], section: 'anthropic', tls_fingerprint: '' },
      }, {})
    })
    act(() => {
      saveHookResult.beginDiscard()
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400)
    })
    act(() => {
      root.render(null)
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(mocks.updateLLMConfig).not.toHaveBeenCalled()
    expect(onSaved).not.toHaveBeenCalled()
  })
})
