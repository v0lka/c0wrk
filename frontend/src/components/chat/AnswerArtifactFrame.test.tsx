// @vitest-environment jsdom
// AnswerArtifactFrame — the sandboxed artifact renderer's contract: the
// containment invariants (sandbox attribute, relative src, lazy mount),
// the postMessage receiver (height clamp + debounce, source isolation,
// per-type dispatch), and the export modal's plain-text rendering. The
// boundary modules are mocked so no real window.runtime / window.go
// binding is touched; the logger is mocked because the save-rejection
// test deliberately drives the component's error path.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

import { AnswerArtifactFrame } from './AnswerArtifactFrame'
import { openExternalURL } from '@/api/runtime'
import { saveAnswerArtifactExport } from '@/api/answerPresent'
import { useThemeStore } from '@/stores/themeStore'
import { useUiScaleStore } from '@/stores/uiScaleStore'

vi.mock('@/api/runtime', () => ({
  openExternalURL: vi.fn(),
}))

vi.mock('@/api/answerPresent', () => ({
  saveAnswerArtifactExport: vi.fn(),
}))

// The save-rejection test below deliberately drives the component's error
// path; without the mock, logger.error writes the expected failure to the
// real console and pollutes the test output.
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

/** Dispatch a 'message' event on the parent window as if sent by `source`.
 *  jsdom's MessageEvent may ignore the init dict's `source`, so it is set
 *  explicitly when the constructor did not carry it. The dispatch runs
 *  inside act(): the receiver's state updates must flush before the
 *  surrounding assertions read the DOM. */
function postFromFrame(source: unknown, data: unknown): void {
  const event = new MessageEvent('message', { data })
  if (event.source !== source) {
    Object.defineProperty(event, 'source', { value: source, configurable: true })
  }
  act(() => {
    window.dispatchEvent(event)
  })
}

describe('AnswerArtifactFrame', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    vi.useFakeTimers()
    useThemeStore.setState({ themeId: 'default-dark', themeCss: '', themeType: 'dark' })
    useUiScaleStore.setState({ scale: 100 })
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    vi.clearAllMocks()
    vi.useRealTimers()
  })

  const render = (props: React.ComponentProps<typeof AnswerArtifactFrame>) =>
    act(() => {
      root.render(<AnswerArtifactFrame {...props} />)
    })

  const frame = () => container.querySelector<HTMLIFrameElement>('[data-testid="artifact-iframe"]')

  // --- containment invariants ------------------------------------------------

  it('renders the artifact chrome (category chip + HTML-артефакт label) as plain text', () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    expect(container.textContent).toContain('HTML-артефакт')
    const chip = container.querySelector('[data-testid="artifact-category-chip"]')
    expect(chip?.textContent).toBe('Сравнение')
  })

  it('joins the primary and secondary labels into ONE compact chrome chip', () => {
    render({ taskId: 'task-1', categories: ['Сравнение', 'Диаграмма', 'Таблица'] })
    // One chip, never a chip per label: the labels join compactly, the
    // primary first.
    const chips = container.querySelectorAll('[data-testid="artifact-category-chip"]')
    expect(chips).toHaveLength(1)
    expect(chips[0]?.textContent).toBe('Сравнение · Диаграмма · Таблица')
    // The iframe's accessible title carries the same joined text.
    expect(frame()?.getAttribute('title')).toBe('HTML-артефакт: Сравнение · Диаграмма · Таблица')
  })

  it('mounts the iframe with sandbox="allow-scripts" and NEVER allow-same-origin', () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const iframe = frame()
    expect(iframe).not.toBeNull()
    expect(iframe?.getAttribute('sandbox')).toBe('allow-scripts')
  })

  it('builds a RELATIVE src from location (theme + zoom on the query, no hardcoded scheme)', () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    expect(frame()?.getAttribute('src')).toBe('/c0wrk-artifact/task-1?theme=default-dark&zoom=100')

    // Theme and UI-scale changes ride the query (the opaque-origin frame
    // cannot read the parent DOM) — the src swaps, never a scheme.
    act(() => {
      useThemeStore.setState({ themeId: 'default-light' })
      useUiScaleStore.setState({ scale: 125 })
    })
    expect(frame()?.getAttribute('src')).toBe('/c0wrk-artifact/task-1?theme=default-light&zoom=125')
  })

  it('encodes a hostile task id instead of splicing it into the path', () => {
    render({ taskId: 'a/b?c=d', categories: ['x'] })
    expect(frame()?.getAttribute('src')).toBe(
      `/c0wrk-artifact/${encodeURIComponent('a/b?c=d')}?theme=default-dark&zoom=100`,
    )
  })

  // --- lazy mount --------------------------------------------------------------

  it('keeps the iframe unmounted until the host intersects the viewport', () => {
    const instances: Array<{ callback: IntersectionObserverCallback }> = []
    class FakeIntersectionObserver {
      callback: IntersectionObserverCallback
      observe = vi.fn()
      unobserve = vi.fn()
      disconnect = vi.fn()
      constructor(callback: IntersectionObserverCallback) {
        this.callback = callback
        instances.push(this)
      }
    }
    const globalWindow = window as unknown as { IntersectionObserver?: unknown }
    const original = globalWindow.IntersectionObserver
    globalWindow.IntersectionObserver = FakeIntersectionObserver
    try {
      render({ taskId: 'task-1', categories: ['Сравнение'] })
      // Off-screen: the chrome renders, the frame does not.
      expect(frame()).toBeNull()
      expect(container.querySelector('[data-testid="artifact-category-chip"]')).not.toBeNull()

      // Scrolling into view mounts the frame — once.
      const fake = instances[0]!
      act(() => {
        fake.callback(
          [{ isIntersecting: true } as IntersectionObserverEntry],
          fake as unknown as IntersectionObserver,
        )
      })
      expect(frame()).not.toBeNull()
    } finally {
      globalWindow.IntersectionObserver = original
    }
  })

  it('mounts immediately when IntersectionObserver is unavailable', () => {
    // jsdom has no IntersectionObserver — the component's own fallback.
    expect(typeof IntersectionObserver).toBe('undefined')
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    expect(frame()).not.toBeNull()
  })

  // --- height: clamp + debounce -------------------------------------------------

  it('starts at the protocol floor and applies clamped heights from bridge messages', async () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    expect(frame()?.style.height).toBe('64px')

    const frameWindow = frame()?.contentWindow ?? null
    // Below the floor → clamped up to 64 (already there).
    postFromFrame(frameWindow, { v: 1, type: 'height', px: 10 })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150)
    })
    expect(frame()?.style.height).toBe('64px')

    // Above the ceiling → clamped down to 2000.
    postFromFrame(frameWindow, { v: 1, type: 'height', px: 5000 })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150)
    })
    expect(frame()?.style.height).toBe('2000px')

    // In-window value passes through (rounded).
    postFromFrame(frameWindow, { v: 1, type: 'height', px: 300.4 })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150)
    })
    expect(frame()?.style.height).toBe('300px')
  })

  it('debounces height bursts: the last message inside the window wins, applied once', async () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null

    postFromFrame(frameWindow, { v: 1, type: 'height', px: 300 })
    postFromFrame(frameWindow, { v: 1, type: 'height', px: 420 })
    postFromFrame(frameWindow, { v: 1, type: 'height', px: 480 })
    // Not applied before the debounce elapses…
    expect(frame()?.style.height).toBe('64px')
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150)
    })
    // …and only the LATEST value lands.
    expect(frame()?.style.height).toBe('480px')
  })

  it('ignores height messages from any window other than its own frame', async () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const foreign = document.createElement('iframe')
    document.body.appendChild(foreign)
    postFromFrame(foreign.contentWindow, { v: 1, type: 'height', px: 900 })
    postFromFrame(window, { v: 1, type: 'height', px: 900 })
    postFromFrame(null, { v: 1, type: 'height', px: 900 })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150)
    })
    expect(frame()?.style.height).toBe('64px')
  })

  // --- link dispatch ------------------------------------------------------------

  it('routes link messages through openExternalURL', () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    postFromFrame(frameWindow, { v: 1, type: 'link', url: 'https://example.com/paper' })
    expect(openExternalURL).toHaveBeenCalledTimes(1)
    expect(openExternalURL).toHaveBeenCalledWith('https://example.com/paper')
  })

  it('drops invalid link messages (never reaches the browser funnel)', () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    postFromFrame(frameWindow, { v: 1, type: 'link', url: 'javascript:alert(1)' })
    postFromFrame(frameWindow, { v: 1, type: 'link', url: '//evil.example' })
    expect(openExternalURL).not.toHaveBeenCalled()
  })

  // --- error badge ---------------------------------------------------------------

  it('renders an error message from the frame as a plain-text badge', () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    postFromFrame(frameWindow, { v: 1, type: 'error', message: 'таблица не построилась' })
    const badge = container.querySelector('[data-testid="artifact-error-badge"]')
    expect(badge?.textContent).toContain('таблица не построилась')
  })

  // --- export modal ----------------------------------------------------------------

  it('opens the export modal and renders the payload as PLAIN TEXT (an HTML-shaped payload stays inert)', async () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    const hostile = '<img src=x onerror="alert(1)"><script>alert(2)</script>&table'
    postFromFrame(frameWindow, { v: 1, type: 'export', format: 'text', payload: hostile })

    // Radix portals the dialog into document.body.
    const payload = document.querySelector('[data-testid="artifact-export-payload"]')
    expect(payload).not.toBeNull()
    // The payload is a TEXT node, never parsed markup: no img, no script.
    expect(payload?.querySelector('img')).toBeNull()
    expect(payload?.querySelector('script')).toBeNull()
    expect(payload?.textContent).toContain(hostile)
    expect(document.body.textContent).toContain('Экспорт артефакта')
  })

  it('saves the payload through the native save dialog and shows the written path', async () => {
    vi.mocked(saveAnswerArtifactExport).mockResolvedValue('/proj/artifact.json')
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    postFromFrame(frameWindow, { v: 1, type: 'export', format: 'json', payload: '{"a":1}' })

    const saveButton = [...document.body.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Сохранить в файл'),
    )
    expect(saveButton).toBeDefined()
    await act(async () => {
      saveButton?.click()
      await vi.advanceTimersByTimeAsync(0)
    })

    expect(saveAnswerArtifactExport).toHaveBeenCalledTimes(1)
    expect(saveAnswerArtifactExport).toHaveBeenCalledWith('json', '{"a":1}')
    expect(document.querySelector('[data-testid="artifact-save-state"]')?.textContent).toContain(
      '/proj/artifact.json',
    )
  })

  it('keeps the modal idle when the user cancels the native save dialog', async () => {
    vi.mocked(saveAnswerArtifactExport).mockResolvedValue(null)
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    postFromFrame(frameWindow, { v: 1, type: 'export', format: 'text', payload: 'x' })

    const saveButton = [...document.body.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Сохранить в файл'),
    )
    await act(async () => {
      saveButton?.click()
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(saveAnswerArtifactExport).toHaveBeenCalledTimes(1)
    // Cancel = no feedback state at all — the modal stays usable.
    expect(document.querySelector('[data-testid="artifact-save-state"]')).toBeNull()
  })

  it('shows an inline error when the save fails (never a toast while the modal is open)', async () => {
    vi.mocked(saveAnswerArtifactExport).mockRejectedValue(new Error('boom'))
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    postFromFrame(frameWindow, { v: 1, type: 'export', format: 'text', payload: 'x' })

    const saveButton = [...document.body.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Сохранить в файл'),
    )
    await act(async () => {
      saveButton?.click()
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(document.querySelector('[data-testid="artifact-save-state"]')?.textContent).toContain(
      'Не удалось сохранить файл',
    )
  })

  it('closes the export modal and resets its save feedback', async () => {
    vi.mocked(saveAnswerArtifactExport).mockResolvedValue('/proj/a.txt')
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    postFromFrame(frameWindow, { v: 1, type: 'export', format: 'text', payload: 'x' })
    const closeButton = [...document.body.querySelectorAll('button')].find((b) =>
      b.textContent === 'Закрыть',
    )
    await act(async () => {
      closeButton?.click()
    })
    expect(document.querySelector('[data-testid="artifact-export-payload"]')).toBeNull()

    // A second export message opens a clean modal (feedback reset).
    postFromFrame(frameWindow, { v: 1, type: 'export', format: 'text', payload: 'y' })
    expect(document.querySelector('[data-testid="artifact-save-state"]')).toBeNull()
  })

  it('drops oversize and malformed export messages without opening the modal', () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    postFromFrame(frameWindow, { v: 1, type: 'export', format: 'text', payload: 'a'.repeat(64 * 1024 + 1) })
    postFromFrame(frameWindow, { v: 1, type: 'export', format: 'html', payload: '<b>x</b>' })
    postFromFrame(frameWindow, { v: 2, type: 'export', format: 'text', payload: 'x' })
    expect(document.querySelector('[data-testid="artifact-export-payload"]')).toBeNull()
    expect(document.body.textContent).not.toContain('Экспорт артефакта')
  })

  // --- listener lifecycle --------------------------------------------------------

  it('removes the window listener on unmount (a late message reaches no handler)', () => {
    render({ taskId: 'task-1', categories: ['Сравнение'] })
    const frameWindow = frame()?.contentWindow ?? null
    act(() => {
      root.unmount()
    })
    postFromFrame(frameWindow, { v: 1, type: 'link', url: 'https://evil.example/late' })
    expect(openExternalURL).not.toHaveBeenCalled()
  })

  // --- the plain-text rendering pin ------------------------------------------------

  it('uses zero dangerouslySetInnerHTML in the new artifact files', () => {
    const files = [
      'src/components/chat/AnswerArtifactFrame.tsx',
      'src/lib/answerArtifactMessages.ts',
      'src/api/answerPresent.ts',
    ]
    for (const file of files) {
      const source = readFileSync(join(process.cwd(), file), 'utf8')
      expect(source, `${file} must not use dangerouslySetInnerHTML`).not.toContain(
        'dangerouslySetInnerHTML',
      )
    }
  })
})
