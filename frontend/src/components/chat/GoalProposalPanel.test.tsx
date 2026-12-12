// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import type { ActiveGoal } from '@/stores/goalStore'

// Mock the stores with minimal state the component selects.
const { updateMessage, clearPendingProposal, confirmGoal, cancelGoal, useActiveGoal } = vi.hoisted(() => ({
  updateMessage: vi.fn(),
  clearPendingProposal: vi.fn(),
  confirmGoal: vi.fn(async () => ({ ok: true })),
  cancelGoal: vi.fn(async () => ({ ok: true })),
  // Typed so mockReturnValue accepts an ActiveGoal | undefined (the real hook's
  // return type); an untyped vi.fn() would infer a () => undefined signature and
  // reject a goal snapshot argument.
  useActiveGoal: vi.fn<(sessionId: string | null) => ActiveGoal | undefined>(() => undefined),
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
vi.mock('@/stores/goalStore', () => ({
  useGoalStore: {
    getState: () => ({ clearPendingProposal }),
  },
  useActiveGoal,
}))

// Mock the api so no real Wails binding is touched. The component imports
// { goal } from '@/api' (the index re-export), so mock that module.
vi.mock('@/api', () => ({
  goal: { confirmGoal, cancelGoal },
}))
const openFile = vi.hoisted(() => vi.fn())
vi.mock('@/stores/fileViewerStore', () => ({ useFileViewerStore: { getState: () => ({ openFile }) } }))
vi.mock('@/api/runtime', () => ({ getApp: () => ({}) }))
vi.mock('@/lib/logger', () => ({ logger: { error: vi.fn() } }))

import { GoalProposalPanel } from './GoalProposalPanel'
import type { DisplayItem } from '@/types/messages'

type GoalProposalItem = Extract<DisplayItem, { kind: 'goal_proposal' }>

function makeItem(opts: { condition?: string; verify?: string; requestId?: string; verificationMode?: string }): GoalProposalItem {
  return {
    kind: 'goal_proposal',
    message: {
      id: 'msg-1',
      sessionId: 'sess-1',
      type: 'goal_proposal',
      content: '',
      metadata: { request_id: opts.requestId ?? 'req-1' },
      timestamp: 1,
    },
    condition: opts.condition ?? 'Make tests pass',
    verify: opts.verify ?? 'go test ./...',
    verification_mode: opts.verificationMode ?? 'executable',
  }
}

function render(el: React.ReactElement): { container: HTMLElement; root: Root } {
  const container = document.createElement('div')
  document.body.replaceChildren(container)
  const root = createRoot(container)
  act(() => { root.render(el) })
  return { container, root }
}

describe('GoalProposalPanel', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    vi.clearAllMocks()
    const r = render(<GoalProposalPanel item={makeItem({})} />)
    container = r.container
    root = r.root
  })

  function cleanup() {
    act(() => { root.unmount() })
  }

  it('renders Approve + Cancel by default', () => {
    try {
      const buttons = container.querySelectorAll('button')
      const labels = Array.from(buttons).map((b) => b.textContent ?? '')
      expect(labels.some((l) => l.includes('Approve'))).toBe(true)
      expect(labels.some((l) => l.includes('Cancel'))).toBe(true)
      expect(labels.some((l) => l.includes('Send'))).toBe(false)
    } finally {
      cleanup()
    }
  })

  it('approve calls confirmGoal and marks resolved', async () => {
    try {
      const approveBtn = Array.from(container.querySelectorAll('button')).find(
        (b) => (b.textContent ?? '').includes('Approve'),
      )! as HTMLButtonElement
      await act(async () => { approveBtn.click() })
      // confirmGoal now carries the (default) verification mode as the 5th arg.
      expect(confirmGoal).toHaveBeenCalledWith('sess-1', 'req-1', 'Make tests pass', 'go test ./...', 'executable')
      expect(updateMessage).toHaveBeenCalled()
    } finally {
      cleanup()
    }
  })

  it('renders the chosen verification mode in the panel', () => {
    // The default proposal mode ('executable') shows the "Executable check"
    // option as the selected (aria-checked) radio.
    try {
      const radios = Array.from(container.querySelectorAll('button[role="radio"]'))
      const selected = radios.find((b) => b.getAttribute('aria-checked') === 'true')
      expect(selected).toBeTruthy()
      expect(selected!.textContent).toContain('Executable check')
    } finally {
      cleanup()
    }
  })

  it('approve sends the user-edited verification mode', async () => {
    // Switch the segmented toggle to "Re-run verification", then approve: the
    // edited mode ('re_derivation') must reach the backend via confirmGoal.
    try {
      const reRunBtn = Array.from(container.querySelectorAll('button[role="radio"]')).find(
        (b) => (b.textContent ?? '').includes('Re-run verification'),
      )! as HTMLButtonElement
      await act(async () => { reRunBtn.click() })

      const approveBtn = Array.from(container.querySelectorAll('button')).find(
        (b) => (b.textContent ?? '').includes('Approve'),
      )! as HTMLButtonElement
      await act(async () => { approveBtn.click() })
      expect(confirmGoal).toHaveBeenCalledWith('sess-1', 'req-1', 'Make tests pass', 'go test ./...', 're_derivation')
    } finally {
      cleanup()
    }
  })

  it('falls back to executable for an empty/unknown proposed mode', () => {
    act(() => { root.unmount() })
    const r = render(<GoalProposalPanel item={makeItem({ verificationMode: '' })} />)
    container = r.container
    root = r.root
    try {
      const selected = Array.from(container.querySelectorAll('button[role="radio"]')).find(
        (b) => b.getAttribute('aria-checked') === 'true',
      )
      expect(selected).toBeTruthy()
      expect(selected!.textContent).toContain('Executable check')
    } finally {
      cleanup()
    }
  })

  it('cancel calls cancelGoal and marks resolved', async () => {
    try {
      const cancelBtn = Array.from(container.querySelectorAll('button')).find(
        (b) => (b.textContent ?? '').includes('Cancel'),
      )! as HTMLButtonElement
      await act(async () => { cancelBtn.click() })
      expect(cancelGoal).toHaveBeenCalledWith('sess-1', 'req-1')
    } finally {
      cleanup()
    }
  })

  it('a no-pending result settles the card stale neutrally instead of an error badge', async () => {
    // The task was stopped after the card rendered; the RPC reports the
    // structured not-ok result (backend GoalDecisionResult). The card must
    // settle as a dismissed stale prompt with NO decision — the click never
    // reached a live prompt, so no approve/cancel is claimed on the user's
    // behalf — and not paint an error for a prompt nobody owns.
    try {
      confirmGoal.mockResolvedValueOnce({ ok: false })
      const approveBtn = Array.from(container.querySelectorAll('button')).find(
        (b) => (b.textContent ?? '').includes('Approve'),
      )! as HTMLButtonElement
      await act(async () => { approveBtn.click() })
      expect(updateMessage).toHaveBeenCalledTimes(1)
      const patch = updateMessage.mock.calls[0]?.[2] as { metadata: Record<string, unknown> }
      expect(patch.metadata).toMatchObject({ resolved: true, stale: true })
      expect(patch.metadata.decision).toBeUndefined()
      expect(patch.metadata.error).toBeUndefined()
      expect(clearPendingProposal).toHaveBeenCalledWith('sess-1')
    } finally {
      cleanup()
    }
  })

  it('a real confirm failure surfaces the error badge', async () => {
    try {
      confirmGoal.mockRejectedValueOnce(new Error('backend gone'))
      const approveBtn = Array.from(container.querySelectorAll('button')).find(
        (b) => (b.textContent ?? '').includes('Approve'),
      )! as HTMLButtonElement
      await act(async () => { approveBtn.click() })
      const patch = updateMessage.mock.calls[0]?.[2] as { metadata: Record<string, unknown> }
      expect(patch.metadata.error).toBe('Failed to approve goal')
      expect(patch.metadata.resolved).toBeUndefined()
    } finally {
      cleanup()
    }
  })

  it('renders graceful "Dismissed" card for a legacy decision=clarify', () => {
    // A persisted proposal from the removed needs_clarification mode carries
    // decision='clarify', which no longer matches the 'approve'/'cancel'
    // settled branches. With resolved=true it must fall through to the generic
    // isResolved → 'Dismissed' card (graceful render of old data).
    act(() => { root.unmount() })
    const item = makeItem({})
    item.message.metadata = { request_id: 'req-1', resolved: true, decision: 'clarify' }
    const r = render(<GoalProposalPanel item={item} />)
    try {
      expect(r.container.textContent).toContain('Dismissed')
      expect(r.container.textContent).not.toContain('Clarification sent')
    } finally {
      act(() => { r.root.unmount() })
    }
  })

  it('settled approve card shows "Goal approved" when no verdict yet', () => {
    act(() => { root.unmount() })
    // No active goal / no verdict → plain placeholder.
    useActiveGoal.mockReturnValue(undefined)
    const item = makeItem({})
    item.message.metadata = { request_id: 'req-1', resolved: true, decision: 'approve' }
    const r = render(<GoalProposalPanel item={item} />)
    try {
      expect(r.container.textContent).toContain('Goal approved')
    } finally {
      useActiveGoal.mockReturnValue(undefined)
      act(() => { r.root.unmount() })
    }
  })

  it('shows each explanation above its full reference in the expanded approved card', () => {
    const path = `core/${'nested/'.repeat(140)}main.go`
    const command = `go test -run ${'LongTest'.repeat(120)} ./...`
    const reason = `The independent check passed.\n${'details'.repeat(140)}`
    useActiveGoal.mockReturnValue({
      condition: 'ship it', status: 'met', turn: 3, verdict: 'met', verification: 'confirmed',
      verificationReason: reason,
      verificationEvidence: [
        { type: 'file', ref: path, summary: 'Implementation inspected' },
        { type: 'command', ref: command, summary: 'Regression test passed' },
      ],
    })
    const item = makeItem({})
    item.message.metadata = { request_id: 'req-1', resolved: true, decision: 'approve' }
    act(() => { root.render(<GoalProposalPanel item={item} />) })
    try {
      const toggle = container.querySelector<HTMLButtonElement>('button[aria-expanded="false"]')!
      const list = container.querySelector('ul')!
      expect(container.querySelector('p')?.textContent).toBe(reason)
      expect(toggle.textContent).toBe('Evidence (2)')
      expect(toggle.getAttribute('aria-controls')).toBe(list.id)
      expect(list.hidden).toBe(true)
      act(() => { toggle.click() })
      expect(list.hidden).toBe(false)
      expect(Array.from(list.querySelectorAll('li'), (entry) => Array.from(entry.children, (el) => el.textContent)))
        .toEqual([['Implementation inspected', path], ['Regression test passed', command]])
      expect(list.querySelector('code')?.textContent).toBe(command)
      list.querySelector<HTMLElement>('[role="button"]')!.click()
      expect(openFile).toHaveBeenCalledExactlyOnceWith(path)
    } finally {
      useActiveGoal.mockReturnValue(undefined)
      cleanup()
    }
  })

  it.each([
    { name: 'confirmed', verdict: 'met', label: 'Met', verificationReason: 'independent result', verificationEvidence: [{ type: 'file', ref: 'core/main.go', summary: 'the fix' }], expectedReason: 'independent result', expectedRef: 'core/main.go' },
    { name: 'missing verifier fields', verdict: 'met', label: 'Met', verificationReason: '', verificationEvidence: undefined, expectedReason: 'agent result', expectedRef: 'go test ./...' },
    { name: 'explicitly empty verifier evidence', verdict: 'met', label: 'Met', verificationReason: 'independent result', verificationEvidence: [], expectedReason: 'independent result', expectedRef: undefined },
    { name: 'legacy partial', verdict: 'partial', label: 'Partial', expectedReason: 'agent result', expectedRef: 'go test ./...' },
    { name: 'rejected', verdict: 'not_met', label: 'Not met', expectedReason: 'agent result', expectedRef: 'go test ./...' },
    { name: 'blocked', verdict: 'blocked', label: 'Blocked', expectedReason: 'agent result', expectedRef: 'go test ./...' },
  ])('settled card preserves verdict sources: $name', ({ verdict, label, verificationReason, verificationEvidence, expectedReason, expectedRef }) => {
    useActiveGoal.mockReturnValue({
      condition: 'ship it',
      status: 'met',
      turn: 3,
      verdict,
      reason: 'agent result',
      evidence: [{ type: 'command', ref: 'go test ./...', summary: 'all pass' }],
      verification: verdict === 'met' ? 'confirmed' : undefined,
      verificationReason,
      verificationEvidence,
    })
    const item = makeItem({})
    item.message.metadata = { request_id: 'req-1', resolved: true, decision: 'approve' }
    act(() => { root.render(<GoalProposalPanel item={item} />) })
    try {
      expect(container.textContent).toContain(label)
      expect(container.textContent).not.toContain('attempt')
      expect(container.textContent).not.toContain('Goal approved')
      expect(container.querySelector('p')?.textContent).toBe(expectedReason)
      expect(Boolean(container.querySelector('[aria-label="verified"]'))).toBe(verdict === 'met')
      const list = container.querySelector('ul')
      const toggle = container.querySelector<HTMLButtonElement>('button[aria-expanded]')
      if (expectedRef === undefined) {
        expect(list).toBeNull()
        expect(toggle).toBeNull()
      } else {
        expect(list?.hidden).toBe(true)
        expect(toggle?.getAttribute('aria-expanded')).toBe('false')
        expect(toggle?.textContent).toBe('Evidence (1)')
        act(() => { toggle!.click() })
        expect(toggle?.getAttribute('aria-expanded')).toBe('true')
        expect(list?.hidden).toBe(false)
        expect(list?.querySelector('[role="button"], code')?.textContent).toBe(expectedRef)
        expect(list?.querySelectorAll('li')).toHaveLength(1)
        act(() => { toggle!.click() })
        expect(toggle?.getAttribute('aria-expanded')).toBe('false')
        expect(list?.hidden).toBe(true)
      }
    } finally {
      useActiveGoal.mockReturnValue(undefined)
      cleanup()
    }
  })
})
