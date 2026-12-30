// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const spies = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateProxySettings: vi.fn<(req: unknown) => Promise<void>>(),
}))

vi.mock('@/api/config', () => ({
  getConfig: spies.getConfig,
  updateProxySettings: spies.updateProxySettings,
}))

import { ProxySettings } from './ProxySettings'
import { useProxyDraftStore } from '@/stores/proxyDraftStore'
import { SettingsSearchProvider } from './search/SettingsSearchContext'
import { SETTINGS_SEARCH_UNITS } from './search/settingsSearchUnits'
import type { SettingsSearchFlags } from '@/lib/settingsSearch'

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  vi.clearAllMocks()
  vi.useFakeTimers()
  spies.updateProxySettings.mockResolvedValue(undefined)
  useProxyDraftStore.setState({ active: null })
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

type ProxyPayload = { enabled: boolean; url: string; bypass_list: string[]; tls_cert_dir: string }

async function renderProxySettings(proxy: ProxyPayload) {
  spies.getConfig.mockResolvedValue({ proxy })
  await act(async () => {
    root.render(<ProxySettings />)
  })
}

/** The "Use proxy" master toggle. */
function enabledToggle(): HTMLInputElement {
  const input = container.querySelector('input[type="checkbox"]')
  if (!input) throw new Error('proxy enabled toggle not found')
  return input as HTMLInputElement
}

/** The proxy URL text input (only rendered while the proxy is enabled). */
function urlInput(): HTMLInputElement {
  const input = container.querySelector('input[placeholder^="http://user"]')
  if (!input) throw new Error('proxy URL input not found')
  return input as HTMLInputElement
}

/** Click a checkbox the way React sees it (native click → synthetic change). */
function toggle(input: HTMLInputElement) {
  act(() => {
    input.click()
  })
}

/**
 * Type into a controlled input. React tracks the previous value on the DOM
 * node, so the native setter has to be used or the synthetic change event is
 * suppressed as a no-op (the repo idiom, see ModelConfigDialog.test).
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

describe('ProxySettings → proxyDraftStore', () => {
  it('publishes the effective proxy state on load', async () => {
    await renderProxySettings({ enabled: true, url: 'http://proxy.lan:3128', bypass_list: [], tls_cert_dir: '' })
    expect(useProxyDraftStore.getState().active).toBe(true)
  })

  it('publishes false for an enabled-but-empty proxy URL on load', async () => {
    await renderProxySettings({ enabled: true, url: '', bypass_list: [], tls_cert_dir: '' })
    expect(useProxyDraftStore.getState().active).toBe(false)
  })

  // The LLM tab must see the change even if the user switches tabs inside
  // the 800 ms debounce window, so publishing cannot wait for the save.
  it('publishes synchronously, without waiting for the debounced save', async () => {
    await renderProxySettings({ enabled: false, url: 'http://proxy.lan:3128', bypass_list: [], tls_cert_dir: '' })
    expect(useProxyDraftStore.getState().active).toBe(false)

    toggle(enabledToggle())

    // No timer has fired yet: the backend has NOT been told.
    expect(spies.updateProxySettings).not.toHaveBeenCalled()
    // ...but the store already reflects the user's action.
    expect(useProxyDraftStore.getState().active).toBe(true)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(800)
    })
    expect(spies.updateProxySettings).toHaveBeenCalledTimes(1)
    expect(useProxyDraftStore.getState().active).toBe(true)
  })

  it('publishes false when the proxy is switched off', async () => {
    await renderProxySettings({ enabled: true, url: 'http://proxy.lan:3128', bypass_list: [], tls_cert_dir: '' })
    toggle(enabledToggle())
    expect(useProxyDraftStore.getState().active).toBe(false)
  })

  // Clearing the URL makes an enabled proxy dial directly, which re-arms the
  // pin — the store has to follow.
  it('publishes false when the URL is cleared on an enabled proxy', async () => {
    await renderProxySettings({ enabled: true, url: 'http://proxy.lan:3128', bypass_list: [], tls_cert_dir: '' })
    expect(useProxyDraftStore.getState().active).toBe(true)

    typeInto(urlInput(), '')
    expect(useProxyDraftStore.getState().active).toBe(false)

    typeInto(urlInput(), 'http://proxy.lan:3128')
    expect(useProxyDraftStore.getState().active).toBe(true)
  })

  // The bypass-list description is de-verbosed: the always-visible text is
  // the one-line digest; the wildcard/defaults explanation lives behind the
  // "?" affordance (the tooltip itself is not opened here — hover plumbing
  // is SettingHint.test.tsx's domain).
  it('renders the bypass digest with the hint affordance, not the inline details', async () => {
    await renderProxySettings({ enabled: true, url: 'http://proxy.lan:3128', bypass_list: ['localhost'], tls_cert_dir: '' })
    expect(container.textContent).toContain('Comma-separated hosts that bypass the proxy')
    expect(container.textContent).not.toContain('Supports wildcards')
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })

  // The backend keeps the persisted URL only when the incoming value equals
  // the EXACT mask GetConfig served (UpdateProxySettings); a partially
  // edited masked URL would be stored verbatim, turning the asterisks into
  // the real password. The field shows the mask as-is, so the warning must
  // tell the operator to re-type the whole URL — the same contract the
  // per-provider proxy field documents (ADR-179).
  it('warns that the masked URL must be re-entered in full', async () => {
    await renderProxySettings({ enabled: true, url: 'http://user:%2A%2A%2A@proxy.lan:3128', bypass_list: ['localhost'], tls_cert_dir: '' })
    expect(container.querySelector('[data-testid="proxy-mask-warning"]')).not.toBeNull()
    expect(container.textContent).toContain('re-type the whole URL')

    typeInto(urlInput(), 'http://user:real-secret@proxy.lan:3128')
    expect(container.querySelector('[data-testid="proxy-mask-warning"]')).toBeNull()
  })

  it('does not warn while the URL carries no credential mask', async () => {
    await renderProxySettings({ enabled: true, url: 'http://proxy.lan:3128', bypass_list: ['localhost'], tls_cert_dir: '' })
    expect(container.querySelector('[data-testid="proxy-mask-warning"]')).toBeNull()
  })
})

describe('ProxySettings settings search', () => {
  // The modal's provider flags: neither gate applies to the proxy units, so
  // the plain values keep the corpus fully available.
  const FLAGS: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }

  /** Render the form inside the settings search provider, as the modal does. */
  async function renderInSearch(query: string, proxy: ProxyPayload) {
    spies.getConfig.mockResolvedValue({ proxy })
    await act(async () => {
      root.render(
        <SettingsSearchProvider query={query} units={SETTINGS_SEARCH_UNITS} flags={FLAGS}>
          <ProxySettings />
        </SettingsSearchProvider>,
      )
    })
  }

  const ENABLED_PROXY: ProxyPayload = {
    enabled: true,
    url: 'http://proxy.lan:3128',
    bypass_list: ['localhost'],
    tls_cert_dir: '',
  }

  it('"bypass" leaves only the Bypass List row of an enabled proxy', async () => {
    await renderInSearch('bypass', ENABLED_PROXY)

    const text = container.textContent ?? ''
    expect(text).toContain('Bypass List')
    // Every other row is filtered out: the master toggle and the two
    // sibling detail rows.
    expect(text).not.toContain('Use proxy')
    expect(text).not.toContain('Proxy URL')
    expect(text).not.toContain('TLS Certificate Directory')
  })

  it('a query cannot lift a row past its functional visibility: "bypass" on a disabled proxy renders no rows', async () => {
    await renderInSearch('bypass', { ...ENABLED_PROXY, enabled: false })

    // The bypass row stays under config.enabled — the search gate
    // intersects, it does not replace.
    const text = container.textContent ?? ''
    expect(text).not.toContain('Bypass List')
    expect(text).not.toContain('Use proxy')
  })

  it('a query reaching nothing hides every row', async () => {
    await renderInSearch('zzzzz', ENABLED_PROXY)

    const text = container.textContent ?? ''
    expect(text).not.toContain('Use proxy')
    expect(text).not.toContain('Bypass List')
    expect(text).not.toContain('Proxy URL')
    expect(text).not.toContain('TLS Certificate Directory')
  })

  it('an empty query renders the original full form', async () => {
    await renderInSearch('', ENABLED_PROXY)

    const text = container.textContent ?? ''
    expect(text).toContain('Use proxy')
    expect(text).toContain('Proxy URL')
    expect(text).toContain('Bypass List')
    expect(text).toContain('TLS Certificate Directory')
  })
})
