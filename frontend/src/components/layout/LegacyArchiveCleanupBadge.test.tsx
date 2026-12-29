// @vitest-environment jsdom
//
// LegacyArchiveCleanupBadge — the STATUS BAR's persistent attention badge of
// the legacy archive cleanup: nothing renders while no failed run is
// pending (no stray separator either); with `attention` set it is an icon
// button with a leading separator, always in layout (the status bar is
// width-independent — a hidden cue is no cue), whose click re-opens the
// last failed run's report in the dialog's result view through the store's
// openResult.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { apiMocks } = vi.hoisted(() => ({
  apiMocks: {
    status: vi.fn<() => Promise<{ candidates: number }>>(),
    run: vi.fn<() => Promise<unknown>>(),
  },
}))

vi.mock('@/api/legacyArchive', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/legacyArchive')>()
  return {
    getLegacyArchiveStatus: apiMocks.status,
    runLegacyArchiveCleanup: apiMocks.run,
    isLegacyArchiveCleanupResult: actual.isLegacyArchiveCleanupResult,
    revealLegacyArchiveSessionDir: vi.fn(),
  }
})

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

import { LegacyArchiveCleanupBadge } from './LegacyArchiveCleanupBadge'
import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

const FAILED_RESULT = {
  migrated: 0,
  blocked: 0,
  failed: 1,
  failures: [{ session_id: 'sess-a', name: 'Poison', path: '/data/p/sess-a', error: 'not a directory' }],
}

let root: Root
let container: HTMLDivElement

function renderBadge() {
  act(() => {
    root.render(<LegacyArchiveCleanupBadge />)
  })
}

function badge(): HTMLButtonElement | null {
  return container.querySelector<HTMLButtonElement>('[data-testid="legacy-archive-cleanup-badge"]')
}

beforeEach(() => {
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
})

describe('LegacyArchiveCleanupBadge', () => {
  it('renders nothing while no failed run is pending', () => {
    renderBadge()
    expect(badge()).toBeNull()
    expect(container.textContent).toBe('')
  })

  it('with attention set it is a titled icon button with its leading separator, always in layout', () => {
    act(() => {
      useLegacyArchiveCleanupStore.setState({ attention: true, result: FAILED_RESULT })
    })
    renderBadge()
    const btn = badge()
    expect(btn).not.toBeNull()
    // Native title tooltip (the status bar's indicator channel) plus the
    // accessible name — the button-title invariant.
    expect(btn?.title).toContain('Legacy archive cleanup')
    expect(btn?.getAttribute('aria-label')).toBe('Legacy archive cleanup needs attention')
    // The warning cue is the icon color, not an extra label.
    const icon = btn?.querySelector('svg')
    expect(icon?.getAttribute('class')).toContain('text-warning')
    // The badge owns a leading separator, and it is ALWAYS in layout: the
    // status bar has no width budget, so there is no `hidden` guard to
    // push the cue out of sight (the reason it is not a header button).
    const sep = container.querySelector('[data-orientation="vertical"]')
    expect(sep).not.toBeNull()
    expect(sep?.nextElementSibling).toBe(btn)
    expect(btn?.className).not.toContain('hidden')
  })

  it('with no attention it leaves no stray separator behind', () => {
    renderBadge()
    expect(badge()).toBeNull()
    expect(container.querySelector('[data-orientation="vertical"]')).toBeNull()
  })

  it('a click re-opens the last failed run\'s report in the result view', () => {
    act(() => {
      useLegacyArchiveCleanupStore.setState({ attention: true, result: FAILED_RESULT })
    })
    renderBadge()
    act(() => {
      badge()?.click()
    })
    const s = useLegacyArchiveCleanupStore.getState()
    expect(s.phase).toBe('done')
    expect(s.result).toEqual(FAILED_RESULT)
    // The attention stands — closing the report keeps the badge.
    expect(s.attention).toBe(true)
  })

  it('follows the store: the badge leaves with the attention', () => {
    act(() => {
      useLegacyArchiveCleanupStore.setState({ attention: true, result: FAILED_RESULT })
    })
    renderBadge()
    expect(badge()).not.toBeNull()
    act(() => {
      useLegacyArchiveCleanupStore.setState({ attention: false })
    })
    expect(badge()).toBeNull()
  })
})
