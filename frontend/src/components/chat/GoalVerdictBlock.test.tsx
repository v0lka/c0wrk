// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { GoalVerdictBlock } from './GoalVerdictBlock'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'
import type { ChatMessage } from '@/types/models'
import { chatMessageToUI, groupMessages } from '@/lib/chatUtils'

const openFile = vi.hoisted(() => vi.fn())
vi.mock('@/stores/fileViewerStore', () => ({ useFileViewerStore: { getState: () => ({ openFile }) } }))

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

function restoreVerdict(payload: object, content: string): GoalVerdictItem {
  const row: ChatMessage = {
    id: 7,
    session_id: 'sess-1',
    role: 'goal_verdict',
    content,
    metadata: Array.from(new TextEncoder().encode(JSON.stringify(payload))),
    created_at: '2026-01-01T00:00:00Z',
  }
  const item = groupMessages([chatMessageToUI(row)]).items.find((it) => it.kind === 'goal_verdict')
  if (!item) throw new Error('Expected a restored verdict')
  return item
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
    expect(text).toContain('Not met')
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
    expect(text).toContain('Blocked')
    expect(text).toContain('attempt 2')
    expect(text).toContain('contradictory criteria')
  })

  it('renders the met verdict (ADR-159 D5) with the success tone, its own glyph and the verifier\u2019s reason', () => {
    // A confirmed claim is a verdict card too — the loop ends on met, so this
    // card is the confirmation's only reader-facing surface (no status notice).
    render(makeItem({
      verdict: 'met',
      attempt: 1,
      reason: 'tests pass and the build is green',
      evidence: [{ type: 'command', ref: 'go test ./...', summary: 'all pass' }],
    }))
    const cls = svgClasses()[0] ?? ''
    expect(cls).toContain('lucide-shield-check')
    expect(cls).toContain('text-success')
    expect(cls).not.toContain('text-destructive')
    expect(cls).not.toContain('text-warning')
    expect(card().className).toContain('border-success/30')
    expect(card().className).toContain('bg-success/5')
    const text = container.textContent ?? ''
    expect(text).toContain('Verifier verdict')
    expect(text).toContain('Met')
    expect(text).not.toContain('Not met')
    expect(text).toContain('attempt 1')
    expect(text).toContain('tests pass and the build is green')
    expect(container.querySelector<HTMLButtonElement>('button[aria-expanded]')?.textContent).toBe('Evidence (1)')
  })

  it('keeps the full reason visible as plain text above collapsed evidence', () => {
    const reason = `The build failed.\n<em>${'long'.repeat(200)}</em>`
    render(makeItem({ reason, evidence: [{ type: 'command', ref: 'go build ./...', summary: 'fails' }] }))
    const toggle = container.querySelector('button[aria-expanded]')!
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    expect(toggle.textContent).toBe('Evidence (1)')
    expect(toggle.parentElement?.previousElementSibling?.textContent).toBe(reason)
    expect(container.querySelector('ul')?.hidden).toBe(true)
    expect(container.querySelector('em')).toBeNull()
  })

  it('opens and closes evidence on click, with summaries above full references and an active FileLink', () => {
    const path = `core/${'long'.repeat(200)}.go`
    const command = `go build ${'long'.repeat(200)}`
    openFile.mockClear()
    render(makeItem({
      evidence: [
        { type: 'file', ref: path, summary: 'the failing file' },
        { type: 'command', ref: command, summary: 'fails' },
      ],
    }))
    const toggle = container.querySelector<HTMLButtonElement>('button[aria-expanded]')!
    const list = container.querySelector('ul')!
    expect(toggle.textContent).toBe('Evidence (2)')
    expect(toggle.getAttribute('aria-controls')).toBe(list.id)
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    expect(list.hidden).toBe(true)
    act(() => { toggle.click() })
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(list.hidden).toBe(false)

    const [file, build] = list.querySelectorAll('li')
    if (!file || !build) throw new Error('Expected both evidence entries')
    const fileLink = file.querySelector<HTMLElement>('[role="button"]')!
    expect(file.firstElementChild?.textContent).toBe('the failing file')
    expect(file.firstElementChild?.nextElementSibling).toBe(fileLink)
    expect(fileLink.textContent).toBe(path)
    expect(build.firstElementChild?.textContent).toBe('fails')
    expect(build.firstElementChild?.nextElementSibling).toBe(build.querySelector('code'))
    expect(build.querySelector('code')?.textContent).toBe(command)
    fileLink.click()
    fileLink.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    expect(openFile.mock.calls).toEqual([[path], [path]])

    act(() => { toggle.dispatchEvent(new KeyboardEvent('keydown', { key: ' ', bubbles: true, cancelable: true })) })
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    expect(list.hidden).toBe(true)
    act(() => { toggle.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })) })
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(list.hidden).toBe(false)
  })

  it.each([{ evidence: undefined }, { evidence: [] }])('omits the evidence section for $evidence', ({ evidence }) => {
    render(makeItem({ evidence }))
    expect(container.querySelector('button[aria-expanded]')).toBeNull()
    expect(container.querySelector('ul')).toBeNull()
  })

  it.each(['missing', 'empty'])('restores the full legacy message when the structured reason is %s', (reasonState) => {
    const text = 'The independent verifier rejected attempt 2: the build is red.\nAddress the findings before the next finish.'
    const payload = {
      kind: 'goal_verdict', verdict: 'not_met', attempt: 2, text,
      ...(reasonState === 'empty' ? { reason: '' } : {}),
    }
    render(restoreVerdict(payload, JSON.stringify(payload)))

    expect(container.textContent).toContain('Not met')
    expect(container.textContent).toContain('attempt 2')
    expect(container.querySelector('p')?.textContent).toBe(text)
    expect(container.querySelector('button[aria-expanded]')).toBeNull()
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
    render(restoreVerdict(payload, payload.text))

    const cls = svgClasses()[0] ?? ''
    expect(cls).toContain('lucide-shield-x')
    expect(cls).toContain('text-destructive')
    const text = container.textContent ?? ''
    expect(text).toContain('Not met')
    expect(text).toContain('attempt 2')
    expect(container.querySelector('p')?.textContent).toBe(payload.reason)
    const list = container.querySelector('ul')!
    const toggle = container.querySelector<HTMLButtonElement>('button[aria-expanded="false"]')!
    expect(list.hidden).toBe(true)
    expect(toggle.textContent).toBe('Evidence (1)')
    act(() => { toggle.click() })
    expect(list.hidden).toBe(false)
    expect(Array.from(list.querySelector('li')!.children, (el) => el.textContent))
      .toEqual(['the failing file', 'core/x.go'])
  })
})
