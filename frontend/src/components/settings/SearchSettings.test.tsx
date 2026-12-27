// @vitest-environment jsdom
// SearchSettings — the web-search provider / API-key panel.
//
// The API-key field is an explicit-commit field: keystrokes stay in a local
// draft (the stored key is invisible while masked, so an autosaved fragment
// could overwrite the real key) and only blur/Enter move the draft into the
// save flow, which persists behind a 500 ms debounce. A pending COMMITTED
// edit must still be FLUSHED when the panel unmounts (closing the settings
// dialog / switching tabs) instead of being silently discarded — the same
// hardening the ProxySettings / VectorIndexSettings siblings carry — and an
// UNCOMMITTED draft must never persist, not even via the flush.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const spies = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateSearchSettings: vi.fn<(req: unknown) => Promise<void>>(),
  updateIndexingSettings: vi.fn<(req: unknown) => Promise<void>>(),
  listVectorIndexGPUs: vi.fn<() => Promise<{ devices: unknown[]; supported_providers: string[] }>>(),
}))

vi.mock('@/api/config', () => ({
  getConfig: spies.getConfig,
  updateSearchSettings: spies.updateSearchSettings,
  updateIndexingSettings: spies.updateIndexingSettings,
  MASKED_API_KEY: '***configured***',
}))
// IndexingSettings (rendered above the provider section) embeds
// VectorIndexSettings, which probes the GPU list on mount on Linux hosts.
vi.mock('@/api/vector', () => ({
  listVectorIndexGPUs: spies.listVectorIndexGPUs,
}))
vi.mock('@/lib/logger', () => ({
  logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
}))

import { SearchSettings } from './SearchSettings'
import { SettingsSearchProvider } from './search/SettingsSearchContext'
import { SETTINGS_SEARCH_UNITS } from './search/settingsSearchUnits'
import type { SettingsSearchFlags } from '@/lib/settingsSearch'

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  vi.clearAllMocks()
  vi.useFakeTimers()
  spies.updateSearchSettings.mockResolvedValue(undefined)
  spies.updateIndexingSettings.mockResolvedValue(undefined)
  spies.listVectorIndexGPUs.mockResolvedValue({ devices: [], supported_providers: ['auto', 'cpu', 'cuda', 'openvino'] })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
  vi.useRealTimers()
})

type SearchPayload = { provider: string; api_key: string; base_url?: string }

async function renderSearchSettings(search: SearchPayload) {
  spies.getConfig.mockResolvedValue({ search: { base_url: '', ...search } })
  await act(async () => {
    root.render(<SearchSettings />)
  })
}

/** The API-key text input (rendered as a password field for plain keys). */
function apiKeyInput(): HTMLInputElement {
  const input = container.querySelector('input[type="password"]')
  if (!input) throw new Error('api key input not found')
  return input as HTMLInputElement
}

/** The SearXNG instance-URL input (only rendered for the searxng provider). */
function searxngBaseUrlInput(): HTMLInputElement {
  const input = container.querySelector('[data-testid="searxng-base-url"]')
  if (!input) throw new Error('searxng base url input not found')
  return input as HTMLInputElement
}

/**
 * Type into a controlled input. React tracks the previous value on the DOM
 * node, so the native setter has to be used or the synthetic change event is
 * suppressed as a no-op (the repo idiom, see ProxySettings.test).
 */
function typeInto(input: HTMLInputElement, value: string) {
  const nativeInputSetter = Object.getOwnPropertyDescriptor(
    window.HTMLInputElement.prototype,
    'value',
  )?.set
  if (!nativeInputSetter) throw new Error('native input setter not found')
  act(() => {
    nativeInputSetter.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

describe('SearchSettings — explicit-commit debounced save', () => {
  /**
   * Move focus to the input and then away from it (React binds onBlur to the
   * delegated focusout; jsdom fires the native blur/focusout pair on .blur()).
   */
  function blurInput(input: HTMLInputElement) {
    act(() => {
      input.focus()
    })
    act(() => {
      input.blur()
    })
  }

  it('saves the API key only after the explicit commit (blur), through the 500 ms debounce', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '' })

    typeInto(apiKeyInput(), 'sk-test')
    // Keystrokes NEVER schedule a save: the stored key is invisible while the
    // field is masked/empty, so autosaving per keystroke would persist a
    // half-typed fragment over the real key.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()

    // The blur commit is the single point where a key edit becomes saveable;
    // from there it flows through the normal 500 ms debounce.
    blurInput(apiKeyInput())
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })
    expect(spies.updateSearchSettings).toHaveBeenCalledTimes(1)
    expect(spies.updateSearchSettings).toHaveBeenCalledWith({
      provider: 'tavily',
      api_key: 'sk-test',
      base_url: '',
    })
  })

  it('commits the API key draft on Enter without a blur', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '' })

    const input = apiKeyInput()
    typeInto(input, 'sk-test')
    act(() => {
      input.dispatchEvent(
        new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }),
      )
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })
    expect(spies.updateSearchSettings).toHaveBeenCalledTimes(1)
    expect(spies.updateSearchSettings).toHaveBeenCalledWith({
      provider: 'tavily',
      api_key: 'sk-test',
      base_url: '',
    })
  })

  it('never persists an uncommitted half-typed API key on unmount', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '***configured***' })

    // The user focuses the (empty-rendering, masked) key field and types a
    // fragment, then closes the dialog without ever leaving the field — no
    // blur, no Enter. The stored key must survive untouched.
    const input = apiKeyInput()
    act(() => {
      input.focus()
    })
    typeInto(input, 'sk-tes')
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()

    act(() => {
      root.unmount()
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000)
    })
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()
  })

  it('blur without an edit commits nothing over a masked stored key', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '***configured***' })

    // Focus clears the input for a fresh value; leaving without typing must
    // not schedule a save (an empty draft maps back to the masked sentinel,
    // which would only re-send the existing state anyway).
    blurInput(apiKeyInput())
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000)
    })
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()
  })

  it('flushes a committed pending edit on unmount instead of discarding it', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '' })

    typeInto(apiKeyInput(), 'sk-test')
    blurInput(apiKeyInput())
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()

    // Close the settings dialog BEFORE the debounce window elapses — the
    // committed edit must be flushed, not cancelled (a cancelled edit is
    // lost with no error surfaced anywhere).
    act(() => {
      root.unmount()
    })

    expect(spies.updateSearchSettings).toHaveBeenCalledTimes(1)
    expect(spies.updateSearchSettings).toHaveBeenCalledWith({
      provider: 'tavily',
      api_key: 'sk-test',
      base_url: '',
    })

    // The abandoned timer must not produce a duplicate save afterwards.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })
    expect(spies.updateSearchSettings).toHaveBeenCalledTimes(1)
  })

  it('does not fire a save on unmount when nothing is pending', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '' })

    act(() => {
      root.unmount()
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()
  })
})

describe('SearchSettings — SearXNG instance URL', () => {
  /** Blur + focus pair for the explicit-commit inputs (see the sibling helper). */
  function blurInput(input: HTMLInputElement) {
    act(() => {
      input.focus()
    })
    act(() => {
      input.blur()
    })
  }

  it('renders the instance-URL input only for the searxng provider', async () => {
    await renderSearchSettings({ provider: 'searxng', api_key: '', base_url: 'http://10.0.0.5:8888' })
    expect(searxngBaseUrlInput().value).toBe('http://10.0.0.5:8888')

    // The panel remounts per render call in this suite; assert the absence
    // for a key-bearing provider with a fresh mount.
    container.remove()
    container = document.createElement('div')
    document.body.appendChild(container)
    await renderSearchSettings({ provider: 'tavily', api_key: '' })
    expect(() => searxngBaseUrlInput()).toThrow()
  })

  it('saves the instance URL only after the explicit commit (blur), through the 500 ms debounce', async () => {
    await renderSearchSettings({ provider: 'searxng', api_key: '', base_url: '' })

    typeInto(searxngBaseUrlInput(), 'http://10.0.0.5:8888')
    // Keystrokes never schedule a save — a half-typed URL must not be
    // autosaved and rejected by the backend validation mid-typing.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()

    blurInput(searxngBaseUrlInput())
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })
    expect(spies.updateSearchSettings).toHaveBeenCalledTimes(1)
    expect(spies.updateSearchSettings).toHaveBeenCalledWith({
      provider: 'searxng',
      api_key: '',
      base_url: 'http://10.0.0.5:8888',
    })
  })

  it('never persists an uncommitted half-typed instance URL on unmount', async () => {
    await renderSearchSettings({ provider: 'searxng', api_key: '', base_url: '' })

    const input = searxngBaseUrlInput()
    act(() => {
      input.focus()
    })
    typeInto(input, 'http://10.0.0.')
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()

    act(() => {
      root.unmount()
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000)
    })
    expect(spies.updateSearchSettings).not.toHaveBeenCalled()
  })

  it('de-verboses the instance-URL note into one sentence plus the hint affordance', async () => {
    await renderSearchSettings({ provider: 'searxng', api_key: '', base_url: 'http://10.0.0.5:8888' })

    const note = [...container.querySelectorAll('p')].find((p) =>
      p.textContent?.includes('URL of your self-hosted SearXNG instance'),
    )
    expect(note).toBeDefined()
    expect(note!.textContent).toBe('URL of your self-hosted SearXNG instance')
    expect(note!.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
    // The JSON-output requirement moved into the hover tooltip, not the page.
    expect(container.textContent).not.toContain('JSON output')
  })
})

describe('SearchSettings — provider guidance copy', () => {
  it('warns when the best-effort DuckDuckGo provider is selected', async () => {
    await renderSearchSettings({ provider: 'duckduckgo', api_key: '' })
    const text = container.textContent ?? ''
    expect(text).toContain('best-effort')
    expect(text).toContain('anti-bot')
    expect(text).toContain('API-backed provider')
  })

  it('states the API-backed recommendation without the DDG warning for API providers', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '' })
    const text = container.textContent ?? ''
    // The recommendation is always present...
    expect(text).toContain('Recommended: an API-backed provider')
    // ...but the DDG-specific warning only renders for duckduckgo.
    expect(text).not.toContain('best-effort scraper')
  })
})

describe('SearchSettings — section heading', () => {
  it('renders the picker under the shared section heading: Globe icon + Web Search Provider', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '' })

    const heading = [...container.querySelectorAll('label')].find((el) =>
      (el.textContent ?? '').includes('Web Search Provider'),
    )
    expect(heading).toBeTruthy()
    // Shared settings-heading idiom — a muted lucide icon next to
    // text-sm font-medium text (see "Default Model" in LLMSettings and
    // the section headers in SettingsModal; the Globe is the same web
    // glyph "HTTP Proxy" carries). The old variant was a bare
    // text-xs text-muted-foreground label with no icon.
    expect(heading!.querySelector('svg.lucide-globe')).not.toBeNull()
    expect(heading!.className).toContain('flex items-center gap-2')
    expect(heading!.className).toContain('text-sm font-medium')
    expect(heading!.className).not.toContain('text-xs')
  })
})

describe('SearchSettings — tab composition (indexing block first)', () => {
  it('renders the Indexing section above the Web Search Provider section in the shared stack', async () => {
    await renderSearchSettings({ provider: 'tavily', api_key: '' })

    // The Indexing section header (master toggle, exclude-glob editor,
    // policy toggles, and the moved vector-index controls) renders first.
    const indexingHeader = [...container.querySelectorAll('span')].find(
      (s) => s.textContent === 'Indexing',
    )
    expect(indexingHeader).toBeDefined()

    const providerHeading = [...container.querySelectorAll('label')].find((el) =>
      (el.textContent ?? '').includes('Web Search Provider'),
    )
    expect(providerHeading).toBeDefined()

    // DOM order pins the placement contract: indexing before the provider.
    expect(
      indexingHeader!.compareDocumentPosition(providerHeading!) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    // The provider section sits as a direct block in the same tab stack —
    // the vertical rhythm alone separates it from the Indexing section,
    // with no divider wrapper in between.
    const providerSection = container.querySelector<HTMLElement>(
      '[data-testid="web-search-provider-settings"]',
    )
    expect(providerSection).not.toBeNull()
    expect(providerSection!.parentElement).toBe(indexingHeader!.closest('div.space-y-6'))
  })
})

describe('SearchSettings settings search', () => {
  // The modal's provider flags: the indexing rows' units gate on
  // indexingEnabled, so the flag mirrors the mocked config's enabled policy
  // (the mock carries no vector_index block — the resolved default is on).
  const FLAGS: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }
  const INDEXING_OFF: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: false, indexingEnabled: false, webviewGpuAvailable: false, modelProfilesEnabled: false }

  /** Render the tab inside the settings search provider, as the modal does. */
  async function renderInSearch(
    query: string,
    search: SearchPayload,
    flags: SettingsSearchFlags = FLAGS,
  ) {
    spies.getConfig.mockResolvedValue({ search: { base_url: '', ...search } })
    await act(async () => {
      root.render(
        <SettingsSearchProvider query={query} units={SETTINGS_SEARCH_UNITS} flags={flags}>
          <SearchSettings />
        </SettingsSearchProvider>,
      )
    })
  }

  it('"indexing" leaves the Indexing block and hides the provider block and the unmatched rows', async () => {
    await renderInSearch('indexing', { provider: 'tavily', api_key: '' })

    const text = container.textContent ?? ''
    // The block's header and master toggle survive (search:indexing)…
    expect(text).toContain('Indexing enabled')
    // …while its unmatched inner rows and the whole web-search block go.
    expect(text).not.toContain('Index Git submodules')
    expect(text).not.toContain('Vector Index')
    expect(text).not.toContain('Web Search Provider')
    expect(text).not.toContain('API Key')
  })

  it('"gitignore" leaves only the Respect .gitignore row while indexing is on', async () => {
    await renderInSearch('gitignore', { provider: 'tavily', api_key: '' })

    const text = container.textContent ?? ''
    // The row's unit matches and the policy renders it…
    expect(text).toContain('Respect .gitignore')
    // …while the master toggle (an unmatched sibling unit) and the other
    // rows stay hidden, as does the whole web-search block.
    expect(text).not.toContain('Indexing enabled')
    expect(text).not.toContain('Index Git submodules')
    expect(text).not.toContain('Vector Index')
    expect(text).not.toContain('Web Search Provider')
  })

  it('"gitignore" with indexing off reaches no unit, so nothing renders', async () => {
    // The rows live under the master switch's policy.enabled guard and the
    // corpus gates mirror it: with the gate closed the query matches no
    // unit at all, so every block is filtered out — the modal's "No
    // settings match" empty state replaces the tab instead of a blank
    // Search tab.
    await renderInSearch('gitignore', { provider: 'tavily', api_key: '' }, INDEXING_OFF)

    const text = container.textContent ?? ''
    expect(text).not.toContain('Indexing enabled')
    expect(text).not.toContain('Respect .gitignore')
    expect(text).not.toContain('Index Git submodules')
    expect(text).not.toContain('Vector Index')
    expect(text).not.toContain('Web Search Provider')
  })

  it('a provider-name query leaves only the Web Search Provider block', async () => {
    await renderInSearch('tavily', { provider: 'tavily', api_key: '' })

    const text = container.textContent ?? ''
    // The block's heading and its matched picker row survive…
    expect(text).toContain('Web Search Provider')
    // …while the API-key row (an unmatched sibling unit) and the whole
    // Indexing block are filtered out.
    expect(text).not.toContain('API Key')
    expect(text).not.toContain('Indexing enabled')
  })

  it('an empty query renders the original full tab', async () => {
    await renderInSearch('', { provider: 'tavily', api_key: '' })

    const text = container.textContent ?? ''
    expect(text).toContain('Indexing enabled')
    expect(text).toContain('Index Git submodules')
    expect(text).toContain('Vector Index')
    expect(text).toContain('Web Search Provider')
    expect(text).toContain('API Key')
  })
})
