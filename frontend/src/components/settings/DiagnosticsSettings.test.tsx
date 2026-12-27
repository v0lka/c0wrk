// @vitest-environment jsdom
//
// Tests for the General tab's Diagnostics block (DumpDiagnostics,
// specs/domains/diagnostics.md): the block renders its corpus title and
// description with the "?" hint, latches while the RPC is in flight (one
// click per in-flight collection — the ref latch for a second click inside
// one render window, and the committed disabled state for a later click),
// surfaces the written path on success, reports a rejection through the
// app-wide runtime_error toast instead of a silent no-op (the stalled-pill
// "Collect diagnostics" precedent), and names the hang recipe per HOST: the
// SIGUSR1 sentence on a local macOS/Linux client, the --dump-diagnostics CLI
// command on a local Windows client, neither over the web transport (the
// signal handler and the named-event listener live in the desktop host
// process; over the web the client platform says nothing about the host).

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// The block must never reach the Wails backend: mock the RPC under test and
// the runtime emit (a rejected RPC surfaces as a runtime_error toast —
// spied so tests can assert it stays silent on the happy path).
vi.mock('@/api/diagnostics', () => ({
  dumpDiagnostics: dumpMock,
}))
vi.mock('@/api/runtime', () => ({
  emit: emitMock,
  isWebTransport: () => webTransportMock.value,
}))
const dumpMock = vi.hoisted(() => vi.fn())
const emitMock = vi.hoisted(() => vi.fn())
const webTransportMock = vi.hoisted(() => ({ value: false }))

import { DiagnosticsSettings } from './DiagnosticsSettings'
import { diagnosticsHintText } from './diagnosticsHint'
import type { DiagnosticsDump } from '@/types/models'

const WRITTEN: DiagnosticsDump = {
  path: '/home/user/.c0wrk/diagnostics/c0wrk-20261222T120000.000000000Z.txt',
  bytes: 4096,
  truncated: false,
  trigger: 'rpc',
}

let container: HTMLDivElement
let root: Root

function render(): void {
  act(() => {
    root.render(<DiagnosticsSettings />)
  })
}

function collectButton(): HTMLButtonElement {
  const btn = container.querySelector<HTMLButtonElement>('button[data-testid="diagnostics-collect"]')
  if (!btn) throw new Error('collect button not found')
  return btn
}

beforeEach(() => {
  vi.clearAllMocks()
  webTransportMock.value = false
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
})

describe('DiagnosticsSettings', () => {
  it('renders the corpus title and description with the hint affordance', () => {
    render()
    expect(container.textContent).toContain('Diagnostics')
    expect(container.textContent).toContain('~/.c0wrk/diagnostics/')
    expect(container.querySelector('button[data-testid="setting-hint"]')).not.toBeNull()
    const btn = collectButton()
    expect(btn.textContent).toBe('Collect diagnostics')
    expect(btn.disabled).toBe(false)
    expect(container.querySelector('[data-testid="diagnostics-saved-path"]')).toBeNull()
    expect(dumpMock).not.toHaveBeenCalled()
  })

  it('latches while the RPC is in flight and shows the written path on success', async () => {
    let resolve!: (v: DiagnosticsDump) => void
    dumpMock.mockReturnValue(
      new Promise<DiagnosticsDump>((r) => {
        resolve = r
      }),
    )
    render()

    await act(async () => {
      collectButton().click()
    })
    expect(dumpMock).toHaveBeenCalledTimes(1)
    const busy = collectButton()
    expect(busy.disabled).toBe(true)
    expect(busy.textContent).toBe('Collecting…')

    // A second click after the busy state has committed is blocked by the
    // disabled attribute (the state half of the latch).
    await act(async () => {
      busy.click()
    })
    expect(dumpMock).toHaveBeenCalledTimes(1)

    await act(async () => {
      resolve(WRITTEN)
    })
    const done = collectButton()
    expect(done.disabled).toBe(false)
    expect(done.textContent).toBe('Collect diagnostics')
    const saved = container.querySelector('[data-testid="diagnostics-saved-path"]')
    expect(saved?.textContent).toBe(`Saved to ${WRITTEN.path}`)
    expect(emitMock).not.toHaveBeenCalled()
  })

  it('latches a second click inside the same render window (ref latch)', async () => {
    let resolve!: (v: DiagnosticsDump) => void
    dumpMock.mockReturnValue(
      new Promise<DiagnosticsDump>((r) => {
        resolve = r
      }),
    )
    render()

    const btn = collectButton()
    // Both clicks dispatch synchronously inside one act — before React commits
    // the busy re-render (and the disabled attribute) — so only the busyRef
    // latch stops the second RPC. dispatchEvent bypasses jsdom's
    // disabled-button click() guard, which would otherwise swallow the second
    // click regardless of the latch.
    act(() => {
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      btn.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(dumpMock).toHaveBeenCalledTimes(1)

    await act(async () => {
      resolve(WRITTEN)
    })
    expect(collectButton().disabled).toBe(false)
  })

  it('surfaces a rejection as a runtime_error toast and re-enables the action', async () => {
    dumpMock.mockRejectedValue(new Error('agent directory not set'))
    render()

    await act(async () => {
      collectButton().click()
    })

    const btn = collectButton()
    expect(btn.disabled).toBe(false)
    expect(container.querySelector('[data-testid="diagnostics-saved-path"]')).toBeNull()
    expect(emitMock).toHaveBeenCalledTimes(1)
    const [event, payload] = emitMock.mock.calls[0] as [string, { id: string; message: string }]
    expect(event).toBe('runtime_error')
    expect(typeof payload.id).toBe('string')
    expect(payload.id.length).toBeGreaterThan(0)
    expect(payload.message).toBe('Collect diagnostics failed: agent directory not set')
  })
})

describe('diagnosticsHintText platform gating', () => {
  const originalPlatform = navigator.platform

  function setPlatform(value: string): void {
    Object.defineProperty(navigator, 'platform', { configurable: true, value })
  }

  afterEach(() => {
    Object.defineProperty(navigator, 'platform', { configurable: true, value: originalPlatform })
  })

  it('names the SIGUSR1 fallback on macOS and Linux (where the handler exists)', () => {
    setPlatform('MacIntel')
    expect(diagnosticsHintText()).toContain('SIGUSR1')
    expect(diagnosticsHintText()).toContain('kill -USR1')
    setPlatform('Linux x86_64')
    expect(diagnosticsHintText()).toContain('SIGUSR1')
    expect(diagnosticsHintText()).toContain('kill -USR1')
  })

  it('names the --dump-diagnostics CLI command on Windows (where the named-event channel exists)', () => {
    setPlatform('Win32')
    expect(diagnosticsHintText()).toContain('--dump-diagnostics')
    expect(diagnosticsHintText()).toContain('c0wrk-desktop')
    // The signal recipe is the OTHER hosts' channel and never shows here.
    expect(diagnosticsHintText()).not.toContain('SIGUSR1')
    expect(diagnosticsHintText()).not.toContain('kill -USR1')
    expect(diagnosticsHintText()).toContain('attach it to a bug report')
  })

  it('withholds both recipes over the web transport (the client OS is not the host)', () => {
    // A macOS/Linux CLIENT may be driving a Windows host and vice versa:
    // navigator.platform describes the browser, never the process that owns
    // the signal handler or the named-event listener.
    webTransportMock.value = true
    for (const platform of ['MacIntel', 'Linux x86_64', 'Win32']) {
      setPlatform(platform)
      expect(diagnosticsHintText()).not.toContain('SIGUSR1')
      expect(diagnosticsHintText()).not.toContain('kill -USR1')
      expect(diagnosticsHintText()).not.toContain('--dump-diagnostics')
      expect(diagnosticsHintText()).toContain('attach it to a bug report')
    }
  })
})
