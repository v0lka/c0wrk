// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// --- Mock the RPC boundary so tests never touch the Wails backend ---

type RunResult = {
  migrated: number
  blocked: number
  failed: number
  failures: Array<{ session_id: string; name: string; path: string; error: string }>
}

const { apiMocks } = vi.hoisted(() => ({
  apiMocks: {
    status: vi.fn<() => Promise<{ candidates: number }>>(),
    run: vi.fn<() => Promise<RunResult>>(),
    reveal: vi.fn<(sessionID: string) => Promise<void>>(),
  },
}))

vi.mock('@/api/legacyArchive', () => ({
  getLegacyArchiveStatus: apiMocks.status,
  runLegacyArchiveCleanup: apiMocks.run,
  revealLegacyArchiveSessionDir: apiMocks.reveal,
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
  apiMocks.run.mockResolvedValue({ migrated: 0, blocked: 0, failed: 0, failures: [] })
  apiMocks.reveal.mockReset()
  apiMocks.reveal.mockResolvedValue(undefined)
  // Reset the full state (close(false) PRESERVES a dismissal — the store's
  // own contract — so it cannot serve as a test reset).
  useLegacyArchiveCleanupStore.setState({
    dismissed: false,
    attention: false,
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
    expect(parsed?.state).toEqual({ dismissed: false, attention: false, result: null })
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
    apiMocks.run.mockResolvedValue({ migrated: 2, blocked: 0, failed: 0, failures: [] })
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
    let release!: (v: RunResult) => void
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
      release({ migrated: 2, blocked: 0, failed: 0, failures: [] })
    })
  })

  it('the result view reports migrated, kept trees and failures, with the checkbox and the retry', () => {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        candidates: 2,
        result: { migrated: 2, blocked: 1, failed: 3, failures: [] },
      })
    })
    const text = bodyText()
    expect(text).toContain('Cleanup complete')
    expect(text).toContain('Brought 2 sessions to the current archive semantics')
    expect(text).toContain('1 worktree was kept')
    // A failed run no longer re-opens the modal on the next launch: the
    // report names the badge as the way back, and the retry is right here.
    expect(text).toContain(
      '3 sessions failed — this report stays available from the status bar\'s warning badge',
    )
    expect(text).not.toContain('will be offered again on the next launch')
    expect(button('Close')).toBeDefined()
    expect(button('Try again')).toBeDefined()
    // The checkbox renders in the result view too — unticked by default.
    expect(checkbox().checked).toBe(false)
    expect(checkbox().disabled).toBe(false)
  })

  it('a clean result renders the checkbox but no retry — nothing is left to run', () => {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        candidates: 2,
        result: { migrated: 2, blocked: 0, failed: 0, failures: [] },
      })
    })
    expect(bodyText()).not.toContain('failed —')
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-retry"]')).toBeNull()
    expect(checkbox()).toBeDefined()
  })

  it('the badge\'s re-open renders the result view with the failure list and an unticked checkbox', () => {
    // The state a restart hydrates from a failed run: attention + report,
    // modal closed. The badge calls openResult.
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        attention: true,
        phase: 'idle',
        result: {
          migrated: 0,
          blocked: 0,
          failed: 1,
          failures: [{ session_id: 'sess-a', name: 'Poison', path: '/data/p/sess-a', error: 'not a directory' }],
        },
      })
    })
    renderDialog()
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-dialog"]')).toBeNull()
    act(() => {
      useLegacyArchiveCleanupStore.getState().openResult()
    })
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-dialog"]')).not.toBeNull()
    const text = bodyText()
    expect(text).toContain('Cleanup complete')
    expect(text).toContain('Poison')
    expect(text).toContain('1 session failed')
    expect(checkbox().checked).toBe(false)
    expect(button('Try again')).toBeDefined()
  })

  it('Close on the result view resets the modal without touching the dismissal', () => {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        candidates: 1,
        result: { migrated: 1, blocked: 0, failed: 0, failures: [] },
      })
    })
    clickButton('Close')
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('idle')
    expect(s.dismissed).toBe(false)
    expect(s.result).toBeNull()
  })

  it('the checkbox + Close in the result view persists the dismissal (the badge goes too)', () => {
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        attention: true,
        result: { migrated: 0, blocked: 0, failed: 1, failures: [] },
      })
    })
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.getState().openResult()
    })
    expect(useLegacyArchiveCleanupStore.getState().attention).toBe(true)
    act(() => {
      checkbox().click()
    })
    clickButton('Close')
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('idle')
    expect(s.dismissed).toBe(true)
    expect(s.attention).toBe(false)
    expect(s.result).toBeNull()
    expect(localStorage.getItem('c0wrk-legacy-archive-cleanup-dismissed')).not.toBeNull()
  })

  it('the result view\'s X close consults its checkbox like Close', () => {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        result: { migrated: 0, blocked: 0, failed: 1, failures: [] },
      })
    })
    const closeX = () => {
      const el = document.querySelector<HTMLButtonElement>('[data-slot="dialog-close"]')
      if (!el) throw new Error('dialog close button not found')
      return el
    }
    act(() => {
      closeX().click()
    })
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(false)
    // Radix remounts the content on re-open — query the X again.
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        result: { migrated: 0, blocked: 0, failed: 1, failures: [] },
      })
    })
    act(() => {
      checkbox().click()
    })
    act(() => {
      closeX().click()
    })
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(true)
  })

  it('Try again re-runs the sweep with the report in place, then shows the fresh report', async () => {
    let release!: (v: RunResult) => void
    apiMocks.run.mockImplementation(() => new Promise((resolve) => { release = resolve }))
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        candidates: 2,
        result: { migrated: 0, blocked: 0, failed: 2, failures: [] },
      })
    })
    await act(async () => {
      button('Try again').click()
    })
    expect(apiMocks.run).toHaveBeenCalledTimes(1)
    // The result view stays up while the retry is in flight: the report
    // being retried from is the context, and nothing can be dismissed
    // behind a disabled control.
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('running')
    expect(bodyText()).toContain('Cleaning up…')
    expect(bodyText()).toContain('2 sessions failed')
    expect(button('Close').disabled).toBe(true)
    expect(checkbox().disabled).toBe(true)
    expect(document.querySelector<HTMLButtonElement>('[data-testid="legacy-archive-cleanup-retry"]')?.disabled).toBe(true)

    await act(async () => {
      release({ migrated: 2, blocked: 0, failed: 0, failures: [] })
    })
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('done')
    expect(bodyText()).toContain('Brought 2 sessions')
    expect(bodyText()).not.toContain('failed —')
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-retry"]')).toBeNull()
    expect(checkbox().disabled).toBe(false)
  })

  it('a refused retry surfaces inline in the result view and stays retryable', async () => {
    apiMocks.run.mockRejectedValueOnce(new Error('legacy archive cleanup is already running'))
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        result: { migrated: 0, blocked: 0, failed: 1, failures: [] },
      })
    })
    await act(async () => {
      button('Try again').click()
    })
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('error')
    const box = document.querySelector('[data-testid="legacy-archive-cleanup-error"]')
    expect(box?.textContent).toContain('already running')
    expect(bodyText()).toContain('Cleanup could not run')
    expect(bodyText()).toContain('1 session failed')
    expect(button('Try again')).toBeDefined()
    expect(checkbox().disabled).toBe(false)

    apiMocks.run.mockResolvedValue({ migrated: 1, blocked: 0, failed: 0, failures: [] })
    await act(async () => {
      button('Try again').click()
    })
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('done')
    expect(apiMocks.run).toHaveBeenCalledTimes(2)
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-error"]')).toBeNull()
  })
})

describe('LegacyArchiveCleanupDialog — per-session failure list', () => {
  const FAILURES = [
    {
      session_id: 'sess-a',
      name: 'Poison',
      path: '/data/projects/p/sess-a',
      error: 'read session dir: not a directory',
    },
    {
      session_id: 'sess-b',
      name: 'Locked',
      path: '/data/projects/p/sess-b',
      error: 'purge session artifacts: permission denied',
    },
  ]

  function showResult(failures: RunResult['failures']) {
    renderDialog()
    act(() => {
      useLegacyArchiveCleanupStore.setState({
        phase: 'done',
        candidates: 2,
        result: { migrated: 0, blocked: 0, failed: failures.length, failures },
      })
    })
  }

  /** The rendered failure rows, re-queried (React reconciles the <li>s in place). */
  function failureRows(): HTMLLIElement[] {
    return [...document.querySelectorAll<HTMLLIElement>('[data-testid="legacy-archive-cleanup-failure-row"]')]
  }

  function revealButton(row: HTMLLIElement): HTMLButtonElement {
    const btn = row.querySelector<HTMLButtonElement>('[data-testid="legacy-archive-cleanup-reveal"]')
    if (!btn) throw new Error('reveal button not found')
    return btn
  }

  it('renders one row per failure with its path, its error and a Reveal button', () => {
    showResult(FAILURES)
    const rows = failureRows()
    expect(rows).toHaveLength(2)
    const [poison, locked] = rows
    expect(poison?.textContent).toContain('Poison')
    expect(poison?.textContent).toContain('/data/projects/p/sess-a')
    expect(poison?.textContent).toContain('read session dir: not a directory')
    expect(locked?.textContent).toContain('Locked')
    expect(locked?.textContent).toContain('/data/projects/p/sess-b')
    expect(locked?.textContent).toContain('permission denied')
    expect(document.querySelectorAll('[data-testid="legacy-archive-cleanup-reveal"]')).toHaveLength(2)
    // The summary sentence names the badge and the retry as the way back
    // (a failed run no longer re-opens the modal by itself).
    expect(bodyText()).toContain('2 sessions failed — this report stays available from the status bar\'s warning badge')
    expect(bodyText()).toContain('Try again')
    // Nothing was refused before any click.
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-reveal-error"]')).toBeNull()
  })

  it('a clean run (failures: []) renders no list', () => {
    showResult([])
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-failures"]')).toBeNull()
  })

  it("Reveal calls the RPC with that row's session id and stays silent on success", async () => {
    showResult(FAILURES)
    const locked = failureRows()[1]
    if (!locked) throw new Error('second failure row not found')
    await act(async () => {
      revealButton(locked).click()
    })
    expect(apiMocks.reveal).toHaveBeenCalledTimes(1)
    expect(apiMocks.reveal).toHaveBeenCalledWith('sess-b')
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-reveal-error"]')).toBeNull()
  })

  it('a refused Reveal surfaces inline on that row only, and a successful retry clears it', async () => {
    apiMocks.reveal.mockRejectedValueOnce(new Error('session "sess-a" is not archived'))
    showResult(FAILURES)
    const [poison, locked] = failureRows()
    if (!poison || !locked) throw new Error('both failure rows must render')
    const first = revealButton(poison)

    await act(async () => {
      first.click()
    })
    expect(apiMocks.reveal).toHaveBeenCalledWith('sess-a')
    const errors = document.querySelectorAll('[data-testid="legacy-archive-cleanup-reveal-error"]')
    expect(errors).toHaveLength(1)
    expect(errors[0]?.textContent).toContain('is not archived')
    // The refusal lives on the clicked row only.
    expect(poison.querySelector('[data-testid="legacy-archive-cleanup-reveal-error"]')).not.toBeNull()
    expect(locked.querySelector('[data-testid="legacy-archive-cleanup-reveal-error"]')).toBeNull()

    // The retry (now accepted) clears the inline refusal.
    await act(async () => {
      first.click()
    })
    expect(apiMocks.reveal).toHaveBeenCalledTimes(2)
    expect(document.querySelector('[data-testid="legacy-archive-cleanup-reveal-error"]')).toBeNull()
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

    apiMocks.run.mockResolvedValue({ migrated: 2, blocked: 0, failed: 0, failures: [] })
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

  it('a tick from the consent view does not leak into the result view — the report starts unticked', async () => {
    apiMocks.run.mockResolvedValue({ migrated: 2, blocked: 0, failed: 0, failures: [] })
    renderDialog()
    openModal(2)
    act(() => {
      checkbox().click()
    })
    await act(async () => {
      button('Clean up now').click()
    })
    expect(useLegacyArchiveCleanupStore.getState().phase).toBe('done')
    // The result view carries its own checkbox, reset on entry: the
    // pre-run tick cannot silently dismiss behind the report — the user
    // sees an unticked box and decides again.
    expect(checkbox().checked).toBe(false)
    const x = document.querySelector<HTMLButtonElement>('[data-slot="dialog-close"]')
    if (!x) throw new Error('dialog close button not found')
    act(() => {
      x.click()
    })
    expect(useLegacyArchiveCleanupStore.getState().dismissed).toBe(false)
  })
})
