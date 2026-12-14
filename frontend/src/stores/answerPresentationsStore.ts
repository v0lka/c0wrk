import { create } from 'zustand'
import type { AnswerPresentationRow } from '@/api/answerPresent'
import { generateAnswerPresentation, getAnswerPresentations } from '@/api/answerPresent'
import { logger } from '@/lib/logger'

// Answer-presentations store (ADR-154, amended by ADR-156,
// specs/domains/answer-presentation.md) — the per-session presentation rows,
// keyed by ANSWER id. A session's continuations each produce their own final
// answer, so the store holds a map (answer_id → row) rather than a single
// slot: every final answer's card reads its own row, its own generating
// flag, and its own error.
//
// Rows are loaded for the active session (GetAnswerPresentations — the
// backend is the single authority). The manual Format/Reformat action
// applies its own RPC response; the follow-up `answer_presentation` event
// refetch lands the same row and converges.
//
// No view/toggle/hide state: the artifact is never rendered inline in the
// chat (it opens in the File Viewer's virtual tab), so there is nothing to
// toggle or dismiss.

/** The virtual File Viewer tab prefix for one answer's presentation
 *  (c0wrk:answer:<answer_id> — the c0wrk:graph / c0wrk:paper pattern; the
 *  tab is virtual, never persisted, and the viewer's data loader never reads
 *  it). */
export const ANSWER_TAB_PREFIX = 'c0wrk:answer:'

/** The virtual tab path for one answer's presentation. */
export function answerTabPath(answerId: string): string {
  return `${ANSWER_TAB_PREFIX}${answerId}`
}

/** Parse the answer id out of a c0wrk:answer:<answer_id> tab path ('' when
 *  the path carries none — the viewer router's no-op guard). */
export function answerIdFromPath(path: string): string {
  return path.startsWith(ANSWER_TAB_PREFIX) ? path.slice(ANSWER_TAB_PREFIX.length) : ''
}

export interface AnswerPresentationsState {
  /** The session the current rows were loaded for (null = pristine). */
  sessionId: string | null
  /** Presentation rows keyed by answer_id. Direct reference — the object
   *  identity changes only when rows are applied. */
  rows: Record<string, AnswerPresentationRow>
  /** True while a load is in flight for the current session. */
  loading: boolean
  /** Answers whose manual Format/Reformat pass is in flight. */
  generating: Record<string, boolean>
  /** The manual pass's failure text per answer (absent = clean). */
  errors: Record<string, string>
  /** The `answer_presentation.enabled` OWN flag from GetConfig (fail-closed
   *  false until loaded; the effective gate is the conjunction with
   *  experimental.enabled, composed by consumers). */
  gateEnabled: boolean
  /** True once the own flag was read (lets the sync hook retry a failed
   *  gate read on remount). */
  gateLoaded: boolean
}

interface AnswerPresentationsActions {
  /** Load the session's rows (the single refetch entry). A switch to a
   *  different session clears the previous rows immediately; responses are
   *  sequence-guarded so a stale in-flight response never applies. */
  load: (sessionId: string) => Promise<void>
  /** Re-run load for the store's current session — the `answer_presentation`
   *  event entry point. */
  refetch: () => Promise<void>
  /** Drop everything (no active session / chat teardown). */
  reset: () => void
  /** The manual Format/Reformat action for one answer: one synchronous
   *  generation pass. Applies the response row; failures surface through the
   *  per-answer error map and never throw. Resolves the applied row (null on
   *  failure) so the caller can open the viewer on a generated pass. */
  generate: (answerId: string) => Promise<AnswerPresentationRow | null>
  /** Set the `answer_presentation.enabled` own flag. */
  setGate: (enabled: boolean, loaded: boolean) => void
}

/** Monotonic load token — only the latest load response may apply. */
let loadSeq = 0

export const useAnswerPresentationsStore = create<AnswerPresentationsState & AnswerPresentationsActions>((set, get) => ({
  sessionId: null,
  rows: {},
  loading: false,
  generating: {},
  errors: {},
  gateEnabled: false,
  gateLoaded: false,

  load: async (sessionId) => {
    const switching = get().sessionId !== sessionId
    const seq = ++loadSeq
    if (switching) {
      set({
        sessionId,
        rows: {},
        loading: true,
        generating: {},
        errors: {},
      })
    } else {
      set({ loading: true })
    }

    const resp = await getAnswerPresentations(sessionId)
    if (seq !== loadSeq) return // a newer load superseded this one
    if (resp === null || resp.session_id !== sessionId) {
      if (resp !== null) {
        logger.warn('answerPresentationsStore: response session mismatch, dropping', {
          requested: sessionId,
          returned: resp.session_id,
        })
      }
      set({ loading: false })
      return
    }
    const rows: Record<string, AnswerPresentationRow> = {}
    for (const row of resp.presentations) rows[row.answer_id] = row
    set({ rows, loading: false })
  },

  refetch: async () => {
    const { sessionId } = get()
    if (sessionId === null) return
    await get().load(sessionId)
  },

  reset: () => {
    ++loadSeq
    const s = get()
    if (s.sessionId === null && Object.keys(s.rows).length === 0 && !s.loading && Object.keys(s.generating).length === 0) {
      return // already pristine
    }
    set({
      sessionId: null,
      rows: {},
      loading: false,
      generating: {},
      errors: {},
    })
  },

  generate: async (answerId) => {
    const { sessionId } = get()
    if (sessionId === null || answerId === '') return null
    if (get().generating[answerId] === true) return null // already in flight
    set((s) => ({
      generating: { ...s.generating, [answerId]: true },
      errors: omitKey(s.errors, answerId),
    }))
    try {
      const resp = await generateAnswerPresentation(sessionId, answerId)
      if (get().sessionId !== sessionId) return null
      const row = resp.presentation
      set((s) => {
        const nextRows = row !== null ? { ...s.rows, [row.answer_id]: row } : s.rows
        return {
          rows: nextRows,
          generating: omitKey(s.generating, answerId),
          errors: omitKey(s.errors, answerId),
        }
      })
      return row
    } catch (err) {
      logger.error('answerPresentationsStore: manual presentation pass failed', err)
      if (get().sessionId !== sessionId) return null
      set((s) => ({
        generating: omitKey(s.generating, answerId),
        errors: { ...s.errors, [answerId]: err instanceof Error ? err.message : String(err) },
      }))
      return null
    }
  },

  setGate: (enabled, loaded) => set({ gateEnabled: enabled, gateLoaded: loaded }),
}))

function omitKey<T>(rec: Record<string, T>, key: string): Record<string, T> {
  if (!(key in rec)) return rec
  const next = { ...rec }
  delete next[key]
  return next
}

// --- Stable selectors (hooks) ---
//
// Each selector returns a PRIMITIVE or a DIRECT store reference (the row
// object) — never a freshly allocated array/object (the React 19
// useSyncExternalStore stability contract). The sessionId guard keeps a
// mid-switch row from leaking into another session's card.

/** One answer's presentation row (null when none, or when the snapshot
 *  belongs to another / no session). */
export function useAnswerPresentationRow(
  sessionId: string | null,
  answerId: string | null,
): AnswerPresentationRow | null {
  return useAnswerPresentationsStore((s) =>
    sessionId !== null && answerId !== null && s.sessionId === sessionId ? s.rows[answerId] ?? null : null,
  )
}

/** True while the manual Format pass for `answerId` is in flight. */
export function useAnswerPresentationGenerating(
  sessionId: string | null,
  answerId: string | null,
): boolean {
  return useAnswerPresentationsStore((s) =>
    sessionId !== null && answerId !== null && s.sessionId === sessionId ? s.generating[answerId] === true : false,
  )
}

/** The manual pass's failure text for `answerId` (null when clean). */
export function useAnswerPresentationError(
  sessionId: string | null,
  answerId: string | null,
): string | null {
  return useAnswerPresentationsStore((s) =>
    sessionId !== null && answerId !== null && s.sessionId === sessionId ? s.errors[answerId] ?? null : null,
  )
}

// --- Category labels ---
//
// The chip labels are UI CHROME and always render in English — the
// artifact CONTENT stays in the answer's language (the row's `language`,
// set by the generation prompt, drives the backend's generation only). An
// unknown category falls back to the raw token (honest, never a guess).

const CATEGORY_LABELS: Readonly<Record<string, string>> = {
  comparison: 'Comparison',
  plan: 'Plan',
  status_report: 'Status report',
  explainer: 'Explainer',
  code_findings: 'Code findings',
  data_table: 'Data table',
  diagram: 'Diagram',
  prose: 'Prose',
}

/** The category chip label for one presentation row — always English UI
 *  chrome. Pure — safe in any render path. */
export function answerCategoryLabel(category: string): string {
  return CATEGORY_LABELS[category] ?? category
}

/** The secondary chip labels for one presentation row (always English). */
export function answerSecondaryLabels(row: AnswerPresentationRow): string[] {
  const entries = row.secondary_categories
  if (entries === null) return []
  return entries.map((entry) => answerCategoryLabel(entry.category))
}
