// @vitest-environment jsdom
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { McpBody } from './McpBody'
import { prettyJsonOrRaw } from '@/lib/toolCardExtractors'
import type { ToolBodyProps } from '../toolCardRegistry'

// McpBody renders its result through the SHARED prettyJsonOrRaw formatter
// (lib/toolCardExtractors) — the same function the chat-search corpus counts
// the 'result' field with — so a JSON result must display pretty-printed,
// byte-identical to the formatter's output, and a non-JSON result must
// display raw. These tests pin the renderer side of that parity.
function makeProps(overrides: Partial<ToolBodyProps>): ToolBodyProps {
  return {
    args: '',
    status: 'success',
    ...overrides,
  }
}

describe('McpBody', () => {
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

  const render = (props: ToolBodyProps) =>
    act(async () => {
      root.render(<McpBody {...props} />)
      await Promise.resolve()
      await Promise.resolve()
    })

  const preText = (): string => container.querySelector('pre')?.textContent ?? ''

  it('renders a JSON result pretty-printed — byte-identical to the shared formatter', async () => {
    const result = '{"alpha":1,"nested":{"list":["x","y"]}}'
    await render(makeProps({ result }))
    expect(preText()).toBe(prettyJsonOrRaw(result))
    expect(preText()).toContain('"alpha": 1')
    // The compact form the body never shows must not appear anywhere.
    expect(container.textContent).not.toContain('"alpha":1')
  })

  it('renders a non-JSON result as the raw text', async () => {
    const result = 'plain MCP failure: not json'
    await render(makeProps({ result }))
    expect(preText()).toBe(result)
  })

  it('renders a JSON-array result pretty-printed across lines', async () => {
    const result = '["one","two"]'
    await render(makeProps({ result }))
    expect(preText()).toBe('[\n  "one",\n  "two"\n]')
  })

  it('renders running chrome only, with no body text', async () => {
    await render(makeProps({ status: 'running', result: '{"a":1}' }))
    expect(container.textContent).toContain('Calling...')
    expect(preText()).toBe('')
  })

  it('renders nothing without a result', async () => {
    await render(makeProps({}))
    expect(container.textContent).toBe('')
  })
})
