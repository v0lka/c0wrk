// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { withVirtualTimers } from '@/test/virtualTime'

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
  getChatGPTAuthStatus: vi.fn(),
  startChatGPTSignIn: vi.fn(),
  cancelChatGPTSignIn: vi.fn(),
  signOutChatGPT: vi.fn(),
  getChatGPTModelPreset: vi.fn(),
  fetchChatGPTModels: vi.fn(),
  onChatGPTAuthState: vi.fn(),
  onChatGPTAuthStateUnsubscribe: vi.fn(),
  getKimiAuthStatus: vi.fn(),
  startKimiSignIn: vi.fn(),
  cancelKimiSignIn: vi.fn(),
  signOutKimi: vi.fn(),
  getKimiModelPreset: vi.fn(),
  fetchKimiModels: vi.fn(),
  onKimiAuthState: vi.fn(),
  onKimiAuthStateUnsubscribe: vi.fn(),
}))

vi.mock('@/api/config', () => ({
  getConfig: mocks.getConfig,
  updateLLMConfig: mocks.updateLLMConfig,
  MASKED_API_KEY: '***configured***',
}))
vi.mock('@/hooks/useConfigData', () => ({ invalidateConfigCache: mocks.invalidateConfigCache }))
// The auth RPC surface is spied; the pure normalizers stay actual — the
// config records' auth_mode/auth_region normalization is load-bearing.
vi.mock('@/api/auth', async () => {
  const actual = await vi.importActual<typeof import('@/api/auth')>('@/api/auth')
  return {
    ...actual,
    getChatGPTAuthStatus: mocks.getChatGPTAuthStatus,
    startChatGPTSignIn: mocks.startChatGPTSignIn,
    cancelChatGPTSignIn: mocks.cancelChatGPTSignIn,
    signOutChatGPT: mocks.signOutChatGPT,
    getChatGPTModelPreset: mocks.getChatGPTModelPreset,
    fetchChatGPTModels: mocks.fetchChatGPTModels,
    onChatGPTAuthState: mocks.onChatGPTAuthState,
    getKimiAuthStatus: mocks.getKimiAuthStatus,
    startKimiSignIn: mocks.startKimiSignIn,
    cancelKimiSignIn: mocks.cancelKimiSignIn,
    signOutKimi: mocks.signOutKimi,
    getKimiModelPreset: mocks.getKimiModelPreset,
    fetchKimiModels: mocks.fetchKimiModels,
    onKimiAuthState: mocks.onKimiAuthState,
  }
})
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
      anthropic: { anthropic: { api_key: 'sk', models: ['claude-sonnet'] } },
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
  await withVirtualTimers(() => {
  }, 10)
}

/**
 * Opens the add-form's Type dropdown (`aria-label="Type"`) and picks the
 * option labelled exactly `label`. The Combobox is a Radix dropdown: the
 * trigger toggles on `pointerdown`, the portaled items fire on `click`.
 */
async function pickAddType(label: string): Promise<void> {
  const trigger = container.querySelector('button[aria-label="Type"]')
  expect(trigger, 'no Type combobox trigger').not.toBeNull()
  await act(async () => {
    trigger!.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
  })
  const option = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')).find(
    (o) => (o.textContent ?? '').trim() === label,
  )
  expect(option, `no Type option labelled ${JSON.stringify(label)}`).toBeDefined()
  await act(async () => {
    option!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
  await flush()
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

  it('places Add Provider directly after the default-model field, above the provider lists', async () => {
    await renderPanel()

    const buttons = Array.from(container.querySelectorAll('button'))
    const addBtn = buttons.find(
      (b) => (b.textContent ?? '').trim() === 'Add Provider',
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
      (b) => (b.textContent ?? '').trim() === 'Add Provider',
    )
    expect(addBtn).toBeDefined()

    await act(async () => {
      addBtn!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    // The form opens on the default type: the OpenAI-compatible section.
    const form = container.querySelector('h4')
    expect(form?.textContent).toBe('New OpenAI-compatible provider')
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
        anthropic: { anthropic: { api_key: 'sk', models: [] } },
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

// --- Multi-instance typed providers ---

describe('LLMSettings multi-instance typed providers', () => {
  beforeEach(() => {
    useProxyDraftStore.setState({ active: null })
    mocks.getChatGPTAuthStatus.mockResolvedValue({ signed_in: false, mode: 'oauth', in_flight: false })
    mocks.getChatGPTModelPreset.mockResolvedValue({ models: [] })
    mocks.getKimiAuthStatus.mockResolvedValue({ signed_in: false, mode: 'oauth', in_flight: false })
    mocks.getKimiModelPreset.mockResolvedValue({ models: [] })
    mocks.onChatGPTAuthState.mockReturnValue(mocks.onChatGPTAuthStateUnsubscribe)
    mocks.onKimiAuthState.mockReturnValue(mocks.onKimiAuthStateUnsubscribe)
  })

  async function renderPanel(config?: unknown): Promise<void> {
    mocks.getConfig.mockResolvedValue(config ?? makeConfig())
    await act(async () => {
      root.render(
        <TooltipProvider>
          <LLMSettings />
        </TooltipProvider>,
      )
    })
    await flush()
  }

  /** The accordion header button whose label is exactly `label` (plus the
   *  enabled-models counter). */
  function headerFor(label: string): HTMLButtonElement | undefined {
    return Array.from(container.querySelectorAll('button')).find((b) =>
      new RegExp(`^${label.replace(/[()]/g, '\\$&')}\\d+ models? enabled$`).test((b.textContent ?? '').trim()),
    )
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

  it('renders one accordion per instance of a typed family under its group heading', async () => {
    await renderPanel({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: '',
        chatgpt: {
          chatgpt: { api_key: '', models: [], auth_mode: 'api_key' },
          work: { api_key: '', models: ['gpt-5'], auth_mode: 'oauth' },
        },
        openai_compatible: {},
      },
    })

    // One heading for the family; two accordions for its two instances.
    expect(container.textContent).toContain('ChatGPT')
    expect(headerFor('ChatGPT')).toBeDefined()
    expect(headerFor('work')).toBeDefined()

    // Expand both: the auth selector mounts with the instance's body, and
    // each instance carries its OWN flow (two independent selectors).
    for (const header of [headerFor('ChatGPT'), headerFor('work')]) {
      await act(async () => {
        header!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      })
      await flush()
    }
    expect(container.querySelectorAll('button[aria-label="ChatGPT authentication mode"]')).toHaveLength(2)
    // No kimi instances: no kimi accordion, no kimi auth controls.
    expect(container.querySelectorAll('button[aria-label="Kimi authentication mode"]')).toHaveLength(0)
  })

  it('adds a named instance of a typed family through its own Add provider action', async () => {
    await renderPanel({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/claude-sonnet',
        anthropic: { anthropic: { api_key: 'sk', models: ['claude-sonnet'] } },
        chatgpt: { chatgpt: { api_key: '', models: [] } },
        openai_compatible: {},
      },
    })

    clickButton('Add Provider')
    await flush()
    await pickAddType('ChatGPT')

    // The typed form: a name only — no API key input, no transport selector,
    // no base URL. A typed instance's endpoint family IS its section, and
    // authentication is configured afterwards in the accordion.
    expect(container.querySelector('h4')?.textContent).toBe('New ChatGPT provider')
    expect(container.textContent).not.toContain('API type')
    // Scoped to the form itself: the EXISTING providers' accordions do
    // carry "API Key" fields, the add form must not.
    const typedForm = container.querySelector('h4')!.closest('div.rounded-lg')
    expect(typedForm?.textContent).not.toContain('API Key')
    expect(typedForm?.querySelector('input[type="password"]')).toBeNull()
    expect(container.textContent).not.toContain('Base URL')

    const nameInput = container.querySelector<HTMLInputElement>('input[placeholder="e.g. work"]')
    expect(nameInput).not.toBeNull()
    typeInto(nameInput!, 'work')
    await flush()
    clickButton('Add Provider')
    await flush()

    // The new instance renders immediately under the family's group. The
    // accordion header is the bare instance name — the family heading
    // above carries the type.
    expect(headerFor('work')).toBeDefined()

    // The structural save carries the typed map with BOTH instances — the
    // replacement semantics make the map authoritative.
    await vi.waitFor(() => {
      expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
      const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, Record<string, Record<string, unknown>>>
      expect(Object.keys(req.chatgpt ?? {}).sort()).toEqual(['chatgpt', 'work'])
      expect(req.chatgpt?.work).toEqual({ api_key: '', models: [] })
      // Typed entries carry no base_url / TLS pin.
      expect(req.chatgpt?.work).not.toHaveProperty('base_url')
      expect(req.chatgpt?.work).not.toHaveProperty('tls_fingerprint')
    })
  })

  it('deletes one typed instance and keeps its siblings in the replacement map', async () => {
    await renderPanel({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'chatgpt/gpt-5',
        chatgpt: {
          chatgpt: { api_key: '', models: ['gpt-5'], auth_mode: 'api_key' },
          work: { api_key: '', models: [], auth_mode: 'api_key' },
        },
        openai_compatible: {},
      },
    })

    const header = headerFor('work')
    expect(header).toBeDefined()
    const del = header!.querySelector('[role="button"][title="Delete provider"]') as HTMLElement | null
    expect(del).not.toBeNull()
    act(() => {
      del!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    await vi.waitFor(() => {
      expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
      const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, Record<string, Record<string, unknown>>>
      // The surviving instance stays; the deleted one leaves the map.
      expect(Object.keys(req.chatgpt ?? {})).toEqual(['chatgpt'])
    })
    expect(headerFor('work')).toBeUndefined()
    expect(headerFor('ChatGPT')).toBeDefined()
  })

  it('rejects a name already carried by ANY instance — the flat instance namespace is unique', async () => {
    await renderPanel({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/claude-sonnet',
        anthropic: { anthropic: { api_key: 'sk', models: ['claude-sonnet'] } },
        kimi: { kimi: { api_key: '', models: [] } },
        openai_compatible: {},
      },
    })

    clickButton('Add Provider')
    await flush()

    const nameInput = container.querySelector<HTMLInputElement>('input[placeholder="e.g. deepseek"]')
    expect(nameInput).not.toBeNull()
    // "kimi" is carried by the typed kimi instance — taken, whatever section
    // the new provider would land in.
    typeInto(nameInput!, 'kimi')
    await flush()
    clickButton('Add Provider')
    await flush()

    expect(container.textContent).toContain('A provider named "kimi" already exists.')
    expect(mocks.updateLLMConfig).not.toHaveBeenCalled()
  })

  it('keeps the fixed-name reservation for COMPATIBLE adds while typed families take their own id', async () => {
    await renderPanel()

    clickButton('Add Provider')
    await flush()
    const nameInput = container.querySelector<HTMLInputElement>('input[placeholder="e.g. deepseek"]')
    typeInto(nameInput!, 'anthropic')
    await flush()
    clickButton('Add Provider')
    await flush()
    expect(container.textContent).toContain('"anthropic" is a reserved name.')

    // A typed instance MAY carry its own family's id — the legacy migrated
    // record does exactly that. Re-adding it while one exists is still a
    // uniqueness rejection, not a reservation one.
    clickButton('Cancel')
    await flush()
    clickButton('Add Provider')
    await flush()
    await pickAddType('Anthropic')
    const typedInput = container.querySelector<HTMLInputElement>('input[placeholder="e.g. work"]')
    typeInto(typedInput!, 'anthropic')
    await flush()
    clickButton('Add Provider')
    await flush()
    expect(container.textContent).toContain('A provider named "anthropic" already exists.')
    expect(container.textContent).not.toContain('is a reserved name')
  })

  it('a panel re-render does not re-run the auth status RPC or re-arm the event subscription', async () => {
    await renderPanel({
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'chatgpt/gpt-5',
        chatgpt: { main: { api_key: '', models: ['gpt-5'], auth_mode: 'oauth' } },
        openai_compatible: {},
      },
    })

    // Expanding the accordion mounts the instance's auth flow: the status
    // read lands and the auth-state subscription arms.
    const header = headerFor('main')
    expect(header).toBeDefined()
    await act(async () => {
      header!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()
    expect(container.querySelectorAll('button[aria-label="ChatGPT authentication mode"]')).toHaveLength(1)
    const readsAfterMount = mocks.getChatGPTAuthStatus.mock.calls.length
    const subsAfterMount = mocks.onChatGPTAuthState.mock.calls.length
    expect(readsAfterMount).toBeGreaterThan(0)

    // Every LLMSettings re-render (add-form open + keystrokes — the churn
    // any draft edit produces) must leave the auth wiring alone: the
    // beforeSignIn callback identity is stable, so the flow's api memo
    // never changes and no status read or resubscribe fires.
    clickButton('Add Provider')
    await flush()
    await pickAddType('ChatGPT')
    const nameInput = container.querySelector<HTMLInputElement>('input[placeholder="e.g. work"]')
    expect(nameInput).not.toBeNull()
    typeInto(nameInput!, 'w')
    await flush()
    typeInto(nameInput!, 'ork')
    await flush()

    expect(mocks.getChatGPTAuthStatus.mock.calls.length).toBe(readsAfterMount)
    expect(mocks.onChatGPTAuthState.mock.calls.length).toBe(subsAfterMount)
    expect(mocks.onChatGPTAuthStateUnsubscribe).not.toHaveBeenCalled()
  })
})

// --- Add-provider form: one button, Type dropdown ---

describe('LLMSettings add-provider form (one button + Type dropdown)', () => {
  beforeEach(() => {
    useProxyDraftStore.setState({ active: null })
  })

  async function renderPanel(config?: unknown): Promise<void> {
    mocks.getConfig.mockResolvedValue(config ?? makeConfig())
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

  it('renders exactly one Add Provider button while the form is closed — no per-family buttons', async () => {
    await renderPanel()

    const addButtons = Array.from(container.querySelectorAll('button')).filter(
      (b) => (b.textContent ?? '').trim() === 'Add Provider',
    )
    expect(addButtons).toHaveLength(1)
    // The retired per-family / per-transport buttons are gone.
    expect(container.textContent).not.toContain('Add Anthropic provider')
    expect(container.textContent).not.toContain('Add ChatGPT provider')
    expect(container.textContent).not.toContain('Add Kimi provider')
    expect(container.textContent).not.toContain('Add compatible provider')
  })

  it('the Type dropdown offers the five sections and switches the field set', async () => {
    await renderPanel()
    clickButton('Add Provider')
    await flush()

    // Default type: the OpenAI-compatible section — heading and trigger
    // agree, the compatible field set (required Base URL) shows, and the
    // form carries no API Key field (creation fixes type + name only; the
    // key or subscription login is configured afterwards in the accordion).
    expect(container.querySelector('h4')?.textContent).toBe('New OpenAI-compatible provider')
    expect(container.querySelector('button[aria-label="Type"]')?.getAttribute('title')).toBe('OpenAI-compatible')
    expect(container.querySelector<HTMLInputElement>('input[placeholder="http://localhost:1234"]')).not.toBeNull()
    expect(container.querySelector<HTMLInputElement>('input[placeholder="e.g. deepseek"]')).not.toBeNull()
    // Scoped to the form itself (existing accordions carry their own API
    // Key fields): the add form fixes type + name only — authentication is
    // configured afterwards in the created provider's accordion.
    const form = container.querySelector('h4')!.closest('div.rounded-lg')
    expect(form?.textContent).not.toContain('API Key')
    expect(form?.querySelector('input[type="password"]')).toBeNull()

    // Five section entries, in the enumeration order.
    const trigger = container.querySelector('button[aria-label="Type"]')!
    await act(async () => {
      trigger.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    })
    await flush()
    const items = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')).map(
      (o) => (o.textContent ?? '').trim(),
    )
    expect(items).toEqual(['Anthropic', 'ChatGPT', 'Kimi', 'OpenAI-compatible', 'Anthropic-compatible'])

    // Switching to a typed family: the Base URL field is gone (a typed
    // instance's endpoint family IS its section) and the heading follows.
    const option = Array.from(document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')).find(
      (o) => (o.textContent ?? '').trim() === 'Anthropic',
    )
    await act(async () => {
      option!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    await flush()

    expect(container.querySelector('h4')?.textContent).toBe('New Anthropic provider')
    expect(container.textContent).not.toContain('Base URL')
    expect(container.querySelector<HTMLInputElement>('input[placeholder="e.g. work"]')).not.toBeNull()
    const typedForm = container.querySelector('h4')!.closest('div.rounded-lg')
    expect(typedForm?.textContent).not.toContain('API Key')
    expect(typedForm?.querySelector('input[type="password"]')).toBeNull()
  })

  it('requires a Base URL only for the compatible sections', async () => {
    await renderPanel()
    clickButton('Add Provider')
    await flush()

    // OpenAI-compatible (the default): an empty base URL is refused up
    // front — an empty-URL record would persist unusable.
    const nameInput = container.querySelector<HTMLInputElement>('input[placeholder="e.g. deepseek"]')
    expect(nameInput).not.toBeNull()
    typeInto(nameInput!, 'deepseek')
    await flush()
    clickButton('Add Provider')
    await flush()
    expect(container.textContent).toContain('A base URL is required for compatible providers')
    expect(mocks.updateLLMConfig).not.toHaveBeenCalled()

    // Switching the type to a typed family drops the stale error (the rule
    // is section-dependent) and the add goes through with no base URL.
    await pickAddType('Anthropic')
    expect(container.textContent).not.toContain('A base URL is required for compatible providers')
    const typedName = container.querySelector<HTMLInputElement>('input[placeholder="e.g. work"]')
    expect(typedName).not.toBeNull()
    typeInto(typedName!, 'work')
    await flush()
    clickButton('Add Provider')
    await flush()

    await vi.waitFor(() => {
      expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
      const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, Record<string, Record<string, unknown>>>
      expect(Object.keys(req.anthropic ?? {}).sort()).toEqual(['anthropic', 'work'])
    })
  })

  it('creates an OpenAI-compatible provider with its base URL through the new flow', async () => {
    await renderPanel(makeConfig({ openai_compatible: {} }))
    clickButton('Add Provider')
    await flush()

    const nameInput = container.querySelector<HTMLInputElement>('input[placeholder="e.g. deepseek"]')
    expect(nameInput).not.toBeNull()
    typeInto(nameInput!, 'deepseek')
    const urlInput = container.querySelector<HTMLInputElement>('input[placeholder="http://localhost:1234"]')
    expect(urlInput).not.toBeNull()
    typeInto(urlInput!, 'http://localhost:11434/v1')
    await flush()
    clickButton('Add Provider')
    await flush()

    // The record lands in the openai_compatible section and renders under
    // its group heading immediately (auto-expanded).
    await vi.waitFor(() => {
      expect(mocks.updateLLMConfig).toHaveBeenCalledTimes(1)
      const req = mocks.updateLLMConfig.mock.calls[0]![0] as Record<string, Record<string, Record<string, unknown>>>
      expect(req.openai_compatible?.deepseek).toEqual({
        api_key: '',
        models: [],
        base_url: 'http://localhost:11434/v1',
        tls_fingerprint: '',
      })
    })
    expect(container.textContent).toContain('OpenAI-compatible providers')
    expect(container.textContent).toContain('deepseek')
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
        anthropic: { anthropic: { api_key: 'sk', models: [] } },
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
      b.textContent?.includes('lmstudio') && /\d+ models? enabled$/.test((b.textContent ?? '').trim()),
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
        anthropic: { anthropic: { api_key: 'sk', models: [] } },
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
      /^Anthropic\d+ models? enabled$/.test((b.textContent ?? '').trim()),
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
      b.textContent?.includes(name) && /\d+ models? enabled$/.test((b.textContent ?? '').trim()),
    )
    expect(header, `no accordion header for ${name}`).toBeDefined()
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
        anthropic: { anthropic: { api_key: 'sk', models: [] } },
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
        anthropic: { anthropic: { api_key: 'sk', models: ['glm-5.3'] } },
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
        anthropic: { anthropic: { api_key: 'sk', models: [] } },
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
      // An omitted typed interval remains omitted, not an explicit zero.
      const typed = last?.[0]?.anthropic as Record<string, Record<string, unknown>> | undefined
      expect(typed?.anthropic).not.toHaveProperty('auto_retry_seconds')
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
        anthropic: { anthropic: { api_key: 'sk', models: ['claude-sonnet'] } },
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
      const section = last?.[0]?.anthropic as Record<string, Record<string, unknown>> | undefined
      expect(section?.anthropic?.auto_retry_seconds).toBe(30)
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
        anthropic: { anthropic: { api_key: 'sk', models: [] } },
        chatgpt: { chatgpt: { api_key: '', models: ['gpt-5'], auth_mode: 'oauth', auto_retry_seconds: 30 } },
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
      const section = last?.[0]?.chatgpt as Record<string, Record<string, unknown>> | undefined
      expect(section?.chatgpt?.auto_retry_seconds).toBe(60)
    })
  })
})

describe('LLMSettings — gated block placement', () => {
  beforeEach(() => {
    // The gate-ON view: this describe pins the service-models block's
    // placement, which only exists while the experimental switch is on (its
    // default is OFF).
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

  // The service-models override block (ADR-131) rides the experimental gate
  // and sits directly below the default-model field, so "Add Provider" —
  // the escape hatch for a remote endpoint — sits BELOW it, and the
  // accordions an added provider turns into follow in turn.
  it('renders "Add Provider" after the gated Service models block', async () => {
    await renderSettings()

    const serviceBlock = container.querySelector('[data-testid="service-models-settings"]')
    expect(serviceBlock).not.toBeNull()

    // While its form is closed the button is the add-provider block's only
    // child, so the block is the button's parent.
    const addButton = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('Add Provider'),
    )
    expect(addButton).toBeDefined()
    const addBlock = addButton!.parentElement
    expect(addBlock).not.toBeNull()

    // The gated block leads, with only the default-model field above it.
    expect(serviceBlock!.previousElementSibling?.textContent).toContain('Default Model')
    expect(serviceBlock!.nextElementSibling).toBe(addBlock)

    // …and the provider accordions still follow the add-provider block, in order.
    expect(addBlock!.nextElementSibling?.textContent).toContain('Anthropic')
  })
})

// The fixed providers own their top-level config keys, so a user provider
// created under one of their names would collide with them. The name is
// reserved STATICALLY: no loaded record needs to exist for the rejection to
// apply.
describe('LLMSettings — a fixed provider name stays reserved', () => {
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

  it('rejects a fixed provider\'s name as a new provider name', async () => {
    mocks.getConfig.mockResolvedValue(makeConfig())
    await renderPanel()

    clickButton('Add Provider')
    await flush()

    const nameInput = container.querySelector<HTMLInputElement>(
      'input[placeholder="e.g. deepseek"]',
    )
    expect(nameInput).not.toBeNull()
    typeInto(nameInput!, 'anthropic')
    await flush()

    clickButton('Add Provider')
    await flush()

    expect(container.textContent).toContain('"anthropic" is a reserved name.')
    expect(mocks.updateLLMConfig).not.toHaveBeenCalled()
  })
})

// The service-models override block (ADR-131) rides the experimental gate:
// while the switch is off the backend adapter drops llm.service_models from
// every BuilderConfig, so the block must not mount — it would advertise pins
// that resolve nothing. Gate on, the block mounts as a collapsed-by-default
// collapsible shell.
describe('LLMSettings — the experimental gate hides the service-models block', () => {
  function gateConfig() {
    return {
      loaded: true,
      llm: {
        auto_retry_max_seconds: 3600,
        default_model: 'anthropic/claude-sonnet',
        anthropic: { anthropic: { api_key: 'sk', models: ['claude-sonnet'] } },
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

  it('gate on: mounts the block collapsed', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
    mocks.getConfig.mockResolvedValue(gateConfig())
    await renderPanel()

    expect(container.querySelector('[data-testid="service-models-settings"]')).not.toBeNull()
    // Collapsed by default: the toggle is present, the rows are not.
    expect(container.querySelector('[data-testid="service-models-toggle"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="service-model-row-judge"]')).toBeNull()
    // The experimental-surface marker: the header carries the flask glyph
    // next to the title (the block rides the experimental master switch).
    // It is a superscript annotation — small, raised, theme green — not a
    // block icon.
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
  // The corpus gates the service-model unit on the experimental flag, and the
  // section's render gate reads the STORE — the modal derives both from the
  // same switch, so the tests keep the two in lockstep.
  const OFF: SettingsSearchFlags = { experimentalEnabled: false, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }
  const ON: SettingsSearchFlags = { experimentalEnabled: true, webTransport: false, autonomyModeSilent: false, indexingEnabled: true, webviewGpuAvailable: false, modelProfilesEnabled: false }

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

  it('"service models" reveals the gated section only while the experimental switch is on', async () => {
    // Switch off: the corpus unit is unreachable, so the query matches
    // nothing inside the section — and the render gate agrees.
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
    })
    await renderInSearch('service models', OFF)
    expect(container.querySelector('[data-testid="service-models-settings"]')).toBeNull()

    // Switch on: the double gate opens and the section renders.
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
    await renderInSearch('service models', ON)
    expect(container.querySelector('[data-testid="service-models-settings"]')).not.toBeNull()
    // The unmatched Default Model section stays hidden.
    expect(container.textContent).not.toContain('Default Model')
  })

  it('an empty query renders the original full section', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: true, loaded: true })
    })
    await renderInSearch('', ON)

    expect(container.textContent).toContain('Default Model')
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
    // The Add Provider button — no corpus unit, never filtered — is the
    // section's creation affordance, so the matched tab never renders
    // blank; the heading appears once the first provider exists.
    expect(container.textContent).toContain('Add Provider')
    expect(container.textContent).not.toContain('OpenAI-compatible providers')
    expect(container.textContent).not.toContain('Default Model')
  })

  it('a "kimi" query with a compatible Kimi record keeps the Add buttons (no typed instance matches)', async () => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: true })
    })
    // A compatible provider named kimi is an ordinary openai_compatible
    // record: its accordion sits under the compatible group, whose unit
    // this query does not reach, and no typed Kimi instance exists.
    await renderInSearch(
      'kimi',
      OFF,
      makeConfig({ openai_compatible: { kimi: { api_key: '', base_url: 'http://localhost:1234', models: [] } } }),
    )

    // The llm:provider-kimi unit matches the typed Kimi family, but the
    // family carries no instances, so no group renders. The Add Provider
    // button — no corpus unit, never filtered — is the residual: one
    // heading (or a cleared query) away.
    expect(container.textContent).toContain('Add Provider')
    expect(container.textContent).not.toContain('OpenAI-compatible providers')
    expect(container.textContent).not.toContain('Default Model')
    // The compatible record's accordion stays filtered with its group.
    expect(container.textContent).not.toContain('models enabled')
  })

  afterEach(() => {
    act(() => {
      useExperimentalStore.setState({ enabled: false, loaded: false })
    })
  })
})
