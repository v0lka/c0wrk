// @vitest-environment jsdom
//
// ScheduledTaskRow — the shared scheduled-task row of both session-list
// surfaces (flat CHAT variant + dropdown CODE variant):
// - the task-kind glyph: Clock for a one-shot, Repeat for a recurring task;
// - the name, the pinned badge and the nearest firing's local time
//   (formatScheduledNextRun), '—' for a parked task;
// - the THREE-action overlay (Pin/Unpin, Rename, Delete) — nothing else;
// - the click opens the task's detail view (onSelect); an action click
//   never selects the row (the overlay's stopPropagation);
// - the inline rename editor swap while the task is being renamed.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import type { RefObject } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
} from '@/components/ui/dropdown-menu'

import { ScheduledTaskRow } from './ScheduledTaskRow'
import { formatScheduledNextRun } from '@/lib/formatters'
import type { ScheduledTaskInfo } from '@/types/models'

// Radix dropdown positioning observes the trigger with ResizeObserver, which
// jsdom does not provide.
vi.stubGlobal(
  'ResizeObserver',
  class {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  },
)

function makeTask(overrides: Partial<ScheduledTaskInfo> = {}): ScheduledTaskInfo {
  return {
    id: 't1',
    project_id: 'proj-1',
    name: 'Nightly review',
    message_text: 'Review the diff and summarize',
    next_run_at: new Date(Date.now() + 3600_000).toISOString(),
    recurrence: undefined,
    single_session: false,
    pinned: false,
    created_at: '2026-12-01T00:00:00Z',
    runs: { total: 0, dispatched: 0, failed: 0, skipped: 0 },
    params: {
      active_skills: [],
      active_agents: [],
      active_mcp_servers: [],
      model_override: '',
      reasoning_effort: '',
      workdirs: [],
      attachments: [],
    },
    ...overrides,
  }
}

function callbacks() {
  return { onSelect: vi.fn(), onRename: vi.fn(), onPin: vi.fn(), onDelete: vi.fn() }
}

let activeRoot: Root | null = null

function renderFlat(
  task: ScheduledTaskInfo,
  cb: ReturnType<typeof callbacks>,
  opts: { isActive?: boolean } = {},
): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  activeRoot = root
  act(() => {
    root.render(
      <ScheduledTaskRow variant="flat" task={task} isActive={opts.isActive ?? false} {...cb} />,
    )
  })
  return container
}

/** The dropdown variant renders inside a real Radix menu — the same harness
 *  shape SessionGroupedList.test.tsx uses. */
async function renderInMenu(
  task: ScheduledTaskInfo,
  cb: ReturnType<typeof callbacks>,
  opts: { isActive?: boolean } = {},
): Promise<HTMLElement> {
  const container = document.createElement('div')
  document.body.replaceChildren(container)
  const root = createRoot(container)
  activeRoot = root
  await act(async () => {
    root.render(
      <DropdownMenu open onOpenChange={() => {}}>
        <DropdownMenuTrigger asChild>
          <button type="button">open</button>
        </DropdownMenuTrigger>
        <DropdownMenuContent>
          <ScheduledTaskRow task={task} isActive={opts.isActive ?? false} {...cb} />
        </DropdownMenuContent>
      </DropdownMenu>,
    )
  })
  const menu = document.body.querySelector('[role="menu"]')
  expect(menu).not.toBeNull()
  return menu as HTMLElement
}

beforeEach(() => {
  vi.clearAllMocks()
})

afterEach(() => {
  if (activeRoot) {
    act(() => {
      activeRoot!.unmount()
    })
    activeRoot = null
  }
  document.body.innerHTML = ''
})

/** React-observable click. */
async function click(el: HTMLElement): Promise<void> {
  await act(async () => {
    el.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
  })
}

describe('ScheduledTaskRow — content', () => {
  it('renders the name and the nearest firing (local formatting) for a one-shot task', () => {
    const task = makeTask()
    const container = renderFlat(task, callbacks())

    expect(container.textContent).toContain('Nightly review')
    expect(container.textContent).toContain(formatScheduledNextRun(task.next_run_at))
    // One-shot → the Clock glyph, never the Repeat glyph.
    expect(container.querySelector('svg.lucide-clock')).not.toBeNull()
    expect(container.querySelector('svg.lucide-repeat')).toBeNull()
  })

  it('renders the Repeat glyph for a recurring task', () => {
    const task = makeTask({ recurrence: { kind: 'daily', time: '09:00' } })
    const container = renderFlat(task, callbacks())

    expect(container.querySelector('svg.lucide-repeat')).not.toBeNull()
    expect(container.querySelector('svg.lucide-clock')).toBeNull()
  })

  it('reads a parked task (no next_run_at) as the em dash with the not-scheduled title', () => {
    const task = makeTask({ next_run_at: undefined })
    const container = renderFlat(task, callbacks())

    const time = Array.from(container.querySelectorAll('span')).find(
      (s) => s.title === 'Not currently scheduled',
    )
    expect(time).toBeTruthy()
    expect(time?.textContent).toBe('—')
  })

  it('renders the pinned badge only for a pinned task', () => {
    // The badge is a DIRECT child of the name row; the Pin ACTION icon sits
    // inside the overlay's span>button — the direct-child selector tells
    // them apart.
    const badgeOf = (c: HTMLElement) =>
      c.querySelector('[role="button"] > div > svg.lucide-pin')
    expect(badgeOf(renderFlat(makeTask(), callbacks()))).toBeNull()
    expect(badgeOf(renderFlat(makeTask({ pinned: true }), callbacks()))).not.toBeNull()
  })

  it('marks the active task with aria-current and the check glyph', () => {
    const container = renderFlat(makeTask(), callbacks(), { isActive: true })
    const row = container.querySelector('[role="button"]')
    expect(row?.getAttribute('aria-current')).toBe('true')
    expect(row?.querySelector('svg.lucide-check')).not.toBeNull()
  })
})

describe('ScheduledTaskRow — actions', () => {
  it('offers exactly the three task actions: Pin/Unpin, Rename, Delete', () => {
    const container = renderFlat(makeTask(), callbacks())
    const buttons = Array.from(container.querySelectorAll('button')).map((b) => b.title)
    expect(buttons).toEqual(['Pin', 'Rename', 'Delete'])
  })

  it('labels the pin action Unpin for a pinned task', () => {
    const container = renderFlat(makeTask({ pinned: true }), callbacks())
    const titles = Array.from(container.querySelectorAll('button')).map((b) => b.title)
    expect(titles).toEqual(['Unpin', 'Rename', 'Delete'])
  })

  it('routes each action to its callback and never selects the row', async () => {
    const cb = callbacks()
    const container = renderFlat(makeTask(), cb)

    await click(container.querySelector('button[title="Pin"]')!)
    expect(cb.onPin).toHaveBeenCalledTimes(1)
    expect(cb.onSelect).not.toHaveBeenCalled()

    await click(container.querySelector('button[title="Rename"]')!)
    expect(cb.onRename).toHaveBeenCalledTimes(1)
    expect(cb.onSelect).not.toHaveBeenCalled()

    await click(container.querySelector('button[title="Delete"]')!)
    expect(cb.onDelete).toHaveBeenCalledTimes(1)
    expect(cb.onSelect).not.toHaveBeenCalled()
  })

  it('selects the task on a row click (the detail view opens)', async () => {
    const cb = callbacks()
    const container = renderFlat(makeTask(), cb)
    await click(container.querySelector('[role="button"]')!)
    expect(cb.onSelect).toHaveBeenCalledTimes(1)
  })

  it('selects the task on Enter and Space keydowns', async () => {
    const cb = callbacks()
    const container = renderFlat(makeTask(), cb)
    const row = container.querySelector('[role="button"]')!
    await act(async () => {
      row.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    })
    await act(async () => {
      row.dispatchEvent(new KeyboardEvent('keydown', { key: ' ', bubbles: true }))
    })
    expect(cb.onSelect).toHaveBeenCalledTimes(2)
  })
})

describe('ScheduledTaskRow — dropdown variant', () => {
  it('renders as a menu item and selects the task on click', async () => {
    const cb = callbacks()
    const menu = await renderInMenu(makeTask(), cb)

    const item = menu.querySelector('[role="menuitem"]')
    expect(item).not.toBeNull()
    expect(item?.textContent).toContain('Nightly review')
    // Radix composes its select handler into onClick — the same dispatch
    // path the real menu uses.
    await click(item as HTMLElement)
    expect(cb.onSelect).toHaveBeenCalledTimes(1)
  })

  it('carries the same three-action overlay as the flat variant', async () => {
    const menu = await renderInMenu(makeTask(), callbacks())
    const titles = Array.from(menu.querySelectorAll('button')).map((b) => b.title)
    expect(titles).toEqual(['Pin', 'Rename', 'Delete'])
  })
})

describe('ScheduledTaskRow — inline rename', () => {
  function renderRenaming(
    task: ScheduledTaskInfo,
    cb: ReturnType<typeof callbacks>,
    renameValue = 'New name',
  ) {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    activeRoot = root
    const renameState = {
      isRenaming: true,
      renameValue,
      onRenameChange: vi.fn(),
      onRenameCommit: vi.fn(),
      onRenameCancel: vi.fn(),
      renameRef: { current: null } as RefObject<HTMLInputElement | null>,
    }
    act(() => {
      root.render(
        <ScheduledTaskRow variant="flat" task={task} isActive={false} rename={renameState} {...cb} />,
      )
    })
    return { container, renameState }
  }

  it('swaps the row for the rename editor while renaming', () => {
    const { container } = renderRenaming(makeTask(), callbacks())
    const input = container.querySelector('input')
    expect(input).not.toBeNull()
    // The row itself is gone — no name, no actions.
    expect(container.textContent).not.toContain('Nightly review')
    expect(container.querySelectorAll('button').length).toBe(0)
  })

  it('keeps the row when a DIFFERENT task is being renamed', () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    activeRoot = root
    const cb = callbacks()
    const renameState = {
      isRenaming: false,
      renameValue: '',
      onRenameChange: vi.fn(),
      onRenameCommit: vi.fn(),
      onRenameCancel: vi.fn(),
      renameRef: { current: null } as RefObject<HTMLInputElement | null>,
    }
    act(() => {
      root.render(
        <ScheduledTaskRow variant="flat" task={makeTask()} isActive={false} rename={renameState} {...cb} />,
      )
    })
    expect(container.textContent).toContain('Nightly review')
    expect(container.querySelector('input')).toBeNull()
  })

  it('commits on Enter and cancels on Escape through the editor', async () => {
    const { container, renameState } = renderRenaming(makeTask(), callbacks())
    const input = container.querySelector('input')!

    await act(async () => {
      input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    })
    expect(renameState.onRenameCommit).toHaveBeenCalledTimes(1)

    await act(async () => {
      input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(renameState.onRenameCancel).toHaveBeenCalledTimes(1)
  })

  it('routes typing into the rename value', async () => {
    const { container, renameState } = renderRenaming(makeTask(), callbacks())
    const input = container.querySelector('input')!
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
    expect(setter).toBeTruthy()
    await act(async () => {
      setter!.call(input, 'Typed')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect(renameState.onRenameChange).toHaveBeenCalledWith('Typed')
  })
})
