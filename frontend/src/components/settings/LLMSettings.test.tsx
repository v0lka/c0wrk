// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// Radix popper positioning (autoUpdate) observes the trigger/content with
// ResizeObserver, which jsdom does not provide.
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

const mocks = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateLLMConfig: vi.fn(),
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

import { LLMSettings } from './LLMSettings'
import { TooltipProvider } from '@/components/ui/tooltip'
import { useProxyDraftStore } from '@/stores/proxyDraftStore'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { SettingsSearchProvider } from './search/SettingsSearchContext'
import { SETTINGS_SEARCH_UNITS } from './search/settingsSearchUnits'
import type { SettingsSearchFlags } from '@/lib/settingsSearch'

let container: HTMLDivElement
let root: Root

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
    await Promise.resolve()
  })
}

function makeConfig(overrides?: { openai_compatible?: Record<string, { api_key: string; base_url: string; models: string[] }> }) {
  return {
    loaded: true,
    llm: {
      auto_retry_max_seconds: 3600,
      default_model: 'anthropic/claude-sonnet',
      anthropic: { api_key: 'sk', models: ['claude-sonnet'] },
      openai_compatible: overrides?.openai_compatible ?? {
        lmstudio: { api_key: '', base_url: 'http://localhost:1234', models: ['glm-5.3'] },
      },
    },
  }
}

beforeEach(() => {
  vi.clearAllMocks()
  mocks.updateLLMConfig.mockResolvedValue(undefined)
  mocks.getConfig.mockResolvedValue(makeConfig())
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  document.body.innerHTML = ''
})

/** The default-model picker's trigger button (first button in the panel). */
function defaultModelTrigger(): HTMLButtonElement {
  const btn = container.querySelector('button[aria-label="Default model"]') as HTMLButtonElement | null
  expect(btn).not.toBeNull()
  return btn!
}

/** Radix's DropdownMenuTrigger toggles on `pointerdown`, not `click`. */
async function openDefaultPicker(): Promise<void> {
  act(() => {
    defaultModelTrigger().dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
  })
  await act(async () => {
    await new Promise((r) => setTimeout(r, 10))
  })
}

describe('LLMSettings default-model picker (shared ModelPickerMenu)', () => {
  it('renders the shared picker showing the current default, not the old Combobox', async () => {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()

    const trigger = defaultModelTrigger()
    // The trigger shows the bare model name of the composite default.
    expect(trigger.textContent).toContain('claude-sonnet')
    // The old "— Select a default model —" Combobox placeholder is gone.
    expect(container.textContent).not.toContain('Select a default model')
    // The description is one laconic sentence trailed by the "?" affordance;
    // the enabled-in-a-provider requirement lives in its tooltip.
    expect(container.textContent).toContain('Used for every request without a per-message model override')
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })

  it('lists provider-grouped models and picks one by composite id', async () => {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()

    await openDefaultPicker()

    const menu = document.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    // Provider group headers are rendered for both providers.
    expect(menu!.textContent).toContain('Anthropic')
    expect(menu!.textContent).toContain('lmstudio')
    // The "Default" option is hidden in the settings context (the picker IS
    // the default — a "use the default" entry would be self-referential).
    expect(menu!.textContent).not.toContain('Defaultactive')

    // Pick the lmstudio model — the menu item whose text is glm-5.3.
    const glmItem = Array.from(
      menu!.querySelectorAll<HTMLElement>('[role="menuitem"]'),
    ).find((b) => b.textContent?.includes('glm-5.3'))
    expect(glmItem).toBeDefined()
    act(() => {
      glmItem!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    // The trigger now shows the newly picked bare name…
    expect(defaultModelTrigger().textContent).toContain('glm-5.3')
    // …and the config save path fired with the composite selector.
    await vi.waitFor(() => {
      const last = mocks.updateLLMConfig.mock.calls[mocks.updateLLMConfig.mock.calls.length - 1]
      expect(last?.[0]?.default_model).toBe('lmstudio/glm-5.3')
    })
  })

  it('portals the opened menu to <body> through Radix (issue #71: escapes the dialog transform/overflow)', async () => {
    // The previous hand-rolled menu portaled INTO the settings dialog so it
    // stayed interactive under the modal body lock — but DialogContent's
    // centering `transform` then became the containing block for its
    // `position: fixed`, displacing and clipping it (issue #71). Radix's
    // DismissableLayer instead portals to <body> (escaping any transformed or
    // overflow-hidden ancestor) while still counting as "inside" the dialog.
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()

    // First interaction with the freshly-mounted panel: open the picker.
    await openDefaultPicker()

    const menu = document.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    expect(container.contains(menu)).toBe(false)
    expect(document.body.contains(menu)).toBe(true)
  })
})

describe('LLMSettings section order', () => {
  /** Renders the panel and returns the panel container. */
  async function renderPanel(): Promise<void> {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  it('places Add compatible provider directly after the default-model field, above the provider lists', async () => {
    await renderPanel()

    const buttons = Array.from(container.querySelectorAll('button'))
    const addBtn = buttons.find(
      (b) => (b.textContent ?? '').trim() === 'Add compatible provider',
    )
    expect(addBtn).toBeDefined()

    const defaultTrigger = container.querySelector('button[aria-label="Default model"]')
    expect(defaultTrigger).not.toBeNull()

    // Rendered AFTER the default-model picker (the "after the default-model
    // picker" requirement)…
    expect(
      defaultTrigger!.compareDocumentPosition(addBtn!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    // …and BEFORE the first provider accordion (Anthropic is a fixed provider
    // present in the mocked config) — i.e. it no longer trails the lists.
    const anthropicAccordion = buttons.find((b) =>
      /^Anthropic\d+ models? enabled$/.test((b.textContent ?? '').trim()),
    )
    expect(anthropicAccordion).toBeDefined()
    expect(
      addBtn!.compareDocumentPosition(anthropicAccordion!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
  })

  it('opens the add-provider form in place, still above the provider lists', async () => {
    await renderPanel()

    const addBtn = Array.from(container.querySelectorAll('button')).find(
      (b) => (b.textContent ?? '').trim() === 'Add compatible provider',
    )
    expect(addBtn).toBeDefined()

    await act(async () => {
      addBtn!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    const form = container.querySelector('h4')
    expect(form?.textContent).toBe('New compatible provider')
  })
})

// --- Compatible-provider grouping ---

describe('LLMSettings compatible-provider grouping', () => {
  async function renderPanel(): Promise<void> {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  /** The accordion header button whose label is exactly `name` (plus the
   *  enabled-models counter). */
  function headerFor(name: string): HTMLButtonElement | undefined {
    return Array.from(container.querySelectorAll('button')).find((b) =>
      new RegExp(`^${name}\\d+ models? enabled$`).test((b.textContent ?? '').trim()),
    )
  }

  it('gathers each transport type under its heading; labels carry no transport prefix', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'lmstudio/glm-5.3',
        anthropic: { api_key: 'sk', models: [] },
        openai_compatible: {
          lmstudio: { api_key: '', base_url: 'http://localhost:1234', models: ['glm-5.3'] },
        },
        anthropic_compatible: {
          'my-proxy': { api_key: 'k', base_url: 'https://proxy.example.com', models: ['sonnet-x'] },
        },
      },
    })
    await renderPanel()

    // One heading per transport; the old per-accordion prefixes are gone.
    expect(container.textContent).toContain('OpenAI-compatible providers')
    expect(container.textContent).toContain('Anthropic-compatible providers')
    expect(container.textContent).not.toContain('OpenAI Compatible:')
    expect(container.textContent).not.toContain('Anthropic Compatible:')

    expect(headerFor('lmstudio')).toBeDefined()
    expect(headerFor('my-proxy')).toBeDefined()
  })

  it('renders no heading for a transport with no providers', async () => {
    await renderPanel()

    expect(container.textContent).toContain('OpenAI-compatible providers')
    expect(container.textContent).not.toContain('Anthropic-compatible providers')
  })
})

// --- Per-provider TLS pin gate (ADR-054) ---

describe('LLMSettings TLS pin proxy gate', () => {
  const pin = 'k3J9vQ1Z0mF7hD2xS8pL4wR6tY5uI3oP1aE9cX0bN7g='

  beforeEach(() => {
    useProxyDraftStore.setState({ active: null })
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      proxy: { enabled: false, url: '', bypass_list: [], tls_cert_dir: '' },
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'lmstudio/glm-5.3',
        anthropic: { api_key: 'sk', models: [] },
        openai_compatible: {
          lmstudio: {
            api_key: 'k',
            base_url: 'http://localhost:1234',
            models: ['glm-5.3'],
            tls_fingerprint: pin,
          },
        },
      },
    })
  })

  async function renderSettings() {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  /**
   * Expand the compatible provider's accordion so its form is mounted, then
   * open the Advanced settings section so the pin field is mounted too (the
   * section ships collapsed by default; the guard skips a DOM with no form
   * mounted).
   */
  async function expandProvider() {
    const header = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('lmstudio'),
    )
    expect(header).toBeDefined()
    await act(async () => {
      header!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    const advancedTrigger = container.querySelector<HTMLButtonElement>('[data-slot="collapsible-trigger"]')
    if (advancedTrigger) {
      await act(async () => {
        advancedTrigger.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      })
      await flush()
    }
  }

  function fingerprintInput(): HTMLInputElement | null {
    return container.querySelector('input[placeholder*="SPKI DER"]')
  }

  function getButton(): HTMLButtonElement | null {
    const buttons = Array.from(container.querySelectorAll('button'))
    return (buttons.find((b) => b.textContent?.trim() === 'Get') as HTMLButtonElement) ?? null
  }

  it('shows an enabled pin section when no proxy is configured', async () => {
    await renderSettings()
    await expandProvider()

    expect(fingerprintInput()).not.toBeNull()
    expect(fingerprintInput()?.value).toBe(pin)
    expect(fingerprintInput()?.disabled).toBe(false)
    expect(getButton()?.disabled).toBe(false)
  })

  // The whole point of the draft store: the General tab toggles the proxy and
  // an ALREADY-MOUNTED LLM tab must react, with no dialog reload and no extra
  // config read (a re-read would be stale behind the 800 ms debounce, and
  // would contend with the proxy rebuild).
  it('disables the pin section when the proxy is toggled on elsewhere, without re-reading the config', async () => {
    await renderSettings()
    await expandProvider()
    expect(fingerprintInput()?.disabled).toBe(false)
    const readsBefore = mocks.getConfig.mock.calls.length

    await act(async () => {
      useProxyDraftStore.getState().setActive(true)
    })
    await flush()

    expect(fingerprintInput()?.disabled).toBe(true)
    expect(getButton()?.disabled).toBe(true)
    // The gated state's one-line explanation renders, with the full
    // remediation behind the trailing "?" affordance's tooltip.
    expect(container.textContent).toContain('Unavailable while the proxy dials for this host')
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
    expect(mocks.getConfig.mock.calls.length).toBe(readsBefore)
  })

  it('re-enables the pin section when the proxy is turned back off', async () => {
    await renderSettings()
    await expandProvider()

    await act(async () => { useProxyDraftStore.getState().setActive(true) })
    await flush()
    expect(fingerprintInput()?.disabled).toBe(true)

    await act(async () => { useProxyDraftStore.getState().setActive(false) })
    await flush()
    expect(fingerprintInput()?.disabled).toBe(false)
    // The persisted pin was preserved throughout and re-arms.
    expect(fingerprintInput()?.value).toBe(pin)
  })

  it('starts disabled when the loaded config already has an effective proxy', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      proxy: { enabled: true, url: 'http://proxy.lan:3128', bypass_list: [], tls_cert_dir: '' },
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'lmstudio/glm-5.3',
        anthropic: { api_key: 'sk', models: [] },
        openai_compatible: {
          lmstudio: { api_key: 'k', base_url: 'http://localhost:1234', models: ['glm-5.3'], tls_fingerprint: pin },
        },
      },
    })

    await renderSettings()
    await expandProvider()

    expect(fingerprintInput()?.disabled).toBe(true)
    expect(getButton()?.disabled).toBe(true)
  })

  it('shows no pin section for the fixed anthropic provider', async () => {
    await renderSettings()
    const header = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('Anthropic') && !b.textContent?.includes('Compatible'),
    )
    expect(header).toBeDefined()
    await act(async () => {
      header!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    // Open Advanced settings, where the compatible form's pin block lives.
    await act(async () => {
      container
        .querySelector<HTMLButtonElement>('[data-slot="collapsible-trigger"]')!
        .dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    // Only the compatible provider's form carries a pin: the fixed one has
    // no base_url and talks to a vendor endpoint with a public certificate.
    const inputs = container.querySelectorAll('input[placeholder*="SPKI DER"]')
    expect(inputs).toHaveLength(0)
    expect(container.textContent).not.toContain('Pin TLS certificate')
  })
})

// --- Auto-retry interval ---

describe('LLMSettings auto-retry interval', () => {
  beforeEach(() => {
    useProxyDraftStore.setState({ active: null })
  })

  async function renderSettings() {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  /** Expand the provider accordion whose header mentions `name`. */
  async function expandProvider(name: string) {
    const header = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes(name),
    )
    expect(header).toBeDefined()
    await act(async () => {
      header!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()
  }

  /**
   * The form's Advanced settings section (which houses the auto-retry field)
   * ships collapsed by default; open it so the field is mounted.
   */
  async function expandAdvanced() {
    const trigger = container.querySelector<HTMLButtonElement>('[data-slot="collapsible-trigger"]')
    expect(trigger).not.toBeNull()
    await act(async () => {
      trigger!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()
  }

  it('renders the field with the persisted interval for a compatible provider', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      proxy: { enabled: false, url: '', bypass_list: [], tls_cert_dir: '' },
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'lmstudio/glm-5.3',
        anthropic: { api_key: 'sk', models: [] },
        openai_compatible: {
          lmstudio: {
            api_key: 'k',
            base_url: 'http://localhost:1234',
            models: ['glm-5.3'],
            auto_retry_seconds: 30,
          },
        },
      },
    })

    await renderSettings()
    await expandProvider('lmstudio')
    await expandAdvanced()

    const input = container.querySelector<HTMLInputElement>('input[aria-label="Auto-retry interval"]')
    expect(input).not.toBeNull()
    // The value from GetConfig is displayed.
    expect(input?.value).toBe('30')
    expect(container.textContent).toContain('Auto-retry interval')
  })

  it('shows the default-off field for fixed Anthropic without endpoint or TLS settings', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      proxy: { enabled: false, url: '', bypass_list: [], tls_cert_dir: '' },
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'lmstudio/glm-5.3',
        anthropic: { api_key: 'sk', models: ['glm-5.3'] },
        openai_compatible: {
          lmstudio: { api_key: 'k', base_url: 'http://localhost:1234', models: [] },
        },
      },
    })

    await renderSettings()
    await expandProvider('Anthropic')
    await expandAdvanced()

    expect(container.querySelector<HTMLInputElement>('input[aria-label="Auto-retry interval"]')?.value).toBe('0')
    expect(container.textContent).not.toContain('Base URL')
    expect(container.textContent).not.toContain('Pin TLS certificate')
  })

  // End-to-end through the real form: picking a preset writes the draft and
  // the debounced save carries the interval in the compatible map.
  it('saves an explicit 0 through the form into the compatible map', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      proxy: { enabled: false, url: '', bypass_list: [], tls_cert_dir: '' },
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'lmstudio/glm-5.3',
        anthropic: { api_key: 'sk', models: [] },
        openai_compatible: {
          lmstudio: {
            api_key: 'k',
            base_url: 'http://localhost:1234',
            models: ['glm-5.3'],
            auto_retry_seconds: 120,
          },
        },
      },
    })

    await renderSettings()
    await expandProvider('lmstudio')
    await expandAdvanced()

    const input = container.querySelector<HTMLInputElement>('input[aria-label="Auto-retry interval"]')
    expect(input?.value).toBe('120')

    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
    await act(async () => {
      setter!.call(input!, '0')
      input!.dispatchEvent(new Event('input', { bubbles: true }))
      input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
      await Promise.resolve()
      await Promise.resolve()
    })

    await vi.waitFor(() => {
      const last = mocks.updateLLMConfig.mock.calls[mocks.updateLLMConfig.mock.calls.length - 1]
      const compatible = last?.[0]?.openai_compatible as Record<string, { auto_retry_seconds?: number }> | undefined
      expect(compatible?.lmstudio?.auto_retry_seconds).toBe(0)
      // An omitted fixed interval remains omitted, not an explicit zero.
      const fixed = last?.[0]?.anthropic
      expect(fixed).not.toHaveProperty('auto_retry_seconds')
    })
  })

  // The fixed path through the same chain: an explicitly set interval is
  // saved into the fixed anthropic entry, not only the compatible map.
  it('saves an edited interval through the form into the fixed anthropic entry', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      proxy: { enabled: false, url: '', bypass_list: [], tls_cert_dir: '' },
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/claude-sonnet',
        anthropic: { api_key: 'sk', models: ['claude-sonnet'] },
        openai_compatible: {
          lmstudio: { api_key: 'k', base_url: 'http://localhost:1234', models: [] },
        },
      },
    })

    await renderSettings()
    await expandProvider('Anthropic')
    await expandAdvanced()

    const input = container.querySelector<HTMLInputElement>('input[aria-label="Auto-retry interval"]')
    expect(input?.value).toBe('0')

    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
    await act(async () => {
      setter!.call(input!, '30')
      input!.dispatchEvent(new Event('input', { bubbles: true }))
      input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
      await Promise.resolve()
      await Promise.resolve()
    })

    await vi.waitFor(() => {
      const last = mocks.updateLLMConfig.mock.calls[mocks.updateLLMConfig.mock.calls.length - 1]
      const fixed = last?.[0]?.anthropic as Record<string, unknown> | undefined
      expect(fixed?.auto_retry_seconds).toBe(30)
    })
  })

  // The subscription branch is derived from the loaded auth_mode at this
  // level (not an injected prop): saving must keep working with the OAuth
  // auth section mounted above the form.
  it('saves the chatgpt interval while the OAuth branch is active', async () => {
    mocks.getConfig.mockResolvedValue({
      loaded: true,
      proxy: { enabled: false, url: '', bypass_list: [], tls_cert_dir: '' },
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'chatgpt/gpt-5',
        anthropic: { api_key: 'sk', models: [] },
        chatgpt: { api_key: '', models: ['gpt-5'], auth_mode: 'oauth', auto_retry_seconds: 30 },
        openai_compatible: {
          lmstudio: { api_key: 'k', base_url: 'http://localhost:1234', models: [] },
        },
      },
    })

    await renderSettings()
    await expandProvider('ChatGPT')
    await expandAdvanced()

    const input = container.querySelector<HTMLInputElement>('input[aria-label="Auto-retry interval"]')
    expect(input?.value).toBe('30')

    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
    await act(async () => {
      setter!.call(input!, '60')
      input!.dispatchEvent(new Event('input', { bubbles: true }))
      input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
      await Promise.resolve()
      await Promise.resolve()
    })

    await vi.waitFor(() => {
      const last = mocks.updateLLMConfig.mock.calls[mocks.updateLLMConfig.mock.calls.length - 1]
      const fixed = last?.[0]?.chatgpt as Record<string, unknown> | undefined
      expect(fixed?.auto_retry_seconds).toBe(60)
    })
  })
})

describe('LLMSettings — Embedded LLM block placement', () => {
  beforeEach(() => {
    // The gate-ON view: this describe pins the block's placement, which only
    // exists while the experimental switch is on (its default is OFF).
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
    mocks.getConfig.mockResolvedValue(makeConfig())
  })

  afterEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: false })
    })
  })

  async function renderSettings() {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  // The embedded local model LEADS the provider section: running fully local is
  // the primary offering, so "+ Add compatible provider" — the escape hatch for
  // a remote endpoint — sits BELOW it, and the accordions an added provider
  // turns into follow in turn. The default-model field stays above both.
  it('renders "+ Add compatible provider" after the gated blocks (Embedded, Service models)', async () => {
    await renderSettings()

    const embeddedBlock = container.querySelector('[data-testid="embedded-llm-settings"]')
    expect(embeddedBlock).not.toBeNull()
    expect(embeddedBlock!.textContent).toContain('Embedded LLM')

    // The service-models override block (ADR-131) rides the same gate and
    // sits directly below the embedded one, above the add-provider action.
    const serviceBlock = container.querySelector('[data-testid="service-models-settings"]')
    expect(serviceBlock).not.toBeNull()

    // While its form is closed the button is the add-provider block's only
    // child, so the block is the button's parent.
    const addButton = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('Add compatible provider'),
    )
    expect(addButton).toBeDefined()
    const addBlock = addButton!.parentElement
    expect(addBlock).not.toBeNull()

    // The gated blocks lead, with only the default-model field above them.
    expect(embeddedBlock!.previousElementSibling?.textContent).toContain('Default Model')
    expect(embeddedBlock!.nextElementSibling).toBe(serviceBlock)
    expect(serviceBlock!.nextElementSibling).toBe(addBlock)

    // …and the provider accordions still follow the add-provider block, in order.
    expect(addBlock!.nextElementSibling?.textContent).toContain('Anthropic')
  })
})

// The Settings default-model picker builds its list from the DRAFT provider
// configs (`allEnabledModels`), which include the backend-owned
// `openai_compatible.embedded` record the install generates. That record's key
// is an internal identifier, so the entry must read as provider "Embedded" /
// model "Bonsai 2 27B" while the value saved stays the composite
// `embedded/Bonsai 2 27B` (specs/domains/embedded-llm.md).
describe('LLMSettings — embedded model in the default-model picker', () => {
  // The gate-ON view: the experimental switch is the embedded surfaces'
  // frontend availability gate and its default is OFF, so these tests turn it
  // on explicitly and restore the default afterwards.
  beforeEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
  })

  afterEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: false })
    })
  })

  function embeddedConfig() {
    return {
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'embedded/Bonsai 2 27B',
        anthropic: { api_key: 'sk', models: ['claude-sonnet'] },
        openai_compatible: {
          embedded: {
            api_key: '',
            base_url: 'http://127.0.0.1:52341/v1',
            models: ['Bonsai 2 27B'],
          },
        },
      },
    }
  }

  async function renderPanel(): Promise<void> {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  it('reads the entry as provider "Embedded" / model "Bonsai 2 27B"', async () => {
    mocks.getConfig.mockResolvedValue(embeddedConfig())
    await renderPanel()

    // The trigger shows the bare name of the composite default, whole.
    expect(defaultModelTrigger().textContent).toContain('Bonsai 2 27B')

    await openDefaultPicker()

    const menu = document.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    const groups = Array.from(menu!.querySelectorAll('[role="group"]'))
    expect(groups.map((g) => g.getAttribute('aria-label'))).toContain('Embedded')

    const embeddedGroup = groups.find((g) => g.getAttribute('aria-label') === 'Embedded')!
    expect(embeddedGroup.textContent).toContain('Bonsai 2 27B')
    // Case-sensitive: the raw config key is never what the user reads, and the
    // composite selector is never displayed.
    expect(embeddedGroup.textContent).not.toContain('embedded')
    expect(menu!.textContent).not.toContain('embedded/')
  })

  it('saves the composite id when the embedded model is picked', async () => {
    mocks.getConfig.mockResolvedValue(embeddedConfig())
    await renderPanel()
    await openDefaultPicker()

    const menu = document.querySelector('[role="menu"]')!
    const item = Array.from(menu.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((b) =>
      b.textContent?.includes('Bonsai 2 27B'),
    )
    expect(item).toBeDefined()
    act(() => {
      item!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    await vi.waitFor(() => {
      const last = mocks.updateLLMConfig.mock.calls[mocks.updateLLMConfig.mock.calls.length - 1]
      expect(last?.[0]?.default_model).toBe('embedded/Bonsai 2 27B')
    })
  })
})

// The experimental switch is the embedded local model's FRONTEND availability
// gate: with it off the Settings block is not mounted and the model's entries
// stay out of the default-model picker, while the rest of the section is
// untouched. Backend RPCs stay ungated — the gate hides the surfaces, it does
// not disable the subsystem.
describe('LLMSettings — the experimental gate hides the embedded surfaces', () => {
  beforeEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
    })
  })

  afterEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: false })
    })
  })

  function gateConfig() {
    return {
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/claude-sonnet',
        anthropic: { api_key: 'sk', models: ['claude-sonnet'] },
        openai_compatible: {
          lmstudio: { api_key: '', base_url: 'http://localhost:1234', models: ['glm-5.3'] },
          embedded: {
            api_key: '',
            base_url: 'http://127.0.0.1:52341/v1',
            models: ['Bonsai 2 27B'],
          },
        },
      },
    }
  }

  async function renderPanel(): Promise<void> {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  it('does not mount the EmbeddedLLMSettings block', async () => {
    mocks.getConfig.mockResolvedValue(gateConfig())
    await renderPanel()

    expect(container.querySelector('[data-testid="embedded-llm-settings"]')).toBeNull()
    // The rest of the section is untouched.
    expect(defaultModelTrigger()).not.toBeNull()
  })

  it('drops the embedded model from the default-model picker but keeps other providers', async () => {
    mocks.getConfig.mockResolvedValue(gateConfig())
    await renderPanel()
    await openDefaultPicker()

    const menu = document.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    expect(menu!.textContent).not.toContain('Bonsai 2 27B')
    const groups = Array.from(menu!.querySelectorAll('[role="group"]'))
    expect(groups.map((g) => g.getAttribute('aria-label'))).not.toContain('Embedded')
    expect(menu!.textContent).toContain('glm-5.3')
  })

  it('reveals the block and the picker entry live once the switch is on', async () => {
    mocks.getConfig.mockResolvedValue(gateConfig())
    await renderPanel()

    expect(container.querySelector('[data-testid="embedded-llm-settings"]')).toBeNull()

    act(() => {
      useExperimentalStore.setState({ enabled: true })
    })
    await flush()

    // The block mounts without a remount of the section…
    expect(container.querySelector('[data-testid="embedded-llm-settings"]')).not.toBeNull()
    // …and the picker lists the embedded model again.
    await openDefaultPicker()
    const menu = document.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    expect(menu!.textContent).toContain('Bonsai 2 27B')
  })
})

// The generated `openai_compatible.embedded` record is backend-owned: it is
// regenerated from embedded_llm on every load and save, so an accordion for it
// would offer edits that are silently discarded. It must stay out of the
// compatible-provider list while its model remains selectable as the default.
describe('LLMSettings — the backend-owned embedded provider is not user-editable', () => {
  // The gate-ON view: the picker assertions below need the embedded surfaces
  // available (the experimental switch's default is OFF).
  beforeEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
  })

  afterEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: false })
    })
  })

  function configWithEmbedded() {
    return {
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/claude-sonnet',
        anthropic: { api_key: 'sk', models: ['claude-sonnet'] },
        openai_compatible: {
          embedded: {
            api_key: '',
            base_url: 'http://127.0.0.1:52341/v1',
            models: ['Bonsai 2 27B'],
          },
          // A real user provider, so the assertions prove the filtering is
          // selective rather than the whole compatible list being empty.
          lmstudio: { api_key: '', base_url: 'http://localhost:1234', models: ['glm-5.3'] },
        },
      },
    }
  }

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

  async function renderPanel(): Promise<void> {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  function clickButton(text: string): void {
    const btn = Array.from(container.querySelectorAll('button')).find(
      (b) => (b.textContent ?? '').trim() === text,
    )
    expect(btn, `no button labelled ${JSON.stringify(text)}`).toBeDefined()
    act(() => {
      btn!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
  }

  it('renders an accordion for a user provider but not for "embedded"', async () => {
    mocks.getConfig.mockResolvedValue(configWithEmbedded())
    await renderPanel()

    // The transport lives once on the group heading; an accordion's label is
    // just the provider name.
    expect(container.textContent).toContain('OpenAI-compatible providers')
    const headerFor = (name: string) =>
      Array.from(container.querySelectorAll('button')).find((b) =>
        new RegExp(`^${name}\\d+ models? enabled$`).test((b.textContent ?? '').trim()),
      )
    expect(headerFor('lmstudio')).toBeDefined()
    // The backend-owned record still renders no accordion.
    expect(headerFor('embedded')).toBeUndefined()
  })

  it('still lists the embedded model in the default-model picker', async () => {
    mocks.getConfig.mockResolvedValue(configWithEmbedded())
    await renderPanel()
    await openDefaultPicker()

    const menu = document.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    expect(menu!.textContent).toContain('Bonsai 2 27B')
  })

  it('omits "embedded" from the saved openai_compatible map', async () => {
    mocks.getConfig.mockResolvedValue(configWithEmbedded())
    await renderPanel()
    await openDefaultPicker()

    // Switching the default re-sends the whole draft; the backend-owned key
    // must not travel in it, while the user provider survives.
    const menu = document.querySelector('[role="menu"]')!
    const item = Array.from(menu.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((b) =>
      b.textContent?.includes('glm-5.3'),
    )
    expect(item).toBeDefined()
    act(() => {
      item!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    await vi.waitFor(() => {
      expect(mocks.updateLLMConfig).toHaveBeenCalled()
    })
    const payload = mocks.updateLLMConfig.mock.calls[
      mocks.updateLLMConfig.mock.calls.length - 1
    ]?.[0]
    expect(Object.keys(payload.openai_compatible)).toEqual(['lmstudio'])
    expect(payload.default_model).toBe('lmstudio/glm-5.3')
  })

  // The name is reserved STATICALLY: while the model is not installed there is
  // no `embedded` record to collide with, so a uniqueness check derived from
  // the loaded providers would let a user create one — and the next
  // SyncEmbeddedProvider would silently delete it.
  it('rejects "embedded" as a new provider name when the model is not installed', async () => {
    mocks.getConfig.mockResolvedValue(makeConfig())
    await renderPanel()

    clickButton('Add compatible provider')
    await flush()

    const nameInput = container.querySelector<HTMLInputElement>(
      'input[placeholder="e.g. deepseek"]',
    )
    expect(nameInput).not.toBeNull()
    typeInto(nameInput!, 'embedded')
    await flush()

    clickButton('Add Provider')
    await flush()

    expect(container.textContent).toContain('"embedded" is a reserved name.')
    expect(mocks.updateLLMConfig).not.toHaveBeenCalled()
  })
})

// The service-models override block (ADR-131) rides the SAME experimental
// gate as the embedded surfaces: while the switch is off the backend adapter
// drops llm.service_models from every BuilderConfig, so the block must not
// mount — it would advertise pins that resolve nothing. Gate on, the block
// mounts as a collapsed-by-default collapsible shell next to the embedded one.
describe('LLMSettings — the experimental gate hides the service-models block', () => {
  function gateConfig() {
    return {
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/claude-sonnet',
        anthropic: { api_key: 'sk', models: ['claude-sonnet'] },
        service_models: { judge: 'anthropic/claude-3-haiku' },
      },
    }
  }

  async function renderPanel(): Promise<void> {
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  afterEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: false })
    })
  })

  it('gate off: does not mount the ServiceModelsSettings block', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
    })
    mocks.getConfig.mockResolvedValue(gateConfig())
    await renderPanel()

    expect(container.querySelector('[data-testid="service-models-settings"]')).toBeNull()
    // The rest of the section is untouched.
    expect(defaultModelTrigger()).not.toBeNull()
  })

  it('gate on: mounts the block collapsed next to the embedded one', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
    mocks.getConfig.mockResolvedValue(gateConfig())
    await renderPanel()

    expect(container.querySelector('[data-testid="service-models-settings"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="embedded-llm-settings"]')).not.toBeNull()
    // Collapsed by default: the toggle is present, the rows are not.
    expect(container.querySelector('[data-testid="service-models-toggle"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="service-model-row-judge"]')).toBeNull()
    // The experimental-surface marker: the header carries the flask glyph
    // next to the title (the block rides the SAME master switch as the
    // embedded one above). It is a superscript annotation — small, raised,
    // theme green — not a block icon.
    const flask = container
      .querySelector('[data-testid="service-models-toggle"]')
      ?.querySelector('svg.lucide-flask-conical')
    expect(flask).not.toBeNull()
    expect(flask!.getAttribute('class')).toContain('text-success')
    expect(flask!.getAttribute('class')).toContain('h-3 w-3')
    expect(flask!.getAttribute('class')).toContain('self-start')
  })
})

describe('LLMSettings settings search', () => {
  // The corpus gates the embedded/service-model units on the experimental
  // flag, and the section's render gate reads the STORE — the modal derives
  // both from the same switch, so the tests keep the two in lockstep.
  const OFF: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, linuxHost: false, modelProfilesEnabled: false }
  const ON: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, linuxHost: false, modelProfilesEnabled: false }

  async function renderInSearch(query: string, flags: SettingsSearchFlags, config = makeConfig()) {
    mocks.getConfig.mockResolvedValue(config)
    await act(async () => {
      root.render(
        <TooltipProvider>
          <SettingsSearchProvider query={query} units={SETTINGS_SEARCH_UNITS} flags={flags}>
            <LLMSettings />
          </SettingsSearchProvider>
        </TooltipProvider>,
      )
    })
    await flush()
  }

  it('"anthropic" leaves the fixed Anthropic accordion and hides the unmatched sections', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
    })
    await renderInSearch('anthropic', OFF)

    // The matched fixed provider accordion survives…
    expect(container.textContent).toContain('Anthropic')
    // …while the default-model section and the compatible-provider group
    // heading are filtered out (the empty anthropic-compatible group
    // renders nothing by design).
    expect(container.textContent).not.toContain('Default Model')
    expect(container.textContent).not.toContain('OpenAI-compatible providers')
  })

  it('"embedded" reveals the embedded section only while the experimental switch is on', async () => {
    // Switch off: the corpus unit is unreachable, so the query matches
    // nothing inside the section — and the render gate agrees.
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
    })
    await renderInSearch('embedded', OFF)
    expect(container.querySelector('[data-testid="embedded-llm-settings"]')).toBeNull()

    // Switch on: the double gate opens and the section renders.
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
    await renderInSearch('embedded', ON)
    expect(container.querySelector('[data-testid="embedded-llm-settings"]')).not.toBeNull()
    // The unmatched Default Model section stays hidden.
    expect(container.textContent).not.toContain('Default Model')
  })

  it('an empty query renders the original full section', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
    await renderInSearch('', ON)

    expect(container.textContent).toContain('Default Model')
    expect(container.querySelector('[data-testid="embedded-llm-settings"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="service-models-settings"]')).not.toBeNull()
    expect(container.textContent).toContain('Anthropic')
    expect(container.textContent).toContain('OpenAI-compatible providers')
  })

  it('a transport query on an empty group leaves the Add button as the reachable residual', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
    })
    // A fresh install: no compatible providers of either transport.
    await renderInSearch('openai-compatible', OFF, makeConfig({ openai_compatible: {} }))

    // The llm:openai-compatible-providers unit matches, but the group
    // renders nothing by design (a heading over an empty list is noise).
    // The Add-compatible-provider button — no corpus unit, never filtered —
    // is the section's creation affordance, so the matched tab never
    // renders blank; the heading appears once the first provider exists.
    expect(container.textContent).toContain('Add compatible provider')
    expect(container.textContent).not.toContain('OpenAI-compatible providers')
    expect(container.textContent).not.toContain('Default Model')
  })

  it('a "kimi" query with a legacy compatible Kimi leaves the Add button (the fixed accordion is filtered)', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
    })
    // A pre-rename config: kimi lives in the openai_compatible map, so the
    // fixed Kimi accordion is suppressed and the record's accordion renders
    // under the compatible group instead.
    await renderInSearch(
      'kimi',
      OFF,
      makeConfig({ openai_compatible: { kimi: { api_key: '', base_url: 'http://localhost:1234', models: [] } } }),
    )

    // The llm:provider-kimi unit matches, but the fixed accordion is
    // filtered by the legacy rule and the record's accordion sits under
    // the compatible group, whose unit this query does not reach. The Add
    // button is the residual — one heading (or a cleared query) away.
    expect(container.textContent).toContain('Add compatible provider')
    expect(container.textContent).not.toContain('Kimi')
    expect(container.textContent).not.toContain('OpenAI-compatible providers')
    expect(container.textContent).not.toContain('Default Model')
  })

  afterEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: false })
    })
  })
})
