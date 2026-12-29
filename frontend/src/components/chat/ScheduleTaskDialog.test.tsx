// @vitest-environment jsdom
//
// ScheduleTaskDialog — the Outlook-style scheduling modal. These tests pin:
//  - the dialog opens for BOTH arming kinds (new from the toolbar context,
//    edit from a loaded task record) with the right title and prefills;
//  - the 1-shot name suggestion substitutes into the field on arrival and
//    is DISCARDED when the user typed first (discard-on-arrival);
//  - validation: past first firing / weekly without weekdays / bad monthly
//    day surface an inline error and disable the confirm button;
//  - confirm arms the store with the dialog's schedule; cancel keeps any
//    existing arm; "Remove schedule" disarms;
//  - the pickers (date grid + hour/minute columns) drive the draft values;
//  - the fixed attachment chips (origin session's pending list for new, the
//    task's frozen chips for edit).

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { suggestMock, cancelTitleMock, createMock, updateMock } = vi.hoisted(() => ({
  suggestMock: vi.fn<(text: string, requestId: string) => Promise<string>>(),
  cancelTitleMock: vi.fn<(id: string) => Promise<void>>().mockResolvedValue(undefined),
  createMock: vi.fn(),
  updateMock: vi.fn(),
}))

vi.mock('@/api/scheduled', () => ({
  suggestScheduledTaskTitle: suggestMock,
  cancelScheduledTaskTitle: cancelTitleMock,
  createScheduledTask: createMock,
  updateScheduledTask: updateMock,
}))

vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))

import { ScheduleTaskDialog } from './ScheduleTaskDialog'
import { useScheduleDraftStore } from '@/stores/scheduleDraftStore'
import { useScheduledStore } from '@/stores/scheduledStore'
import { useChatInputStore } from '@/stores/chatInputStore'
import { useAttachmentsStore } from '@/stores/attachmentsStore'
import { useSessionStore } from '@/stores/sessionStore'
import type { ScheduledTaskInfo } from '@/types/models'

// --- Fixtures -------------------------------------------------------------

function taskFixture(overrides: Partial<ScheduledTaskInfo> = {}): ScheduledTaskInfo {
  return {
    id: 't1',
    project_id: 'p1',
    name: 'Nightly review',
    message_text: "Review yesterday's diff and summarize the risky spots",
    next_run_at: new Date(2099, 5, 15, 9, 30).toISOString(),
    recurrence: { kind: 'weekly', time: '09:30', weekdays: [1, 3] },
    single_session: true,
    pinned: false,
    created_at: '2026-12-01T00:00:00Z',
    runs: { total: 0, dispatched: 0, failed: 0, skipped: 0 },
    params: {
      active_skills: ['code-reviewer'],
      active_agents: [],
      active_mcp_servers: [],
      model_override: '',
      reasoning_effort: '',
      workdirs: [],
      attachments: [
        {
          id: 'att-1',
          original_name: 'spec.pdf',
          format: 'pdf',
          is_image: false,
          size_bytes: 2048,
        },
      ],
    },
    ...overrides,
  }
}

/** Seed the origin session's draft, then open the dialog for a NEW arm. */
function openForNew(sessionId: string | null = 's1', draftText = 'Fix the flaky CI test'): void {
  act(() => {
    useChatInputStore.setState({
      inputs: {
        [sessionId ?? '']: { draft: draftText, isOptimizing: false, optimizeError: null, sendError: null },
      },
    })
    useScheduleDraftStore.getState().openForNew(sessionId)
  })
}

// --- Harness ---------------------------------------------------------------

let container: HTMLDivElement
let root: Root

function renderDialog(): void {
  act(() => {
    root.render(<ScheduleTaskDialog />)
  })
}

/** Type into a React-controlled input the house way: the native prototype
 *  value setter + an `input` event (React's onChange sees a real user edit). */
function typeInto(input: HTMLInputElement, value: string): void {
  act(() => {
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
    if (setter) setter.call(input, value)
    else input.value = value
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function click(el: HTMLElement): void {
  act(() => {
    el.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
}

function nameInput(): HTMLInputElement {
  const el = document.querySelector<HTMLInputElement>('input[data-testid="schedule-name-input"]')
  expect(el).not.toBeNull()
  return el!
}

function confirmButton(): HTMLButtonElement {
  const el = document.querySelector<HTMLButtonElement>('[data-testid="schedule-confirm"]')
  expect(el).not.toBeNull()
  return el!
}

function validationError(): string | null {
  const el = document.querySelector<HTMLElement>('[data-testid="schedule-validation-error"]')
  return el?.textContent ?? null
}

async function openPopover(trigger: HTMLElement): Promise<void> {
  await act(async () => {
    trigger.dispatchEvent(new MouseEvent('click', { bubbles: true }))
  })
  expect(trigger.getAttribute('aria-expanded')).toBe('true')
}

beforeEach(() => {
  vi.clearAllMocks()
  // The API wrapper always returns a promise; tests that need control
  // override this default with their own implementation. The default NEVER
  // settles: a settling promise would update the form state outside act()
  // (the tests that care about the arrival flush it inside their own act).
  suggestMock.mockReset()
  suggestMock.mockImplementation(() => new Promise<string>(() => {}))
  useScheduleDraftStore.setState({ armed: null, dialogOpen: false, pending: null })
  useChatInputStore.setState({
    inputs: { s1: { draft: 'Fix the flaky CI test', isOptimizing: false, optimizeError: null, sendError: null } },
  })
  useAttachmentsStore.setState({ attachmentsBySession: {}, uploadsBySession: {} })
  useScheduledStore.setState({ projectId: 'p1', tasks: [], taskById: {}, runsByTaskId: {}, runsLoadingByTaskId: {}, activeScheduledTaskId: null, isLoading: false, error: null })
  useSessionStore.setState({ activeSessionId: 's1' })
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

// --- Tests -----------------------------------------------------------------

describe('ScheduleTaskDialog visibility and context', () => {
  it('renders nothing while closed', () => {
    renderDialog()
    expect(document.querySelector('[data-testid="schedule-dialog"]')).toBeNull()
  })

  it('opens for a NEW context with the draft message preview', () => {
    renderDialog()
    openForNew('s1')
    expect(document.querySelector('[data-testid="schedule-dialog"]')).not.toBeNull()
    expect(document.querySelector('h2')?.textContent).toBe('Schedule task') // DialogTitle
    const preview = document.querySelector('[data-testid="schedule-message-preview"]')
    expect(preview?.textContent).toContain('Fix the flaky CI test')
  })

  it('edits a saved interval without losing the active weekdays', () => {
    const task = taskFixture({ recurrence: { kind: 'weekly', time: '09:30', interval: 2, weekdays: [1, 3] } })
    act(() => {
      useScheduledStore.setState({ taskById: { t1: task } })
    })
    renderDialog()
    act(() => {
      useScheduleDraftStore.getState().openForEdit('t1')
    })
    const input = document.querySelector<HTMLInputElement>('[data-testid="schedule-interval"]')!
    expect(input.value).toBe('2')
    for (const invalid of ['', '0', '1.5', '366']) {
      typeInto(input, invalid)
      expect(confirmButton().disabled).toBe(true)
      expect(validationError()).toMatch(/Interval/)
    }
    typeInto(input, '3')
    click(confirmButton())
    expect(useScheduleDraftStore.getState().armed?.schedule).toMatchObject({
      recurrenceKind: 'weekly', interval: 3, weekdays: [1, 3], timeHM: '09:30',
    })
  })

  it('opens for an EDIT context from the loaded task record (no suggestion fetch)', () => {
    act(() => {
      useScheduledStore.setState({ taskById: { t1: taskFixture() } })
    })
    renderDialog()
    act(() => {
      useScheduleDraftStore.getState().openForEdit('t1')
    })
    expect(document.querySelector('[data-testid="schedule-dialog"]')).not.toBeNull()
    // Prefilled from the task: name, message preview, single-session armed.
    expect(nameInput().value).toBe('Nightly review')
    expect(document.querySelector('[data-testid="schedule-message-preview"]')?.textContent)
      .toContain('Review yesterday')
    expect((document.querySelector('[data-testid="schedule-single-session"]') as HTMLInputElement).checked).toBe(true)
    // The task's frozen attachments render as fixed chips.
    expect(document.querySelectorAll('[data-testid="schedule-attachment-chip"]').length).toBe(1)
    // A named edit never asks for a suggestion.
    expect(suggestMock).not.toHaveBeenCalled()
  })
})

describe('ScheduleTaskDialog 1-shot name suggestion', () => {
  it('substitutes the suggested title when it arrives (user had not typed)', async () => {
    let resolveSuggest!: (title: string) => void
    suggestMock.mockImplementation(() => new Promise((res) => { resolveSuggest = res }))
    renderDialog()
    openForNew('s1')
    expect(suggestMock).toHaveBeenCalledWith('Fix the flaky CI test', expect.stringMatching(/\S/))
    expect(nameInput().value).toBe('')
    await act(async () => {
      resolveSuggest('Flaky CI fix')
      await Promise.resolve()
    })
    expect(nameInput().value).toBe('Flaky CI fix')
    act(() => useScheduleDraftStore.getState().cancelDialog())
    expect(cancelTitleMock).not.toHaveBeenCalled()
  })

  it('cancels on close and isolates a reopened dialog from the previous reply', async () => {
    let resolveFirst!: (title: string) => void
    suggestMock.mockImplementationOnce(() => new Promise((res) => { resolveFirst = res }))
    renderDialog()
    openForNew('s1')
    const first = suggestMock.mock.calls[0]?.[1]
    expect(first).toBeTruthy()
    act(() => useScheduleDraftStore.getState().cancelDialog())
    expect(cancelTitleMock).toHaveBeenCalledWith(first)
    openForNew('s1')
    const second = suggestMock.mock.calls[1]?.[1]
    expect(second).toBeTruthy()
    expect(second).not.toBe(first)
    await act(async () => { resolveFirst('Stale title') })
    expect(nameInput().value).toBe('')
    expect(cancelTitleMock).toHaveBeenCalledTimes(1)
    typeInto(nameInput(), 'New name')
    expect(cancelTitleMock).toHaveBeenLastCalledWith(second)
  })

  it('cancels on first edit and discards a late suggestion even if cancellation fails', async () => {
    let resolveSuggest!: (title: string) => void
    suggestMock.mockImplementation(() => new Promise((res) => { resolveSuggest = res }))
    renderDialog()
    openForNew('s1')
    cancelTitleMock.mockRejectedValueOnce(new Error('offline'))
    typeInto(nameInput(), 'M')
    expect(cancelTitleMock).toHaveBeenCalledWith(suggestMock.mock.calls[0]?.[1])
    expect(document.querySelector('[aria-label="Suggesting name"]')).toBeNull()
    typeInto(nameInput(), 'My own name')
    expect(cancelTitleMock).toHaveBeenCalledTimes(1)
    await act(async () => {
      resolveSuggest('Suggested title')
      await Promise.resolve()
    })
    expect(nameInput().value).toBe('My own name')
  })

  it('fires the suggestion exactly once per open (never re-fires on draft changes)', async () => {
    suggestMock.mockResolvedValue('A title')
    renderDialog()
    openForNew('s1')
    await act(async () => {
      await Promise.resolve()
    })
    expect(suggestMock).toHaveBeenCalledTimes(1)
    // A draft change after the open does not re-trigger the one-shot.
    act(() => {
      useChatInputStore.setState({
        inputs: { s1: { draft: 'Different text entirely', isOptimizing: false, optimizeError: null, sendError: null } },
      })
    })
    expect(suggestMock).toHaveBeenCalledTimes(1)
  })

  it('skips the suggestion entirely for an empty draft (nothing to name from)', () => {
    renderDialog()
    openForNew('s1', '')
    expect(suggestMock).not.toHaveBeenCalled()
  })

  it('keeps the empty name usable when the suggestion fails (server derives it)', async () => {
    suggestMock.mockRejectedValue(new Error('llm down'))
    renderDialog()
    openForNew('s1')
    await act(async () => {
      await Promise.resolve()
    })
    expect(nameInput().value).toBe('')
    // No unhandled rejection surfaced as a validation error.
    expect(validationError()).toBeNull()
  })
})

describe('ScheduleTaskDialog validation', () => {
  it('shows an error and disables Schedule for a first firing in the past', async () => {
    renderDialog()
    openForNew('s1')
    // Navigate to the PREVIOUS month and pick day 1 — always in the past.
    await openPopover(document.querySelector<HTMLButtonElement>('[data-testid="schedule-date-trigger"]')!)
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-date-prev-month"]')!)
    // Day 1 of the previous month.
    const view = new Date()
    view.setMonth(view.getMonth() - 1, 1)
    const iso = `${view.getFullYear()}-${String(view.getMonth() + 1).padStart(2, '0')}-01`
    click(document.querySelector<HTMLButtonElement>(`[data-testid="schedule-day-${iso}"]`)!)
    expect(validationError()).toBe('The first firing must be in the future')
    expect(confirmButton().disabled).toBe(true)
  })

  it('shows an error for weekly recurrence with no weekdays', () => {
    renderDialog()
    openForNew('s1')
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-recurrence-weekly"]')!)
    // Clear the default weekday selection.
    for (const btn of Array.from(document.querySelectorAll<HTMLButtonElement>('[data-testid^="schedule-weekday-"]'))) {
      if (btn.getAttribute('aria-pressed') === 'true') click(btn)
    }
    expect(validationError()).toBe('Weekly recurrence needs at least one weekday')
    expect(confirmButton().disabled).toBe(true)
  })

  it('shows an error for a monthly day-of-month that is not 1..31', () => {
    renderDialog()
    openForNew('s1')
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-recurrence-monthly"]')!)
    typeInto(document.querySelector<HTMLInputElement>('[data-testid="schedule-day-of-month"]')!, '')
    expect(validationError()).toBe('Day of month must be between 1 and 31')
    expect(confirmButton().disabled).toBe(true)
  })
})

describe('ScheduleTaskDialog confirm / cancel / remove', () => {
  /** Pick TOMORROW through the date picker (month navigation as needed) so
   *  a fixed wall-clock time is always in the future regardless of when the
   *  suite runs. */
  async function pickTomorrow(): Promise<void> {
    const now = new Date()
    const tomorrow = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1)
    const monthsAhead =
      (tomorrow.getFullYear() - now.getFullYear()) * 12 + (tomorrow.getMonth() - now.getMonth())
    const trigger = document.querySelector<HTMLButtonElement>('[data-testid="schedule-date-trigger"]')!
    await openPopover(trigger)
    for (let i = 0; i < monthsAhead; i++) {
      click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-date-next-month"]')!)
    }
    const iso = `${tomorrow.getFullYear()}-${String(tomorrow.getMonth() + 1).padStart(2, '0')}-${String(tomorrow.getDate()).padStart(2, '0')}`
    // Radix returns focus asynchronously; a late focus would dismiss the time picker.
    const focusReturned = new Promise<void>((resolve) => {
      trigger.addEventListener('focus', () => resolve(), { once: true })
    })
    click(document.querySelector<HTMLButtonElement>(`[data-testid="schedule-day-${iso}"]`)!)
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
    await act(async () => { await focusReturned })
  }

  it('confirm arms the store with the dialog schedule and closes the dialog', async () => {
    renderDialog()
    openForNew('s1')
    await pickTomorrow()
    // Pick 23:45 through the time picker (hour and minute columns).
    await openPopover(document.querySelector<HTMLButtonElement>('[data-testid="schedule-time-trigger"]')!)
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-hour-23"]')!)
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-minute-45"]')!)
    click(confirmButton())
    const st = useScheduleDraftStore.getState()
    expect(st.dialogOpen).toBe(false)
    expect(st.armed?.kind).toBe('new')
    expect(st.armed?.originSessionId).toBe('s1')
    expect(st.armed?.schedule.timeHM).toBe('23:45')
    expect(st.armed?.schedule.recurrenceKind).toBe('none')
  })

  it('confirm threads the weekly weekday selection', () => {
    renderDialog()
    openForNew('s1')
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-recurrence-weekly"]')!)
    // Clear the default weekday (the draft seeds today's), then pick a
    // deterministic pair — the armed set must be exactly the clicked pair.
    for (const btn of Array.from(document.querySelectorAll<HTMLButtonElement>('[data-testid^="schedule-weekday-"]'))) {
      if (btn.getAttribute('aria-pressed') === 'true') click(btn)
    }
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-weekday-2"]')!)
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-weekday-5"]')!)
    // The single-session checkbox appears for recurring kinds and threads.
    const single = document.querySelector<HTMLInputElement>('[data-testid="schedule-single-session"]')!
    expect(single).not.toBeNull()
    click(single.closest('label')!)
    click(confirmButton())
    const armed = useScheduleDraftStore.getState().armed
    expect(armed?.schedule.recurrenceKind).toBe('weekly')
    expect(armed?.schedule.weekdays).toEqual([2, 5])
    expect(armed?.schedule.singleSession).toBe(true)
  })

  it('cancel closes the dialog without arming anything', () => {
    renderDialog()
    openForNew('s1')
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-cancel"]')!)
    const st = useScheduleDraftStore.getState()
    expect(st.dialogOpen).toBe(false)
    expect(st.armed).toBeNull()
  })

  it('re-editing an armed schedule: cancel keeps the arm, remove disarms', () => {
    renderDialog()
    openForNew('s1')
    click(confirmButton())
    expect(useScheduleDraftStore.getState().armed).not.toBeNull()

    // Re-open (the calendar button's armed path) — the remove action appears.
    openForNew('s1')
    const remove = document.querySelector<HTMLButtonElement>('[data-testid="schedule-remove"]')
    expect(remove).not.toBeNull()
    // Cancel keeps the armed schedule.
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-cancel"]')!)
    expect(useScheduleDraftStore.getState().armed).not.toBeNull()

    // Remove scheduling disarms — the Send button returns.
    openForNew('s1')
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-remove"]')!)
    const st = useScheduleDraftStore.getState()
    expect(st.armed).toBeNull()
    expect(st.dialogOpen).toBe(false)
  })

  it('hides the remove action while a schedule was never confirmed', () => {
    renderDialog()
    openForNew('s1')
    expect(document.querySelector('[data-testid="schedule-remove"]')).toBeNull()
  })
})

describe('ScheduleTaskDialog pickers', () => {
  it('the date picker updates the trigger label and closes on pick', async () => {
    renderDialog()
    openForNew('s1')
    const trigger = document.querySelector<HTMLButtonElement>('[data-testid="schedule-date-trigger"]')!
    await openPopover(trigger)
    // The grid renders for the current month; pick day 15.
    const now = new Date()
    const iso = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-15`
    click(document.querySelector<HTMLButtonElement>(`[data-testid="schedule-day-${iso}"]`)!)
    expect(trigger.textContent).toContain('15,')
    // Picking a day closes the popover.
    expect(document.querySelector('[data-slot="popover-content"]')).toBeNull()
  })

  it('the time picker updates the value live across hour and minute columns', async () => {
    renderDialog()
    openForNew('s1')
    const trigger = document.querySelector<HTMLButtonElement>('[data-testid="schedule-time-trigger"]')!
    await openPopover(trigger)
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-hour-09"]')!)
    // Still open after the hour pick (a two-part choice).
    expect(document.querySelector('[data-slot="popover-content"]')).not.toBeNull()
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-minute-07"]')!)
    expect(trigger.textContent).toContain('09:07')
  })

  it('the date picker navigates months without changing the value', async () => {
    renderDialog()
    openForNew('s1')
    const trigger = document.querySelector<HTMLButtonElement>('[data-testid="schedule-date-trigger"]')!
    const labelBefore = trigger.textContent
    await openPopover(trigger)
    click(document.querySelector<HTMLButtonElement>('[data-testid="schedule-date-next-month"]')!)
    expect(document.querySelector('[data-testid="schedule-date-month-label"]')).not.toBeNull()
    expect(trigger.textContent).toBe(labelBefore)
  })
})

describe('ScheduleTaskDialog fixed attachment chips (new kind)', () => {
  it('renders the origin session\'s pending attachments as fixed chips', () => {
    act(() => {
      useAttachmentsStore.setState({
        attachmentsBySession: {
          s1: [
            { id: 'a1', originalName: 'notes.md', format: 'md', sizeBytes: 512 },
            { id: 'a2', originalName: 'shot.png', format: 'png', sizeBytes: 4096, isImage: true },
          ],
        },
      })
    })
    renderDialog()
    openForNew('s1')
    const chips = document.querySelectorAll('[data-testid="schedule-attachment-chip"]')
    expect(chips.length).toBe(2)
    expect(chips[0]?.textContent).toContain('notes.md')
    expect(chips[1]?.textContent).toContain('shot.png')
  })

  it('renders no chips row when the origin session has no pending attachments', () => {
    renderDialog()
    openForNew('s1')
    expect(document.querySelector('[data-testid="schedule-attachment-chip"]')).toBeNull()
  })
})
