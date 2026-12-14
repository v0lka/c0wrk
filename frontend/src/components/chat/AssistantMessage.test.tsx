// @vitest-environment jsdom
// Layout contract for the answer-presentation controls on a final assistant
// answer: they render in the message footer row — the same row as the copy
// control — to its right and separated by a vertical divider, while the
// untouched original markdown stays the chat surface.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'

vi.mock('@/components/MarkdownViewer', () => ({
  MarkdownViewer: ({ content }: { content: string }) => <div data-md={content} />,
}))

vi.mock('@/api/runtime', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/runtime')>()
  return { ...actual, isWebTransport: () => false }
})

const generateAnswerPresentationMock = vi.hoisted(() => vi.fn())

vi.mock('@/api/answerPresent', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/answerPresent')>()
  return { ...actual, generateAnswerPresentation: generateAnswerPresentationMock }
})

vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn() },
}))

import { AssistantMessage } from './AssistantMessage'
import { useAnswerPresentationsStore } from '@/stores/answerPresentationsStore'
import { useExperimentalStore } from '@/stores/experimentalStore'

const SESSION = 'sess-1'
const ANSWER = 'answer-1'
const CONTENT = 'the original answer markdown'

const assistantItem: Extract<DisplayItem, { kind: 'assistant' }> = {
  kind: 'assistant',
  message: {
    id: 'm1',
    sessionId: SESSION,
    type: 'assistant',
    content: CONTENT,
    metadata: { answer_id: ANSWER },
    timestamp: 0,
  } satisfies ChatMessageUI,
}

let container: HTMLDivElement
let root: Root

function render(): void {
  act(() => {
    root.render(<AssistantMessage item={assistantItem} />)
  })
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

describe('AssistantMessage answer-presentation controls', () => {
  it('renders the presentation controls in the footer row right of copy, after a divider', () => {
    render()

    // The original markdown is the chat surface.
    expect(container.querySelector('[data-md]')).not.toBeNull()

    const presentButton = container.querySelector('[data-testid="answer-present-button"]')
    expect(presentButton).not.toBeNull()

    const copyButton = Array.from(container.querySelectorAll('button')).find(
      (b) => b.textContent === 'Copy',
    )
    expect(copyButton).toBeDefined()

    const divider = container.querySelector('[data-testid="message-footer-divider"]')
    expect(divider).not.toBeNull()

    // Copy, divider, and the presentation control share the same footer row.
    const row = copyButton!.closest('.h-6') as HTMLElement | null
    expect(row).not.toBeNull()
    expect(presentButton!.closest('.h-6')).toBe(row)
    expect(divider!.closest('.h-6')).toBe(row)

    // They also share the single hover-reveal wrapper, so they appear and
    // disappear in lockstep with the copy control.
    const reveal = copyButton!.parentElement as HTMLElement
    expect(reveal.className).toContain('opacity-0')
    expect(reveal.className).toContain('group-hover:opacity-100')
    expect(reveal.contains(divider!)).toBe(true)
    expect(reveal.contains(presentButton!)).toBe(true)

    // Order: Copy → divider → Format.
    expect(
      copyButton!.compareDocumentPosition(divider!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
    expect(
      divider!.compareDocumentPosition(presentButton!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
  })

  it('renders no presentation controls in the footer while the gate is off', () => {
    useExperimentalStore.setState({ enabled: false, loaded: true })
    render()
    expect(container.querySelector('[data-testid="answer-present-button"]')).toBeNull()
    expect(container.querySelector('[data-testid="message-footer-divider"]')).toBeNull()
    expect(container.querySelector('[data-md]')).not.toBeNull()
  })
})
