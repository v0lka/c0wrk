// legacyArchiveCleanupStore — the state machine of the startup consent
// modal for the legacy archive cleanup (ADR-170, amending ADR-169 D7): the
// opt-in bulk sweep over sessions archived under the old semantics. The
// backend never starts the sweep on its own; this store drives the whole
// frontend half — the status pull (hooks/useLegacyArchiveCleanup), the
// modal's phases, the run orchestration, and the header badge that keeps a
// failed run reachable.
//
// A store rather than hook-local state for the same reason as
// exitGuardStore: the app-phase remounts (splash → waiting_ready → main)
// would drop hook-local state, and the modal must survive them — the status
// pull starts on mount (splash phase) while the dialog renders only in the
// main phase. Persisted to localStorage (the soundStore/themeStore
// convention — desktop UX state that does not belong in the backend
// config.yaml; the backend never reads it, and without the explicit run RPC
// nothing is ever deleted): the "don't show again" dismissal, and the
// `attention` flag a run with `failed > 0` raises. From then on the startup
// pull never opens the modal by itself — the same report on every launch is
// noise, not information — and the status-bar badge
// (LegacyArchiveCleanupBadge) holds that run's report and re-opens it in
// the result view instead (`openResult`), where the user retries or
// dismisses. A clean run (failed = 0) or a dismissal lowers the flag.
// Cataloged in specs/domains/frontend/stores.md.

import { create } from 'zustand'
import { persist } from 'zustand/middleware'
import {
  isLegacyArchiveCleanupResult,
  getLegacyArchiveStatus,
  runLegacyArchiveCleanup,
  type LegacyArchiveCleanupResult,
} from '@/api/legacyArchive'
import { logger } from '@/lib/logger'

/** The modal's lifecycle: idle (nothing to show) → open (consent) →
 *  running (the sweep RPC is in flight) → done (the result report) | error
 *  (a refused/failed run, retryable in place). */
type LegacyArchiveCleanupPhase = 'idle' | 'open' | 'running' | 'done' | 'error'

interface LegacyArchiveCleanupState {
  /** The persisted "don't show again" dismissal (the modal's checkbox). */
  dismissed: boolean
  /** Persisted: the last run ended with `failed > 0`. While it stands the
   *  startup pull never opens the modal — the status-bar badge owns the
   *  re-entry — and `result` keeps that run's report as the badge's
   *  content. Lowered by a clean run or by a dismissal. */
  attention: boolean
  /** The modal's current phase. */
  phase: LegacyArchiveCleanupPhase
  /** Candidates from the last status pull — the count the consent copy
   *  names. Meaningful while the modal is visible. */
  candidates: number
  /** The completed run's report (phase 'done', and the retry's running /
   *  error phases that keep the result view up); while `attention` stands
   *  it is also the badge's persisted content. */
  result: LegacyArchiveCleanupResult | null
  /** The refused/failed run's error message (phase 'error'). */
  error: string | null
}

interface LegacyArchiveCleanupActions {
  /** Pull the pure status scan and open the consent modal when there is
   *  work, the user has not dismissed it and no failed run's attention
   *  stands (the badge owns that re-entry). Fail-soft: a failed pull logs
   *  one Error diagnostic and leaves the modal closed — the
   *  `backend:ready` retry covers the startup race, and a permanently
   *  failing RPC surfaces through its own log, not a broken startup. */
  pullStatus: () => Promise<void>
  /** Run the consented cleanup (the modal's confirm). From 'open', the
   *  retryable 'error' phase, or the result view's 'done' phase (a failed
   *  run's "Try again" — the only way to settle the attention besides a
   *  dismissal); the buttons are disabled while the RPC is in flight. */
  confirmCleanup: () => Promise<void>
  /** Re-open the last failed run's report from the status-bar badge: the
   *  modal returns in its result view — the failure list, the checkbox and
   *  the retry — so the causes can be resolved and the cleanup run again,
   *  or the report dismissed, without the startup pull ever nagging. A
   *  no-op without a report or while the modal is already up. */
  openResult: () => void
  /** Close the modal and reset the transient state. `neverAgain` (the
   *  checkbox) persists the dismissal — and lowers the attention with it,
   *  so the badge goes too; a plain close leaves the attention and its
   *  report in place (the badge stays) and, with no attention, lets the
   *  modal re-offer itself on the next launch while candidates > 0. */
  close: (neverAgain: boolean) => void
}

/** The persisted slice — exactly what `partialize` writes. */
interface PersistedLegacyArchiveCleanupState {
  dismissed: boolean
  attention: boolean
  result: LegacyArchiveCleanupResult | null
}

/** Storage key mirrors the persisted-store convention (c0wrk-*). The name
 *  predates the attention flag (it named the only field there was) and is
 *  kept on purpose: a rename would orphan an existing dismissal under the
 *  old key and re-offer the modal to users who already opted out. */
const STORAGE_KEY = 'c0wrk-legacy-archive-cleanup-dismissed'
/** Bumped to 2 with the attention flag and the persisted report; the
 *  migration below normalizes every payload regardless of version. */
const PERSISTED_VERSION = 2

/** Rehydration boundary: localStorage comes back as untyped JSON, so every
 *  field is validated rather than trusted. A missing or malformed report
 *  can never leave `attention` set without content (the badge would open
 *  an empty dialog, or `result.failures` would throw on render); a v1
 *  payload (the dismissal only) hydrates with the new fields at their
 *  defaults; a dismissal always wins over a stale attention flag, the
 *  store's own invariant (a dismissed modal has no badge). */
function normalizePersisted(persisted: unknown): PersistedLegacyArchiveCleanupState {
  const p = typeof persisted === 'object' && persisted !== null
    ? (persisted as Record<string, unknown>)
    : {}
  const result = isLegacyArchiveCleanupResult(p.result) ? p.result : null
  const dismissed = p.dismissed === true
  return {
    dismissed,
    attention: !dismissed && p.attention === true && result !== null,
    result,
  }
}

export const useLegacyArchiveCleanupStore = create<LegacyArchiveCleanupState & LegacyArchiveCleanupActions>()(
  persist(
    (set, get) => ({
      dismissed: false,
      attention: false,
      phase: 'idle',
      candidates: 0,
      result: null,
      error: null,

      pullStatus: async () => {
        try {
          const status = await getLegacyArchiveStatus()
          // Only a fresh, dismissal-free, untouched state opens the modal:
          // a replayed backend:ready must not re-open over a run in flight
          // or a result the user is still reading, a dismissal is final for
          // this machine profile, and a failed run's attention hands the
          // re-entry to the badge instead of the startup pull.
          if (
            status.candidates > 0 &&
            !get().dismissed &&
            !get().attention &&
            get().phase === 'idle'
          ) {
            set({ phase: 'open', candidates: status.candidates })
          }
        } catch (err) {
          logger.error('Failed to load the legacy archive cleanup status:', err)
        }
      },

      confirmCleanup: async () => {
        const { phase } = get()
        // 'done' is the result view's retry: a failed run's report stays
        // reachable from the badge, and a re-run is what settles it.
        if (phase !== 'open' && phase !== 'error' && phase !== 'done') return
        set({ phase: 'running' })
        try {
          const result = await runLegacyArchiveCleanup()
          // A failed run raises the attention (the badge takes over from
          // the startup pull); a clean run settles it.
          set({ phase: 'done', result, error: null, attention: result.failed > 0 })
        } catch (err) {
          // The refusal (a concurrent run's "already running", or a sweep
          // failure) is surfaced in the modal for an in-place retry — no
          // log here, the single diagnostic is the visible error itself.
          set({ phase: 'error', error: err instanceof Error ? err.message : String(err) })
        }
      },

      openResult: () => {
        const { attention, result, phase } = get()
        if (!attention || result === null || phase !== 'idle') return
        set({ phase: 'done' })
      },

      close: (neverAgain) => set((s) => {
        const dismissed = s.dismissed || neverAgain
        // A dismissal lowers the attention with it — the badge and the
        // modal both go away for good; a plain close keeps a failed run's
        // report reachable from the badge.
        const attention = dismissed ? false : s.attention
        return {
          phase: 'idle',
          candidates: 0,
          error: null,
          dismissed,
          attention,
          result: attention ? s.result : null,
        }
      }),
    }),
    {
      name: STORAGE_KEY,
      version: PERSISTED_VERSION,
      // Runs only for a payload of another version (zustand skips it
      // otherwise): the normalized slice is written back at the current
      // version, so a v1 payload upgrades on first load.
      migrate: (persistedState) => normalizePersisted(persistedState),
      // Runs on every hydration, whatever the version — the validation
      // lives here, spread over the defaults so the slice is always whole.
      merge: (persistedState, currentState) => ({
        ...currentState,
        ...normalizePersisted(persistedState),
      }),
      partialize: (state) => ({
        dismissed: state.dismissed,
        attention: state.attention,
        // The report is persisted only as the badge's content; a clean
        // run's report is transient (it leaves with the close).
        result: state.attention ? state.result : null,
      }),
    },
  ),
)
