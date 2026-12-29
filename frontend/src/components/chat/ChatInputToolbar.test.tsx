// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { ChatInputToolbar } from './ChatInputToolbar'
import { GOAL_BLOCKED_BY_MODEL_PROFILES_REASON } from '@/lib/goalGate'
import type { ChatInputController } from '@/hooks/useChatInputController'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useChatStore } from '@/stores/chatStore'
import { useScheduleDraftStore } from '@/stores/scheduleDraftStore'
import { defaultScheduleDraft } from '@/lib/scheduleDraft'

// Mock the config hook so the comboboxes render synchronously with a
// reasoning-capable model, without touching the Wails backend.
vi.mock('@/hooks/useConfigData', () => ({
  useConfigData: () => ({
    allModels: [
      {
        name: 'claude-sonnet',
        provider: 'anthropic',
        family: 'anthropic',
        vision: true,
        reasoning: { default: 'high', options: ['low', 'medium', 'high'] },
      },
    ],
    defaultModel: 'claude-sonnet',
    loaded: true,
  }),
  invalidateConfigCache: vi.fn(),
}) as unknown as typeof import('@/hooks/useConfigData'))

// The toolbar wires the attach action through this hook; keep it inert.
vi.mock('@/hooks/useAttachmentsInput', () => ({
  useAttachmentsInput: () => ({ handleAttach: vi.fn() }),
}) as unknown as typeof import('@/hooks/useAttachmentsInput'))

// The toolbar mounts the schedule dialog, whose 1-shot name suggestion goes
// through the Wails bindings (unavailable in jsdom). Mock the whole API
// module — the dialog's own test file owns the suggestion behavior.
vi.mock('@/api/scheduled', () => ({
  suggestScheduledTaskTitle: vi.fn(),
  createScheduledTask: vi.fn(),
  updateScheduledTask: vi.fn(),
}))

// E2SToggle (rendered by the toolbar) consults the experimental gate through
// this hook, whose real implementation fetches the config via the Wails
// bindings — unavailable in jsdom, so every mount logged two backend errors.
// The gate is irrelevant to most lock behaviour but must be flippable for the
// E2S-toggle lock cases; pin it off by default (the same default the store
// latches in these tests).
const experimentalGate = vi.hoisted(() => ({ enabled: false }))
vi.mock('@/hooks/useExperimentalFeatures', () => ({
  useExperimentalFeatures: () => experimentalGate.enabled,
}))

// The toolbar consults the Model Profiles goal gate through this hook, whose real
// implementation also fetches the config via the Wails bindings (unavailable in
// jsdom). Expose a mutable flag so each test drives the blocked/unblocked state.
const modelProfilesGate = vi.hoisted(() => ({ blocked: false }))
vi.mock('@/hooks/useModelProfilesGate', () => ({
  useModelProfilesGate: () => modelProfilesGate.blocked,
}))

function makeController(overrides: Partial<ChatInputController>): ChatInputController {
  return {
    editor: {} as ChatInputController['editor'],
    hasContent: false,
    isOptimizing: false,
    optimizeError: null,
    sendError: null,
    showCancel: false,
    isInputDisabled: false,
    isNoProject: false,
    taskActive: false,
    paused: false,
    pausing: false,
    compacting: false,
    attachmentsUploading: false,
    scheduleSaving: false,
    mode: 'chat',
    setMode: vi.fn(),
    height: 200,
    setHeight: vi.fn(),
    isExpanded: false,
    toggleExpanded: vi.fn(),
    activeSessionId: null,
    handleSend: vi.fn(),
    handleOptimize: vi.fn(),
    handleScheduleSave: vi.fn(),
    handlePause: vi.fn(),
    handleResume: vi.fn(),
    cancel: vi.fn(),
    ...overrides,
  }
}

let container: HTMLDivElement
let root: Root

function renderToolbar(overrides: Partial<ChatInputController> = {}) {
  act(() => {
    root.render(<ChatInputToolbar controller={makeController(overrides)} />)
  })
}

/** The model trigger shows the resolved default model label. */
function modelTrigger(): HTMLButtonElement {
  const btn = Array.from(container.querySelectorAll('button')).find((b) =>
    b.textContent?.includes('Default: claude-sonnet'),
  )
  expect(btn).toBeDefined()
  return btn as HTMLButtonElement
}

/** The reasoning trigger carries a "Reasoning: …" title when unlocked. */
function reasoningTrigger(): HTMLButtonElement {
  const btn = Array.from(container.querySelectorAll('button')).find((b) =>
    (b.getAttribute('title') ?? '').startsWith('Reasoning:'),
  )
  if (!btn) {
    // Locked state replaces the title; fall back to the lock hint.
    const locked = Array.from(container.querySelectorAll('button')).find((b) =>
      b.getAttribute('title') === 'Locked while the session is running',
    )
    expect(locked).toBeDefined()
    return locked as HTMLButtonElement
  }
  return btn
}

function goalTrigger(): HTMLButtonElement {
  const btn = container.querySelector('button[aria-label="Toggle goal mode"]')
  expect(btn).not.toBeNull()
  return btn as HTMLButtonElement
}

function e2sTrigger(): HTMLButtonElement {
  const btn = container.querySelector('button[aria-label="Toggle E2S mode"]')
  expect(btn).not.toBeNull()
  return btn as HTMLButtonElement
}

beforeEach(() => {
  useInputModeStore.setState({ goalEnabled: false, e2sEnabled: false, selectedModel: null })
  experimentalGate.enabled = false
  // The toolbar reads the active session's live unfinished-task overlay (the
  // goal/E2S mode-toggle lock) straight from chatStore — reset it so tests
  // seed exactly the state they assert on.
  useChatStore.setState({ unfinishedTaskStatus: {} })
  modelProfilesGate.blocked = false
  // The schedule arming is per-test state (the morphing tests drive it
  // through the store, the same way the production toolbar does).
  useScheduleDraftStore.setState({ armed: null, dialogOpen: false, pending: null })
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

describe('ChatInputToolbar selector lock', () => {
  it('locks model, reasoning, and goal selectors while the task is running', () => {
    renderToolbar({ taskActive: true })
    expect(modelTrigger().disabled).toBe(true)
    expect(reasoningTrigger().disabled).toBe(true)
    expect(goalTrigger().disabled).toBe(true)
  })

  it('locks the selectors while a cooperative pause is in flight (pausing)', () => {
    renderToolbar({ taskActive: true, pausing: true })
    expect(goalTrigger().disabled).toBe(true)
    expect(modelTrigger().disabled).toBe(true)
  })

  it('locks the selectors while compacting', () => {
    renderToolbar({ compacting: true })
    expect(goalTrigger().disabled).toBe(true)
    expect(modelTrigger().disabled).toBe(true)
  })

  it('unlocks model/reasoning when the task is cooperatively paused (resume honors overrides)', () => {
    renderToolbar({ taskActive: false, paused: true, showCancel: true })
    expect(modelTrigger().disabled).toBe(false)
    expect(reasoningTrigger().disabled).toBe(false)
  })

  it('keeps goal and E2S locked while the task is cooperatively paused (mode-armed sends abandon the task)', () => {
    experimentalGate.enabled = true
    renderToolbar({ taskActive: false, paused: true, showCancel: true })
    expect(goalTrigger().disabled).toBe(true)
    expect(goalTrigger().getAttribute('title')).toBe('Locked while the task is paused — resume or cancel it first')
    expect(e2sTrigger().disabled).toBe(true)
    expect(e2sTrigger().getAttribute('title')).toBe('Locked while the task is paused — resume or cancel it first')
    // Model/reasoning stay unlocked (resume honors those overrides).
    expect(modelTrigger().disabled).toBe(false)
    expect(reasoningTrigger().disabled).toBe(false)
  })

  it('keeps goal and E2S locked while a failed task awaits resume or cancel', () => {
    experimentalGate.enabled = true
    act(() => {
      useChatStore.setState({ unfinishedTaskStatus: { s1: 'failed' } })
    })
    renderToolbar({ activeSessionId: 's1' })
    expect(goalTrigger().disabled).toBe(true)
    expect(goalTrigger().getAttribute('title')).toBe('Locked while a failed task awaits resume or cancel')
    expect(e2sTrigger().disabled).toBe(true)
    expect(e2sTrigger().getAttribute('title')).toBe('Locked while a failed task awaits resume or cancel')
    // Model/reasoning still unlock — the failed task is resumable with fresh
    // model/reasoning overrides.
    expect(modelTrigger().disabled).toBe(false)
    expect(reasoningTrigger().disabled).toBe(false)
  })

  it('releases goal and E2S after the failed task is cancelled (overlay cleared)', () => {
    act(() => {
      useChatStore.setState({ unfinishedTaskStatus: { s1: '' } })
    })
    renderToolbar({ activeSessionId: 's1' })
    expect(goalTrigger().disabled).toBe(false)
    expect(goalTrigger().getAttribute('title')).toBe('Goal mode off — click to turn on')
  })

  it('keeps goal and E2S unlocked for a continuation after a settled task', () => {
    experimentalGate.enabled = true
    act(() => {
      useChatStore.setState({ unfinishedTaskStatus: { s1: '' } })
    })
    renderToolbar({ activeSessionId: 's1' })
    expect(goalTrigger().disabled).toBe(false)
    expect(e2sTrigger().disabled).toBe(false)
  })

  it('unlocks the selectors when the session is idle (finished/failed)', () => {
    renderToolbar()
    expect(modelTrigger().disabled).toBe(false)
    expect(reasoningTrigger().disabled).toBe(false)
    expect(goalTrigger().disabled).toBe(false)
  })

  it('locks the budget selector with the goal toggle when goal mode is armed mid-run', () => {
    act(() => {
      useInputModeStore.setState({ goalEnabled: true })
    })
    renderToolbar({ taskActive: true })
    const budget = container.querySelector('button[aria-label="Select goal budget"]')
    expect(budget).not.toBeNull()
    expect((budget as HTMLButtonElement).disabled).toBe(true)
    expect(goalTrigger().disabled).toBe(true)
  })
})

describe('ChatInputToolbar resume lock during attachment uploads', () => {
  const resumeButton = (): HTMLButtonElement =>
    container.querySelector<HTMLButtonElement>('button[aria-label="Resume task"]')!

  it('disables the Resume button while attachments are uploading (mirroring Send)', () => {
    renderToolbar({ paused: true, showCancel: true, attachmentsUploading: true })
    expect(resumeButton().disabled).toBe(true)
    expect(resumeButton().title).toContain('Processing attachments')
  })

  it('keeps Resume enabled when no uploads are in flight', () => {
    renderToolbar({ paused: true, showCancel: true })
    expect(resumeButton().disabled).toBe(false)
    expect(resumeButton().title).toBe('Resume task')
  })
})

describe('ChatInputToolbar goal block under the Model Profiles gate', () => {
  it('disables the goal toggle and shows the reason hint while blocked', () => {
    modelProfilesGate.blocked = true
    renderToolbar()
    expect(goalTrigger().disabled).toBe(true)
    expect(goalTrigger().getAttribute('title')).toBe(GOAL_BLOCKED_BY_MODEL_PROFILES_REASON)
    const hint = container.querySelector('[data-testid="goal-blocked-hint"]')
    expect(hint).not.toBeNull()
    expect(hint?.textContent).toBe(GOAL_BLOCKED_BY_MODEL_PROFILES_REASON)
  })

  it('auto-resets an armed goal toggle when the gate blocks', () => {
    act(() => {
      useInputModeStore.setState({ goalEnabled: true })
    })
    modelProfilesGate.blocked = true
    renderToolbar()
    expect(useInputModeStore.getState().goalEnabled).toBe(false)
  })

  it('leaves the goal toggle enabled and hides the hint when not blocked', () => {
    renderToolbar()
    expect(goalTrigger().disabled).toBe(false)
    expect(container.querySelector('[data-testid="goal-blocked-hint"]')).toBeNull()
  })
})

// The optimize call has NO client-side timeout, so the pending tooltip is the
// only thing that tells a long wait apart from a hang. The title rule is the
// shared useServiceCallTitle one (pending label while in flight, idle title
// otherwise) — the same rule CommitSection applies to `GenerateCommitMessage`.
describe('ChatInputToolbar optimize-prompt title', () => {
  const optimizeButton = (): HTMLButtonElement => {
    const btn = container.querySelector<HTMLButtonElement>('button[aria-label="Optimize prompt"]')
    expect(btn).not.toBeNull()
    return btn as HTMLButtonElement
  }

  it('shows the pending title while the call is in flight', () => {
    renderToolbar({ hasContent: true, isOptimizing: true })
    expect(optimizeButton().title).toBe('Optimizing…')
  })

  it('shows the idle title while nothing is in flight', () => {
    renderToolbar({ hasContent: true })
    expect(optimizeButton().title).toBe('Optimize prompt')
  })
})

describe('ChatInputToolbar mode segments', () => {
  const segment = (value: string): HTMLButtonElement => {
    const btn = container.querySelector<HTMLButtonElement>(`[data-testid="input-mode-${value}"]`)
    expect(btn).not.toBeNull()
    return btn as HTMLButtonElement
  }

  it('renders the three mode segments: chat, terminal, search', () => {
    renderToolbar()
    for (const value of ['chat', 'terminal', 'search']) {
      expect(segment(value)).not.toBeNull()
    }
    // The search segment is an icon-only switcher: the tooltip names it.
    expect(segment('search').title).toBe('Search mode')
  })

  it('routes a search-segment click to setMode("search")', () => {
    const setMode = vi.fn()
    renderToolbar({ setMode })
    act(() => {
      segment('search').dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(setMode).toHaveBeenCalledTimes(1)
    expect(setMode).toHaveBeenCalledWith('search')
  })

  it('marks only the active segment selected', () => {
    renderToolbar({ mode: 'search' })
    expect(segment('search').getAttribute('data-active')).toBe('true')
    expect(segment('chat').getAttribute('data-active')).toBe('false')
    expect(segment('terminal').getAttribute('data-active')).toBe('false')
  })

  it('keeps the send/optimize cluster hidden in search mode (a read-only overlay never sends)', () => {
    renderToolbar({ mode: 'search', hasContent: true })
    expect(container.querySelector('button[aria-label="Send message"]')).toBeNull()
    expect(container.querySelector('button[aria-label="Optimize prompt"]')).toBeNull()
  })

  it('disables all three segments while compacting', () => {
    renderToolbar({ compacting: true })
    for (const value of ['chat', 'terminal', 'search']) {
      expect(segment(value).disabled).toBe(true)
    }
  })
})

// --- Scheduled-task arming (the Send→Clock morph + the calendar entry) ---

/** Arm a fresh 'new' schedule through the store (the production flow:
 *  dialog confirm → armed). */
function armNew(sessionId: string | null = 's1'): void {
  act(() => {
    const st = useScheduleDraftStore.getState()
    st.openForNew(sessionId)
    st.confirm(defaultScheduleDraft(new Date()))
  })
}

describe('ChatInputToolbar scheduled-task arming', () => {
  const calendarButton = (): HTMLButtonElement => {
    const btn = container.querySelector<HTMLButtonElement>('button[data-testid="schedule-task-button"]')
    expect(btn).not.toBeNull()
    return btn as HTMLButtonElement
  }

  it('renders the calendar button with the Schedule task hint and opens the dialog on click', () => {
    renderToolbar({ hasContent: true, activeSessionId: 's1' })
    expect(calendarButton().title).toBe('Schedule task')
    expect(calendarButton().disabled).toBe(false)
    act(() => {
      calendarButton().dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(useScheduleDraftStore.getState().dialogOpen).toBe(true)
    expect(useScheduleDraftStore.getState().pending?.kind).toBe('new')
    expect(useScheduleDraftStore.getState().pending?.originSessionId).toBe('s1')
    // The dialog itself (a portal on document.body) is visible.
    expect(document.querySelector('[data-testid="schedule-dialog"]')).not.toBeNull()
  })

  it('disables the calendar button while the draft is empty (nothing to schedule)', () => {
    renderToolbar({ hasContent: false })
    expect(calendarButton().disabled).toBe(true)
  })

  it('morphs the Send button into the save-Clock while a schedule is armed', () => {
    armNew('s1')
    renderToolbar({ hasContent: true, activeSessionId: 's1' })
    expect(container.querySelector('button[aria-label="Send message"]')).toBeNull()
    const clock = container.querySelector<HTMLButtonElement>('button[data-testid="schedule-save-button"]')
    expect(clock).not.toBeNull()
    expect(clock?.title).toBe('Save scheduled task')
    // The armed summary names what the Clock will freeze.
    const hint = container.querySelector('[data-testid="schedule-armed-hint"]')
    expect(hint?.textContent).toMatch(/^Once · /)
  })

  it('routes the Clock click to handleScheduleSave, never to handleSend', () => {
    armNew('s1')
    const handleSend = vi.fn()
    const handleScheduleSave = vi.fn()
    renderToolbar({ hasContent: true, activeSessionId: 's1', handleSend, handleScheduleSave })
    const clock = container.querySelector<HTMLButtonElement>('button[data-testid="schedule-save-button"]')!
    act(() => {
      clock.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(handleScheduleSave).toHaveBeenCalledTimes(1)
    expect(handleSend).not.toHaveBeenCalled()
  })

  it('disables the Clock (spinner state) while the save is in flight', () => {
    armNew('s1')
    renderToolbar({ hasContent: true, activeSessionId: 's1', scheduleSaving: true })
    const clock = container.querySelector<HTMLButtonElement>('button[data-testid="schedule-save-button"]')!
    expect(clock.disabled).toBe(true)
  })

  it('keeps the Clock enabled without draft content for an armed EDIT (the message round-trips)', () => {
    act(() => {
      const st = useScheduleDraftStore.getState()
      st.openForEdit('t1')
      st.confirm(defaultScheduleDraft(new Date()))
    })
    renderToolbar({ hasContent: false, activeSessionId: 's1' })
    const clock = container.querySelector<HTMLButtonElement>('button[data-testid="schedule-save-button"]')!
    expect(clock.disabled).toBe(false)
  })

  it('returns the plain Send button without sending when Remove schedule is clicked', async () => {
    armNew('s1')
    const handleSend = vi.fn()
    const handleScheduleSave = vi.fn()
    renderToolbar({ hasContent: true, activeSessionId: 's1', handleSend, handleScheduleSave })
    expect(container.querySelector('button[data-testid="schedule-save-button"]')).not.toBeNull()
    await act(async () => calendarButton().click())
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="schedule-remove"]')!.click())
    expect(handleSend).not.toHaveBeenCalled()
    expect(handleScheduleSave).not.toHaveBeenCalled()
    expect(container.querySelector('button[aria-label="Send message"]')).not.toBeNull()
    expect(container.querySelector('button[data-testid="schedule-save-button"]')).toBeNull()
    expect(container.querySelector('[data-testid="schedule-armed-hint"]')).toBeNull()
  })

  it('re-opens the dialog from the armed state (adjust, not re-arm)', () => {
    armNew('s1')
    renderToolbar({ hasContent: true, activeSessionId: 's1' })
    act(() => {
      calendarButton().dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    const st = useScheduleDraftStore.getState()
    expect(st.dialogOpen).toBe(true)
    // The armed schedule SURVIVES the re-open (cancel keeps it armed).
    expect(st.armed).not.toBeNull()
    act(() => {
      st.cancelDialog()
    })
    expect(useScheduleDraftStore.getState().armed).not.toBeNull()
    expect(useScheduleDraftStore.getState().dialogOpen).toBe(false)
  })
})

describe('ChatInputToolbar schedule availability across project modes', () => {
  const scheduleButton = (): HTMLButtonElement => {
    const btn = container.querySelector<HTMLButtonElement>('button[data-testid="schedule-task-button"]')
    expect(btn).not.toBeNull()
    return btn as HTMLButtonElement
  }

  it('offers scheduling in both CHAT (No Project row) and CODE contexts — the input lock is the only gate', () => {
    // CHAT context: the No Project pseudo-project is active (isNoProject
    // false, a resolvable project id for the save).
    renderToolbar({ hasContent: true, activeSessionId: 's-chat', isNoProject: false })
    expect(scheduleButton().disabled).toBe(false)
  })

  it('blocks scheduling while NO project is selected at all (the save needs a project)', () => {
    renderToolbar({ hasContent: true, isNoProject: true, isInputDisabled: true })
    expect(scheduleButton().disabled).toBe(true)
  })
})
