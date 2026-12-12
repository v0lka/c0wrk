// @vitest-environment jsdom
import { describe, it, expect, vi } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// The mark round-trip is spy-wrapped (delegating to the real implementation)
// so the gating tests can assert the branch that never renders marked output
// does not pay for the DOM parse either.
const applySearchMarksMock = vi.hoisted(() => vi.fn())

vi.mock('@/lib/htmlSearchMark', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/lib/htmlSearchMark')>()
  applySearchMarksMock.mockImplementation(actual.applySearchMarksToHtml)
  return { ...actual, applySearchMarksToHtml: applySearchMarksMock }
})

import { BashBody } from './BashBody'
import { buildSearchHighlightToken } from '@/lib/rehypeSearchMark'
import type { ToolBodyProps } from '../toolCardRegistry'

// The ≤20-line branch renders the ansi_up-converted HTML through
// dangerouslySetInnerHTML; the chat-search marks ride the DOM round-trip
// (lib/htmlSearchMark.ts). These tests pin: marks mount in the ANSI branch
// (hit + active), the converter's colored spans survive, a matchless body
// renders unchanged, and the >20-line TruncatedContent path keeps marking too.

function makeProps(overrides: Partial<ToolBodyProps>): ToolBodyProps {
  return {
    args: '{"command":"echo npm"}',
    status: 'success',
    ...overrides,
  }
}

const token = (query: string, a = -1) =>
  buildSearchHighlightToken({ query, caseSensitive: false, regex: false, activeOccurrence: a })

describe('BashBody — chat-search marks on the ANSI stdout branch', () => {
  let container: HTMLElement
  let root: Root

  const setup = () => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
    applySearchMarksMock.mockClear()
  }
  const teardown = () => {
    act(() => {
      root.unmount()
    })
    container.remove()
    document.body.replaceChildren()
  }
  const render = (props: ToolBodyProps) =>
    act(async () => {
      root.render(<BashBody {...props} />)
      await Promise.resolve()
      await Promise.resolve()
    })

  it('mounts hit marks inside the colored spans and leaves the rest verbatim', async () => {
    setup()
    try {
      await render(makeProps({ result: '\x1b[31merror npm\x1b[0m install npm' }))
      expect(container.querySelectorAll('mark[data-search-mark]')).toHaveLength(0)
      await render(makeProps({ result: '\x1b[31merror npm\x1b[0m install npm', resultHighlight: token('npm', 1) }))
      const marks = Array.from(container.querySelectorAll('mark[data-search-mark]'))
      expect(marks).toHaveLength(2)
      expect(marks[0]!.getAttribute('data-search-mark')).toBe('hit')
      expect(marks[1]!.getAttribute('data-search-mark')).toBe('active')
      // The converter's colored span survived the round-trip and wraps the hit.
      const colored = container.querySelector('pre span[style]')
      expect(colored).not.toBeNull()
      expect(colored!.querySelector('mark[data-search-mark="hit"]')).not.toBeNull()
      expect(container.querySelector('pre')!.textContent).toContain('install ')
    } finally {
      teardown()
    }
  })

  it('renders a matchless short body without marks', async () => {
    setup()
    try {
      await render(makeProps({ result: 'plain stdout', resultHighlight: token('npm') }))
      expect(container.querySelectorAll('mark[data-search-mark]')).toHaveLength(0)
      expect(container.querySelector('pre')!.textContent).toBe('plain stdout')
    } finally {
      teardown()
    }
  })

  it('keeps marking on the >20-line TruncatedContent path', async () => {
    setup()
    try {
      const lines = Array.from({ length: 25 }, (_, i) => `step ${i} npm`).join('\n')
      await render(makeProps({ result: lines, resultHighlight: token('npm') }))
      expect(container.querySelectorAll('mark[data-search-mark]')).toHaveLength(20) // truncated preview
      expect(container.querySelector('button')?.textContent).toBe('Show all (25 lines)')
    } finally {
      teardown()
    }
  })

  it('strips ANSI escapes on the >20-line path (the corpus text is what renders)', async () => {
    setup()
    try {
      // The corpus counts the ANSI-stripped projection (lib/chatSearch
      // ANSI_RESULT_TOOLS → lib/ansiText); before the shared stripper the
      // long branch rendered the RAW bytes, so escape-spanning matches were
      // counted but unmarkable. Both finished branches now display — and
      // mark — the same stripped text.
      const lines = Array.from({ length: 25 }, (_, i) => `\x1b[31mstep ${i}\x1b[0m npm`).join('\n')
      await render(makeProps({ result: lines, resultHighlight: token('npm') }))
      expect(container.querySelectorAll('mark[data-search-mark]')).toHaveLength(20)
      expect(container.querySelector('pre')!.textContent).not.toContain('\x1b')
      expect(container.querySelector('pre')!.textContent).toContain('step 0 npm')
    } finally {
      teardown()
    }
  })

  it('running status still short-circuits before any markup', async () => {
    setup()
    try {
      await render(makeProps({ status: 'running', result: '', resultHighlight: token('npm') }))
      expect(container.querySelector('pre')).toBeNull()
      expect(container.textContent).toContain('Running...')
    } finally {
      teardown()
    }
  })

  it('skips the mark round-trip on branches that never render it', async () => {
    setup()
    try {
      // >20 lines: TruncatedContent marks its own plain-text preview.
      const long = Array.from({ length: 25 }, (_, i) => `step ${i} npm`).join('\n')
      await render(makeProps({ result: long, resultHighlight: token('npm') }))
      expect(applySearchMarksMock).not.toHaveBeenCalled()

      // Running status: the body is a static label.
      await render(makeProps({ status: 'running', result: 'out', resultHighlight: token('npm') }))
      expect(applySearchMarksMock).not.toHaveBeenCalled()

      // Short body WITHOUT an active highlight token: the round-trip would be
      // a guaranteed identity — skipped, converter output served directly.
      await render(makeProps({ result: 'plain stdout' }))
      expect(applySearchMarksMock).not.toHaveBeenCalled()

      // Short body WITH a token: exactly one round-trip per render.
      await render(makeProps({ result: 'error npm install npm', resultHighlight: token('npm') }))
      expect(applySearchMarksMock).toHaveBeenCalledTimes(1)
      expect(container.querySelectorAll('mark[data-search-mark]')).toHaveLength(2)
    } finally {
      teardown()
    }
  })
})
