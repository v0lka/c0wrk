// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { MessageFooter } from './MessageFooter'

describe('MessageFooter', () => {
  let container: HTMLElement
  let root: Root
  let clipboardSetText: ReturnType<typeof vi.fn>

  beforeEach(() => {
    vi.useFakeTimers()
    clipboardSetText = vi.fn().mockResolvedValue(true)
    // Copy must go through the native Wails runtime, NOT navigator.clipboard
    // (mirrors FileViewerTabContextMenu/FileTreeContextMenu). Set the Web
    // Clipboard API to undefined to prove the native path is taken.
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: undefined,
    })
    Object.defineProperty(globalThis, 'runtime', {
      configurable: true,
      value: { ClipboardSetText: clipboardSetText },
    })
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  const render = (props: React.ComponentProps<typeof MessageFooter>) =>
    act(() => {
      root.render(<MessageFooter {...props} />)
    })

  it('renders the timestamp text', () => {
    render({ time: '12:34' })
    expect(container.textContent).toContain('12:34')
  })

  it('renders a copy control when copyText is provided', () => {
    render({ copyText: 'hello' })
    expect(container.textContent).toContain('Copy')
  })

  it('hides the copy control when copyText is omitted', () => {
    render({ time: '12:34' })
    expect(container.textContent).not.toContain('Copy')
    expect(container.textContent).toContain('12:34')
  })

  it('hides the copy control when copyText is blank', () => {
    render({ copyText: '   ', time: '12:34' })
    expect(container.textContent).not.toContain('Copy')
  })

  it('reserves a fixed-height row and reveals the copy control via opacity only (no height animation)', () => {
    render({ copyText: 'hello', time: '12:34' })
    const row = container.firstElementChild as HTMLElement
    // Fixed row height keeps the layout stable regardless of hover state.
    expect(row.className).toContain('h-6')
    expect(row.className).not.toContain('max-h')
    // The copy control is present but starts transparent — revealed on
    // group-hover without changing the row height.
    const copyWrapper = row.querySelector('button')?.parentElement as HTMLElement
    expect(copyWrapper.className).toContain('opacity-0')
    expect(copyWrapper.className).toContain('group-hover:opacity-100')
    expect(copyWrapper.className).not.toContain('max-h')
  })

  it('copies the provided text to the clipboard on click', async () => {
    render({ copyText: 'copy me' })
    const button = container.querySelector('button')!
    await act(async () => {
      button.click()
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(clipboardSetText).toHaveBeenCalledTimes(1)
    expect(clipboardSetText).toHaveBeenCalledWith('copy me')
  })

  it('does not bubble the copy click to ancestor handlers', async () => {
    const parentClick = vi.fn()
    act(() => {
      root.render(
        <div onClick={parentClick}>
          <MessageFooter copyText="hello" time="12:34" />
        </div>,
      )
    })
    const button = container.querySelector('button')!
    await act(async () => {
      button.click()
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(clipboardSetText).toHaveBeenCalledTimes(1)
    expect(parentClick).not.toHaveBeenCalled()
  })

  it('renders actions to the right of the copy control in the same row', () => {
    render({
      copyText: 'hello',
      time: '12:34',
      actions: <button type="button">Format</button>,
    })
    const row = container.firstElementChild as HTMLElement
    const copy = row.querySelector('button') as HTMLElement
    const actionButton = Array.from(row.querySelectorAll('button')).find(
      (b) => b.textContent === 'Format',
    ) as HTMLElement
    expect(actionButton).toBeDefined()
    expect(actionButton.closest('.h-6')).toBe(row)
    // DOM order: Copy → actions.
    expect(copy.compareDocumentPosition(actionButton) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('reveals the copy control and the actions through one shared hover wrapper', () => {
    render({
      copyText: 'hello',
      time: '12:34',
      actions: <button type="button">Format</button>,
    })
    const row = container.firstElementChild as HTMLElement
    const copy = row.querySelector('button') as HTMLElement
    const actionButton = Array.from(row.querySelectorAll('button')).find(
      (b) => b.textContent === 'Format',
    ) as HTMLElement
    const reveal = copy.parentElement as HTMLElement
    expect(reveal.className).toContain('opacity-0')
    expect(reveal.className).toContain('transition-opacity')
    expect(reveal.className).toContain('duration-150')
    expect(reveal.className).toContain('group-hover:opacity-100')
    expect(reveal.contains(actionButton)).toBe(true)
    // Exactly one reveal wrapper owns the whole left slot, so the actions
    // appear and disappear in lockstep with the copy control.
    expect(row.querySelectorAll('.opacity-0').length).toBe(1)
  })

  it('renders actions when there is no copy control', () => {
    render({ time: '12:34', actions: <button type="button">Format</button> })
    expect(container.textContent).toContain('Format')
  })

  it('does not bubble action clicks to ancestor handlers', () => {
    const parentClick = vi.fn()
    act(() => {
      root.render(
        <div onClick={parentClick}>
          <MessageFooter copyText="hello" actions={<button type="button">Format</button>} />
        </div>,
      )
    })
    const actionButton = Array.from(container.querySelectorAll('button')).find(
      (b) => b.textContent === 'Format',
    ) as HTMLButtonElement
    act(() => {
      actionButton.click()
    })
    expect(parentClick).not.toHaveBeenCalled()
  })
})
