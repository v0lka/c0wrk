// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { ReactNode } from 'react'
import type { ProviderConfig } from '@/lib/llm-providers'

vi.mock('./ProviderAccordion', () => ({
  ProviderAccordion: ({ authSection, provider }: { authSection?: ReactNode; provider: string }) => (
    <div data-testid="fixed-accordion" data-provider={provider}>{authSection}</div>
  ),
}))

vi.mock('@/hooks/useKimiAuthFlow', () => ({
  useKimiAuthFlow: vi.fn(() => ({
    status: null,
    signInBusy: false,
    signOutBusy: false,
    authError: null,
    handleSignIn: vi.fn(),
    handleCancel: vi.fn(),
    handleSignOut: vi.fn(),
  })),
}))

import { FixedProviderForms } from './FixedProviderForms'
import { useKimiAuthFlow } from '@/hooks/useKimiAuthFlow'

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

function kimiConfig(): ProviderConfig {
  return {
    api_key: 'key',
    base_url: '',
    models: ['model'],
    section: 'kimi',
    tls_fingerprint: '',
    auth_mode: 'api_key',
    auth_region: 'global',
  }
}

function renderTyped(providerConfigs: Record<string, ProviderConfig>): void {
  act(() => root.render(
    <FixedProviderForms
      providerConfigs={providerConfigs}
      expandedProviders={new Set()}
      onToggle={() => {}}
      onConfigChange={() => {}}
      onToggleModel={() => {}}
      onDelete={() => {}}
      defaultModel=""
      autoRetryMaxSeconds={3600}
    />,
  ))
}

describe('FixedProviderForms typed instances', () => {
  it('renders one accordion per kimi instance, each addressed to its own auth flow', () => {
    renderTyped({
      kimi: kimiConfig(),
      cn: { ...kimiConfig(), auth_region: 'mainland_cn' },
    })

    const accordions = container.querySelectorAll('[data-testid="fixed-accordion"]')
    expect(accordions).toHaveLength(2)
    expect(accordions[0]!.getAttribute('data-provider')).toBe('cn')
    expect(accordions[1]!.getAttribute('data-provider')).toBe('kimi')
    // One auth mode selector per instance — the flows are independent.
    expect(container.querySelectorAll('button[aria-label="Kimi authentication mode"]')).toHaveLength(2)
    expect(vi.mocked(useKimiAuthFlow)).toHaveBeenCalledWith('kimi', undefined)
    expect(vi.mocked(useKimiAuthFlow)).toHaveBeenCalledWith('cn', undefined)
  })

  it('renders no accordion for a legacy compatible Kimi record (an ordinary compatible provider)', () => {
    renderTyped({
      // A pre-rename record lives in openai_compatible — the typed families
      // render nothing for it; the compatible group owns it now.
      kimi: { ...kimiConfig(), section: 'openai_compatible' },
    })
    expect(container.querySelector('[data-testid="fixed-accordion"]')).toBeNull()
  })

  it('renders nothing when a family has no instances', () => {
    renderTyped({})
    expect(container.querySelector('[data-testid="fixed-accordion"]')).toBeNull()
    expect(container.textContent).not.toContain('Kimi')
  })
})
