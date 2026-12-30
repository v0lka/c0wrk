// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Mock the stores and runtime the component selects.
const { updateMessage, emitChecked, openFile, setFileContent } = vi.hoisted(() => ({
  updateMessage: vi.fn(),
  // Delivery-checked emit: resolves to true by default (frame left the
  // page); the failed-send test flips it to false.
  emitChecked: vi.fn(() => true),
  openFile: vi.fn(),
  setFileContent: vi.fn(),
}))
vi.mock('@/stores/chatStore', () => ({
  useChatStore: {
    getState: () => ({ updateMessage }),
  },
}))
vi.mock('@/stores/sessionStore', () => ({
  useSessionStore: (selector: (s: { activeSessionId: string | null }) => unknown) =>
    selector({ activeSessionId: 'sess-1' }),
}))
vi.mock('@/stores/fileViewerStore', () => ({
  useFileViewerStore: {
    getState: () => ({ openFile, setFileContent }),
  },
}))
// Mock the Wails event emitter so no real runtime binding is touched.
vi.mock('@/api/runtime', () => ({ emitChecked }))

import { PlanReviewViewer } from '@/components/fileViewer/PlanReviewViewer'
import { PlanApprovalPanel } from './PlanApprovalPanel'
import { usePlanNotesStore, type PlanNoteField } from '@/stores/planNotesStore'
import { usePlanFeedbackDraftStore } from '@/stores/planFeedbackDraftStore'
import type { DisplayItem } from '@/types/messages'

type PlanReviewItem = Extract<DisplayItem, { kind: 'plan_review' }>

function makeItem(overrides?: { planPath?: string; content?: string }): PlanReviewItem {
  return {
    kind: 'plan_review',
    message: {
      id: 'msg-1',
      sessionId: 'sess-1',
      type: 'plan_review',
      content: overrides?.content ?? '# Plan',
      metadata: { request_id: 'req-1', ...(overrides?.planPath ? { plan_path: overrides.planPath } : {}) },
      timestamp: 1,
    },
  }
}

function render(el: React.ReactElement): { container: HTMLElement; root: Root } {
  const container = document.createElement('div')
  document.body.replaceChildren(container)
  const root = createRoot(container)
  act(() => { root.render(el) })
  return { container, root }
}

/** Open the feedback editor and focus its textarea. */
function openFeedbackEditor(container: HTMLElement): HTMLTextAreaElement {
  const requestChangesBtn = sendBtn(container, 'Request Changes')
  act(() => { requestChangesBtn.click() })
  const textarea = container.querySelector('textarea') as HTMLTextAreaElement
  expect(textarea).toBeTruthy()
  return textarea
}

/** Find a rendered button by its visible label (first match wins). */
function sendBtn(container: HTMLElement, label: string): HTMLButtonElement {
  const btn = Array.from(container.querySelectorAll('button')).find(
    (b) => (b.textContent ?? '').includes(label),
  )! as HTMLButtonElement
  expect(btn).toBeTruthy()
  return btn
}

/** Set a controlled textarea value in a way React detects (see BranchPicker.test). */
function setTextareaValue(textarea: HTMLTextAreaElement, value: string) {
  act(() => {
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')?.set
    setter?.call(textarea, value)
    textarea.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function pressEnter(textarea: HTMLTextAreaElement, shiftKey = false): KeyboardEvent {
  const event = new KeyboardEvent('keydown', { key: 'Enter', shiftKey, bubbles: true, cancelable: true })
  act(() => { textarea.dispatchEvent(event) })
  return event
}

beforeEach(() => {
  usePlanFeedbackDraftStore.setState({ drafts: new Map() })
})

/** Unmount and mount again, as switching to another chat and back does. */
function switchChats(root: Root, item = makeItem()): { container: HTMLElement; root: Root } {
  act(() => { root.unmount() })
  return render(<PlanApprovalPanel item={item} />)
}

describe('PlanApprovalPanel Request Changes draft', () => {
  const textareaOf = (c: HTMLElement) => c.querySelector('textarea')

  it('keeps the open form and its text across a chat switch', () => {
    let view = render(<PlanApprovalPanel item={makeItem()} />)
    setTextareaValue(openFeedbackEditor(view.container), 'split step 2')

    view = switchChats(view.root)
    expect(textareaOf(view.container)?.value).toBe('split step 2')

    act(() => { sendBtn(view.container, 'Send Feedback').click() })
    expect(emitChecked).toHaveBeenLastCalledWith('plan_approval_response', {
      request_id: 'req-1', decision: 'request_changes', feedback: 'split step 2',
    })
    expect(usePlanFeedbackDraftStore.getState().drafts.size).toBe(0)
    act(() => { view.root.unmount() })
  })

  it('does not show the draft on another plan review', () => {
    let view = render(<PlanApprovalPanel item={makeItem()} />)
    setTextareaValue(openFeedbackEditor(view.container), 'for the first plan')

    const other = makeItem()
    other.message = { ...other.message, id: 'msg-2', metadata: { request_id: 'req-2' } }
    view = switchChats(view.root, other)
    expect(textareaOf(view.container)).toBeNull()
    act(() => { view.root.unmount() })
  })

  it('Cancel discards the draft', () => {
    let view = render(<PlanApprovalPanel item={makeItem()} />)
    setTextareaValue(openFeedbackEditor(view.container), 'never mind')
    act(() => { sendBtn(view.container, 'Cancel').click() })

    view = switchChats(view.root)
    expect(textareaOf(view.container)).toBeNull()
    expect(openFeedbackEditor(view.container).value).toBe('')
    act(() => { view.root.unmount() })
  })

  it('a failed send keeps the draft', () => {
    emitChecked.mockReturnValueOnce(false)
    const view = render(<PlanApprovalPanel item={makeItem()} />)
    setTextareaValue(openFeedbackEditor(view.container), 'try again')
    act(() => { sendBtn(view.container, 'Send Feedback').click() })
    expect(textareaOf(view.container)?.value).toBe('try again')
    act(() => { view.root.unmount() })
  })
})

describe('PlanApprovalPanel', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    vi.clearAllMocks()
    // Fresh notes store per test: the module-level store would otherwise leak
    // notes between cases.
    usePlanNotesStore.setState({ reviews: new Map() })
    const r = render(<PlanApprovalPanel item={makeItem()} />)
    container = r.container
    root = r.root
  })

  function cleanup() {
    act(() => { root.unmount() })
  }

  it('Enter sends the feedback as request_changes (chat-input parity)', () => {
    try {
      const textarea = openFeedbackEditor(container)
      setTextareaValue(textarea, 'more tests please')

      const event = pressEnter(textarea)
      // The default (newline insertion) is suppressed so Enter acts as Send.
      expect(event.defaultPrevented).toBe(true)
      expect(emitChecked).toHaveBeenCalledTimes(1)
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'request_changes',
        feedback: 'more tests please',
      })
      expect(updateMessage).toHaveBeenCalled()
    } finally {
      cleanup()
    }
  })

  it('Shift+Enter inserts a newline instead of sending', () => {
    try {
      const textarea = openFeedbackEditor(container)
      setTextareaValue(textarea, 'first line')

      const event = pressEnter(textarea, /* shiftKey */ true)
      // Not default-prevented: the browser performs the native newline insert.
      expect(event.defaultPrevented).toBe(false)
      expect(emitChecked).not.toHaveBeenCalled()
      expect(updateMessage).not.toHaveBeenCalled()
    } finally {
      cleanup()
    }
  })

  it('Enter with empty feedback does not send (chat-input parity)', () => {
    try {
      const textarea = openFeedbackEditor(container)

      pressEnter(textarea)
      expect(emitChecked).not.toHaveBeenCalled()
      expect(updateMessage).not.toHaveBeenCalled()
    } finally {
      cleanup()
    }
  })

  it('Send Feedback button still works alongside the keymap', () => {
    try {
      const textarea = openFeedbackEditor(container)
      setTextareaValue(textarea, 'button path')

      const sendBtn = Array.from(container.querySelectorAll('button')).find(
        (b) => (b.textContent ?? '').includes('Send Feedback'),
      )! as HTMLButtonElement
      act(() => { sendBtn.click() })
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'request_changes',
        feedback: 'button path',
      })
    } finally {
      cleanup()
    }
  })

  it('renders the plan body as Markdown instead of raw preformatted text', () => {
    try {
      // The plan is model-authored Markdown (SerializePlan) — it must be
      // rendered to HTML like the plan-step tooltips, not shown as raw text.
      expect(container.querySelector('pre')).toBeNull()
      const heading = container.querySelector('h1')
      expect(heading?.textContent).toBe('Plan')
    } finally {
      cleanup()
    }
  })
})

/**
 * The notes-aware review surface: Send gating (general text OR ≥1 note),
 * the assembled feedback document sent as `feedback`, note clearing on every
 * resolving decision, and the viewer affordance for annotating the plan.
 */
describe('PlanApprovalPanel — notes gating, assembled feedback, clearing', () => {
  // A real one-step plan (the SerializePlan shape) so the assembler can
  // anchor notes to the step ids the plan editor resolves.
  const PLAN_CONTENT = [
    '# Step 1 (s1): First',
    '',
    '**What**: a',
    '',
    '**Where**: b',
    '',
    '**How**: c',
    '',
    '**Acceptance Criteria**: d',
    '',
  ].join('\n')

  let container: HTMLElement
  let root: Root

  let planPath: string

  function cleanup() {
    act(() => { root?.unmount() })
  }

  beforeEach(() => {
    vi.clearAllMocks()
    usePlanNotesStore.setState({ reviews: new Map() })
  })

  function renderItem(item: PlanReviewItem = makeItem({ content: PLAN_CONTENT, planPath: '/h/.c0wrk/projects/p/s/plans/plan_default.md' })): void {
    planPath = (item.message.metadata?.plan_path as string | undefined) ?? '/other/review.md'
    const r = render(<PlanApprovalPanel item={item} />)
    container = r.container
    root = r.root
  }

  function seedNote(stepId: string, field: PlanNoteField, text: string, quote?: string): void {
    act(() => {
      usePlanNotesStore.getState().addNote(planPath, { stepId, field, text, ...(quote !== undefined ? { quote } : {}) })
    })
  }

  it('attaches only the notes scoped to THIS card (a foreign review never leaks into the feedback)', () => {
    try {
      // Notes left by another review, scoped to another plan path — and a
      // card with NO plan_path of its own (no editor ever scoped to it).
      renderItem(makeItem({ content: PLAN_CONTENT }))
      seedNote('s1', 'what', 'foreign note')
      openFeedbackEditor(container)
      const send = sendBtn(container, 'Send Feedback')
      // The card never had an editor, so it sees an empty list: Send stays
      // disabled despite the seeded note.
      expect(send.disabled).toBe(true)
      expect(container.textContent).not.toContain('comment')
    } finally {
      cleanup()
    }
  })

  it('keeps Send disabled until the reviewer writes a remark or adds a note', () => {
    try {
      renderItem()
      const textarea = openFeedbackEditor(container)
      const send = sendBtn(container, 'Send Feedback')
      expect(send.disabled).toBe(true)
      expect(textarea.getAttribute('placeholder')).toBeTruthy()
    } finally {
      cleanup()
    }
  })

  it('sends the textarea text verbatim when no notes exist', () => {
    try {
      renderItem()
      const textarea = openFeedbackEditor(container)
      setTextareaValue(textarea, 'rework step 2')
      const send = sendBtn(container, 'Send Feedback')
      expect(send.disabled).toBe(false)
      act(() => { send.click() })
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'request_changes',
        feedback: 'rework step 2',
      })
    } finally {
      cleanup()
    }
  })

  it('enables Send on notes alone and sends the assembled notes document', () => {
    try {
      renderItem()
      seedNote('s1', 'what', 'Tighten this', 'a')
      openFeedbackEditor(container)
      expect(container.textContent).toContain('Comments to send (1)')
      const send = sendBtn(container, 'Send Feedback')
      expect(send.disabled).toBe(false)
      act(() => { send.click() })
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'request_changes',
        feedback: 'Plan review feedback: 1 note\n\nNotes:\n- s1 / What — quote: «a»\n  Tighten this',
      })
    } finally {
      cleanup()
    }
  })

  it('shows the comments to send and includes only saved edits and retained comments', () => {
    try {
      renderItem()
      seedNote('s1', 'what', 'Original comment', 'first quote')
      seedNote('s1', 'how', 'Remove this comment', 'second quote')
      openFeedbackEditor(container)
      const cards = container.querySelectorAll<HTMLElement>('[data-plan-note]')
      expect(cards[0]?.textContent).toContain('first quote')
      expect(cards[1]?.textContent).toContain('second quote')
      act(() => { cards[1]!.querySelector<HTMLButtonElement>('[title="Delete comment"]')!.click() })
      act(() => { cards[0]!.querySelector<HTMLButtonElement>('[title="Edit comment"]')!.click() })
      const send = sendBtn(container, 'Send Feedback')
      expect(send.disabled).toBe(true)
      setTextareaValue(cards[0]!.querySelector('textarea')!, 'Revised comment')
      act(() => { cards[0]!.querySelector<HTMLButtonElement>('[type="submit"]')!.click() })
      expect(send.disabled).toBe(false)
      act(() => { send.click() })
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'request_changes',
        feedback: 'Plan review feedback: 1 note\n\nNotes:\n- s1 / What — quote: «first quote»\n  Revised comment',
      })
    } finally {
      cleanup()
    }
  })

  it.each(['save', 'cancel', 'close viewer'] as const)(
    'blocks both send paths during a viewer edit and unlocks after %s',
    (action) => {
      const path = '/plans/review.md'
      const item = makeItem({ content: PLAN_CONTENT, planPath: path })
      const view = (showViewer: boolean) => (
        <>
          <PlanApprovalPanel item={item} />
          {showViewer && <div data-viewer><PlanReviewViewer content={PLAN_CONTENT} path={path} /></div>}
        </>
      )
      const mounted = render(view(true))
      container = mounted.container
      root = mounted.root
      planPath = path
      try {
        seedNote('s1', 'what', 'Original comment', 'a')
        const remark = openFeedbackEditor(container)
        setTextareaValue(remark, 'General remark')
        const viewer = container.querySelector('[data-viewer]')!
        const click = (title: string) =>
          act(() => { viewer.querySelector<HTMLButtonElement>(`[title="${title}"]`)!.click() })
        click('Edit comment')
        setTextareaValue(viewer.querySelector('textarea')!, 'Revised comment')

        const send = sendBtn(container, 'Send Feedback')
        expect(send.disabled).toBe(true)
        expect(container.querySelector<HTMLButtonElement>('[aria-label="Comments to send"] [title="Edit comment"]')?.disabled)
          .toBe(true)
        act(() => { send.click(); pressEnter(remark) })
        expect(emitChecked).not.toHaveBeenCalled()

        if (action === 'close viewer') act(() => { root.render(view(false)) })
        else click(action === 'save' ? 'Save comment edits' : 'Discard comment edits')

        expect(send.disabled).toBe(false)
        act(() => {
          if (action === 'save') send.click()
          else pressEnter(remark)
        })
        const expected = action === 'save' ? 'Revised comment' : 'Original comment'
        expect(emitChecked).toHaveBeenCalledExactlyOnceWith('plan_approval_response', {
          request_id: 'req-1',
          decision: 'request_changes',
          feedback: expect.stringContaining(`«a»\n  ${expected}`),
        })
      } finally {
        cleanup()
      }
    },
  )

  it('combines the general remark with the notes in the assembled document', () => {
    try {
      renderItem()
      seedNote('s1', 'what', 'Tighten this', 'a')
      const textarea = openFeedbackEditor(container)
      setTextareaValue(textarea, 'overall direction is wrong')
      act(() => { pressEnter(textarea) })
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'request_changes',
        feedback: [
          'Plan review feedback: 1 note + general remark',
          '',
          'General remark:',
          'overall direction is wrong',
          '',
          'Notes:',
          '- s1 / What — quote: «a»',
          '  Tighten this',
        ].join('\n'),
      })
    } finally {
      cleanup()
    }
  })

  it('Enter sends when only notes exist (empty textarea)', () => {
    try {
      renderItem()
      seedNote('s1', 'how', 'needs tests')
      const textarea = openFeedbackEditor(container)
      act(() => { pressEnter(textarea) })
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'request_changes',
        feedback: 'Plan review feedback: 1 note\n\nNotes:\n- s1 / How — no quote\n  needs tests',
      })
    } finally {
      cleanup()
    }
  })

  it('a successful send clears the notes', () => {
    try {
      renderItem()
      seedNote('s1', 'what', 'Tighten this', 'a')
      const textarea = openFeedbackEditor(container)
      setTextareaValue(textarea, 'rework')
      act(() => { sendBtn(container, 'Send Feedback').click() })
      expect(usePlanNotesStore.getState().reviews.has(planPath)).toBe(false)
    } finally {
      cleanup()
    }
  })

  it('a failed send keeps the notes for a retry and surfaces the error', () => {
    try {
      const item = makeItem({ content: PLAN_CONTENT, planPath: '/plans/review.md' })
      renderItem(item)
      seedNote('s1', 'what', 'Tighten this', 'a')
      const textarea = openFeedbackEditor(container)
      setTextareaValue(textarea, 'rework')
      emitChecked.mockImplementationOnce(() => false)
      act(() => { sendBtn(container, 'Send Feedback').click() })
      // The notes survive: nothing was resolved, so the review stays alive.
      expect(usePlanNotesStore.getState().reviews.get(planPath)?.notes).toHaveLength(1)
      expect(updateMessage).toHaveBeenCalledTimes(1)
      const call = updateMessage.mock.calls[0]![2] as { metadata: { error?: string } }
      expect(call.metadata.error).toBe('Failed to send approval response')
      act(() => {
        root.render(<PlanApprovalPanel item={{ ...item, message: { ...item.message, metadata: call.metadata } }} />)
      })
      expect(container.querySelector('[role="alert"]')?.textContent).toBe('Failed to send approval response')
      expect(textarea.value).toBe('rework')

      const otherPath = '/plans/other.md'
      act(() => { usePlanNotesStore.getState().addNote(otherPath, { stepId: 's1', field: 'what', text: 'Other review' }) })
      act(() => { sendBtn(container, 'Send Feedback').click() })
      expect(emitChecked).toHaveBeenCalledTimes(2)
      expect(emitChecked).toHaveBeenLastCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'request_changes',
        feedback: expect.stringContaining('Tighten this'),
      })
      expect(usePlanNotesStore.getState().reviews.has(planPath)).toBe(false)
      expect(usePlanNotesStore.getState().reviews.get(otherPath)?.notes[0]?.text).toBe('Other review')
    } finally {
      cleanup()
    }
  })

  it('Approve clears the notes', () => {
    try {
      renderItem()
      seedNote('s1', 'whole_step', 'actually fine')
      act(() => { sendBtn(container, 'Approve').click() })
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'approve',
        feedback: '',
      })
      expect(usePlanNotesStore.getState().reviews.has(planPath)).toBe(false)
    } finally {
      cleanup()
    }
  })

  it('Abandon clears the notes', () => {
    try {
      renderItem()
      seedNote('s1', 'how', 'never mind')
      act(() => { sendBtn(container, 'Abandon').click() })
      expect(emitChecked).toHaveBeenCalledWith('plan_approval_response', {
        request_id: 'req-1',
        decision: 'abandon',
        feedback: '',
      })
      expect(usePlanNotesStore.getState().reviews.has(planPath)).toBe(false)
    } finally {
      cleanup()
    }
  })

  it('opens the plan in the viewer from the single viewer action', () => {
    try {
      renderItem(makeItem({ planPath: '/h/.c0wrk/projects/p/s/plans/plan_x.md' }))
      const notesButton = sendBtn(container, 'Open in viewer')
      expect(container.textContent).not.toContain('Notes in viewer')
      expect(notesButton.disabled).toBe(false)
      act(() => { notesButton.click() })
      expect(openFile).toHaveBeenCalledWith('/h/.c0wrk/projects/p/s/plans/plan_x.md')
      expect(setFileContent).toHaveBeenCalledWith('/h/.c0wrk/projects/p/s/plans/plan_x.md', '# Plan', 'markdown')
    } finally {
      cleanup()
    }
  })
})
