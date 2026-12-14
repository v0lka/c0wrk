// @vitest-environment jsdom
// Tests for AnswerPresentationCard — the presentation controls of a FINAL
// assistant answer (ADR-154, amended by ADR-156), rendered inside the message
// footer row. The chat never renders the formatted HTML: no prepared artifact
// → ONE "Format" button (WandSparkles); a generated artifact → "Reformat"
// (RefreshCcw) + "View" (ScanEye). Retry uses Repeat2, the indicator uses
// LoaderCircle, the error uses CircleAlert. Every control matches the Copy
// control's style (MESSAGE_FOOTER_CONTROL_CLASS) and shares its hover reveal
// through MessageFooter. Format opens the artifact in the File Viewer's
// virtual tab; View reopens it. Gated on the effective feature switch
// (answer_presentation.enabled ∧ experimental.enabled).
//
// Follows the createRoot + jsdom harness pattern (see
// AnswerArtifactFrame.test.tsx).

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const generateAnswerPresentationMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/answerPresent', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/answerPresent')>()
  return { ...actual, generateAnswerPresentation: generateAnswerPresentationMock }
})
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn() },
}))

import { AnswerPresentationCard } from './AnswerPresentationCard'
import { MESSAGE_FOOTER_CONTROL_CLASS } from './messageControlStyles'
import { useAnswerPresentationsStore } from '@/stores/answerPresentationsStore'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import type { AnswerPresentationRow } from '@/api/answerPresent'

const SESSION = 'sess-1'
const ANSWER = 'answer-1'

function makeRow(overrides: Partial<AnswerPresentationRow> = {}): AnswerPresentationRow {
  return {
    session_id: SESSION,
    answer_id: ANSWER,
    category: 'status_report',
    secondary_categories: null,
    status: 'generated',
    html: '<p>done</p>',
    language: 'ru',
    input_tokens: 100,
    output_tokens: 20,
    created_at: '2026-12-13T10:00:00Z',
    ...overrides,
  }
}

let container: HTMLDivElement
let root: Root

function renderCard(answerId = ANSWER): void {
  act(() => {
    root.render(createElement(AnswerPresentationCard, { sessionId: SESSION, answerId }))
  })
}

function text(): string {
  return container.textContent ?? ''
}

function click(testId: string): void {
  const el = container.querySelector(`[data-testid="${testId}"]`)
  if (!(el instanceof HTMLElement)) throw new Error(`no element ${testId}`)
  act(() => { el.click() })
}

beforeEach(() => {
  generateAnswerPresentationMock.mockReset()
  useAnswerPresentationsStore.setState({
    sessionId: SESSION,
    rows: {},
    loading: false,
    generating: {},
    errors: {},
    gateEnabled: true,
    gateLoaded: true,
  })
  useExperimentalStore.setState({ enabled: true, loaded: true })
  useFileViewerStore.setState({ files: {}, openTabs: [], activeFile: null, highlightLine: null, fileIcons: {}, scrollPositions: {} })

  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => { root.unmount() })
  container.remove()
})

describe('AnswerPresentationCard', () => {
  it('renders no controls while the gate is off', () => {
    useAnswerPresentationsStore.setState({ gateEnabled: false })
    renderCard()
    expect(text()).toBe('')
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()
    expect(container.querySelector('[data-testid="message-footer-divider"]')).toBeNull()
  })

  it('renders the vertical separator before its controls only while the gate is on', () => {
    renderCard()
    const divider = container.querySelector('[data-testid="message-footer-divider"]')
    const format = container.querySelector('[data-testid="answer-present-button"]')
    expect(divider).not.toBeNull()
    expect(format).not.toBeNull()
    expect(
      divider!.compareDocumentPosition(format!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    act(() => {
      useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    })
    const reformat = container.querySelector('[data-testid="answer-reformat-button"]')
    expect(
      container
        .querySelector('[data-testid="message-footer-divider"]')!
        .compareDocumentPosition(reformat!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()

    act(() => {
      useAnswerPresentationsStore.setState({ gateEnabled: false })
    })
    expect(container.querySelector('[data-testid="message-footer-divider"]')).toBeNull()
  })

  it('renders no controls when the experimental master gate is off (the conjunction)', () => {
    useExperimentalStore.setState({ enabled: false, loaded: true })
    renderCard()
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()

    act(() => {
      useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    })
    expect(container.querySelector('[data-testid="answer-reformat-button"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-view-button"]')).toBeNull()
  })

  it('never renders the formatted HTML inline', () => {
    useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    renderCard()
    expect(container.querySelector('[data-testid="artifact-frame"]')).toBeNull()
    expect(container.querySelector('[data-testid="artifact-iframe"]')).toBeNull()
    // No toggle / chips / hide / old expand affordances remain in the chat.
    expect(container.querySelector('[data-testid="answer-view-toggle"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-category-chip"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-hide-action"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-expand-action"]')).toBeNull()
  })

  it('offers ONE Format button when no presentation row exists', () => {
    renderCard()
    const button = container.querySelector('[data-testid="answer-present-button"]')
    expect(button?.textContent).toBe('Format')
    expect(container.querySelector('[data-testid="answer-reformat-button"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-view-button"]')).toBeNull()
  })

  it('offers Reformat and View (with icons) for a generated row', () => {
    useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    renderCard()
    const reformat = container.querySelector('[data-testid="answer-reformat-button"]')
    const view = container.querySelector('[data-testid="answer-view-button"]')
    expect(reformat?.textContent).toBe('Reformat')
    expect(view?.textContent).toBe('View')
    expect(reformat?.querySelector('svg')).not.toBeNull()
    expect(view?.querySelector('svg')).not.toBeNull()
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()
  })

  it('styles every action button exactly like the message copy control', () => {
    renderCard()
    const format = container.querySelector('[data-testid="answer-present-button"]') as HTMLElement
    expect(format.className).toBe(MESSAGE_FOOTER_CONTROL_CLASS)
    expect(format.className).not.toContain('success')

    act(() => {
      useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    })
    for (const id of ['answer-reformat-button', 'answer-view-button']) {
      const button = container.querySelector(`[data-testid="${id}"]`) as HTMLElement
      expect(button.className).toBe(MESSAGE_FOOTER_CONTROL_CLASS)
      expect(button.className).not.toContain('success')
    }
  })

  it('uses the unused footer icons for every control', () => {
    renderCard()
    expect(
      container.querySelector('[data-testid="answer-present-button"] svg')?.getAttribute('class'),
    ).toContain('lucide-wand-sparkles')

    act(() => {
      useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    })
    expect(
      container.querySelector('[data-testid="answer-reformat-button"] svg')?.getAttribute('class'),
    ).toContain('lucide-refresh-ccw')
    expect(
      container.querySelector('[data-testid="answer-view-button"] svg')?.getAttribute('class'),
    ).toContain('lucide-scan-eye')
  })

  it('styles the indicator like a passive footer control and uses the unused spinner icon', () => {
    useAnswerPresentationsStore.setState({ generating: { [ANSWER]: true } })
    renderCard()
    const indicator = container.querySelector(
      '[data-testid="answer-presentation-indicator"]',
    ) as HTMLElement
    expect(indicator.className).toContain('px-1.5 py-1 text-xs text-muted-foreground')
    expect(indicator.querySelector('svg')?.getAttribute('class')).toContain('lucide-loader-circle')
  })

  it('offers Format again for a declined row (no prepared HTML)', () => {
    useAnswerPresentationsStore.setState({
      rows: { [ANSWER]: makeRow({ status: 'declined', category: 'prose', html: '' }) },
    })
    renderCard()
    expect(container.querySelector('[data-testid="answer-present-button"]')?.textContent).toBe('Format')
    expect(container.querySelector('[data-testid="answer-view-button"]')).toBeNull()
  })

  it('keeps each answer’s controls independent (per-answer rows)', () => {
    useAnswerPresentationsStore.setState({
      rows: { 'answer-other': makeRow({ answer_id: 'answer-other' }) },
    })
    renderCard(ANSWER)
    expect(container.querySelector('[data-testid="answer-present-button"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="answer-view-button"]')).toBeNull()
  })

  it('shows only the cosmetic indicator while a pass is in flight', () => {
    useAnswerPresentationsStore.setState({ generating: { [ANSWER]: true } })
    renderCard()
    expect(text()).toContain('Formatting answer…')
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()

    act(() => {
      useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    })
    expect(container.querySelector('[data-testid="answer-reformat-button"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-view-button"]')).toBeNull()
  })

  it('shows the inline error with a retry after a failed manual pass', async () => {
    generateAnswerPresentationMock.mockRejectedValue(new Error('answer presentation is disabled'))
    renderCard()
    click('answer-present-button')
    await act(async () => {})

    const errorEl = container.querySelector('[data-testid="answer-presentation-error"]')
    expect(errorEl).not.toBeNull()
    expect(text()).toContain('answer presentation is disabled')
    expect(text()).toContain('Retry')
    expect(errorEl?.querySelector('svg')?.getAttribute('class')).toContain('lucide-circle-alert')
    const retryButton = errorEl?.querySelector(
      '[data-testid="answer-retry-button"]',
    ) as HTMLElement
    expect(retryButton.className).toContain(MESSAGE_FOOTER_CONTROL_CLASS)
    expect(retryButton.className).not.toContain('success')
    expect(retryButton.querySelector('svg')?.getAttribute('class')).toContain('lucide-repeat2')

    // Retry re-runs the pass.
    generateAnswerPresentationMock.mockReset()
    generateAnswerPresentationMock.mockResolvedValue({
      session_id: SESSION,
      presentations: [],
      presentation: makeRow(),
    })
    act(() => { retryButton.click() })
    await act(async () => {})
    expect(generateAnswerPresentationMock).toHaveBeenCalledWith(SESSION, ANSWER)
  })

  it('Format prepares the HTML and opens it in the viewer', async () => {
    generateAnswerPresentationMock.mockResolvedValue({
      session_id: SESSION,
      presentations: [],
      presentation: makeRow(),
    })
    renderCard()
    click('answer-present-button')
    await act(async () => {})
    expect(generateAnswerPresentationMock).toHaveBeenCalledWith(SESSION, ANSWER)
    const s = useFileViewerStore.getState()
    expect(s.activeFile).toBe('c0wrk:answer:answer-1')
    expect(s.files['c0wrk:answer:answer-1']?.virtual).toBe(true)
    // The row landed: the controls are now Reformat + View.
    expect(container.querySelector('[data-testid="answer-reformat-button"]')).not.toBeNull()
  })

  it('Reformat regenerates without forcing the viewer open', async () => {
    useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    generateAnswerPresentationMock.mockResolvedValue({
      session_id: SESSION,
      presentations: [],
      presentation: makeRow({ created_at: '2026-12-13T12:00:00Z' }),
    })
    renderCard()
    click('answer-reformat-button')
    await act(async () => {})
    expect(generateAnswerPresentationMock).toHaveBeenCalledWith(SESSION, ANSWER)
    expect(useFileViewerStore.getState().activeFile).toBeNull()
  })

  it('View opens the c0wrk:answer:<answer_id> virtual tab in the file viewer', () => {
    useAnswerPresentationsStore.setState({ rows: { [ANSWER]: makeRow() } })
    renderCard()
    click('answer-view-button')
    const s = useFileViewerStore.getState()
    expect(s.openTabs).toEqual(['c0wrk:answer:answer-1'])
    expect(s.activeFile).toBe('c0wrk:answer:answer-1')
    expect(s.files['c0wrk:answer:answer-1']?.virtual).toBe(true)
  })

  it('does not treat a declined pass as an artifact — the viewer does not open', async () => {
    generateAnswerPresentationMock.mockResolvedValue({
      session_id: SESSION,
      presentations: [],
      presentation: makeRow({ status: 'declined', category: 'prose', html: '' }),
    })
    renderCard()
    click('answer-present-button')
    await act(async () => {})
    expect(useFileViewerStore.getState().activeFile).toBeNull()
  })
})
