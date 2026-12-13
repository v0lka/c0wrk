import { create } from 'zustand'
import type { AnswerPresentationRow } from '@/api/answerPresent'
import { generateAnswerPresentation, getAnswerPresentation } from '@/api/answerPresent'
import { getBlackboardState } from '@/api/blackboard'
import { logger } from '@/lib/logger'

// Answer-presentations store (ADR-154, specs/domains/answer-presentation.md)
// — the per-session presentation slot the FINAL assistant message card serves.
// Single-slot by design (the promptSuggestionsStore pattern): only the active
// session's row is ever displayed, so the store holds one row plus the
// identity (sessionId) it was loaded for. Consumers MUST compare the store's
// sessionId against their own before rendering — a mid-switch row may briefly
// lag the active id.
//
// Refetch semantics: the session-scoped `answer_presentation` event is the
// NOTIFICATION, never the render source — the handler refetches through
// GetAnswerPresentation (the backend stays the single authority on which row
// is latest). Triggers live in useAnswerPresentationsSync: session switch,
// and the event. The manual «Оформить» action applies its own RPC response
// (the synchronous read-back of the pass it just ran); the follow-up event
// refetch lands the same row and converges.
//
// UI state (view / hidden) is per-session interaction state, reset when a
// NEW task's row arrives: a fresh presentation for a fresh answer starts in
// the progressive rhythm (markdown on top, the toggle appears), regardless
// of what the previous answer's presentation was left as.

/** The virtual File Viewer tab prefix for one task's presentation
 *  (c0wrk:answer:<task_id> — the c0wrk:graph / c0wrk:paper pattern; the tab
 *  is virtual, never persisted, and the viewer's data loader never reads it). */
export const ANSWER_TAB_PREFIX = 'c0wrk:answer:'

/** The virtual tab path for one task's presentation. */
export function answerTabPath(taskId: string): string {
  return `${ANSWER_TAB_PREFIX}${taskId}`
}

/** Parse the task id out of a c0wrk:answer:<task_id> tab path ('' when the
 *  path carries none — the viewer router's no-op guard). */
export function answerTaskIdFromPath(path: string): string {
  return path.startsWith(ANSWER_TAB_PREFIX) ? path.slice(ANSWER_TAB_PREFIX.length) : ''
}

// --- Types ---

/** Which half of the final answer the card shows: the untouched original
 *  markdown, or the sandboxed artifact frame. */
export type AnswerPresentationView = 'original' | 'formatted'

export interface AnswerPresentationsState {
  /** The session the current row was loaded for (null = pristine). */
  sessionId: string | null
  /** The session's LATEST presentation row (null = none yet). Direct
   *  reference — the object identity changes only when a row is applied. */
  row: AnswerPresentationRow | null
  /** True while a load is in flight for the current session (the restore /
   *  switch read; not the manual pass — that is `generating`). */
  loading: boolean
  /** True while the manual «Оформить» pass is in flight. Drives the cosmetic
   *  «Оформляю ответ…» indicator — never a pending action (the task is
   *  already finished; see the UX contract). */
  generating: boolean
  /** The manual pass's failure text (null = clean). Surfaced inline on the
   *  card — a user-initiated action deserves a visible failure. */
  error: string | null
  /** The card's current half (see AnswerPresentationView). */
  view: AnswerPresentationView
  /** True once the user hid THIS presentation (the «Скрыть» action): the
   *  card renders neither the chrome nor the frame until a new task's row
   *  arrives. */
  hidden: boolean
  /** The `answer_presentation.enabled` OWN flag from GetConfig (fail-closed
   *  false until loaded; the effective gate is the conjunction with
   *  experimental.enabled, composed by consumers). */
  gateEnabled: boolean
  /** True once the own flag was read (lets the sync hook retry a failed
   *  gate read on remount). */
  gateLoaded: boolean
}

interface AnswerPresentationsActions {
  /** Load the session's row (the single refetch entry): the switch/restore
   *  read. A switch to a different session clears the previous row
   *  immediately (skeleton); responses are sequence-guarded so a stale
   *  in-flight response never applies. A failed/null response degrades
   *  fail-open WITHOUT blanking a row this session may already display. */
  load: (sessionId: string) => Promise<void>
  /** Re-run load for the store's current session — the `answer_presentation`
   *  event entry point. No-op without a loaded context. */
  refetch: () => Promise<void>
  /** Drop the slot entirely (no active session / chat teardown). */
  reset: () => void
  /** Drop the presentation ROW while KEEPING the session context: the final
   *  assistant message identity changed (a new answer landed), so the row in
   *  the slot — which by construction belongs to the PREVIOUS message's task
   *  — is stale and must not render under the new answer. The slot stays
   *  session-bound so the `answer_presentation` event refetch can land the
   *  new task's row when its pass runs. In-flight manual passes are
   *  superseded (their response would re-apply the old task's row);
   *  in-flight loads are NOT invalidated — their responses are
   *  correlation-guarded at apply time, and a session-switch load fires in
   *  the same commit as this clear. */
  clearRow: () => void
  /** The toggle: switch the card's half. */
  setView: (view: AnswerPresentationView) => void
  /** The «Скрыть» action: dismiss this presentation (back to the original). */
  hide: () => void
  /** The manual «Оформить» action: one synchronous generation pass. Resolves
   *  the task id from the row when one exists, else from the session's
   *  blackboard state (the latest completed task); applies the response row
   *  and flips the view to `formatted` on a generated pass. Failures surface
   *  through `error` (never a throw — the card renders the flag). */
  generate: () => Promise<void>
  /** Set the `answer_presentation.enabled` own flag (read once from
   *  GetConfig by the sync hook; updated optimistically by the Settings
   *  toggle after its write lands). */
  setGate: (enabled: boolean, loaded: boolean) => void
}

/** Monotonic load token — only the latest load response may apply, and a
 *  response in flight when the store is torn down can never re-populate it.
 *  Lives on the closure, not the state (not a selector concern). */
let loadSeq = 0

/** Monotonic generate token — a second manual pass supersedes the first. */
let generateSeq = 0

// --- Store ---

export const useAnswerPresentationsStore = create<AnswerPresentationsState & AnswerPresentationsActions>((set, get) => ({
  sessionId: null,
  row: null,
  loading: false,
  generating: false,
  error: null,
  view: 'original',
  hidden: false,
  gateEnabled: false,
  gateLoaded: false,

  load: async (sessionId) => {
    const switching = get().sessionId !== sessionId
    const seq = ++loadSeq
    if (switching) {
      // Immediate skeleton: the outgoing session's row must never render
      // under the incoming one while the fetch is in flight.
      set({
        sessionId,
        row: null,
        loading: true,
        generating: false,
        error: null,
        view: 'original',
        hidden: false,
      })
    } else {
      // Same-session refetch: keep the current row visible until the fresh
      // one lands (the event that triggered the refetch replaced the row on
      // the backend; blanking the card mid-flight would flash the toggle).
      set({ loading: true })
    }

    const resp = await getAnswerPresentation(sessionId)
    if (seq !== loadSeq) return // a newer load superseded this one
    if (resp === null || resp.session_id !== sessionId) {
      // Transport/validation failure (or the backend echoed another
      // session): fail-open WITHOUT blanking a row this session may already
      // display — a switching load already shows the empty skeleton.
      if (resp !== null) {
        logger.warn('answerPresentationsStore: response session mismatch, dropping', {
          requested: sessionId,
          returned: resp.session_id,
        })
      }
      set({ loading: false })
      return
    }
    // TASK CORRELATION: the loaded row is the session's latest pass — which
    // may belong to an OLDER task than the final assistant message (the
    // newest task's pass auto-skipped or failed fail-open, so no newer row
    // exists). The blackboard state is the authority on the final answer's
    // task (the same source the manual action resolves its target through):
    // a row kept only when its task IS the blackboard's task. Any mismatch —
    // including a blackboard read that fails or returns nothing — drops the
    // row (the fail-safe direction: a missing presentation chrome, never a
    // previous task's artifact shown under the new answer). The seq is
    // re-checked after the second await: a switch or clearRow may have
    // superseded this load while the blackboard RPC was in flight.
    let row = resp.presentation
    if (row !== null) {
      const bb = await getBlackboardState(sessionId).catch(() => null)
      if (seq !== loadSeq) return
      if (bb === null || bb.task_id !== row.task_id) {
        row = null
      }
    }
    set((s) => applyRow(s, row, { loading: false }))
  },

  refetch: async () => {
    const { sessionId } = get()
    if (sessionId === null) return // nothing loaded (pristine store)
    await get().load(sessionId)
  },

  reset: () => {
    // Invalidate in-flight loads FIRST, unconditionally — load() publishes
    // its context synchronously before awaiting, so no legitimate response
    // can outlive the teardown (the promptSuggestionsStore reset contract).
    ++loadSeq
    ++generateSeq
    const s = get()
    if (s.sessionId === null && s.row === null && !s.loading && !s.generating && s.error === null) {
      return // already pristine — keep the reference-stable no-op
    }
    set({
      sessionId: null,
      row: null,
      loading: false,
      generating: false,
      error: null,
      view: 'original',
      hidden: false,
    })
  },

  clearRow: () => {
    ++generateSeq // supersede any in-flight manual pass (its row is the OLD task's)
    set({
      row: null,
      view: 'original',
      hidden: false,
      generating: false,
      error: null,
    })
  },

  setView: (view) =>
    set((s) => {
      if (s.view === view) return s // reference-stable no-op
      return { view }
    }),

  hide: () => set({ hidden: true, view: 'original' }),

  generate: async () => {
    const { sessionId, row } = get()
    if (sessionId === null) return
    const seq = ++generateSeq
    set({ generating: true, error: null })
    try {
      // Task-id resolution: the row's own task when one exists (the
      // regenerate case), else the session's latest completed task from the
      // blackboard state — the final answer's task. A failure here surfaces
      // through the error flag (never a throw: the card renders the flag).
      let taskId = row?.task_id ?? null
      if (taskId === null || taskId === '') {
        const bb = await getBlackboardState(sessionId)
        taskId = bb?.task_id ?? null
      }
      if (taskId === null || taskId === '') {
        throw new Error('no finished task to present')
      }
      const resp = await generateAnswerPresentation(sessionId, taskId)
      if (seq !== generateSeq || get().sessionId !== sessionId) {
        return // superseded by a newer pass or a session switch
      }
      set((s) => ({
        ...applyRow(s, resp.presentation, { generating: false, error: null }),
        // The user asked for the presentation: a generated pass switches the
        // card to it. A decline keeps the original (the prose answer stays
        // the surface — the spec's decline contract).
        view: resp.presentation !== null && resp.presentation.status === 'generated' ? 'formatted' : 'original',
      }))
    } catch (err) {
      if (seq !== generateSeq || get().sessionId !== sessionId) {
        return // superseded — the newer pass owns the flags
      }
      logger.error('answerPresentationsStore: manual presentation pass failed', err)
      set({ generating: false, error: err instanceof Error ? err.message : String(err) })
    }
  },

  setGate: (enabled, loaded) => set({ gateEnabled: enabled, gateLoaded: loaded }),
}))

/** Pure row application shared by load/generate: a row for a NEW task resets
 *  the per-answer UI state (view back to the original half, a hide undone) —
 *  a fresh presentation for a fresh answer enters the progressive rhythm
 *  regardless of what the previous answer's presentation was left as. A row
 *  for the SAME task (a regenerate landing) keeps the current view: the user
 *  was looking at the formatted half and the refreshed artifact reloads in
 *  place (the route serves no-store). */
function applyRow(
  s: AnswerPresentationsState,
  row: AnswerPresentationRow | null,
  extra: Partial<AnswerPresentationsState>,
): Partial<AnswerPresentationsState> {
  const taskChanged = (row?.task_id ?? null) !== (s.row?.task_id ?? null)
  return {
    row,
    ...extra,
    ...(taskChanged ? { view: 'original' as const, hidden: false } : {}),
  }
}

// --- Stable selectors (hooks) ---
//
// Each selector returns a PRIMITIVE or a DIRECT store reference (the row
// object) — never a freshly allocated array/object (the React 19
// useSyncExternalStore stability contract). The sessionId guard keeps a
// mid-switch row from leaking into another session's card: consumers pass
// the session they render for and get the neutral value while the store
// still holds (or loads) a different session's row.

/** The session's latest presentation row (null when none, or when the
 *  snapshot belongs to another / no session). */
export function useAnswerPresentationRow(sessionId: string | null): AnswerPresentationRow | null {
  return useAnswerPresentationsStore((s) =>
    sessionId !== null && s.sessionId === sessionId ? s.row : null,
  )
}

/** The card's current half for `sessionId` (always 'original' for a foreign
 *  or absent snapshot). */
export function useAnswerPresentationView(sessionId: string | null): AnswerPresentationView {
  return useAnswerPresentationsStore((s) =>
    sessionId !== null && s.sessionId === sessionId ? s.view : 'original',
  )
}

/** True while the manual «Оформить» pass is in flight for `sessionId`. */
export function useAnswerPresentationGenerating(sessionId: string | null): boolean {
  return useAnswerPresentationsStore((s) =>
    sessionId !== null && s.sessionId === sessionId ? s.generating : false,
  )
}

/** The manual pass's failure text for `sessionId` (null when clean). */
export function useAnswerPresentationError(sessionId: string | null): string | null {
  return useAnswerPresentationsStore((s) =>
    sessionId !== null && s.sessionId === sessionId ? s.error : null,
  )
}

/** True when the user hid the presentation for `sessionId`. */
export function useAnswerPresentationHidden(sessionId: string | null): boolean {
  return useAnswerPresentationsStore((s) =>
    sessionId !== null && s.sessionId === sessionId ? s.hidden : false,
  )
}

// --- Category labels ---
//
// The chip label renders in the ANSWER's language (the row's `language`,
// set by the generation prompt): Russian for 'ru', English otherwise. An
// unknown category falls back to the raw token (honest, never a guess).

const CATEGORY_LABELS_RU: Readonly<Record<string, string>> = {
  comparison: 'Сравнение',
  plan: 'План',
  status_report: 'Отчёт',
  explainer: 'Объяснение',
  code_findings: 'Находки в коде',
  data_table: 'Таблица',
  diagram: 'Диаграмма',
  prose: 'Проза',
}

const CATEGORY_LABELS_EN: Readonly<Record<string, string>> = {
  comparison: 'Comparison',
  plan: 'Plan',
  status_report: 'Status report',
  explainer: 'Explainer',
  code_findings: 'Code findings',
  data_table: 'Data table',
  diagram: 'Diagram',
  prose: 'Prose',
}

/** The category chip label for one presentation row, in the answer's
 *  language (the spec's chip contract). Pure — safe in any render path. */
export function answerCategoryLabel(category: string, language: string): string {
  const labels = language === 'ru' ? CATEGORY_LABELS_RU : CATEGORY_LABELS_EN
  return labels[category] ?? category
}

/** The secondary chip labels for one presentation row, in the answer's
 *  language — one label per secondary category assignment, the row's order
 *  preserved; [] when the row carries none (the decline and fail-safe
 *  rows always carry none). The sections are NOT rendered here — the chips
 *  carry categories only. Pure, but allocates: call from a render path,
 *  never inside a selector (the useSyncExternalStore stability contract). */
export function answerSecondaryLabels(row: AnswerPresentationRow): string[] {
  const entries = row.secondary_categories
  if (entries === null) return []
  return entries.map((entry) => answerCategoryLabel(entry.category, row.language))
}
