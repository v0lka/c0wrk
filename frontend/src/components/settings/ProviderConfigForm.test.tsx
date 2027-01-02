// @vitest-environment jsdom
//
// The per-provider TLS pin section (ADR-054) and the per-provider proxy
// override (ADR-180). Properties that matter most:
//
//  - The pin IS the switch, so the field is always present for a compatible
//    provider and there is no separate toggle checkbox.
//  - The "Get" button is UNCONDITIONAL with respect to the configured pin:
//    it is enabled whether or not a pin exists, sends no pin, and overwrites
//    whatever the field holds. It dials the provider's effective path: the
//    committed draft proxy override rides along, an untouched field omits it
//    (the backend falls back to the persisted override, then the global
//    posture), so the answer is what a working request would verify against.
//  - The proxy field is present for EVERY provider family. It is an
//    explicit-commit field like the API key: an untouched field stays null
//    (the masked persisted value is display-only seed), a committed value
//    applies verbatim, an explicit clear emits ''.

// Radix popper positioning (autoUpdate) observes the trigger/content with
// ResizeObserver, which jsdom does not provide (needed by the preset
// dropdown of the auto-retry EditableCombobox).
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { logger } from '@/lib/logger'
import { createRoot, type Root } from 'react-dom/client'

const spies = vi.hoisted(() => ({
  getProviderTLSCertificate: vi.fn<(req: Record<string, unknown>) => Promise<{ fingerprint: string }>>(),
}))

vi.mock('@/api/config', () => ({
  getProviderTLSCertificate: spies.getProviderTLSCertificate,
  MASKED_API_KEY: '***configured***',
}))

import { ProviderConfigForm } from './ProviderConfigForm'
import type { ProviderSection } from '@/lib/llm-providers'
import type { SubscriptionPresentation } from './providers/ProviderAccordion'
import { withVirtualTimers } from '@/test/virtualTime'

const pin = 'k3J9vQ1Z0mF7hD2xS8pL4wR6tY5uI3oP1aE9cX0bN7g='
const serverPin = 'Zm9vYmFyYmF6cXV1eDEyMzQ1Njc4OWFiY2RlZmdoaT0='

let container: HTMLDivElement
let root: Root
let changes: Array<Record<string, unknown>>

beforeEach(() => {
  vi.clearAllMocks()
  spies.getProviderTLSCertificate.mockResolvedValue({ fingerprint: serverPin })
  changes = []
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  document.body.innerHTML = ''
})

interface RenderOpts {
  subscription?: SubscriptionPresentation
  provider?: string
  baseUrl?: string
  fingerprint?: string
  /** Stored API key for the draft config; defaults to a real 'key'. */
  apiKey?: string
  /** Committed draft proxy override; null/undefined = untouched field. */
  proxyUrl?: string | null
  /** Masked persisted override as GetConfig served it (display seed). */
  persistedProxyMasked?: string
  /** Draft auto-retry interval in seconds; undefined = not carried. */
  autoRetry?: number
  /** Server-published auto-retry upper bound (llm.auto_retry_max_seconds);
   *  omit for the 3600 a healthy backend always publishes. */
  autoRetryMax?: number
  /**
   * The Advanced settings section (auto-retry interval + proxy + TLS pin)
   * ships COLLAPSED by default; tests that touch its fields expand it first
   * (the default), mirroring the user's click on the section header. The
   * collapse behavior itself is tested with expandAdvanced: false.
   */
  expandAdvanced?: boolean
}

function render({
  subscription,
  provider = 'selfhosted',
  baseUrl = 'https://llm.lan:8443/v1',
  fingerprint = '',
  apiKey = 'key',
  proxyUrl = null,
  persistedProxyMasked,
  autoRetry,
  autoRetryMax,
  expandAdvanced = true,
}: RenderOpts = {}) {
  // A fixed family name renders the typed section (no base URL / pin);
  // any other provider is the compatible fixture.
  const section: ProviderSection = (['anthropic', 'chatgpt', 'kimi'] as const).includes(provider as 'anthropic')
    ? (provider as ProviderSection)
    : 'openai_compatible'
  act(() => {
    root.render(
      <ProviderConfigForm
        activeProvider={provider}
        subscription={subscription}
        config={{ api_key: apiKey, base_url: baseUrl, models: [], section, tls_fingerprint: fingerprint, auto_retry_seconds: autoRetry, proxy_url: proxyUrl, persisted_proxy_url_masked: persistedProxyMasked }}
        apiKeyDirty={false}
        hasRequiredCredentials={true}
        modelsLoading={false}
        onConfigChange={(u) => changes.push(u as Record<string, unknown>)}
        onApply={() => {}}
        autoRetryMaxSeconds={autoRetryMax ?? 3600}
      />,
    )
  })
  if (expandAdvanced) {
    // Expand while the fields are not yet mounted: Radix renders the closed
    // content div but strips its children, so the auto-retry input's
    // presence is the real "expanded" signal (it renders for every
    // provider, fixed ones included) — repeated render() calls reuse the
    // component instance, and a blind click would TOGGLE an expanded block
    // back shut.
    const inputMounted = container.querySelector('input[aria-label="Auto-retry interval"]')
    const trigger = container.querySelector<HTMLButtonElement>('[data-slot="collapsible-trigger"]')
    if (trigger && !inputMounted) {
      act(() => {
        trigger.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      })
    }
  }
}

function fingerprintInput(): HTMLInputElement | null {
  return container.querySelector('input[placeholder*="SPKI DER"]')
}

function proxyInput(): HTMLInputElement | null {
  return container.querySelector('input[placeholder^="http://user:password@proxy"]')
}

function getButton(): HTMLButtonElement | null {
  const buttons = Array.from(container.querySelectorAll('button'))
  return (buttons.find((b) => b.textContent?.trim() === 'Get') as HTMLButtonElement) ?? null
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

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
  })
}

describe('ProviderConfigForm TLS section visibility', () => {
  it('is absent for fixed providers', () => {
    for (const provider of ['anthropic', 'chatgpt']) {
      render({ provider, baseUrl: '' })
      expect(fingerprintInput()).toBeNull()
      expect(getButton()).toBeNull()
      // Their Advanced section carries only the auto-retry field: no pin
      // block, no leftover pin title.
      expect(container.textContent).not.toContain('Pin TLS certificate')
    }
  })

  // The pin is the switch: an empty field already means "standard
  // verification", so nothing is gated behind a toggle.
  it('is always present for a compatible provider, pinned or not', () => {
    render({ fingerprint: '' })
    expect(fingerprintInput()).not.toBeNull()
    expect(getButton()).not.toBeNull()

    render({ fingerprint: pin })
    expect(fingerprintInput()?.value).toBe(pin)
    expect(getButton()).not.toBeNull()
  })

  it('renders no toggle checkbox in the form', () => {
    render({ fingerprint: pin })
    expect(container.querySelectorAll('input[type="checkbox"]')).toHaveLength(0)
  })
})

describe('ProviderConfigForm Advanced settings block', () => {
  function collapseTrigger(): HTMLButtonElement | null {
    return container.querySelector<HTMLButtonElement>('[data-slot="collapsible-trigger"]')
  }

  function collapseContent(): HTMLElement | null {
    return container.querySelector<HTMLElement>('[data-slot="collapsible-content"]')
  }

  function retryInput(): HTMLInputElement | null {
    return container.querySelector<HTMLInputElement>('input[aria-label="Auto-retry interval"]')
  }

  // The old "Certificate fingerprint (SPKI, base64)" label is gone; the
  // collapsed section also hides auto-retry and the pin, while Base URL and
  // the API key stay outside on the always-visible path.
  it('titles the section "Advanced settings" and keeps Base URL / API key visible', () => {
    render({ expandAdvanced: false })
    expect(collapseTrigger()?.textContent).toBe('Advanced settings')
    expect(container.textContent).not.toContain('Certificate fingerprint (SPKI, base64)')
    expect(container.textContent).not.toContain('Pin TLS certificate')
    expect(container.querySelector('input[placeholder="http://localhost:1234"]')).not.toBeNull()
    expect(container.querySelector('input[type="password"]')).not.toBeNull()
  })

  // Radix renders the closed content div but strips its children, so
  // "collapsed by default" means the fields are absent from the DOM until
  // the header is clicked — the visual collapse itself is the presentational
  // contract.
  it('is collapsed by default and mounts auto-retry and the pin on expand', async () => {
    render({ fingerprint: pin, expandAdvanced: false })
    expect(collapseContent()?.getAttribute('data-state')).toBe('closed')
    expect(retryInput()).toBeNull()
    expect(fingerprintInput()).toBeNull()

    await act(async () => {
      collapseTrigger()!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(collapseContent()?.getAttribute('data-state')).toBe('open')
    expect(retryInput()).not.toBeNull()
    expect(fingerprintInput()?.value).toBe(pin)
    expect(getButton()).not.toBeNull()
  })

  // The pin block itself is NOT collapsible: a plain field + Get button
  // inside Advanced, titled without the "(optional)" suffix (the pin is the
  // switch — an empty field already means "standard verification").
  it('renders the pin as a plain block titled "Pin TLS certificate"', () => {
    render({ fingerprint: pin })
    expect(container.textContent).toContain('Pin TLS certificate')
    expect(container.textContent).not.toContain('(optional)')
    // Exactly one collapsible trigger — the Advanced settings header; the
    // pin block introduces no nested collapse.
    expect(container.querySelectorAll('[data-slot="collapsible-trigger"]')).toHaveLength(1)
    // The description is one laconic sentence trailed by the "?"
    // affordance; the empty/pin/Get semantics live in its tooltip, not
    // inline.
    expect(container.textContent).toContain('Controls which TLS certificate this provider accepts')
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })
})

describe('ProviderConfigForm pin editing', () => {
  it('emits the typed value', () => {
    render({ fingerprint: '' })
    typeInto(fingerprintInput()!, pin)
    expect(changes).toEqual([{ tls_fingerprint: pin }])
  })

  // Clearing the field is how the override is switched off; nothing else
  // should be emitted alongside it.
  it('emits an explicit empty string when the field is cleared', () => {
    render({ fingerprint: pin })
    typeInto(fingerprintInput()!, '')
    expect(changes).toEqual([{ tls_fingerprint: '' }])
  })
})

describe('ProviderConfigForm Get button', () => {
  it('is enabled whether or not a pin is already set', () => {
    render({ fingerprint: '' })
    expect(getButton()?.disabled).toBe(false)

    render({ fingerprint: pin })
    expect(getButton()?.disabled).toBe(false)
  })

  it('requests the fingerprint with the draft base URL and sends no pin', async () => {
    render({ fingerprint: pin, baseUrl: 'https://draft.lan:8443/v1' })
    await act(async () => {
      getButton()!.click()
    })
    await flush()

    expect(spies.getProviderTLSCertificate).toHaveBeenCalledTimes(1)
    const req = spies.getProviderTLSCertificate.mock.calls[0]![0]
    expect(req).toEqual({ provider: 'selfhosted', base_url: 'https://draft.lan:8443/v1' })
    expect(req).not.toHaveProperty('tls_fingerprint')
    // The untouched proxy field stays absent: the backend probes through the
    // persisted override, itself falling back to the global posture — what a
    // working dial would use.
    expect(req).not.toHaveProperty('proxy_url')
  })

  // The committed draft proxy rides along (ADR-180): the probe dials the same
  // path a working request would.
  it('sends the committed draft proxy override with the probe', async () => {
    render({ fingerprint: pin, proxyUrl: 'socks5://proxy.lan:1080' })
    await act(async () => {
      getButton()!.click()
    })
    await flush()

    const req = spies.getProviderTLSCertificate.mock.calls[0]![0]
    expect(req).toMatchObject({ provider: 'selfhosted', proxy_url: 'socks5://proxy.lan:1080' })
  })

  // "It just takes the current one": an existing pin is replaced, not kept.
  it('overwrites an existing pin with the fetched value', async () => {
    render({ fingerprint: pin })
    await act(async () => {
      getButton()!.click()
    })
    await flush()
    expect(changes).toEqual([{ tls_fingerprint: serverPin }])
  })

  it('fills an empty field with the fetched value', async () => {
    render({ fingerprint: '' })
    await act(async () => {
      getButton()!.click()
    })
    await flush()
    expect(changes).toEqual([{ tls_fingerprint: serverPin }])
  })

  it('is disabled without a base URL', () => {
    render({ baseUrl: '' })
    expect(getButton()?.disabled).toBe(true)
  })

  it('shows the error and emits no change when the fetch fails', async ({ onTestFinished }) => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    onTestFinished(() => logSpy.mockRestore())
    spies.getProviderTLSCertificate.mockRejectedValueOnce(new Error('TLS dial 10.0.0.1:8443: connection refused'))
    render({ fingerprint: pin })

    await act(async () => {
      getButton()!.click()
    })
    await flush()

    expect(changes).toEqual([])
    expect(container.textContent).toContain('connection refused')
    // The component survives and the button is usable again.
    expect(getButton()?.disabled).toBe(false)
    expect(logSpy).toHaveBeenCalledExactlyOnceWith('Get fingerprint failed:', new Error('TLS dial 10.0.0.1:8443: connection refused'))
  })

  it('recovers after a failed attempt', async ({ onTestFinished }) => {
    const logSpy = vi.spyOn(logger, 'error').mockImplementation(() => {})
    onTestFinished(() => logSpy.mockRestore())
    spies.getProviderTLSCertificate.mockRejectedValueOnce(new Error('connection refused'))
    render({ fingerprint: '' })
    await act(async () => { getButton()!.click() })
    await flush()
    expect(container.textContent).toContain('connection refused')

    await act(async () => { getButton()!.click() })
    await flush()
    expect(changes).toEqual([{ tls_fingerprint: serverPin }])
    expect(container.textContent).not.toContain('connection refused')
    expect(logSpy).toHaveBeenCalledExactlyOnceWith('Get fingerprint failed:', new Error('connection refused'))
  })
})

describe('ProviderConfigForm proxy override', () => {
  // ADR-180: the override exists for every provider family — typed ones
  // included — while the pin block stays compatible-only.
  it('renders for every provider family, fixed ones included', () => {
    for (const provider of ['anthropic', 'chatgpt', 'kimi', 'selfhosted']) {
      render({ provider, baseUrl: '' })
      expect(proxyInput()).not.toBeNull()
      expect(container.textContent).toContain('Proxy')
      expect(container.textContent).toContain('Empty = follow the global HTTP proxy')
    }
  })

  it('shows the persisted override in its masked form while untouched', () => {
    const masked = 'http://user:%2A%2A%2A@proxy.lan:3128'
    render({ persistedProxyMasked: masked })
    // Credentials never reach the frontend: the mask is what "configured"
    // looks like, exactly like the global proxy field.
    expect(proxyInput()?.value).toBe(masked)
  })

  // The backend keeps the persisted URL only when the incoming value equals
  // the EXACT mask it was served; a partially edited masked URL would be
  // stored verbatim, turning the asterisks into the real password. The
  // warning tells the operator to re-type the whole URL, and disappears the
  // moment the field holds a full, mask-free value.
  it('warns that masked credentials must be re-entered in full', () => {
    const masked = 'http://user:%2A%2A%2A@proxy.lan:3128'
    render({ persistedProxyMasked: masked })
    expect(container.textContent).toContain('re-type the whole URL')

    const input = proxyInput()!
    act(() => {
      input.focus()
    })
    typeInto(input, 'http://user:real-secret@proxy.lan:3128')
    expect(container.textContent).not.toContain('re-type the whole URL')
  })

  it('warns on literal asterisks typed into the field too', () => {
    render({ proxyUrl: null })
    const input = proxyInput()!
    act(() => {
      input.focus()
    })
    typeInto(input, 'http://user:***@proxy.lan:3128')
    expect(container.textContent).toContain('re-type the whole URL')
  })

  it('an untouched field is a no-op: nothing on blur, nothing emitted', () => {
    const masked = 'http://user:%2A%2A%2A@proxy.lan:3128'
    render({ persistedProxyMasked: masked })
    const input = proxyInput()!
    act(() => {
      input.focus()
    })
    act(() => {
      input.blur()
    })
    // The masked display value never enters the draft record: the untouched
    // field saves the null keep sentinel, not the mask.
    expect(changes).toEqual([])
    expect(proxyInput()?.value).toBe(masked)
  })

  it('keeps keystrokes local: typing never calls onConfigChange', () => {
    render({ proxyUrl: null })
    typeInto(proxyInput()!, 'http://p')
    expect(changes).toEqual([])
    expect(proxyInput()?.value).toBe('http://p')
  })

  it('commits the typed value verbatim on blur and then on Enter', () => {
    render({ proxyUrl: null })
    const input = proxyInput()!
    act(() => {
      input.focus()
    })
    typeInto(input, 'socks5://proxy.lan:1080')
    act(() => {
      input.blur()
    })
    expect(changes).toEqual([{ proxy_url: 'socks5://proxy.lan:1080' }])

    // A second edit commits through Enter without a blur.
    act(() => {
      proxyInput()!.focus()
    })
    typeInto(proxyInput()!, 'http://other.lan:3128')
    act(() => {
      proxyInput()!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    })
    expect(changes).toEqual([
      { proxy_url: 'socks5://proxy.lan:1080' },
      { proxy_url: 'http://other.lan:3128' },
    ])
  })

  it('an explicit clear emits an empty string (back to the global posture)', () => {
    render({ proxyUrl: 'socks5://proxy.lan:1080' })
    const input = proxyInput()!
    act(() => {
      input.focus()
    })
    typeInto(input, '')
    act(() => {
      input.blur()
    })
    expect(changes).toEqual([{ proxy_url: '' }])
  })

  it('an edit reverted to the displayed value commits nothing', () => {
    const masked = 'http://user:%2A%2A%2A@proxy.lan:3128'
    render({ persistedProxyMasked: masked })
    const input = proxyInput()!
    act(() => {
      input.focus()
    })
    typeInto(input, 'http://user:%2A%')
    typeInto(input, masked)
    act(() => {
      input.blur()
    })
    // Equal to the untouched display → no-op; the mask never reaches the
    // record and the field keeps its untouched (keep) semantics.
    expect(changes).toEqual([])
  })

  it('carries no pin gate: the Get button is enabled while the proxy is configured', async () => {
    render({ fingerprint: pin, persistedProxyMasked: 'http://user:%2A%2A%2A@proxy.lan:3128' })
    expect(fingerprintInput()?.disabled).toBe(false)
    expect(getButton()?.disabled).toBe(false)
    // The old gate's explanation is gone; the pin help is the standard one.
    expect(container.textContent).not.toContain('Unavailable while the proxy dials')
    expect(container.textContent).toContain('Controls which TLS certificate this provider accepts')
  })
})

// --- Subscription notice (oauth mode) ---

// The API-key field's oauth-mode notice is de-verbosed: one laconic sentence
// always visible, the details (subscription signs requests, key returns when
// switching back, Fetch models reloads the list) in the "?" tooltip.
describe('ProviderConfigForm subscription notice', () => {
  it('shows one laconic line trailed by the "?" affordance in oauth mode', () => {
    render({
      subscription: { models: [], source: 'preset', providerLabel: 'ChatGPT', liveCatalog: true },
    })

    expect(container.textContent).toContain('The stored API key is unused while subscription sign-in is active')
    // The reload pointer moved into the hover tooltip — no longer inline.
    expect(container.textContent).not.toContain('Press Fetch models to reload')
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
  })
})

// --- Auto-retry interval ---

describe('ProviderConfigForm auto-retry interval', () => {
  function retryInput(): HTMLInputElement | null {
    return container.querySelector<HTMLInputElement>('input[aria-label="Auto-retry interval"]')
  }

  function retryPresetsButton(): HTMLButtonElement | null {
    return container.querySelector<HTMLButtonElement>(
      'button[aria-label="Auto-retry interval presets"]',
    )
  }

  function retryLabel(): string | null {
    const labels = Array.from(container.querySelectorAll('label'))
    return labels.find((l) => l.textContent === 'Auto-retry interval')?.textContent ?? null
  }

  function typeRetry(value: string): void {
    const input = retryInput()
    if (!input) throw new Error('auto-retry input not found')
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

  function pressRetry(key: string): void {
    act(() => {
      retryInput()!.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }))
    })
  }

  async function openRetryPresets(): Promise<void> {
    const btn = retryPresetsButton()
    if (!btn) throw new Error('presets button not found')
    await withVirtualTimers(() => {
      btn.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    }, 10)
  }

  it.each([
    ['anthropic', false], ['chatgpt', false], ['chatgpt', true], ['kimi', false], ['kimi', true],
  ])('renders and edits %s interval with OAuth=%s without opening endpoint controls', (provider, oauth) => {
    render({ provider, baseUrl: '', autoRetry: 30, subscription: oauth ? {
      models: [], source: 'preset', providerLabel: provider, liveCatalog: true,
    } : undefined })
    expect(retryInput()?.value).toBe('30')
    expect(retryInput()?.disabled).toBe(false)
    expect(retryLabel()).toBe('Auto-retry interval')
    // The presets dropdown and the off caption render on the fixed path too.
    expect(retryPresetsButton()).not.toBeNull()
    expect(container.textContent).toContain('auto-resend off')
    expect(fingerprintInput()).toBeNull()
    expect(container.textContent).not.toContain('Base URL')
    expect(container.textContent).not.toContain('Pin TLS certificate')
    typeRetry('0')
    pressRetry('Enter')
    expect(changes).toEqual([{ auto_retry_seconds: 0 }])
  })

  it('renders for a compatible provider with the persisted value from GetConfig', () => {
    render({ autoRetry: 45 })
    expect(retryInput()).not.toBeNull()
    expect(retryInput()?.value).toBe('45')
    expect(retryLabel()).toBe('Auto-retry interval')
  })

  // 0 is a VALID value: it disables the timer, and the field must display
  // it rather than blanking to a placeholder — saving it must emit an
  // EXPLICIT 0 (never undefined, which would keep the persisted interval).
  it('renders 0 as a valid value with the off caption', () => {
    render({ autoRetry: 0 })
    expect(retryInput()?.value).toBe('0')
    expect(container.textContent).toContain('0 = auto-resend off (retry only inside the engine)')
  })

  it('defaults the field to 0 when the config carries no interval', () => {
    render({ autoRetry: undefined })
    expect(retryInput()?.value).toBe('0')
    expect(container.textContent).toContain('0 = auto-resend off (retry only inside the engine)')
  })

  it('shows the unit suffix inside the combobox', () => {
    render({ autoRetry: 30 })
    const wrap = retryInput()?.closest('div')
    expect(wrap).not.toBeNull()
    const unit = Array.from(wrap!.querySelectorAll('span')).find((s) => s.textContent === 's')
    expect(unit).toBeDefined()
  })

  it('offers the presets [0, 5, 10, 30, 60, 120, 300] with the current one marked', async () => {
    render({ autoRetry: 30 })
    await openRetryPresets()

    const menu = document.body.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    for (const p of [0, 5, 10, 30, 60, 120, 300]) {
      expect(menu!.textContent).toContain(String(p))
    }
    const selected = menu!.querySelector<HTMLElement>('[data-selected="true"]')
    expect(selected).not.toBeNull()
    expect(selected!.textContent).toContain('30')
  })

  // Presets are filtered against the server-published bound: a future tighter
  // backend limit must never surface a preset the save would reject wholesale
  // (EditableCombobox clamps only TYPED input — a preset pick is applied
  // verbatim).
  it('filters presets above the server-published max out of the dropdown', async () => {
    render({ autoRetry: 0, autoRetryMax: 120 })
    await openRetryPresets()

    const menu = document.body.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    const offered = Array.from(menu!.querySelectorAll<HTMLElement>('[role="menuitem"]')).map(
      (o) => o.textContent ?? '',
    )
    // 120 survives (inclusive bound), everything above it is gone.
    for (const allowed of ['0', '5', '10', '30', '60', '120']) {
      expect(offered.some((t) => t.trim() === allowed || t.includes(allowed))).toBe(true)
    }
    for (const dropped of ['300']) {
      expect(offered.some((t) => t.includes(dropped))).toBe(false)
    }
    // Picking the highest surviving preset commits it verbatim (in range).
    const item = Array.from(menu!.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((o) =>
      o.textContent?.includes('120'),
    )
    act(() => {
      item!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(changes).toEqual([{ auto_retry_seconds: 120 }])
  })

  // The same clamp on the fixed path: fixed forms always render the presets
  // block, and a regression in the filter here would offer a value the save
  // RPC rejects wholesale.
  it('offers clamped presets and the off caption for a fixed provider', async () => {
    render({ provider: 'anthropic', baseUrl: '', autoRetryMax: 60 })
    await openRetryPresets()

    const menu = document.body.querySelector('[role="menu"]')
    expect(menu).not.toBeNull()
    const offered = Array.from(menu!.querySelectorAll<HTMLElement>('[role="menuitem"]')).map(
      (o) => o.textContent ?? '',
    )
    // 60 survives (inclusive bound), everything above it is gone.
    for (const allowed of ['0', '5', '10', '30', '60']) {
      expect(offered.some((t) => t.trim() === allowed || t.includes(allowed))).toBe(true)
    }
    for (const dropped of ['120', '300']) {
      expect(offered.some((t) => t.includes(dropped))).toBe(false)
    }
  })

  it('commits a preset pick through onConfigChange', async () => {
    render({ autoRetry: 0 })
    await openRetryPresets()

    const menu = document.body.querySelector('[role="menu"]')!
    const item = Array.from(menu.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((o) =>
      o.textContent?.includes('60'),
    )
    expect(item).toBeDefined()
    act(() => {
      item!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })

    expect(changes).toEqual([{ auto_retry_seconds: 60 }])
  })

  // Bounds: the EditableCombobox clamps manual input to [0, 3600].
  it('clamps above-max input to 3600 on Enter', () => {
    render({ autoRetry: 30 })
    typeRetry('9999')
    pressRetry('Enter')
    expect(changes).toEqual([{ auto_retry_seconds: 3600 }])
    expect(retryInput()?.value).toBe('3600')
  })

  // The upper bound is the SERVER-published limit (GetConfig →
  // llm.auto_retry_max_seconds, ADR-065) — there is no compiled-in fallback:
  // a backend with a tighter limit clamps here to that limit, so the form can
  // never propose a value the UpdateLLMConfig RPC would reject.
  it('clamps to the server-published max when it is tighter than the compiled 3600', () => {
    render({ autoRetry: 30, autoRetryMax: 120 })
    typeRetry('9999')
    pressRetry('Enter')
    expect(changes).toEqual([{ auto_retry_seconds: 120 }])
    expect(retryInput()?.value).toBe('120')
  })

  it('commits an explicit 0 from manual input (disables the timer)', () => {
    render({ autoRetry: 120 })
    typeRetry('0')
    pressRetry('Enter')
    expect(changes).toEqual([{ auto_retry_seconds: 0 }])
    expect(retryInput()?.value).toBe('0')
  })

  it('commits a manual value within bounds', () => {
    render({ autoRetry: 0 })
    typeRetry('45')
    pressRetry('Enter')
    expect(changes).toEqual([{ auto_retry_seconds: 45 }])
  })
})

// --- API-key explicit commit ---

// The API-key field is an explicit-commit field: the stored key is invisible
// here (a masked key renders as an empty input), so keystrokes must stay in
// a local draft and only blur/Enter may move an edit into the save flow.
// Otherwise a half-typed fragment — autosaved mid-typing, or flushed by the
// debounced save's unmount cleanup — would overwrite the real stored key
// with a value the user never finished entering.

function apiKeyInput(): HTMLInputElement {
  const input = container.querySelector('input[type="password"]')
  if (!input) throw new Error('api key input not found')
  return input as HTMLInputElement
}

describe('ProviderConfigForm API-key explicit commit', () => {
  it('keeps keystrokes local: typing never calls onConfigChange', () => {
    render({ apiKey: '' })
    typeInto(apiKeyInput(), 'sk-new')
    expect(changes).toEqual([])
    // The draft is visible in the input while typing.
    expect(apiKeyInput().value).toBe('sk-new')
  })

  it('commits the draft on blur', () => {
    render({ apiKey: '' })
    const input = apiKeyInput()
    typeInto(input, 'sk-new')
    act(() => {
      input.focus()
    })
    act(() => {
      input.blur()
    })
    expect(changes).toEqual([{ api_key: 'sk-new' }])
  })

  it('commits the draft on Enter without a blur', () => {
    render({ apiKey: '' })
    typeInto(apiKeyInput(), 'sk-new')
    act(() => {
      apiKeyInput().dispatchEvent(
        new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }),
      )
    })
    expect(changes).toEqual([{ api_key: 'sk-new' }])
  })

  it('never emits an uncommitted draft on unmount', () => {
    render({ apiKey: '***configured***' })
    const input = apiKeyInput()
    // A masked stored key renders as an empty input.
    expect(input.value).toBe('')
    act(() => {
      input.focus()
    })
    typeInto(input, 'sk-tes')
    act(() => {
      root.unmount()
    })
    expect(changes).toEqual([])
  })

  it('an untouched blur over a masked stored key emits nothing', () => {
    render({ apiKey: '***configured***' })
    const input = apiKeyInput()
    act(() => {
      input.focus()
    })
    act(() => {
      input.blur()
    })
    expect(changes).toEqual([])
    // The committed state is untouched: the Configured badge survives.
    expect(container.textContent).toContain('Configured')
  })

  it('a fully-cleared draft on a masked stored key emits nothing', () => {
    render({ apiKey: '***configured***' })
    const input = apiKeyInput()
    act(() => {
      input.focus()
    })
    typeInto(input, 'sk')
    typeInto(input, '')
    act(() => {
      input.blur()
    })
    expect(changes).toEqual([])
    expect(container.textContent).toContain('Configured')
  })
})

describe('ProviderConfigForm API key commit semantics', () => {
  it('a cleared field over a stored REAL key emits nothing: the backend keeps the persisted key, so the UI must not pretend it is gone', () => {
    render({ apiKey: 'sk-stored-real' })
    const input = apiKeyInput()
    act(() => {
      input.focus()
    })
    typeInto(input, '')
    act(() => {
      input.blur()
    })
    // The keep-on-empty backend contract makes a cleared commit a lie (badge
    // gone, Fetch hidden, requests still authenticating with the old key) —
    // the no-op keeps the stored key visible instead.
    expect(changes).toEqual([])
    expect(apiKeyInput()?.value).toBe('sk-stored-real')
  })

  it('overwriting a stored REAL key with a new one still commits', () => {
    render({ apiKey: 'sk-stored-real' })
    const input = apiKeyInput()
    act(() => {
      input.focus()
    })
    typeInto(input, 'sk-replacement')
    act(() => {
      input.blur()
    })
    expect(changes).toEqual([{ api_key: 'sk-replacement' }])
  })
})
