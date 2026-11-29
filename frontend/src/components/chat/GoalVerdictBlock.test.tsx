// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { GoalVerdictBlock } from './GoalVerdictBlock'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'
import type { ChatMessage } from '@/types/models'
import { chatMessageToUI, groupMessages } from '@/lib/chatUtils'

type GoalVerdictItem = Extract<DisplayItem, { kind: 'goal_verdict' }>

function makeItem(over: Partial<Omit<GoalVerdictItem, 'kind' | 'message'>> = {}): GoalVerdictItem {
  const message: ChatMessageUI = {
    id: 'goal-verdict-2',
    sessionId: 'sess-1',
    type: 'goal_verdict',
    content: 'The independent verifier rejected attempt 2: the build is red.',
    metadata: { kind: 'goal_verdict' },
    timestamp: 0,
  }
  return {
    kind: 'goal_verdict',
    message,
    verdict: 'not_met',
    attempt: 2,
    reason: 'the build is red',
    ...over,
  }
}

describe('GoalVerdictBlock', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    container.remove()
    document.body.replaceChildren()
  })

  const render = (item: GoalVerdictItem) =>
    act(() => {
      root.render(<GoalVerdictBlock item={item} />)
    })

  // SVG className is an SVGAnimatedString — read the class attribute instead.
  const svgClasses = () =>
    Array.from(container.querySelectorAll('svg')).map(el => el.getAttribute('class') ?? '')
  const card = () => container.firstElementChild as HTMLElement

  it('renders the not_met verdict with the destructive tone, badge, attempt and reason', () => {
    render(makeItem())
    const cls = svgClasses()[0] ?? ''
    expect(cls).toContain('lucide-shield-x')
    expect(cls).toContain('text-destructive')
    expect(cls).not.toContain('text-warning')
    const text = container.textContent ?? ''
    expect(text).toContain('Verifier verdict')
    expect(text).toContain('not_met')
    expect(text).toContain('attempt 2')
    expect(text).toContain('the build is red')
  })

  it('renders the blocked verdict with the warning tone and its own glyph', () => {
    render(makeItem({ verdict: 'blocked', reason: 'contradictory criteria' }))
    const cls = svgClasses()[0] ?? ''
    expect(cls).toContain('lucide-shield-alert')
    expect(cls).toContain('text-warning')
    expect(cls).not.toContain('text-destructive')
    const text = container.textContent ?? ''
    expect(text).toContain('blocked')
    expect(text).toContain('attempt 2')
    expect(text).toContain('contradictory criteria')
  })

  it('renders file evidence as a clickable link and other evidence as an inline ref', () => {
    render(makeItem({
      evidence: [
        { type: 'file', ref: 'core/x.go', summary: 'the failing file' },
        { type: 'command', ref: 'go build ./...', summary: 'fails' },
      ],
    }))
    // File-typed evidence renders the FileLink affordance (title carries the
    // full path) with the summary appended.
    const fileLink = container.querySelector('span[title="core/x.go"]')
    expect(fileLink).not.toBeNull()
    expect(fileLink!.textContent).toContain('x.go')
    // Non-file evidence renders the ref in a code element.
    const code = container.querySelector('code')
    expect(code?.textContent).toContain('go build ./...')
    const text = container.textContent ?? ''
    expect(text).toContain('the failing file')
    expect(text).toContain('fails')
  })

  it('omits the evidence list when the verdict carried no evidence', () => {
    render(makeItem({ evidence: undefined }))
    expect(container.querySelector('span[title]')).toBeNull()
    expect(container.querySelector('code')).toBeNull()
  })

  it('falls back to the message content when the structured reason is empty', () => {
    // A legacy row whose metadata lacks `reason` still shows the finding —
    // reconstructContent prefers the metadata `text` (the full verdict
    // message) for the row content.
    render(makeItem({ reason: '' }))
    expect(container.textContent).toContain('The independent verifier rejected attempt 2: the build is red.')
  })

  it('uses the standard card chrome per verdict tone', () => {
    render(makeItem())
    const cls = card().className
    expect(cls).toContain('rounded-md')
    expect(cls).toContain('border')
    expect(cls).toContain('px-3')
    expect(cls).toContain('py-2')
    expect(cls).toContain('border-destructive/30')
    expect(cls).toContain('bg-destructive/5')

    act(() => {
      root.render(<GoalVerdictBlock item={makeItem({ verdict: 'blocked' })} />)
    })
    const blockedCls = card().className
    expect(blockedCls).toContain('border-warning/30')
    expect(blockedCls).toContain('bg-warning/5')
  })

  it('reload parity: a persisted row decoded from the DB byte array renders the same card', () => {
    // Faithful reload: the persister stores the goal_verdict payload as JSON
    // (content = the verdict message text); Wails delivers metadata as a byte
    // array. chatMessageToUI decodes + parses it, groupMessages builds the
    // goal_verdict DisplayItem (badge/attempt/reason/evidence narrowing), and
    // the card renders the same verdict tone, attempt number, reason and
    // evidence link as the live-built item.
    const payload = {
      kind: 'goal_verdict',
      verdict: 'not_met',
      attempt: 2,
      turn: 2,
      condition: 'ship it',
      reason: 'the build is red',
      evidence: [{ type: 'file', ref: 'core/x.go', summary: 'the failing file' }],
      text: 'The independent verifier rejected attempt 2: the build is red.',
    }
    const json = JSON.stringify(payload)
    const persisted: ChatMessage = {
      id: 7,
      session_id: 'sess-1',
      role: 'goal_verdict',
      content: payload.text,
      metadata: Array.from(new TextEncoder().encode(json)),
      created_at: '2026-01-01T00:00:00Z',
    }
    const ui = chatMessageToUI(persisted)
    const grouped = groupMessages([ui])
    const item = grouped.items.find((it) => it.kind === 'goal_verdict') as GoalVerdictItem | undefined
    expect(item).toBeDefined()
    render(item!)

    const cls = svgClasses()[0] ?? ''
    expect(cls).toContain('lucide-shield-x')
    expect(cls).toContain('text-destructive')
    const text = container.textContent ?? ''
    expect(text).toContain('not_met')
    expect(text).toContain('attempt 2')
    expect(text).toContain('the build is red')
    expect(container.querySelector('span[title="core/x.go"]')).not.toBeNull()
  })
})
