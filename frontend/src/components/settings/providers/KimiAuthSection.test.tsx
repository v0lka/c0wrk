// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { KimiAuthEventData } from '@/types/events'
import type { KimiAuthStatusResponse } from '@/types/models'

const spies = vi.hoisted(() => ({
  getKimiAuthStatus: vi.fn<() => Promise<KimiAuthStatusResponse>>(),
  startKimiSignIn: vi.fn(),
  cancelKimiSignIn: vi.fn(),
  signOutKimi: vi.fn(),
}))
let authStateHandler: ((data: KimiAuthEventData) => void) | null = null

vi.mock('@/api/auth', () => ({
  getKimiAuthStatus: spies.getKimiAuthStatus,
  startKimiSignIn: spies.startKimiSignIn,
  cancelKimiSignIn: spies.cancelKimiSignIn,
  signOutKimi: spies.signOutKimi,
  onKimiAuthState: (cb: (data: KimiAuthEventData) => void) => {
    authStateHandler = cb
    return () => { authStateHandler = null }
  },
}))

import { KimiAuthSection } from './KimiAuthSection'

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  vi.clearAllMocks()
  authStateHandler = null
  spies.getKimiAuthStatus.mockResolvedValue({ signed_in: false, mode: 'oauth', in_flight: false })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(async () => {
  await act(async () => root.unmount())
  expect(authStateHandler).toBeNull()
  container.remove()
  document.body.innerHTML = ''
})

function renderSection(authMode: 'api_key' | 'oauth' = 'oauth', beforeSignIn?: () => Promise<void>, instance = 'kimi'): void {
  act(() => root.render(<KimiAuthSection instance={instance} authMode={authMode} onAuthModeChange={() => {}} beforeSignIn={beforeSignIn} />))
}

async function settleStatus(): Promise<void> {
  const result = spies.getKimiAuthStatus.mock.results[spies.getKimiAuthStatus.mock.results.length - 1]
  if (!result || result.type !== 'return') throw new Error('no Kimi status RPC')
  await act(async () => { await result.value })
}

function buttonByText(text: string): HTMLButtonElement {
  const button = Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.includes(text))
  if (!button) throw new Error(`button ${text} not found`)
  return button as HTMLButtonElement
}

describe('KimiAuthSection per-instance addressing', () => {
  it('addresses its status and sign-in RPCs to its own instance', async () => {
    spies.startKimiSignIn.mockResolvedValue({ auth_url: 'https://auth.example/kimi' })
    renderSection('oauth')
    await settleStatus()
    expect(spies.getKimiAuthStatus).toHaveBeenCalledWith('kimi')

    await act(async () => {
      buttonByText('Sign in with Kimi').dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await spies.startKimiSignIn.mock.results[spies.startKimiSignIn.mock.results.length - 1]!.value.catch(() => undefined)
    })
    expect(spies.startKimiSignIn).toHaveBeenCalledWith('kimi')
  })

  it('ignores another instance’s flow transitions', async () => {
    spies.startKimiSignIn.mockResolvedValue({ auth_url: 'https://auth.example/kimi' })
    renderSection('oauth')
    await settleStatus()
    await act(async () => {
      buttonByText('Sign in with Kimi').dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await spies.startKimiSignIn.mock.results[spies.startKimiSignIn.mock.results.length - 1]!.value.catch(() => undefined)
    })
    expect(container.textContent).toContain('Waiting for browser')

    // The sibling instance signed in — THIS panel stays busy.
    act(() => { authStateHandler!({ state: 'success', instance: 'cn' }) })
    expect(container.textContent).toContain('Waiting for browser')

    // The matching instance's success clears it.
    spies.getKimiAuthStatus.mockResolvedValue({ signed_in: true, mode: 'oauth', in_flight: false })
    act(() => { authStateHandler!({ state: 'success', instance: 'kimi' }) })
    await settleStatus()
    expect(container.textContent).not.toContain('Waiting for browser')
    expect(container.textContent).toContain('Signed in with Kimi')
  })
})

describe('KimiAuthSection', () => {
  it('renders Kimi-specific auth controls without subscription UI in api_key mode', async () => {
    renderSection('api_key')
    await settleStatus()
    expect(container.querySelector('button[aria-label="Kimi authentication mode"]')).not.toBeNull()
    expect(container.textContent).not.toContain('Sign in with Kimi')
  })

  it('shows the region selector only in oauth mode', async () => {
    renderSection()
    await settleStatus()
    expect(container.querySelector('button[aria-label="Kimi region"]')).not.toBeNull()
    renderSection('api_key')
    expect(container.querySelector('button[aria-label="Kimi region"]')).toBeNull()
  })

  // The mode description is de-verbosed: the oauth branch is one laconic
  // sentence trailed by the "?" affordance (keychain / region-endpoint
  // semantics in the tooltip); the api_key branch stays a plain line.
  it('trails the oauth mode description with the "?" affordance, none in api_key mode', async () => {
    renderSection('oauth')
    await settleStatus()
    expect(container.textContent).toContain('Requests authenticate with your Kimi subscription')
    expect(container.querySelectorAll('button[data-testid="setting-hint"]')).toHaveLength(1)

    renderSection('api_key')
    await settleStatus()
    expect(container.textContent).toContain('Requests authenticate with the static API key below.')
    expect(container.querySelectorAll('button[data-testid="setting-hint"]')).toHaveLength(0)
  })

  it('flushes the region save before starting sign-in', async () => {
    const calls: string[] = []
    const beforeSignIn = vi.fn().mockImplementation(async () => { calls.push('flush') })
    spies.startKimiSignIn.mockResolvedValue({ auth_url: 'https://auth.kimi.com/device?user_code=test' })
    renderSection('oauth', beforeSignIn)
    await settleStatus()
    await act(async () => {
      buttonByText('Sign in with Kimi').dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await beforeSignIn.mock.results[0]!.value
    })
    expect(beforeSignIn).toHaveBeenCalledTimes(1)
    expect(spies.startKimiSignIn).toHaveBeenCalledTimes(1)
    expect(calls).toEqual(['flush'])
    expect(beforeSignIn.mock.invocationCallOrder[0]!).toBeLessThan(spies.startKimiSignIn.mock.invocationCallOrder[0]!)
  })

  it('does not start sign-in when the region save fails', async () => {
    const beforeSignIn = vi.fn().mockRejectedValue(new Error('save failed'))
    renderSection('oauth', beforeSignIn)
    await settleStatus()
    await act(async () => {
      buttonByText('Sign in with Kimi').dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(beforeSignIn).toHaveBeenCalledTimes(1)
    expect(spies.startKimiSignIn).not.toHaveBeenCalled()
    expect(container.textContent).toContain('save failed')
  })

  it('starts sign-in and applies the success transition', async () => {
    renderSection()
    await settleStatus()
    spies.startKimiSignIn.mockResolvedValue({ auth_url: 'https://auth.kimi.com/device?user_code=test' })
    await act(async () => {
      buttonByText('Sign in with Kimi').dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await spies.startKimiSignIn.mock.results[spies.startKimiSignIn.mock.results.length - 1]!.value
    })
    expect(container.textContent).toContain('Waiting for browser')

    spies.getKimiAuthStatus.mockResolvedValue({ signed_in: true, mode: 'oauth', in_flight: false, email: 'kimi@example.com' })
    act(() => authStateHandler?.({ state: 'success', email: 'kimi@example.com' }))
    await settleStatus()
    expect(container.textContent).toContain('Signed in with Kimi')
    expect(container.textContent).toContain('kimi@example.com')
  })

  it('shows restored identity and signs out', async () => {
    spies.getKimiAuthStatus.mockResolvedValue({
      signed_in: true,
      mode: 'oauth',
      in_flight: false,
      email: 'restored@example.com',
      account_id: 'kimi-account',
      expires_at: '2026-10-01T10:00:00Z',
    })
    renderSection()
    await settleStatus()
    expect(container.textContent).toContain('Signed in with Kimi')
    expect(container.textContent).toContain('restored@example.com')
    expect(container.textContent).toContain('Account kimi-account')
    expect(container.textContent).not.toContain('Session valid until')
    expect(container.textContent).not.toContain(new Date('2026-10-01T10:00:00Z').toLocaleString())
    expect(container.textContent).not.toContain('2026-10-01T10:00:00Z')
    spies.signOutKimi.mockResolvedValue(undefined)
    await act(async () => {
      buttonByText('Sign out').dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await spies.signOutKimi.mock.results[spies.signOutKimi.mock.results.length - 1]!.value
    })
    expect(spies.signOutKimi).toHaveBeenCalledTimes(1)
    expect(spies.getKimiAuthStatus.mock.calls.length).toBeGreaterThanOrEqual(2)
  })
})
