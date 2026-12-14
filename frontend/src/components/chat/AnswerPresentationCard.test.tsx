// @vitest-environment jsdom
// Tests for AnswerPresentationCard — the presentation surface of the final
// assistant message card (ADR-154): the progressive rhythm (markdown until a
// row lands; the row never replaces the answer), the «Оригинал / Оформлено»
// toggle swap (markdown ↔ the sandboxed frame), the category chip, the
// actions (regenerate / hide / expand to the viewer's virtual tab), the
// cosmetic generating indicator, the inline error + retry, and the manual
// «Оформить» action's gate. The artifact frame itself is mocked at the
// component boundary (its own 20-test suite pins it) — these tests pin OUR
// wiring: which half renders, with which props, under which state.
//
// Follows the createRoot + jsdom harness pattern (see
// AnswerArtifactFrame.test.tsx).

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const generateAnswerPresentationMock = vi.hoisted(() => vi.fn())
const getBlackboardStateMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/answerPresent', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/answerPresent')>()
  return { ...actual, generateAnswerPresentation: generateAnswerPresentationMock }
})
vi.mock('@/api/blackboard', () => ({
  getBlackboardState: getBlackboardStateMock,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn() },
}))
// The frame is a sibling module — the mock specifier resolves to the same
// file the card imports. The stub surfaces its props for assertions (the
// categories join mirrors the real frame's compact chrome text).
vi.mock('./AnswerArtifactFrame', () => ({
  AnswerArtifactFrame: ({ taskId, categories }: { taskId: string; categories: readonly string[] }) =>
    createElement('div', {
      'data-testid': 'artifact-frame',
      'data-task': taskId,
      'data-categories': categories.join(' · '),
    }),
}))

import { AnswerPresentationCard } from './AnswerPresentationCard'
import { useAnswerPresentationsStore } from '@/stores/answerPresentationsStore'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import type { AnswerPresentationRow } from '@/api/answerPresent'

const SESSION = 'sess-1'

function makeRow(overrides: Partial<AnswerPresentationRow> = {}): AnswerPresentationRow {
  return {
    session_id: SESSION,
    task_id: 'task-1',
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

const MARKDOWN_TEXT = 'the original answer markdown'
const markdown = createElement('p', null, MARKDOWN_TEXT)

function renderCard(): void {
  act(() => {
    root.render(createElement(AnswerPresentationCard, { sessionId: SESSION, markdown }))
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
  getBlackboardStateMock.mockReset()
  useAnswerPresentationsStore.setState({
    sessionId: SESSION,
    row: null,
    loading: false,
    generating: false,
    error: null,
    view: 'original',
    hidden: false,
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
  it('renders the markdown alone while no row exists and the gate is off', () => {
    useAnswerPresentationsStore.setState({ gateEnabled: false })
    renderCard()
    expect(text()).toContain(MARKDOWN_TEXT)
    expect(container.querySelector('[data-testid="answer-presentation-chrome"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()
  })

  it('offers the manual «Оформить» action when no row exists and the effective gate is on', () => {
    renderCard()
    expect(text()).toContain(MARKDOWN_TEXT)
    expect(container.querySelector('[data-testid="answer-present-button"]')).not.toBeNull()
  })

  it('hides the manual action when the experimental master gate is off (the conjunction)', () => {
    useExperimentalStore.setState({ enabled: false, loaded: true })
    renderCard()
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()
  })

  it('shows only the cosmetic indicator while a pass is in flight (no chrome, no second action)', () => {
    useAnswerPresentationsStore.setState({ generating: true })
    renderCard()
    expect(text()).toContain('Оформляю ответ…')
    expect(text()).toContain(MARKDOWN_TEXT)
    expect(container.querySelector('[data-testid="answer-presentation-chrome"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()
  })

  it('renders the toggle, the localized category chip and the actions for a generated row (markdown on top)', () => {
    useAnswerPresentationsStore.setState({ row: makeRow() })
    renderCard()
    const chrome = container.querySelector('[data-testid="answer-presentation-chrome"]')
    expect(chrome).not.toBeNull()
    expect(container.querySelector('[data-testid="answer-view-toggle"]')).not.toBeNull()
    // The chip label renders in the answer's language (ru → «Отчёт»).
    expect(container.querySelector('[data-testid="answer-category-chip"]')?.textContent).toBe('Отчёт')
    expect(container.querySelector('[data-testid="answer-regenerate-action"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="answer-hide-action"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="answer-expand-action"]')).not.toBeNull()
    // The progressive rhythm: the ORIGINAL markdown stays the surface.
    expect(text()).toContain(MARKDOWN_TEXT)
    expect(container.querySelector('[data-testid="artifact-frame"]')).toBeNull()
  })

  it('renders the primary chip plus the secondary chips in the answer language', () => {
    useAnswerPresentationsStore.setState({
      row: makeRow({
        secondary_categories: [
          { category: 'diagram', sections: ['Chart'] },
          { category: 'explainer', sections: [] },
        ],
      }),
    })
    renderCard()
    // The primary chip keeps its own testid; the secondaries render as
    // muted «+Label» chips beside it (the sections never ride the chips).
    expect(container.querySelector('[data-testid="answer-category-chip"]')?.textContent).toBe('Отчёт')
    const secondary = container.querySelectorAll('[data-testid="answer-secondary-category-chip"]')
    expect([...secondary].map((el) => el.textContent)).toEqual(['+Диаграмма', '+Объяснение'])
    expect(secondary[0]?.className).toContain('text-muted-foreground')
  })

  it('renders the secondary chips in English when the answer language is en', () => {
    useAnswerPresentationsStore.setState({
      row: makeRow({
        language: 'en',
        secondary_categories: [{ category: 'diagram', sections: [] }],
      }),
    })
    renderCard()
    expect(container.querySelector('[data-testid="answer-category-chip"]')?.textContent).toBe('Status report')
    expect(
      [...container.querySelectorAll('[data-testid="answer-secondary-category-chip"]')].map(
        (el) => el.textContent,
      ),
    ).toEqual(['+Diagram'])
  })

  it('renders no secondary chips for a row without secondaries (the primary stands alone)', () => {
    useAnswerPresentationsStore.setState({ row: makeRow({ secondary_categories: null }) })
    renderCard()
    expect(container.querySelector('[data-testid="answer-category-chip"]')).not.toBeNull()
    expect(container.querySelectorAll('[data-testid="answer-secondary-category-chip"]')).toHaveLength(0)
  })

  it('passes the primary and secondary labels to the artifact frame (formatted view)', () => {
    useAnswerPresentationsStore.setState({
      row: makeRow({
        secondary_categories: [
          { category: 'diagram', sections: ['Chart'] },
          { category: 'explainer', sections: [] },
        ],
      }),
      view: 'formatted',
    })
    renderCard()
    // One compact label set: primary first, then the secondaries.
    expect(container.querySelector('[data-testid="artifact-frame"]')?.getAttribute('data-categories')).toBe(
      'Отчёт · Диаграмма · Объяснение',
    )
  })

  it('renders neither chrome nor frame for a declined row (markdown remains the surface)', () => {
    useAnswerPresentationsStore.setState({ row: makeRow({ status: 'declined', category: 'prose', html: '' }) })
    renderCard()
    expect(text()).toContain(MARKDOWN_TEXT)
    expect(container.querySelector('[data-testid="answer-presentation-chrome"]')).toBeNull()
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()
  })

  it('swaps the markdown for the artifact frame when the view flips to «Оформлено»', () => {
    useAnswerPresentationsStore.setState({ row: makeRow(), view: 'formatted' })
    renderCard()
    const frame = container.querySelector('[data-testid="artifact-frame"]')
    expect(frame).not.toBeNull()
    expect(frame?.getAttribute('data-task')).toBe('task-1')
    expect(frame?.getAttribute('data-categories')).toBe('Отчёт')
    // The original markdown is swapped OUT (one half at a time).
    expect(text()).not.toContain(MARKDOWN_TEXT)

    // Toggling back restores the original.
    click('answer-view-toggle')
    const original = container.querySelectorAll('[data-testid="answer-view-toggle"] button')[0]
    if (!(original instanceof HTMLElement)) throw new Error('no original toggle button')
    act(() => { original.click() })
    expect(text()).toContain(MARKDOWN_TEXT)
    expect(container.querySelector('[data-testid="artifact-frame"]')).toBeNull()
  })

  it('hide dismisses the presentation (markdown only, no chrome)', () => {
    useAnswerPresentationsStore.setState({ row: makeRow() })
    renderCard()
    click('answer-hide-action')
    expect(text()).toContain(MARKDOWN_TEXT)
    expect(container.querySelector('[data-testid="answer-presentation-chrome"]')).toBeNull()
  })

  it('expand opens the c0wrk:answer:<task_id> virtual tab in the file viewer', () => {
    useAnswerPresentationsStore.setState({ row: makeRow() })
    renderCard()
    click('answer-expand-action')
    const s = useFileViewerStore.getState()
    expect(s.openTabs).toEqual(['c0wrk:answer:task-1'])
    expect(s.activeFile).toBe('c0wrk:answer:task-1')
    expect(s.files['c0wrk:answer:task-1']?.virtual).toBe(true)
  })

  it('regenerate runs the manual pass through the store (row task id)', async () => {
    useAnswerPresentationsStore.setState({ row: makeRow() })
    renderCard()
    generateAnswerPresentationMock.mockResolvedValue({
      session_id: SESSION,
      presentation: makeRow({ created_at: '2026-12-13T12:00:00Z' }),
    })
    click('answer-regenerate-action')
    await act(async () => {})
    expect(generateAnswerPresentationMock).toHaveBeenCalledWith(SESSION, 'task-1')
    // The manual pass flips the view to the fresh formatted half.
    expect(container.querySelector('[data-testid="artifact-frame"]')).not.toBeNull()
  })

  it('shows the inline error with a retry after a failed manual pass', async () => {
    getBlackboardStateMock.mockResolvedValue({ task_id: 'task-9' } as never)
    generateAnswerPresentationMock.mockRejectedValue(new Error('answer presentation is disabled'))
    renderCard()
    click('answer-present-button')
    await act(async () => {})
    const errorRow = container.querySelector('[data-testid="answer-presentation-error"]')
    expect(errorRow?.textContent).toContain('answer presentation is disabled')
    expect(errorRow?.textContent).toContain('Повторить')
  })
})
