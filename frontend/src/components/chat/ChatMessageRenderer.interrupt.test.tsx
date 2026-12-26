// @vitest-environment jsdom
// Container half of the interrupt-wait gate (ToolCard's mainFlow context): only
// the MAIN chat flow's wait cards render the "Interrupt wait" action. The
// main flow survives the visual wrappers (the live turn's TurnWorkBlock), so
// a card grouped there keeps the button — but the nested renderers
// (SubAgentBlock / PlanStepBlock children) pass mainFlow={false} and their
// wait cards never render it, no matter how live they look.

import { vi, describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'
import { ChatMessageRenderer } from './ChatMessageRenderer'
import { TooltipProvider } from '@/components/ui/tooltip'
import { useSessionStore } from '@/stores/sessionStore'

const chatApiMock = vi.hoisted(() => ({
  interruptWait: vi.fn(),
}))
vi.mock('@/api/chat', () => ({
  interruptWait: chatApiMock.interruptWait,
}))

let root: Root | null = null

function message(id: string, type: ChatMessageUI['type'], content: string): ChatMessageUI {
  return { id, sessionId: 'sess-1', type, content, metadata: {}, timestamp: 0 }
}

const user = (id: string, content: string): DisplayItem =>
  ({ kind: 'user', message: message(id, 'user', content) })

const runningWait = (id: string): DisplayItem => ({
  kind: 'tool',
  id,
  toolName: 'wait',
  args: '{"seconds":120}',
  parsedArgs: { seconds: 120 },
  status: 'running',
})

function renderRenderer(items: DisplayItem[], overrides?: { stickyUserMessages?: boolean; lastTurnActive?: boolean }): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(
      <TooltipProvider>
        <ChatMessageRenderer
          items={items}
          stickyUserMessages={overrides?.stickyUserMessages ?? false}
          lastTurnActive={overrides?.lastTurnActive ?? false}
          trailingContent={<div data-testid="trailing">Streaming</div>}
        />
      </TooltipProvider>,
    )
  })
  return container
}

const button = (container: HTMLElement) => container.querySelector('[data-testid="interrupt-wait"]')

describe('ChatMessageRenderer interrupt-wait container gate', () => {
  beforeEach(() => {
    // Radix Presence + EllipsisHint need rAF/ResizeObserver stubs (jsdom lacks
    // both — same harness contract as ChatMessageRenderer.test.tsx).
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback): number => {
      cb(0)
      return 0
    })
    vi.stubGlobal('cancelAnimationFrame', () => {})
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      unobserve() {}
      disconnect() {}
    })
    chatApiMock.interruptWait.mockReset()
    useSessionStore.setState({ activeSessionId: 'sess-1' })
  })

  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    root = null
    useSessionStore.setState({ activeSessionId: null })
    vi.unstubAllGlobals()
    document.body.replaceChildren()
  })

  it('renders the button on a main-flow running wait card', () => {
    const container = renderRenderer([runningWait('t1')])
    expect(button(container)).not.toBeNull()
  })

  it('keeps the button through the live turn work block (still the main flow)', () => {
    const container = renderRenderer(
      [user('u1', 'go'), runningWait('t1')],
      { stickyUserMessages: true, lastTurnActive: true },
    )
    expect(button(container)).not.toBeNull()
  })

  it('never renders the button on a wait card nested in a subagent block', () => {
    const container = renderRenderer([{
      kind: 'subagent',
      id: 'sub-1',
      stepId: 'step-1',
      title: 'Researcher',
      status: 'running',
      children: [runningWait('t-nested')],
    }])
    // The block starts COLLAPSED and its children mount only once it opens —
    // click the block's own trigger (the outermost collapsible in the tree).
    act(() => {
      container.querySelector('[data-slot="collapsible-trigger"]')!
        .dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    // The card itself IS rendered (its header text is visible) — only the
    // action is gated away: a nested wait belongs to the subagent's own
    // lifecycle, not a user-ownable pause of the main flow.
    expect(container.textContent).toContain('Waiting')
    expect(button(container)).toBeNull()
  })

  it('never renders the button on a wait card nested in a plan step block', () => {
    const container = renderRenderer([{
      kind: 'plan_step',
      id: 'ps-1',
      stepId: 'step-1',
      stepNum: 1,
      title: 'Implement',
      status: 'running',
      children: [runningWait('t-nested')],
    }])
    // Same collapsed-by-default contract as the subagent block: open it so
    // the nested card actually mounts before gating is asserted.
    act(() => {
      container.querySelector('[data-slot="collapsible-trigger"]')!
        .dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(container.textContent).toContain('Waiting')
    expect(button(container)).toBeNull()
  })
})
