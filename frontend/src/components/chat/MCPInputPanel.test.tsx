// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Mock the chat store: the panel selects updateMessage/setActivityStatus and
// re-reads the live message list for the stale-click guard, so the mock
// exposes both the selector surface and a controllable message map.
const { storeState, emitMock } = vi.hoisted(() => {
  const storeState = {
    messages: {} as Record<string, Array<{ id: string; metadata?: Record<string, unknown> }>>,
    updateMessage: vi.fn(),
    setActivityStatus: vi.fn(),
  }
  return { storeState, emitMock: vi.fn() }
})
vi.mock('@/stores/chatStore', () => ({
  useChatStore: Object.assign(
    (selector: (s: typeof storeState) => unknown) => selector(storeState),
    { getState: () => storeState },
  ),
  selectSessionMessages: (state: typeof storeState, sessionId: string) => state.messages[sessionId] ?? [],
}))
// Mock the runtime so no real window.runtime binding is touched and the
// emitted mcp_input_response payloads can be asserted.
vi.mock('@/api/runtime', () => ({ emit: emitMock }))

import { MCPInputPanel } from './MCPInputPanel'
import { MAX_ANSWER_CONTENT_BYTES } from '@/lib/mcpInputSchema'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'

type MCPInputItem = Extract<DisplayItem, { kind: 'mcp_input' }>

const SESSION = 'sess-1'
const MSG_ID = 'mcp-input-req-1'

/** Build the live card item and seed the mock store with its message so the
 *  stale-click guard finds it unresolved. */
function makeItem(metadata: Record<string, unknown>, resolved = false): MCPInputItem {
  const message: ChatMessageUI = {
    id: MSG_ID,
    sessionId: SESSION,
    type: 'mcp_input',
    content: typeof metadata.message === 'string' ? metadata.message : '',
    metadata: resolved ? { ...metadata, resolved: true } : metadata,
    timestamp: 0,
  }
  storeState.messages[SESSION] = [{ id: MSG_ID, metadata: message.metadata }]
  return { kind: 'mcp_input', message }
}

/** Set a controlled input value in a way React detects (native setter + the
 *  event React's onChange normalizes to for this control type). */
function setInputValue(input: HTMLInputElement | HTMLTextAreaElement, value: string) {
  act(() => {
    const proto = input instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
    Object.getOwnPropertyDescriptor(proto, 'value')?.set?.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function setSelectValue(select: HTMLSelectElement, value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')?.set?.call(select, value)
    select.dispatchEvent(new Event('change', { bubbles: true }))
  })
}

function clickButton(container: HTMLElement, text: string) {
  const button = Array.from(container.querySelectorAll('button'))
    .find(b => (b.textContent ?? '').trim() === text)
  expect(button, `button "${text}" must exist`).toBeDefined()
  act(() => { (button as HTMLButtonElement).click() })
}

const OBJECT_SCHEMA = JSON.stringify({
  type: 'object',
  properties: {
    city: { type: 'string', title: 'City', description: 'Which city?' },
    days: { type: 'integer' },
    strict: { type: 'boolean' },
    unit: { type: 'string', enum: ['celsius', 'fahrenheit'] },
  },
  required: ['city'],
})

const baseMetadata = {
  request_id: 'req-1',
  server: 'weather',
  message: 'Which city should the forecast cover?',
  schema: OBJECT_SCHEMA,
}

describe('MCPInputPanel — schema-driven form', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
    emitMock.mockClear()
    storeState.updateMessage.mockClear()
    storeState.setActivityStatus.mockClear()
    storeState.messages[SESSION] = []
  })

  afterEach(() => {
    act(() => { root.unmount() })
    container.remove()
    document.body.replaceChildren()
  })

  const render = (item: MCPInputItem) =>
    act(() => { root.render(<MCPInputPanel item={item} />) })

  it('renders typed fields from a supported object schema', () => {
    render(makeItem(baseMetadata))

    expect(container.querySelector('[data-testid="mcp-input-form"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="mcp-input-json"]')).toBeNull()

    // Every property renders a labeled control of its type.
    const labels = Array.from(container.querySelectorAll('label')).map(l => l.textContent ?? '')
    expect(labels.some(t => t.includes('City'))).toBe(true)
    expect(labels.some(t => t.includes('days'))).toBe(true)
    expect(labels.some(t => t.includes('strict'))).toBe(true)
    expect(labels.some(t => t.includes('unit'))).toBe(true)

    expect(container.querySelector('input[type="number"]')).not.toBeNull()
    expect(container.querySelector('input[type="checkbox"]')).not.toBeNull()

    // The enum property renders a closed select, not a free-text input.
    const select = container.querySelector('select')
    expect(select).not.toBeNull()
    const options = Array.from(select!.querySelectorAll('option')).map(o => o.value)
    expect(options).toEqual(['', 'celsius', 'fahrenheit'])

    // The property description is shown as a hint.
    expect(container.textContent).toContain('Which city?')
    // Requiredness is marked.
    expect(container.querySelector('[data-testid="mcp-input-form"] sup, [data-testid="mcp-input-form"] .text-destructive')).not.toBeNull()
  })

  it('renders the plain-text message with the untrusted header attribution', () => {
    render(makeItem(baseMetadata))

    expect(container.textContent).toContain('MCP server')
    expect(container.textContent).toContain('weather')
    expect(container.textContent).toContain('requests input')
    // The message is rendered as plain text (present verbatim, not markdown).
    const message = container.querySelector('[data-testid="mcp-input-message"]')
    expect(message?.textContent).toContain('Which city should the forecast cover?')
  })

  it('marks the card untrusted with styling distinct from ask_user', () => {
    render(makeItem(baseMetadata))

    // The untrusted badge is rendered and named.
    const badge = Array.from(container.querySelectorAll('span'))
      .find(el => (el.textContent ?? '').trim() === 'Untrusted')
    expect(badge).toBeDefined()

    // The card chrome is destructive-accented, NOT the info accent ask_user uses.
    const card = container.querySelector('[data-testid="mcp-input-card"]') as HTMLElement
    expect(card).not.toBeNull()
    expect(card.className).toContain('border-destructive')
    expect(card.className).not.toContain('border-info')
    expect(card.className).not.toContain('bg-info')
  })

  it('caps a very long untrusted message for display', () => {
    const longMessage = 'x'.repeat(4500)
    render(makeItem({ ...baseMetadata, message: longMessage }))

    const message = container.querySelector('[data-testid="mcp-input-message"]')
    expect(message?.textContent).toContain('(truncated)')
    expect(message?.textContent?.length ?? 0).toBeLessThan(longMessage.length)
  })

  it('falls back to a JSON textarea when the schema is outside the subset', () => {
    render(makeItem({ ...baseMetadata, schema: '{"type":"object","properties":{"a":{"type":"array"}}}' }))

    expect(container.querySelector('[data-testid="mcp-input-json"]')).not.toBeNull()
    expect(container.querySelector('[data-testid="mcp-input-form"]')).toBeNull()
    expect(container.querySelector('textarea')).not.toBeNull()
    // The raw schema is visible as inert text (for reference), not parsed.
    expect(container.textContent).toContain('Requested schema')
  })

  it('falls back to a JSON textarea when the schema is not parseable', () => {
    render(makeItem({ ...baseMetadata, schema: 'not json' }))
    expect(container.querySelector('[data-testid="mcp-input-json"]')).not.toBeNull()
  })

  it('emits accept with the typed form values as JSON content', () => {
    render(makeItem(baseMetadata))

    // Submit is gated until the required field is filled.
    const submit = () => Array.from(container.querySelectorAll('button'))
      .find(b => (b.textContent ?? '').trim() === 'Submit') as HTMLButtonElement
    expect(submit().disabled).toBe(true)

    setInputValue(container.querySelector('input[type="text"]') as HTMLInputElement, 'Berlin')
    setInputValue(container.querySelector('input[type="number"]') as HTMLInputElement, '3')
    setSelectValue(container.querySelector('select') as HTMLSelectElement, 'celsius')
    expect(submit().disabled).toBe(false)

    clickButton(container, 'Submit')

    expect(emitMock).toHaveBeenCalledTimes(1)
    expect(emitMock).toHaveBeenCalledWith('mcp_input_response', {
      request_id: 'req-1',
      action: 'accept',
      content: JSON.stringify({ city: 'Berlin', days: 3, strict: false, unit: 'celsius' }),
    })
    // The local settle record carries the decision + sent answer.
    expect(storeState.updateMessage).toHaveBeenCalledWith(SESSION, MSG_ID, {
      metadata: { resolved: true, decision: 'accept', answer: JSON.stringify({ city: 'Berlin', days: 3, strict: false, unit: 'celsius' }) },
    })
    expect(storeState.setActivityStatus).toHaveBeenCalledWith(SESSION, null)
  })

  it('omits empty optional fields from the accepted content', () => {
    render(makeItem(baseMetadata))

    // Fill only the required string; the optional number/enum stay empty.
    setInputValue(container.querySelector('input[type="text"]') as HTMLInputElement, 'Berlin')

    clickButton(container, 'Submit')
    expect(emitMock).toHaveBeenCalledWith('mcp_input_response', {
      request_id: 'req-1',
      action: 'accept',
      // days (number) and unit (enum) are absent — not zero, not "".
      content: JSON.stringify({ city: 'Berlin', strict: false }),
    })
  })

  it('emits decline without content', () => {
    render(makeItem(baseMetadata))
    clickButton(container, 'Decline')
    expect(emitMock).toHaveBeenCalledTimes(1)
    const payload = emitMock.mock.calls[0]![1] as Record<string, unknown>
    expect(payload).toEqual({ request_id: 'req-1', action: 'decline' })
    expect('content' in payload).toBe(false)
    expect(storeState.updateMessage).toHaveBeenCalledWith(SESSION, MSG_ID, {
      metadata: { resolved: true, decision: 'decline' },
    })
  })

  it('emits cancel without content', () => {
    render(makeItem(baseMetadata))
    clickButton(container, 'Cancel')
    expect(emitMock).toHaveBeenCalledTimes(1)
    const payload = emitMock.mock.calls[0]![1] as Record<string, unknown>
    expect(payload).toEqual({ request_id: 'req-1', action: 'cancel' })
    expect(storeState.updateMessage).toHaveBeenCalledWith(SESSION, MSG_ID, {
      metadata: { resolved: true, decision: 'cancel' },
    })
  })

  it('refuses to emit an unparseable JSON fallback answer and keeps the card live', () => {
    render(makeItem({ ...baseMetadata, schema: '{"type":"object","properties":{"a":{"type":"array"}}}' }))

    const textarea = container.querySelector('textarea') as HTMLTextAreaElement
    setInputValue(textarea, '{"city":')

    clickButton(container, 'Submit')
    expect(emitMock).not.toHaveBeenCalled()
    expect(storeState.updateMessage).not.toHaveBeenCalled()
    expect(container.querySelector('[role="alert"]')?.textContent).toContain('valid JSON')

    // Fixing the text and retrying emits the canonical compact JSON.
    setInputValue(textarea, '{"city": "Berlin", "n": 2}')
    clickButton(container, 'Submit')
    expect(emitMock).toHaveBeenCalledWith('mcp_input_response', {
      request_id: 'req-1',
      action: 'accept',
      content: '{"city":"Berlin","n":2}',
    })
  })

  it('refuses to emit an over-cap answer and keeps the card live (mirrors the wire cap)', () => {
    render(makeItem({ ...baseMetadata, schema: '{"type":"object","properties":{"a":{"type":"array"}}}' }))

    // Valid JSON, but past the 64 KiB cap the backend answer path enforces
    // (core/hitlwire MaxAnswerContentBytes) — emitting it would optimistically
    // settle this card while the wire drops the response.
    const textarea = container.querySelector('textarea') as HTMLTextAreaElement
    setInputValue(textarea, `{"pad":"${'x'.repeat(MAX_ANSWER_CONTENT_BYTES)}"}`)

    clickButton(container, 'Submit')
    expect(emitMock).not.toHaveBeenCalled()
    expect(storeState.updateMessage).not.toHaveBeenCalled()
    expect(container.querySelector('[role="alert"]')?.textContent).toContain('64 KiB')

    // A normal-size retry emits and settles.
    setInputValue(textarea, '{"city":"Berlin"}')
    clickButton(container, 'Submit')
    expect(emitMock).toHaveBeenCalledTimes(1)
    expect(emitMock).toHaveBeenCalledWith('mcp_input_response', {
      request_id: 'req-1',
      action: 'accept',
      content: '{"city":"Berlin"}',
    })
    expect(storeState.updateMessage).toHaveBeenCalledTimes(1)
  })

  it('ignores answer clicks after the card was settled elsewhere (stale-click guard)', () => {
    // The store's live copy is already resolved (a hitl_resolved broadcast
    // from another surface landed between render and click), while the
    // rendered prop still carries the active card. The click must first
    // REACH the guard: the form is made valid (required field filled, so
    // Submit is enabled and handleAccept passes its validity gate) — a
    // disabled Submit or an invalid form would suppress the emit without
    // ever exercising isSettled, making the test vacuous.
    render(makeItem(baseMetadata))
    setInputValue(container.querySelector('input[type="text"]') as HTMLInputElement, 'Berlin')
    const submit = () => Array.from(container.querySelectorAll('button'))
      .find(b => (b.textContent ?? '').trim() === 'Submit') as HTMLButtonElement
    expect(submit().disabled).toBe(false)

    storeState.messages[SESSION] = [{ id: MSG_ID, metadata: { resolved: true, decision: 'decline' } }]

    clickButton(container, 'Submit')
    expect(emitMock).not.toHaveBeenCalled()
    expect(storeState.updateMessage).not.toHaveBeenCalled()
    expect(storeState.setActivityStatus).not.toHaveBeenCalled()
  })
})

describe('MCPInputPanel — settled cards', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
    emitMock.mockClear()
    storeState.updateMessage.mockClear()
  })

  afterEach(() => {
    act(() => { root.unmount() })
    container.remove()
    document.body.replaceChildren()
  })

  const render = (item: MCPInputItem) =>
    act(() => { root.render(<MCPInputPanel item={item} />) })

  const settledMetadata = (extra: Record<string, unknown>) => ({
    ...baseMetadata,
    resolved: true,
    ...extra,
  })

  it('renders the sent answer on an accepted card', () => {
    render(makeItem(settledMetadata({ decision: 'accept', answer: '{"city":"Berlin"}' }), true))
    expect(container.textContent).toContain('Answered')
    expect(container.textContent).toContain('{"city":"Berlin"}')
    // No action buttons remain on a settled card.
    expect(Array.from(container.querySelectorAll('button')).map(b => b.textContent)).toEqual([])
  })

  it('renders a declined card', () => {
    render(makeItem(settledMetadata({ decision: 'decline' })))
    expect(container.textContent).toContain('Declined')
  })

  it('renders a cancelled card', () => {
    render(makeItem(settledMetadata({ decision: 'cancel' })))
    expect(container.textContent).toContain('Cancelled')
  })

  it('renders a neutral dismissed card when resolved without a recorded decision', () => {
    render(makeItem(settledMetadata({})))
    expect(container.textContent).toContain('Dismissed')
    // An unrecognized decision string also settles neutrally (never coerced).
    render(makeItem(settledMetadata({ decision: 'maybe' })))
    expect(container.textContent).toContain('Dismissed')
  })
})
