// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { Combobox, type ComboboxOption } from './combobox'
import { withVirtualTimers } from '@/test/virtualTime'

// Radix popper positioning (autoUpdate) observes the trigger/content with
// ResizeObserver, which jsdom does not provide.
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

const OPTIONS: ComboboxOption[] = [
  { value: 'allow', label: 'Allow' },
  { value: 'user_confirm', label: 'User Confirm' },
  { value: 'deny', label: 'Deny' },
]

let container: HTMLDivElement
let root: Root
let onChange: ReturnType<typeof vi.fn<(value: string) => void>>

beforeEach(() => {
  onChange = vi.fn()
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
})

function render(props: Partial<Parameters<typeof Combobox>[0]> = {}) {
  act(() => {
    root.render(
      <Combobox
        ariaLabel="Policy"
        value="user_confirm"
        options={OPTIONS}
        onChange={onChange}
        {...props}
      />,
    )
  })
}

function trigger(): HTMLButtonElement {
  const el = container.querySelector('button')
  expect(el).not.toBeNull()
  return el!
}

/**
 * Open the dropdown. Radix's DropdownMenuTrigger toggles on `pointerdown`
 * (left button, no ctrl), not on `click` — mirroring native menu behavior.
 * The async act also flushes the macrotask queue: Radix attaches its
 * document-level outside-pointerdown listener via setTimeout(0) after the
 * content mounts, so outside-interaction tests need it installed first.
 */
async function openDropdown(): Promise<HTMLButtonElement> {
  const btn = trigger()
  await withVirtualTimers(() => {
    btn.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
  }, 10)
  return btn
}

function menu(): HTMLDivElement {
  const el = document.body.querySelector('[role="menu"]')
  expect(el).not.toBeNull()
  return el as HTMLDivElement
}

function menuItem(label: string): HTMLElement {
  const option = Array.from(menu().querySelectorAll<HTMLElement>('[role="menuitem"]')).find((o) =>
    o.textContent?.includes(label),
  )
  if (!option) throw new Error(`Menu item "${label}" not found`)
  return option
}

describe('Combobox trigger', () => {
  it('shows the label of the currently selected option', () => {
    render()
    expect(trigger().textContent).toContain('User Confirm')
  })

  it('falls back to the placeholder when the value matches no option', () => {
    render({ value: 'missing', placeholder: 'Pick…' })
    expect(trigger().textContent).toContain('Pick…')
  })

  it('does not open the menu when disabled', () => {
    render({ disabled: true })
    act(() => {
      trigger().dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    })
    expect(document.body.querySelector('[role="menu"]')).toBeNull()
  })

  it('force-closes an already-open menu when it becomes disabled', async () => {
    render()
    await openDropdown()
    expect(document.body.querySelector('[role="menu"]')).not.toBeNull()

    // Radix applies `disabled` to the TRIGGER only, so without the force-close
    // the portaled items stayed clickable: one physical click could still fire
    // `onChange` after the control became unavailable.
    render({ disabled: true })

    expect(document.body.querySelector('[role="menu"]')).toBeNull()
    expect(trigger().disabled).toBe(true)
  })

  it('keeps an open menu open across a re-render that leaves it usable', async () => {
    render()
    await openDropdown()

    // The effect must not treat an unrelated re-render as a disable flip.
    render({ value: 'deny' })

    expect(document.body.querySelector('[role="menu"]')).not.toBeNull()
    expect(trigger().textContent).toContain('Deny')
  })
})

describe('Combobox portaled menu', () => {
  it('keeps the default menu width', async () => {
    render()
    await openDropdown()
    expect(menu().classList.contains('min-w-72')).toBe(true)
  })

  it('allows halving the menu width without changing the trigger', async () => {
    render({ contentClassName: 'min-w-36' })
    await openDropdown()
    expect(menu().classList.contains('min-w-36')).toBe(true)
    expect(menu().classList.contains('min-w-72')).toBe(false)
    expect(trigger().classList.contains('w-full')).toBe(true)
    expect(trigger().classList.contains('min-w-36')).toBe(false)
  })
  it('renders into document.body (never clipped by dialog scroll containers)', async () => {
    render()
    await openDropdown()
    const el = menu()
    // The menu lives in a separate DOM subtree from the trigger so settings
    // dialog scroll containers cannot clip it, and sits in the dialog z-50
    // layer (its own DismissableLayer on top of any open dialog).
    expect(container.contains(el)).toBe(false)
    expect(el.className).toContain('z-50')
  })

  it('uses theme tokens (bg-popover) instead of the native OS palette', async () => {
    render()
    await openDropdown()
    expect(menu().className).toContain('bg-popover')
  })

  it('closes on outside pointerdown', async () => {
    render()
    await openDropdown()
    expect(document.body.querySelector('[role="menu"]')).not.toBeNull()
    act(() => {
      document.body.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    })
    expect(document.body.querySelector('[role="menu"]')).toBeNull()
  })

  it('opens and closes from the keyboard', () => {
    render()
    const btn = trigger()
    expect(btn.getAttribute('aria-haspopup')).toBe('menu')
    act(() => {
      btn.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    })
    expect(btn.getAttribute('aria-expanded')).toBe('true')
    expect(document.body.querySelector('[role="menu"]')).not.toBeNull()
    act(() => {
      menu().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(document.body.querySelector('[role="menu"]')).toBeNull()
    expect(btn.getAttribute('aria-expanded')).toBe('false')
  })
})

describe('Combobox selection', () => {
  it('marks the selected option with the primary highlight and a check', async () => {
    render()
    await openDropdown()
    const selected = menu().querySelector<HTMLElement>('[data-selected="true"]')
    expect(selected).not.toBeNull()
    expect(selected!.className).toContain('bg-primary/10')
    expect(selected!.textContent).toContain('User Confirm')
  })

  it('reports the picked value via onChange and closes the menu', async () => {
    render()
    await openDropdown()
    act(() => {
      menuItem('Deny').dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(onChange).toHaveBeenCalledWith('deny')
    expect(document.body.querySelector('[role="menu"]')).toBeNull()
  })

  it('re-picking the already selected value is a no-op (no onChange)', async () => {
    render()
    await openDropdown()
    act(() => {
      menuItem('User Confirm').dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(onChange).not.toHaveBeenCalled()
    // The menu still closes — the user made a (redundant) choice.
    expect(document.body.querySelector('[role="menu"]')).toBeNull()
  })

  it('scrolls the selected option into view when opened', async () => {
    // Radix itself also calls scrollIntoView for keyboard-highlighted items,
    // so capture `this` per call and assert the *selected* item was scrolled
    // by our ref callback.
    const calls: Array<{ el: HTMLElement; args: unknown[] }> = []
    HTMLElement.prototype.scrollIntoView = function scrollIntoViewSpy(
      this: HTMLElement,
      ...args: unknown[]
    ) {
      calls.push({ el: this, args })
    }
    try {
      render()
      await openDropdown()
      expect(calls.length).toBeGreaterThan(0)
      const selectedCalls = calls.filter((c) => c.el.getAttribute('data-selected') === 'true')
      // The open-scoped latch scrolls once per open; `>=1` tolerates Radix's
      // Presence remount cycles in jsdom. What matters: the selected option
      // is scrolled with block:'nearest'.
      expect(selectedCalls.length).toBeGreaterThanOrEqual(1)
      for (const c of selectedCalls) {
        expect(c.args[0]).toEqual({ block: 'nearest' })
      }
    } finally {
      delete (HTMLElement.prototype as { scrollIntoView?: unknown }).scrollIntoView
    }
  })

  it('does not re-scroll the selected option on unrelated re-renders while open', async () => {
    // Regression for the self-scrolling dropdown: Radix's useComposedRefs
    // re-creates the composed content ref on EVERY re-render of the open
    // menu, so React re-invokes the content ref callback after any
    // unrelated update; scroll-under-cursor hover events re-render the open
    // list, and a scroll on every re-attach made it snap back to the
    // selected option in a self-sustaining loop. The open-scoped latch in
    // `useSelectedOptionScroll` must keep the selected-scroll to the opening
    // one, no matter how often the menu re-renders while it stays open.
    let selectedScrolls = 0
    HTMLElement.prototype.scrollIntoView = function scrollIntoViewSpy(this: HTMLElement) {
      if (this.getAttribute('data-selected') === 'true') selectedScrolls += 1
    }
    try {
      render()
      await openDropdown()
      const afterOpen = selectedScrolls
      expect(afterOpen).toBeGreaterThanOrEqual(1)
      // An external re-render while the menu stays open must not scroll again.
      render()
      expect(selectedScrolls).toBe(afterOpen)
    } finally {
      delete (HTMLElement.prototype as { scrollIntoView?: unknown }).scrollIntoView
    }
  })
})

describe('Combobox inside a modal Radix dialog', () => {
  // Regression test for the hand-rolled portal version: a modal Radix dialog
  // sets `body { pointer-events: none }`, and a plain portal to document.body
  // inherits `none` — the menu rendered but was inert in real browsers, and
  // clicks on options fell through and dismissed the dialog. Radix's
  // DismissableLayer must re-enable pointer events on the menu content.
  function renderInDialog() {
    act(() => {
      root.render(
        <Dialog open onOpenChange={() => {}}>
          <DialogContent>
            <DialogTitle>Settings</DialogTitle>
            {/* Real usages pair the title with a description (see e.g.
                ExitConfirmDialog); without one Radix warns about the
                missing Description on every render. */}
            <DialogDescription>Test harness dialog</DialogDescription>
            <Combobox
              ariaLabel="Policy"
              value="user_confirm"
              options={OPTIONS}
              onChange={onChange}
            />
          </DialogContent>
        </Dialog>,
      )
    })
    const dialogContent = document.body.querySelector('[data-slot="dialog-content"]')
    expect(dialogContent).not.toBeNull()
    const btn = dialogContent!.querySelector('button')
    expect(btn).not.toBeNull()
    act(() => {
      btn!.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true }))
    })
    return dialogContent!
  }

  it('gets pointer-events: auto while the modal dialog locks the body', () => {
    renderInDialog()
    // The modal dialog disables body pointer events…
    expect(document.body.style.pointerEvents).toBe('none')
    // …and the menu layer re-enables them for itself (DismissableLayer).
    const el = menu()
    expect(el.style.pointerEvents).toBe('auto')
    // Portaled outside the dialog content subtree, like Radix's own portals.
    const dialogContent = document.body.querySelector('[data-slot="dialog-content"]')!
    expect(dialogContent.contains(el)).toBe(false)
  })

  it('selects an option without dismissing the dialog', () => {
    renderInDialog()
    act(() => {
      menuItem('Deny').dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(onChange).toHaveBeenCalledWith('deny')
    expect(document.body.querySelector('[role="menu"]')).toBeNull()
    // The click on the option must not count as "outside" — the dialog stays.
    expect(document.body.querySelector('[data-slot="dialog-content"]')).not.toBeNull()
    expect(document.body.style.pointerEvents).toBe('none')
  })

  it('Escape closes only the menu, not the dialog', () => {
    renderInDialog()
    act(() => {
      menu().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(document.body.querySelector('[role="menu"]')).toBeNull()
    expect(document.body.querySelector('[data-slot="dialog-content"]')).not.toBeNull()
  })
})

describe('Combobox searchable mode', () => {
  // A registry-shaped list: labels equal values, plus one entry whose label is
  // a friendly form of a dated value (to prove the filter matches the VALUE
  // too, not only the label).
  const MANY: ComboboxOption[] = [
    { value: 'claude-3-5-sonnet', label: 'claude-3-5-sonnet' },
    { value: 'deepseek-chat', label: 'deepseek-chat' },
    { value: 'gemini-1.5-pro', label: 'gemini-1.5-pro' },
    { value: 'gpt-4o', label: 'gpt-4o' },
    { value: 'gpt-4o-2024-11-20', label: 'gpt-4o (fixed snapshot)' },
  ]

  function renderSearchable(props: Partial<Parameters<typeof Combobox>[0]> = {}) {
    render({ options: MANY, ...props, searchable: true })
  }

  /** Type into the menu's search input via the native value setter. */
  async function typeInSearch(text: string): Promise<void> {
    const input = menu().querySelector<HTMLInputElement>('input')
    if (!input) throw new Error('search input not found')
    const nativeInputSetter = Object.getOwnPropertyDescriptor(
      window.HTMLInputElement.prototype,
      'value',
    )?.set
    if (!nativeInputSetter) throw new Error('native input setter not found')
    await act(async () => {
      nativeInputSetter.call(input, text)
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
  }

  function itemTexts(): string[] {
    return Array.from(menu().querySelectorAll('[role="menuitem"]')).map((o) => o.textContent ?? '')
  }

  it('renders a search input above the full option list', async () => {
    renderSearchable()
    await openDropdown()
    expect(menu().querySelector('input')).not.toBeNull()
    expect(itemTexts()).toHaveLength(5)
  })

  it('focuses the search input when the menu opens', async () => {
    renderSearchable()
    await openDropdown()
    expect(document.activeElement).toBe(menu().querySelector('input'))
  })

  it('the default (non-searchable) menu carries no search input', async () => {
    render()
    await openDropdown()
    expect(menu().querySelector('input')).toBeNull()
  })

  it('filters options case-insensitively while typing', async () => {
    renderSearchable()
    await openDropdown()
    await typeInSearch('GPT')
    expect(itemTexts()).toHaveLength(2)
    expect(itemTexts().join('\n')).toContain('gpt-4o')
  })

  it('matches the option value, not only the label', async () => {
    renderSearchable()
    await openDropdown()
    // "2024" exists in the VALUE of the snapshot option; its label hides it.
    await typeInSearch('2024')
    expect(itemTexts()).toEqual(['gpt-4o (fixed snapshot)'])
  })

  it('shows a No matches message for an empty filtered list', async () => {
    renderSearchable()
    await openDropdown()
    await typeInSearch('zzz')
    expect(itemTexts()).toHaveLength(0)
    expect(menu().textContent).toContain('No matches.')
  })

  it('reports onChange for an option picked from a filtered list', async () => {
    renderSearchable({ value: 'user_confirm' })
    await openDropdown()
    await typeInSearch('deep')
    act(() => {
      menuItem('deepseek-chat').dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(onChange).toHaveBeenCalledWith('deepseek-chat')
    expect(document.body.querySelector('[role="menu"]')).toBeNull()
  })

  it('resets the search when the menu closes so the next open lists everything', async () => {
    renderSearchable()
    await openDropdown()
    await typeInSearch('gpt')
    expect(itemTexts()).toHaveLength(2)

    act(() => {
      menu().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(document.body.querySelector('[role="menu"]')).toBeNull()

    await openDropdown()
    expect(menu().querySelector<HTMLInputElement>('input')?.value).toBe('')
    expect(itemTexts()).toHaveLength(5)
  })
})
