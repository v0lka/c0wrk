// The schedule DRAFT store — the armed scheduling state between the
// schedule dialog's confirm and the toolbar's save click (the Outlook-style
// two-step: the dialog collects the schedule, the morphed Send→Clock button
// commits it). One source of truth for both the dialog and the toolbar.
//
// Lifecycle:
//  - idle: `armed` is null — the toolbar renders the normal Send button.
//  - open: `openForNew`/`openForEdit` sets `pending` (the arming CONTEXT —
//    which session's draft / which task) and opens the dialog WITHOUT
//    arming anything. Cancelling the dialog leaves `armed` untouched (a
//    never-confirmed schedule never morphs the Send button).
//  - armed: the dialog's confirm writes `armed` (context + schedule). The
//    Send button morphs into the save-Clock; the calendar button re-opens
//    the dialog to adjust or remove the schedule.
//  - saved/removed: the controller's save (or the dialog's remove action)
//    clears `armed` — the normal Send button returns.
//
// The store is transient (never persisted) and self-cleaning: module-level
// subscriptions disarm it when its context goes away — a session switch
// abandons a 'new' arm whose origin session is no longer active (the editor
// now shows another draft, so freezing the wrong session's message must be
// impossible), and any project switch disarms everything (an 'edit' arm
// references a task of the departed project's list; the scheduledStore
// resets with it).
//
// Selector stability (React #185): every selector returns a primitive or a
// DIRECT store reference — the `armed`/`pending` objects are replaced only
// when they actually change.

import { create } from 'zustand'
import type { ScheduleDraft } from '@/lib/scheduleDraft'
import { useSessionStore } from './sessionStore'
import { useProjectStore } from './projectStore'

/** Which scheduling flow is armed (or pending in the open dialog). */
export type ScheduleDraftKind = 'new' | 'edit'

/** The confirmed schedule + the context it freezes. */
export interface ArmedSchedule {
  kind: ScheduleDraftKind
  /** 'new': the session whose draft text and pending attachments the save
   *  freezes (null = the no-session scratch draft). */
  originSessionId: string | null
  /** 'edit': the task being re-scheduled (its message and frozen send
   *  round-trip; only the schedule fields change). */
  taskId: string | null
  /** The confirmed schedule values. */
  schedule: ScheduleDraft
}

/** The dialog's open context (set by openForNew/openForEdit, cleared on
 *  close — separate from `armed`, which only the dialog's confirm sets). */
export interface SchedulePendingContext {
  kind: ScheduleDraftKind
  originSessionId: string | null
  taskId: string | null
}

interface ScheduleDraftState {
  /** The armed schedule; null = not scheduled (normal Send button). */
  armed: ArmedSchedule | null
  /** Whether the schedule dialog is open. */
  dialogOpen: boolean
  /** The dialog's open context; null while the dialog is closed. */
  pending: SchedulePendingContext | null

  /** Open the dialog to schedule the origin session's draft as a new task
   *  (re-opening an armed 'new' schedule keeps its context). */
  openForNew: (originSessionId: string | null) => void
  /** Open the dialog to re-schedule an existing task (re-opening an armed
   *  'edit' schedule keeps its context). */
  openForEdit: (taskId: string) => void
  /** Confirm the dialog's schedule: arm it (the Send button morphs). */
  confirm: (schedule: ScheduleDraft) => void
  /** Close the dialog without arming (outside click, Esc, Cancel). */
  cancelDialog: () => void
  /** The dialog's "remove scheduling" action: disarm and close. */
  removeScheduling: () => void
  /** Disarm the schedule (save success, consumed draft, context lost). */
  disarm: () => void
}

export const useScheduleDraftStore = create<ScheduleDraftState>((set) => ({
  armed: null,
  dialogOpen: false,
  pending: null,

  openForNew: (originSessionId) =>
    set((s) => ({
      dialogOpen: true,
      // Re-opening keeps the armed context when it matches (adjusting the
      // schedule); a fresh open captures the CURRENT session as the origin.
      pending:
        s.armed?.kind === 'new'
          ? { kind: 'new', originSessionId: s.armed.originSessionId, taskId: null }
          : { kind: 'new', originSessionId, taskId: null },
    })),

  openForEdit: (taskId) =>
    set((s) => ({
      dialogOpen: true,
      pending:
        s.armed?.kind === 'edit' && s.armed.taskId !== null
          ? { kind: 'edit', originSessionId: null, taskId: s.armed.taskId }
          : { kind: 'edit', originSessionId: null, taskId },
    })),

  confirm: (schedule) =>
    set((s) => {
      if (s.pending === null) return s
      return {
        armed: { ...s.pending, schedule },
        dialogOpen: false,
        pending: null,
      }
    }),

  cancelDialog: () => set((s) => (s.dialogOpen ? { dialogOpen: false, pending: null } : s)),

  removeScheduling: () => set({ armed: null, dialogOpen: false, pending: null }),

  disarm: () => set((s) => (s.armed === null ? s : { armed: null })),
}))

// --- Context-loss subscriptions (module-level, one-way imports) ----------

// A session switch abandons a 'new' arm whose origin session is no longer
// active: the editor now shows another session's draft, so the armed freeze
// (message text + pending attachments) would capture the WRONG session. The
// open dialog closes with it — its pending context is equally stale. An
// 'edit' arm survives a session switch (its task reference is
// project-scoped, not session-scoped).
useSessionStore.subscribe((sessionState, previous) => {
  if (sessionState.activeSessionId === previous.activeSessionId) return
  const st = useScheduleDraftStore.getState()
  if (st.armed?.kind === 'new' && st.armed.originSessionId !== sessionState.activeSessionId) {
    st.disarm()
  }
  if (st.pending?.kind === 'new' && st.pending.originSessionId !== sessionState.activeSessionId) {
    st.cancelDialog()
  }
})

// Any project switch disarms everything and closes the dialog: an 'edit'
// arm references a task of the departed project's list (the scheduledStore
// resets with the switch), and a 'new' arm's origin session belongs to the
// departed project too.
useProjectStore.subscribe((projectState, previous) => {
  if (projectState.activeProjectId === previous.activeProjectId) return
  const st = useScheduleDraftStore.getState()
  if (st.armed !== null) st.disarm()
  if (st.dialogOpen) st.cancelDialog()
})
