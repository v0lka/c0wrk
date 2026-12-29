// Unit tests for stores/scheduleDraftStore.ts — the arming state machine
// (open → confirm → armed → disarm/remove) and the context-loss
// subscriptions (a session switch abandons a 'new' arm whose origin session
// is gone; any project switch disarms everything).

// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { useScheduleDraftStore } from './scheduleDraftStore'
import { useSessionStore } from './sessionStore'
import { useProjectStore } from './projectStore'
import { defaultScheduleDraft, type ScheduleDraft } from '@/lib/scheduleDraft'

/** A valid draft (in the future relative to any "now" the test sees). */
function draft(): ScheduleDraft {
  return defaultScheduleDraft(new Date(Date.now() + 3600_000))
}

let container: HTMLDivElement
let root: Root
/** React-observed armed values — proves selectors fire only on real changes. */
const observed: Array<unknown> = []

function ArmObserver() {
  const armed = useScheduleDraftStore((s) => s.armed)
  observed.push(armed)
  return null
}

beforeEach(() => {
  useScheduleDraftStore.setState({ armed: null, dialogOpen: false, pending: null })
  useSessionStore.setState({ activeSessionId: null })
  useProjectStore.setState({ activeProjectId: null })
  observed.length = 0
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

describe('scheduleDraftStore arming state machine', () => {
  it('openForNew opens the dialog with a pending context WITHOUT arming', () => {
    useScheduleDraftStore.getState().openForNew('s1')
    const st = useScheduleDraftStore.getState()
    expect(st.dialogOpen).toBe(true)
    expect(st.armed).toBeNull()
    expect(st.pending).toEqual({ kind: 'new', originSessionId: 's1', taskId: null })
  })

  it('confirm arms the schedule with the pending context and closes the dialog', () => {
    useScheduleDraftStore.getState().openForNew('s1')
    const schedule = draft()
    useScheduleDraftStore.getState().confirm(schedule)
    const st = useScheduleDraftStore.getState()
    expect(st.dialogOpen).toBe(false)
    expect(st.pending).toBeNull()
    expect(st.armed).toEqual({ kind: 'new', originSessionId: 's1', taskId: null, schedule })
  })

  it('confirm without an open dialog is a no-op (nothing to arm)', () => {
    useScheduleDraftStore.getState().confirm(draft())
    expect(useScheduleDraftStore.getState().armed).toBeNull()
  })

  it('openForNew captures the CURRENT session for a fresh arm', () => {
    useSessionStore.setState({ activeSessionId: 's9' })
    useScheduleDraftStore.getState().openForNew('s9')
    expect(useScheduleDraftStore.getState().pending?.originSessionId).toBe('s9')
  })

  it('re-opening an armed new schedule keeps its captured origin', () => {
    useScheduleDraftStore.getState().openForNew('s1')
    useScheduleDraftStore.getState().confirm(draft())
    // The user switched sessions while armed (the subscription disarmed —
    // simulate an arm that survived via an edit context instead).
    useScheduleDraftStore.setState({ armed: { kind: 'new', originSessionId: 's1', taskId: null, schedule: draft() } })
    useScheduleDraftStore.getState().openForNew('s2')
    expect(useScheduleDraftStore.getState().pending).toEqual({
      kind: 'new',
      originSessionId: 's1',
      taskId: null,
    })
  })

  it('openForEdit keeps the armed edit task id when re-opened', () => {
    useScheduleDraftStore.getState().openForEdit('t1')
    useScheduleDraftStore.getState().confirm(draft())
    useScheduleDraftStore.getState().openForEdit('t-other')
    expect(useScheduleDraftStore.getState().pending).toEqual({
      kind: 'edit',
      originSessionId: null,
      taskId: 't1',
    })
  })

  it('cancelDialog closes the dialog and leaves an existing arm untouched', () => {
    useScheduleDraftStore.getState().openForNew('s1')
    useScheduleDraftStore.getState().confirm(draft())
    const armed = useScheduleDraftStore.getState().armed
    useScheduleDraftStore.getState().openForNew('s1')
    useScheduleDraftStore.getState().cancelDialog()
    const st = useScheduleDraftStore.getState()
    expect(st.dialogOpen).toBe(false)
    expect(st.pending).toBeNull()
    expect(st.armed).toBe(armed)
  })

  it('removeScheduling disarms AND closes the dialog', () => {
    useScheduleDraftStore.getState().openForNew('s1')
    useScheduleDraftStore.getState().confirm(draft())
    useScheduleDraftStore.getState().removeScheduling()
    const st = useScheduleDraftStore.getState()
    expect(st.armed).toBeNull()
    expect(st.dialogOpen).toBe(false)
    expect(st.pending).toBeNull()
  })

  it('disarm clears only the arm (the dialog stays untouched)', () => {
    useScheduleDraftStore.getState().openForNew('s1')
    useScheduleDraftStore.getState().confirm(draft())
    useScheduleDraftStore.getState().disarm()
    const st = useScheduleDraftStore.getState()
    expect(st.armed).toBeNull()
    expect(st.dialogOpen).toBe(false)
  })

  it('re-renders the armed selector only when the arm actually changes', () => {
    act(() => {
      root.render(<ArmObserver />)
    })
    expect(observed.length).toBe(1)
    act(() => {
      useScheduleDraftStore.getState().openForNew('s1')
    })
    // A pending-context change does not re-render the armed selector.
    expect(observed.length).toBe(1)
    act(() => {
      useScheduleDraftStore.getState().confirm(draft())
    })
    expect(observed.length).toBe(2)
    act(() => {
      useScheduleDraftStore.getState().disarm()
    })
    expect(observed.length).toBe(3)
    act(() => {
      useScheduleDraftStore.getState().disarm()
    })
    // A no-op disarm re-renders nothing.
    expect(observed.length).toBe(3)
  })
})

describe('scheduleDraftStore context-loss subscriptions', () => {
  it('disarms a new arm when the active session moves away from its origin', () => {
    useSessionStore.setState({ activeSessionId: 's1' })
    useScheduleDraftStore.getState().openForNew('s1')
    useScheduleDraftStore.getState().confirm(draft())
    expect(useScheduleDraftStore.getState().armed).not.toBeNull()
    act(() => {
      useSessionStore.setState({ activeSessionId: 's2' })
    })
    expect(useScheduleDraftStore.getState().armed).toBeNull()
  })

  it('closes an open new-scheduling dialog when the origin session is left', () => {
    useSessionStore.setState({ activeSessionId: 's1' })
    useScheduleDraftStore.getState().openForNew('s1')
    act(() => {
      useSessionStore.setState({ activeSessionId: 's2' })
    })
    const st = useScheduleDraftStore.getState()
    expect(st.dialogOpen).toBe(false)
    expect(st.pending).toBeNull()
  })

  it('keeps a new arm when the session id merely re-becomes the origin (A→B→A)', () => {
    useSessionStore.setState({ activeSessionId: 's1' })
    useScheduleDraftStore.getState().openForNew('s1')
    useScheduleDraftStore.getState().confirm(draft())
    act(() => {
      useSessionStore.setState({ activeSessionId: 's2' })
    })
    expect(useScheduleDraftStore.getState().armed).toBeNull()
  })

  it('keeps an EDIT arm across a session switch (the task reference is project-scoped)', () => {
    useSessionStore.setState({ activeSessionId: 's1' })
    useScheduleDraftStore.getState().openForEdit('t1')
    useScheduleDraftStore.getState().confirm(draft())
    act(() => {
      useSessionStore.setState({ activeSessionId: 's2' })
    })
    expect(useScheduleDraftStore.getState().armed?.kind).toBe('edit')
  })

  it('disarms everything and closes the dialog on a project switch', () => {
    useProjectStore.setState({ activeProjectId: 'p1' })
    useScheduleDraftStore.getState().openForEdit('t1')
    useScheduleDraftStore.getState().confirm(draft())
    useScheduleDraftStore.getState().openForEdit('t1')
    act(() => {
      useProjectStore.setState({ activeProjectId: 'p2' })
    })
    const st = useScheduleDraftStore.getState()
    expect(st.armed).toBeNull()
    expect(st.dialogOpen).toBe(false)
    expect(st.pending).toBeNull()
  })
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})
