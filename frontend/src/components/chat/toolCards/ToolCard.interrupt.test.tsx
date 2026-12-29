// @vitest-environment jsdom
// The "Interrupt wait" header action on interruptible wait cards (the
// wait-family configs carry `interruptible: true` in the tool-card registry).
// The button is the container-gated user affordance for the InterruptWait
// RPC: it renders on a still-running MAIN-flow wait card — plain or
// `(batched)` (batch sub-calls are emitted live and run on the request
// context, so a batched wait parks live too; only a `(cached)` replay is
// excluded — fail-closed on every other gate), optimistically disables on
// click ("Interrupting…"), and disappears naturally when the tool_result
// event flips the card — while a false RPC answer is a silent no-op that
// re-enables the card exactly as it was.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { ToolCard } from './ToolCard'
import { MainFlowContext } from '../MainFlowContext'
import type { DisplayItem } from '@/types/messages'
import { TooltipProvider } from '@/components/ui/tooltip'
import { useSessionStore } from '@/stores/sessionStore'

const chatApiMock = vi.hoisted(() => ({
  interruptWait: vi.fn(),
}))
vi.mock('@/api/chat', () => ({
  interruptWait: chatApiMock.interruptWait,
}))

type ToolItem = Extract<DisplayItem, { kind: 'tool' }>

function makeItem(overrides: Partial<ToolItem>): ToolItem {
  return {
    kind: 'tool',
    id: 'wait-1',
    toolName: 'wait',
    args: '{"seconds":120}',
    parsedArgs: { seconds: 120 },
    status: 'running',
    ...overrides,
  }
}

describe('ToolCard interrupt-wait action', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    // Radix (tooltip/collapsible) uses ResizeObserver (jsdom lacks it) and
    // schedules post-open work on rAF — stub both, drive time virtually (the
    // same harness contract as ToolCard.test.tsx; no real-promise timing).
    vi.useFakeTimers()
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      unobserve() {}
      disconnect() {}
    })
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback): number => {
      cb(0)
      return 0
    })
    vi.stubGlobal('cancelAnimationFrame', () => {})
    chatApiMock.interruptWait.mockReset()
    useSessionStore.setState({ activeSessionId: 'sess-1' })
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    // Restore real timers only after unmount: any pending Radix timer fires
    // into a dead tree otherwise.
    vi.useRealTimers()
    useSessionStore.setState({ activeSessionId: null })
    vi.unstubAllGlobals()
    container.remove()
    document.body.replaceChildren()
  })

  const render = (item: ToolItem, mainFlow?: boolean) =>
    act(() => {
      // mainFlow is a context (MainFlowContext) since the container gate
      // moved off the prop: undefined = outside any provider (the
      // fail-closed default), true/false = the container's scope.
      const card = <ToolCard item={item} />
      root.render(
        <TooltipProvider>
          {mainFlow === undefined ? card : <MainFlowContext.Provider value={mainFlow}>{card}</MainFlowContext.Provider>}
        </TooltipProvider>,
      )
    })

  const button = () => container.querySelector<HTMLButtonElement>('[data-testid="interrupt-wait"]')

  const clickButton = () =>
    act(() => {
      button()!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })

  const flushMicrotasks = () => act(async () => { await Promise.resolve() })

  it('renders the button on a running main-flow wait card, outside the collapsible trigger', () => {
    render(makeItem({}), true)

    const btn = button()
    expect(btn).not.toBeNull()
    expect(btn!.disabled).toBe(false)
    expect(btn!.textContent).toContain('Interrupt wait')
    // Structural guard: the trigger is a <button> itself — a nested button
    // would be invalid HTML and every click would toggle the collapse. The
    // action must sit BESIDE the trigger (CollapsibleBlock headerAction).
    expect(btn!.closest('[data-slot="collapsible-trigger"]')).toBeNull()
    expect(btn!.closest('[data-slot="collapsible"]')).not.toBeNull()
  })

  it('click calls the interruptWait wrapper with the active session id', () => {
    chatApiMock.interruptWait.mockResolvedValue(true)
    render(makeItem({ toolName: 'wait_for_one', args: '{"delegate_id":"del_1"}', parsedArgs: { delegate_id: 'del_1' } }), true)

    clickButton()

    expect(chatApiMock.interruptWait).toHaveBeenCalledTimes(1)
    expect(chatApiMock.interruptWait).toHaveBeenCalledWith('sess-1')
  })

  it('optimistically disables into "Interrupting…" while the RPC is in flight', () => {
    chatApiMock.interruptWait.mockReturnValue(new Promise<boolean>(() => {}))
    render(makeItem({}), true)

    clickButton()

    expect(button()!.disabled).toBe(true)
    expect(button()!.textContent).toContain('Interrupting…')
    // The optimistic disable is also the re-click lock: one click, one RPC.
    clickButton()
    expect(chatApiMock.interruptWait).toHaveBeenCalledTimes(1)
  })

  it('a false RPC answer is a silent no-op: the button re-enables, the card is unchanged', async () => {
    chatApiMock.interruptWait.mockResolvedValue(false)
    render(makeItem({}), true)

    clickButton()
    expect(button()!.disabled).toBe(true)
    await flushMicrotasks()

    const btn = button()
    expect(btn).not.toBeNull()
    expect(btn!.disabled).toBe(false)
    expect(btn!.textContent).toContain('Interrupt wait')
    expect(btn!.textContent).not.toContain('Interrupting…')
    // The card itself stayed a running wait — no error card, no status flip.
    expect(container.querySelector('[aria-label="Tool call failed"]')).toBeNull()
    expect(container.querySelector('.animate-spin')).not.toBeNull()
  })

  it('the button disappears once the result lands, and the interrupted result renders as success', () => {
    render(makeItem({}), true)
    expect(button()).not.toBeNull()

    // The tool_result event: the interrupted wait returns a NORMAL result
    // (the interruption is the user's action, not a tool failure), so the
    // card flips to success and the button unmounts with the running state.
    render(
      makeItem({
        status: 'success',
        result: 'Interrupted by the user — the wait returned early and the task continued.',
      }),
    )

    expect(button()).toBeNull()
    // Success glyph (Check), never an error glyph.
    expect(container.querySelector('svg.text-success')).not.toBeNull()
    expect(container.querySelector('[aria-label="Tool call failed"]')).toBeNull()
    expect(container.querySelector('[aria-label="Invalid tool call — fix the arguments"]')).toBeNull()
  })

  it('cached variants never show the button (a replayed card never runs)', () => {
    render(makeItem({ toolName: 'wait (cached)', args: '{"seconds":5}', parsedArgs: { seconds: 5 } }))
    expect(button()).toBeNull()
  })

  it('a running batched wait card shows the button — batch sub-calls run live on the request context', () => {
    // The executor emits the batched sub-call's tool_call event before
    // dispatch and runs it on the request context (the same WaitInterrupter
    // a plain call gets), so the live `(batched)` card carries the affordance
    // exactly like a plain running wait; the RPC is request-scoped, not per
    // tool-call id.
    render(makeItem({ toolName: 'wait_for_all (batched)', args: '{"delegates":["del_1"]}', parsedArgs: { delegates: ['del_1'] } }), true)

    const btn = button()
    expect(btn).not.toBeNull()
    expect(btn!.disabled).toBe(false)
    expect(btn!.textContent).toContain('Interrupt wait')
    expect(btn!.closest('[data-slot="collapsible-trigger"]')).toBeNull()
  })

  it('clicking a running batched wait card calls the same request-scoped interruptWait RPC', () => {
    chatApiMock.interruptWait.mockResolvedValue(true)
    render(makeItem({ toolName: 'wait (batched)', args: '{"seconds":120}', parsedArgs: { seconds: 120 } }), true)

    clickButton()

    expect(chatApiMock.interruptWait).toHaveBeenCalledTimes(1)
    expect(chatApiMock.interruptWait).toHaveBeenCalledWith('sess-1')
  })

  it('a batched wait card keeps the other gates fail-closed: settled or non-main-flow renders no button', () => {
    // Settled (the sub-call's tool_result landed): the card flipped, no button.
    render(makeItem({
      toolName: 'wait_for_all (batched)',
      args: '{"delegates":["del_1"]}',
      parsedArgs: { delegates: ['del_1'] },
      status: 'success',
      result: 'Interrupted by the user. Not an error — the task continues.',
    }))
    expect(button()).toBeNull()
    // Nested (mainFlow=false): the batched suffix does not lift the container gate.
    render(makeItem({ toolName: 'wait (batched)', args: '{"seconds":120}', parsedArgs: { seconds: 120 } }), false)
    expect(button()).toBeNull()
  })

  it('non-interruptible tools never show the button, even while running on the main flow', () => {
    render(makeItem({ toolName: 'read_file', args: '{"path":"x"}', parsedArgs: { path: 'x' } }))
    expect(button()).toBeNull()
  })

  it('nested cards (mainFlow=false) never show the button', () => {
    render(makeItem({}), false)
    expect(button()).toBeNull()
  })

  it('outside any MainFlowContext provider the button is fail-closed: no button without the container gate', () => {
    render(makeItem({}))
    expect(button()).toBeNull()
  })

  it('settled statuses never show the button', () => {
    render(makeItem({ status: 'awaiting_confirmation' }))
    expect(button()).toBeNull()
    render(makeItem({ status: 'error', errorKind: undefined }))
    expect(button()).toBeNull()
  })

  it('no resolvable session id (transient state) keeps the button hidden', () => {
    useSessionStore.setState({ activeSessionId: null })
    render(makeItem({}))
    expect(button()).toBeNull()
  })

  it('clicking the interrupt button does not toggle the collapsible body', () => {
    chatApiMock.interruptWait.mockResolvedValue(true)
    render(makeItem({}))

    chatApiMock.interruptWait.mockResolvedValue(true)
    render(makeItem({}), true)

    // Radix keeps the closed content element MOUNTED (data-state="closed",
    // hidden) — assert the state, not the node's absence.
    const contentState = () =>
      container.querySelector('[data-slot="collapsible-content"]')?.getAttribute('data-state')
    expect(contentState()).toBe('closed')
    clickButton()
    expect(contentState()).toBe('closed')
    expect(chatApiMock.interruptWait).toHaveBeenCalledTimes(1)
  })
})
