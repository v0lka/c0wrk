// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { GoalPhaseMarker } from './GoalPhaseMarker'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'

type GoalPhaseItem = Extract<DisplayItem, { kind: 'goal_phase' }>

function makeItem(over: Partial<Omit<GoalPhaseItem, 'kind' | 'message'>> = {}): GoalPhaseItem {
  const message: ChatMessageUI = {
    id: 'goal-phase-1',
    sessionId: 'sess-1',
    type: 'goal_phase',
    // The persister writes the payload JSON as the row content — it must
    // never surface in the marker.
    content: '{"kind":"goal_phase","phase":"verification_started"}',
    metadata: { kind: 'goal_phase' },
    timestamp: 0,
  }
  // The default marker carries attempt 1 (verification_started always does).
  return {
    kind: 'goal_phase',
    message,
    phase: 'verification_started',
    turn: 1,
    attempt: 1,
    ...over,
  }
}

describe('GoalPhaseMarker', () => {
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

  const render = (item: GoalPhaseItem) =>
    act(() => {
      root.render(<GoalPhaseMarker item={item} />)
    })

  // SVG className is an SVGAnimatedString — read the class attribute instead.
  const iconClass = () => container.querySelector('svg')?.getAttribute('class') ?? ''
  const text = () => container.textContent ?? ''

  it('renders exactly goalPhaseLabel\u2019s line — never the persisted payload JSON', () => {
    render(makeItem())
    expect(text()).toBe('Verification started — attempt 1')
    expect(text()).not.toContain('goal_phase')
    expect(text()).not.toContain('{')
    // The phase is exposed for the pinned-timeline contract (and tests).
    expect(container.firstElementChild?.getAttribute('data-goal-phase')).toBe('verification_started')
  })

  it('derivation_started: Target icon in the info tone, turn 0 label', () => {
    render(makeItem({ phase: 'derivation_started', turn: 0, attempt: undefined }))
    expect(text()).toBe('Deriving the goal')
    expect(iconClass()).toContain('lucide-target')
    expect(iconClass()).toContain('text-info')
  })

  it('verification_started: ShieldCheck icon, warning tone, attempt + (resumed) qualifiers', () => {
    render(makeItem({ attempt: 2, resumed: true, mode: 'executable', pass_mode: 're_derivation' }))
    expect(text()).toBe('Verification started — attempt 2 (resumed)')
    expect(iconClass()).toContain('lucide-shield-check')
    expect(iconClass()).toContain('text-warning')
  })

  it('turn_started carries the remediation qualifier; turn_continued its own icon', () => {
    render(makeItem({ phase: 'turn_started', turn: 3, remediation: true, attempt: undefined }))
    expect(text()).toBe('Turn 3 started — remediation')
    expect(iconClass()).toContain('lucide-play')

    act(() => {
      root.render(<GoalPhaseMarker item={makeItem({ phase: 'turn_continued', turn: 3, attempt: undefined })} />)
    })
    expect(text()).toBe('Turn 3 continued')
    expect(iconClass()).toContain('lucide-rotate-cw')
  })

  it('claim_submitted: Flag icon with the claim ordinal', () => {
    render(makeItem({ phase: 'claim_submitted', turn: 3, attempt: 2 }))
    expect(text()).toBe('Claim submitted — attempt 2')
    expect(iconClass()).toContain('lucide-flag')
  })

  it('goal_paused / goal_resumed: pause icon in warning tone, play icon in success tone', () => {
    render(makeItem({ phase: 'goal_paused', turn: 3, attempt: undefined }))
    expect(text()).toBe('Goal paused')
    expect(iconClass()).toContain('lucide-circle-pause')
    expect(iconClass()).toContain('text-warning')

    act(() => {
      root.render(<GoalPhaseMarker item={makeItem({ phase: 'goal_resumed', turn: 3, attempt: undefined })} />)
    })
    expect(text()).toBe('Goal resumed')
    expect(iconClass()).toContain('lucide-play')
    expect(iconClass()).toContain('text-success')
  })

  it('an unknown phase (a newer backend) renders a readable fallback instead of throwing', () => {
    render(makeItem({ phase: 'some_future_phase' as GoalPhaseItem['phase'], turn: 4, attempt: undefined }))
    expect(text()).toBe('Some future phase')
    expect(iconClass()).toContain('lucide-target')
    expect(iconClass()).toContain('text-muted-foreground')
  })
})
