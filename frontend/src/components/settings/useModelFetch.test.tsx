// @vitest-environment jsdom
//
// The draft TLS pin (ADR-054) must reach ListProviderModels so Fetch Models
// can list a self-signed endpoint — but it must NOT be part of credentialKey,
// whose only job is to reset the fetched list when the identity of the
// endpoint changes. Keying it on the pin would wipe an already-fetched list
// on every keystroke in the fingerprint field.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const spies = vi.hoisted(() => ({
  listProviderModels: vi.fn<
    (req: Record<string, unknown>) => Promise<import('@/types/models').ProviderModelsResponse>
  >(),
}))

vi.mock('@/api/mcp', () => ({ listProviderModels: spies.listProviderModels }))

import { useModelFetch } from './useModelFetch'
import type { ProviderConfig } from './useLLMConfig'

let container: HTMLDivElement
let root: Root
let result!: ReturnType<typeof useModelFetch>

const pin = 'k3J9vQ1Z0mF7hD2xS8pL4wR6tY5uI3oP1aE9cX0bN7g='

function makeConfig(over: Partial<ProviderConfig> = {}): ProviderConfig {
  return {
    api_key: 'key',
    base_url: 'https://llm.lan:8443/v1',
    models: ['qwen3'],
    section: 'openai_compatible',
    tls_fingerprint: '',
    ...over,
  }
}

function Harness({ config, provider = 'selfhosted' }: { config: ProviderConfig; provider?: string }) {
  result = useModelFetch(provider, { [provider]: config })
  return null
}

async function render(config: ProviderConfig, provider = 'selfhosted') {
  await act(async () => {
    root.render(<Harness config={config} provider={provider} />)
  })
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  spies.listProviderModels.mockResolvedValue({ models: ['qwen3', 'llama'], metadata: { qwen3: { context_window: 512000, output_limit: 32000 } } })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

describe('useModelFetch credential gate', () => {
  it('treats a compatible provider as fetchable WITHOUT an API key (the add form promises optional for local servers)', async () => {
    await render(makeConfig({ api_key: '', base_url: 'http://localhost:11434/v1' }))
    expect(result.hasRequiredCredentials).toBe(true)
  })

  it('still requires the base URL for a compatible provider', async () => {
    await render(makeConfig({ api_key: 'key', base_url: '' }))
    expect(result.hasRequiredCredentials).toBe(false)
  })

  it('requires an API key for a typed api_key-mode instance', async () => {
    await render(makeConfig({ api_key: '', section: 'anthropic' }))
    expect(result.hasRequiredCredentials).toBe(false)
  })

  it('does not require an API key for an oauth-mode subscription instance', async () => {
    await render(makeConfig({ api_key: '', section: 'kimi', auth_mode: 'oauth' }))
    expect(result.hasRequiredCredentials).toBe(true)
  })
})

describe('useModelFetch TLS pin handling', () => {
  it('sends the draft pin verbatim', async () => {
    await render(makeConfig({ tls_fingerprint: pin }))
    await act(async () => { await result.handleApply() })

    expect(spies.listProviderModels).toHaveBeenCalledWith({
      provider: 'selfhosted',
      api_key: 'key',
      base_url: 'https://llm.lan:8443/v1',
      type: 'openai',
      tls_fingerprint: pin,
    })

    // Detector-chain metadata rides the same fetch result, keyed by the
    // exact model name (specs/domains/llm-providers.md, "Detector chain").
    expect(result.modelsMetadata?.qwen3?.context_window).toBe(512000)
    expect(result.modelsMetadata?.qwen3?.output_limit).toBe(32000)
    expect(result.modelsMetadata?.llama).toBeUndefined()
  })

  // An explicit empty draft must win over the persisted pin on the backend,
  // which treats an omitted field as "keep the persisted value".
  it('sends an explicit empty pin rather than omitting the field', async () => {
    await render(makeConfig({ tls_fingerprint: '' }))
    await act(async () => { await result.handleApply() })

    const req = spies.listProviderModels.mock.calls[0]![0]
    expect(req).toHaveProperty('tls_fingerprint', '')
  })

  // ADR-179: the draft proxy override rides the same verbatim discipline.
  // Untouched (null/undefined) stays absent — the listing dials the persisted
  // override, or the global posture; a committed value applies as-is,
  // including an explicit clear.
  it('omits the proxy override when the field is untouched and sends it verbatim once committed', async () => {
    await render(makeConfig())
    await act(async () => { await result.handleApply() })

    let req = spies.listProviderModels.mock.calls[0]![0]
    expect(req).not.toHaveProperty('proxy_url')

    await render(makeConfig({ proxy_url: 'socks5://proxy.lan:1080' }))
    await act(async () => { await result.handleApply() })
    req = spies.listProviderModels.mock.calls[1]![0]
    expect(req).toHaveProperty('proxy_url', 'socks5://proxy.lan:1080')

    await render(makeConfig({ proxy_url: '' }))
    await act(async () => { await result.handleApply() })
    req = spies.listProviderModels.mock.calls[2]![0]
    expect(req).toHaveProperty('proxy_url', '')
  })

  it('keeps a fetched model list when only the pin changes', async () => {
    await render(makeConfig({ tls_fingerprint: '' }))
    await act(async () => { await result.handleApply() })
    await flush()
    expect(result.models).toEqual(['qwen3', 'llama'])
    expect(result.apiKeyDirty).toBe(false)

    // Typing into the fingerprint field must not reset the list.
    await render(makeConfig({ tls_fingerprint: 'k' }))
    await flush()
    expect(result.models).toEqual(['qwen3', 'llama'])
    expect(result.apiKeyDirty).toBe(false)

    await render(makeConfig({ tls_fingerprint: pin }))
    await flush()
    expect(result.models).toEqual(['qwen3', 'llama'])
  })

  // The endpoint identity still resets the list: that is what credentialKey
  // is for.
  it('resets the fetched list when the base URL or key changes', async () => {
    await render(makeConfig())
    await act(async () => { await result.handleApply() })
    await flush()
    expect(result.models).toEqual(['qwen3', 'llama'])

    await render(makeConfig({ base_url: 'https://other.lan:8443/v1' }))
    await flush()
    expect(result.models).toEqual([])
    expect(result.apiKeyDirty).toBe(true)
  })

  // A fetch that failed for lack of a pin must stay retryable: apiKeyDirty is
  // only cleared on success, so the Fetch Models button remains available.
  it('stays retryable after a failure so adding a pin can be applied', async () => {
    spies.listProviderModels.mockRejectedValueOnce(new Error('x509: certificate signed by unknown authority'))
    await render(makeConfig({ tls_fingerprint: '' }))
    await act(async () => { await result.handleApply() })
    await flush()

    expect(result.modelsError).toMatch(/unknown authority/)
    expect(result.apiKeyDirty).toBe(true)

    // Add the pin and retry — no remount, no list reset needed.
    spies.listProviderModels.mockResolvedValueOnce({ models: ['qwen3'] })
    await render(makeConfig({ tls_fingerprint: pin }))
    await act(async () => { await result.handleApply() })
    await flush()

    expect(result.models).toEqual(['qwen3'])
    expect(result.modelsError).toBeNull()
    // A response without a metadata map yields undefined metadata — the
    // pre-feature behavior.
    expect(result.modelsMetadata).toBeUndefined()
  })
})

describe('compatible credentials', () => {
  for (const section of ['openai_compatible', 'anthropic_compatible'] as const) {
    it(`requires a compatible base URL for ${section}`, async () => {
      await render(makeConfig({ base_url: '', section }), 'kimi')
      expect(result.hasRequiredCredentials).toBe(false)
      expect(spies.listProviderModels).not.toHaveBeenCalled()
    })
  }

  it('derives the transport from the compatible section and omits it for typed instances', async () => {
    await render(makeConfig(), 'kimi')
    await act(async () => { await result.handleApply() })
    expect(spies.listProviderModels).toHaveBeenLastCalledWith(
      expect.objectContaining({ provider: 'kimi', type: 'openai' }),
    )

    await render(makeConfig({ base_url: '', section: 'chatgpt', tls_fingerprint: '' }), 'chatgpt')
    await act(async () => { await result.handleApply() })
    const typed = spies.listProviderModels.mock.calls[spies.listProviderModels.mock.calls.length - 1]![0]
    expect(typed).toHaveProperty('provider', 'chatgpt')
    // A typed instance derives its transport backend-side: the request
    // carries no transport.
    expect(typed.type).toBeUndefined()
  })
})
