// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// --- Mock the RPC boundary so tests never touch the Wails backend ---

const { apiMocks } = vi.hoisted(() => ({
  apiMocks: {
    status: vi.fn<() => Promise<{ candidates: number }>>(),
    run: vi.fn<() => Promise<{ migrated: number; blocked: number; failed: number }>>(),
  },
}))

vi.mock('@/api/legacyArchive', () => ({
  getLegacyArchiveStatus: apiMocks.status,
  runLegacyArchiveCleanup: apiMocks.run,
}))

vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

// jsdom in this environment does not expose `window.localStorage`, which
// zustand's `persist` middleware captures at store-creation time. Install
// an in-memory polyfill before the store module is imported.
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>
  const win = (g.window as Record<string, unknown> | undefined) ?? g
  const map = new Map<string, string>()
  win.localStorage = {
    getItem: (k: string) => map.get(k) ?? null,
    setItem: (k: string, v: string) => { map.set(k, v) },
    removeItem: (k: string) => { map.delete(k) },
    clear: () => map.clear(),
    key: (i: number) => Array.from(map.keys())[i] ?? null,
    get length() { return map.size },
  }
})

import { LegacyArchiveCleanupDialog } from './LegacyArchiveCleanupDialog'
import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

// Radix dialog primitives observe layout via ResizeObserver, which jsdom
// does not provide.
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

let root: Root
let container: HTMLDivElement

function renderDialog() {
  act(() => {
    root.render(<LegacyArchiveCleanupDialog />)
  })
}

function bodyText(): string {
  return document.body.textContent ?? ''
}

function button(label: string): HTMLButtonElement {
  const btn = [...document.querySelectorAll('button')].find((b) => b.textContent === label)
  if (!btn) throw new Error(`button "${label}" not found; got: ${[...document.querySelectorAll('button')].map((b) => b.textContent).join(', ')}`)
  return btn
}

function clickButton(label: string) {
  act(() => {
    button(label).click()
  })
}

function checkbox(): HTMLInputElement {
  const el = document.querySelector<HTMLInputElement>('input[type="checkbox"]')
  if (!el) throw new Error('dismiss checkbox not found')
  return el
}

/** Open the modal the way the store would after a candidates>0 pull. */
function openModal(candidates = 2) {
  act(() => {
    useLegacyArchiveCleanupStore.setState({ phase: 'open', candidates })
  })
}

beforeEach(() => {
  apiMocks.status.mockReset()
  apiMocks.run.mockReset()
  apiMocks.run.mockResolvedValue({ migrated: 0, blocked: 0, failed: 0 })
  // Reset the full state (close(false) PRESERVES a dismissal — the store's
  // own contract — so it cannot serve as a test reset).
  useLegacyArchiveCleanupStore.setState({
    dismissed: false,
    phase: 'idle',
    candidates: 0,
    result: null,
    error: null,
  })
  localStorage.clear()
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
})

describe('LegacyArchiveCleanupDialog — consent view', () => {
  it('renders nothing while idle (no pull answer yet)', () => {
    renderDialog()
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-dialog"]')).toBeNull()
  })

  it('names the candidate count and the honest loss inventory', () => {
    renderDialog()
    openModal(3)
    const text = bodyText()
    expect(text).toContain('Clean up old archived sessions?')
    expect(text).toContain('3 archived sessions')
    expect(text).toContain('images, dumps, step dumps, plans and logs are permanently deleted')
    expect(text).toContain('chat histories stay in the database')
    expect(text).toContain('A worktree with uncommitted changes is never touched')
    expect(text).toContain('Clean up now')
    expect(text).toContain("Don't show again")
  })

  it('uses the singular noun for one candidate', () => {
    renderDialog()
    openModal(1)
    expect(bodyText()).toContain('1 archived session')
  })

  it('a plain Not now closes without setting the dismissal', () => {
    renderDialog()
    openModal(2)
    clickButton('Not now')
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('idle')
    expect(s.dismissed).toBe(false)
    const raw = localStorage.getItem('c0wrk-legacy-archive-cleanup-dismissed')
    const parsed = raw === null ? null : JSON.parse(raw) as { state: Record<string, unknown> }
    expect(parsed?.state).toEqual({ dismissed: false })
  })

  it('the checkbox + Not now persists the dismissal (never offers again)', () => {
    renderDialog()
    openModal(2)
    act(() => {
      checkbox().click()
    })
    expect(checkbox().checked).toBe(true)
    clickButton('Not now')
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(true)
    expect(localStorage.getItem('c0wrk-legacy-archive-cleanup-dismissed')).not.toBeNull()
  })

  it('the built-in X close consults the checkbox like Not now', () => {
    renderDialog()
    openModal(2)
    act(() => {
      checkbox().click()
    })
    const x = document.querySelector<HTMLButtonElement>('[data-slot="dialog-close"]')
    if (!x) throw new Error('dialog close button not found')
    act(() => {
      x.click()
    })
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(true)
  })

  it('a fresh consent view resets the checkbox — never a sticky default', () => {
    renderDialog()
    openModal(2)
    act(() => {
      checkbox().click()
    })
    expect(checkbox().checked).toBe(true)
    clickButton('Not now')
    openModal(2)
    expect(checkbox().checked).toBe(false)
  })

  it('Clean up now runs the sweep through the explicit RPC', async () => {
    apiMocks.run.mockResolvedValue({ migrated: 2, blocked: 0, failed: 0 })
    renderDialog()
    openModal(2)
    await act(async () => {
      button('Clean up now').click()
    })
    expect(apiMocks.run).toHaveBeenCalledTimes(1)
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('done')
  })
})

describe('LegacyArchiveCleanupDialog — running and result views', () => {
  it('disables both buttons while the sweep is in flight', async () => {
    let release!: (v: { migrated: number; blocked: number; failed: number }) => void
    apiMocks.run.mockImplementation(() => new Promise((resolve) => { release = resolve }))
    renderDialog()
    openModal(2)
    await act(async () => {
      button('Clean up now').click()
    })
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('running')
    expect(button('Cleaning up…').disabled).toBe(true)
    expect(button('Not now').disabled).toBe(true)
    expect(checkbox().disabled).toBe(true)
    await act(async () => {
      release({ migrated: 2, blocked: 0, failed: 0 })
    })
  })

  it('the result view reports migrated, kept trees and failures', () => {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        candidates: 2,
        result: { migrated: 2, blocked: 1, failed: 3 },
      })
    })
    const text = bodyText()
    expect(text).toContain('Cleanup complete')
    expect(text).toContain('Brought 2 sessions to the current archive semantics')
    expect(text).toContain('1 worktree was kept')
    expect(text).toContain('3 sessions failed — the cleanup will be offered again on the next launch')
    expect(button('Close')).toBeDefined()
    expect(document.querySelector('input[type="checkbox"]')).toBeNull()
  })

  it('Close on the result view resets the modal without touching the dismissal', () => {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        candidates: 1,
        result: { migrated: 1, blocked: 0, failed: 0 },
      })
    })
    clickButton('Close')
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('idle')
    expect(s.dismissed).toBe(false)
    expect(s.result).toBeNull()
  })
})

describe('LegacyArchiveCleanupDialog — refused run', () => {
  it('shows the refusal inline and retries in place', async () => {
    apiMocks.run.mockRejectedValueOnce(new Error('legacy archive cleanup is already running'))
    renderDialog()
    openModal(2)
    await act(async () => {
      button('Clean up now').click()
    })
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('error')
    const box = document.querySelector('[data-testid="legacy-archive-cleanup-error"]')
    expect(box?.textContent).toContain('already running')
    expect(button('Try again')).toBeDefined()

    apiMocks.run.mockResolvedValue({ migrated: 2, blocked: 0, failed: 0 })
    await act(async () => {
      button('Try again').click()
    })
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('done')
    expect(apiMocks.run).toHaveBeenCalledTimes(2)
  })

  it('the refused-run view offers a plain Not now (close, no dismissal)', () => {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({ phase: 'error', error: 'boom' })
    })
    clickButton('Not now')
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('idle')
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(false)
  })

  it('the checkbox + Not now in the error view persists the dismissal', () => {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({ phase: 'error', error: 'legacy archive cleanup is already running' })
    })
    // The error view keeps the checkbox rendered and enabled: a user who
    // gives up on the refused run must be able to opt out permanently, and
    // the ticked box must not be dropped on close.
    expect(checkbox().disabled).toBe(false)
    act(() => {
      checkbox().click()
    })
    clickButton('Not now')
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('idle')
    expect(s.dismissed).toBe(true)
    expect(localStorage.getItem('c0wrk-legacy-archive-cleanup-dismissed')).not.toBeNull()
  })

  it('a tick from the consent view does not leak into the result view close', async () => {
    apiMocks.run.mockResolvedValue({ migrated: 2, blocked: 0, failed: 0 })
    renderDialog()
    openModal(2)
    act(() => {
      checkbox().click()
    })
    await act(async () => {
      button('Clean up now').click()
    })
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('done')
    // The result view renders no checkbox, so its X close is plain: the
    // pre-run tick cannot silently dismiss while invisible.
    expect(document.querySelector('input[type="checkbox"]')).toBeNull()
    const x = document.querySelector<HTMLButtonElement>('[data-slot="dialog-close"]')
    if (!x) throw new Error('dialog close button not found')
    act(() => {
      x.click()
    })
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(false)
  })
})
