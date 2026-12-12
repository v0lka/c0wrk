// @vitest-environment jsdom
// Unit tests for the shared chat-search reveal hooks (useSearchReveal.ts).
// The harnesses mount through createRoot + act like the component tests; the
// stores are seeded directly (the same pattern ThoughtBlock.test.tsx uses for
// its latch tests).
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { useSearchRevealLatch, useSearchRowAnnotations } from './useSearchReveal'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import type { SearchMatch } from '@/lib/chatSearch'

function match(itemKey: string, fieldId = 'content'): SearchMatch {
  return { itemKey, fieldId, start: 0, end: 6 }
}

/** Seed an active match + its counts, like a completed search run would. */
function seedActive(m: SearchMatch): void {
  useSearchStore.setState({
    query: 'findme',
    results: [m],
    countsByItem: new Map([[m.itemKey, 1]]),
    activeIndex: 0,
  })
}

// --- Latch harness -----------------------------------------------------------

let revealCalls: string[]
let latchRenders = 0

interface LatchProps {
  itemKey: string
  fieldId?: string
  matchesField?: (fieldId: string) => boolean
  gated?: boolean
  enabled?: boolean
}

function LatchHarness({ itemKey, fieldId, matchesField, gated, enabled }: LatchProps) {
  latchRenders++
  const { active, dismiss } = useSearchRevealLatch(
    itemKey,
    () => { revealCalls.push(itemKey) },
    { fieldId, matchesField, gated, enabled },
  )
  return (
    <div data-active={active ? '' : undefined} data-renders={latchRenders}>
      <button data-testid="collapse" onClick={dismiss} />
    </div>
  )
}

// --- Annotations harness -----------------------------------------------------

let annotationRenders = 0

function AnnotationsHarness({ itemKey }: { itemKey: string }) {
  annotationRenders++
  const { isSearchHit, isSearchActive } = useSearchRowAnnotations(itemKey)
  return (
    <div
      data-search-hit={isSearchHit ? '' : undefined}
      data-search-active={isSearchActive ? '' : undefined}
      data-renders={annotationRenders}
    />
  )
}

describe('useSearchRevealLatch', () => {
  let container: HTMLElement
  let root: Root | null = null

  const renderLatch = (props: LatchProps): void => {
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root!.render(<LatchHarness {...props} />)
    })
  }

  beforeEach(() => {
    document.body.replaceChildren()
    revealCalls = []
    latchRenders = 0
    useSearchStore.getState().clear()
    useInputModeStore.setState({ mode: 'chat' })
  })

  afterEach(() => {
    act(() => root?.unmount())
    root = null
    document.body.replaceChildren()
    useSearchStore.getState().clear()
    useInputModeStore.setState({ mode: 'chat' })
  })

  it('fires the reveal when the active match targets the item', () => {
    renderLatch({ itemKey: 'a1' })
    expect(revealCalls).toHaveLength(0)

    act(() => { seedActive(match('a1')) })

    expect(revealCalls).toEqual(['a1'])
    expect(container.querySelector('[data-active]')).not.toBeNull()
  })

  it('does not fire for another item\u2019s active match', () => {
    renderLatch({ itemKey: 'a1' })
    act(() => { seedActive(match('other')) })
    expect(revealCalls).toHaveLength(0)
    expect(container.querySelector('[data-active]')).toBeNull()
  })

  it('fires only for the scoped field id', () => {
    renderLatch({ itemKey: 'a1', fieldId: 'reasoning' })
    // Active match in ANOTHER field of the same item — no reveal.
    act(() => { seedActive(match('a1', 'content')) })
    expect(revealCalls).toHaveLength(0)
    // Same field — reveal.
    act(() => {
      useSearchStore.setState({
        results: [match('a1', 'content'), match('a1', 'reasoning')],
        activeIndex: 1,
      })
    })
    expect(revealCalls).toEqual(['a1'])
  })

  it('scopes through the matchesField predicate (multi-field folds)', () => {
    // The ReflectionBlock shape: the Details fold hosts several corpus fields
    // (plus index-shaped hypotheses.N), scoped by exclusion of the
    // always-visible ones.
    const visibleField = (fieldId: string): boolean => fieldId !== 'summary' && fieldId !== 'suggestedAction'
    renderLatch({ itemKey: 'a1', matchesField: visibleField })
    // A match in an always-visible field — no reveal.
    act(() => { seedActive(match('a1', 'summary')) })
    expect(revealCalls).toHaveLength(0)
    // A detail-field match (including the index-shaped kind) — reveal.
    act(() => {
      useSearchStore.setState({
        results: [match('a1', 'summary'), match('a1', 'hypotheses.2')],
        activeIndex: 1,
      })
    })
    expect(revealCalls).toEqual(['a1'])
  })

  it('is gated on search mode only with the gated option (registry blocks stay ungated)', () => {
    renderLatch({ itemKey: 'a1', gated: true })
    // Stale active match retained by the store while OUT of search mode —
    // a gated latch must not fire.
    act(() => { seedActive(match('a1')) })
    expect(revealCalls).toHaveLength(0)
    expect(container.querySelector('[data-active]')).toBeNull()
    // Entering search mode arms it.
    act(() => { useInputModeStore.setState({ mode: 'search' }) })
    expect(revealCalls).toEqual(['a1'])
    expect(container.querySelector('[data-active]')).not.toBeNull()
  })

  it('fires ungated even out of search mode (ReflectionBlock-family behavior)', () => {
    renderLatch({ itemKey: 'a1' })
    act(() => { seedActive(match('a1')) })
    expect(revealCalls).toEqual(['a1'])
  })

  it('respects the enabled guard and fires when it flips true', () => {
    renderLatch({ itemKey: 'a1', enabled: false })
    act(() => { seedActive(match('a1')) })
    expect(revealCalls).toHaveLength(0)
    act(() => {
      root!.render(<LatchHarness itemKey="a1" enabled />)
    })
    expect(revealCalls).toEqual(['a1'])
  })

  it('an explicit collapse (dismiss + enabled flip) does not re-fire while the match stays active', () => {
    // The ThoughtBlock/UserMessage shape: enabled = !open. Navigation lands
    // → reveal fires and the fold opens (enabled flips false); the user's
    // "Show less" calls dismiss() together with the collapse (enabled flips
    // back true) — the enabled flip alone must NOT re-fire the reveal.
    renderLatch({ itemKey: 'a1', enabled: true })
    act(() => { seedActive(match('a1')) })
    expect(revealCalls).toEqual(['a1'])
    // Fold is open now: re-render with enabled=false, as the component does.
    act(() => { root!.render(<LatchHarness itemKey="a1" enabled={false} />) })
    expect(revealCalls).toEqual(['a1'])
    // Explicit collapse: dismiss + enabled flips back true.
    act(() => { container.querySelector<HTMLButtonElement>('[data-testid="collapse"]')!.click() })
    act(() => { root!.render(<LatchHarness itemKey="a1" enabled />) })
    expect(revealCalls).toEqual(['a1'])
    expect(container.querySelector('[data-active]')).not.toBeNull() // match still active
  })

  it('navigation to another match re-arms a dismissed latch (the landing must reveal)', () => {
    renderLatch({ itemKey: 'a1', enabled: true })
    act(() => {
      useSearchStore.setState({
        query: 'findme',
        results: [match('a1'), match('a1', 'reasoning')],
        countsByItem: new Map([['a1', 2]]),
        activeIndex: 0,
      })
    })
    expect(revealCalls).toEqual(['a1'])
    act(() => { container.querySelector<HTMLButtonElement>('[data-testid="collapse"]')!.click() })
    act(() => { root!.render(<LatchHarness itemKey="a1" enabled={false} />) })
    // Navigate next — lands on the second match of the SAME item.
    act(() => { useSearchStore.setState({ activeIndex: 1 }) })
    act(() => { root!.render(<LatchHarness itemKey="a1" fieldId="reasoning" enabled />) })
    expect(revealCalls).toEqual(['a1', 'a1'])
  })

  it('stops firing after the query clears (session switch runs the same clear)', () => {
    renderLatch({ itemKey: 'a1' })
    act(() => { seedActive(match('a1')) })
    expect(revealCalls).toEqual(['a1'])
    act(() => { useSearchStore.getState().clear() })
    // Latch state reset; no spurious re-fire, and a re-armed run of the SAME
    // match does not re-fire until the active match actually changes.
    expect(container.querySelector('[data-active]')).toBeNull()
    const before = revealCalls.length
    act(() => { seedActive(match('a1')) })
    // Fresh run → the active match points here again → one new fire (the
    // sticky-open contract belongs to the block, not the hook).
    expect(revealCalls.length).toBe(before + 1)
  })

  it('keeps the primitive-selector contract: unrelated store writes re-render nothing', () => {
    renderLatch({ itemKey: 'a1' })
    act(() => { seedActive(match('other')) })
    const rendersAfterMount = latchRenders
    // Unrelated writes (a new countsByItem identity the latch never reads,
    // then an activeIndex move within the same results) must not re-render —
    // every selector returns the same primitive. A fresh object/array per
    // selector call would loop here (React error #185) or bump the count.
    act(() => { useSearchStore.setState({ countsByItem: new Map([['x', 1]]) }) })
    act(() => { useSearchStore.setState({ activeIndex: 0 }) })
    act(() => { useInputModeStore.setState({ mode: 'search' }) })
    expect(latchRenders).toBe(rendersAfterMount + 1) // only the gated-flag flip re-renders
    expect(revealCalls).toHaveLength(0)
  })
})

describe('useSearchRowAnnotations', () => {
  let container: HTMLElement
  let root: Root | null = null

  beforeEach(() => {
    document.body.replaceChildren()
    annotationRenders = 0
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    useSearchStore.getState().clear()
    useInputModeStore.setState({ mode: 'search' })
  })

  afterEach(() => {
    act(() => root?.unmount())
    root = null
    document.body.replaceChildren()
    useSearchStore.getState().clear()
    useInputModeStore.setState({ mode: 'chat' })
  })

  const annotations = (): { hit: Element | null; active: Element | null } => ({
    hit: container.querySelector('[data-search-hit]'),
    active: container.querySelector('[data-search-active]'),
  })

  it('lights hit and active only in search mode, like the inline marks', () => {
    act(() => {
      root!.render(<AnnotationsHarness itemKey="a1" />)
    })
    act(() => { seedActive(match('a1')) })
    expect(annotations().hit).not.toBeNull()
    expect(annotations().active).not.toBeNull()

    // Leaving search mode clears both attributes without touching the store's
    // results (the same visibility gate the highlight provider applies).
    act(() => { useInputModeStore.setState({ mode: 'chat' }) })
    expect(annotations().hit).toBeNull()
    expect(annotations().active).toBeNull()
  })

  it('marks hit without active for a non-navigated match', () => {
    act(() => {
      root!.render(<AnnotationsHarness itemKey="a1" />)
    })
    act(() => {
      useSearchStore.setState({
        query: 'findme',
        results: [match('a1'), match('b2')],
        countsByItem: new Map([['a1', 1], ['b2', 1]]),
        activeIndex: 1,
      })
    })
    expect(annotations().hit).not.toBeNull()
    expect(annotations().active).toBeNull()
  })

  it('keeps the primitive-selector contract: an unrelated results rewrite re-renders nothing', () => {
    act(() => {
      root!.render(<AnnotationsHarness itemKey="a1" />)
    })
    act(() => { seedActive(match('a1')) })
    const rendersAfterSeed = annotationRenders
    // A fresh (identity-changed) results array with the SAME booleans must
    // not re-render the consumer.
    act(() => {
      useSearchStore.setState({ results: [match('a1')] })
    })
    expect(annotationRenders).toBe(rendersAfterSeed)
  })
})
