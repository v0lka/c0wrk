// legacyArchiveCleanupStore — the state machine of the startup consent
// modal for the legacy archive cleanup (ADR-170, amending ADR-169 D7): the
// opt-in bulk sweep over sessions archived under the old semantics. The
// backend never starts the sweep on its own; this store drives the whole
// frontend half — the status pull (hooks/useLegacyArchiveCleanup), the
// modal's phases, and the run orchestration.
//
// A store rather than hook-local state for the same reason as
// exitGuardStore: the app-phase remounts (splash → waiting_ready → main)
// would drop hook-local state, and the modal must survive them — the status
// pull starts on mount (splash phase) while the dialog renders only in the
// main phase. The "don't show again" dismissal is persisted to localStorage
// (the soundStore/themeStore convention — a desktop UX preference that does
// not belong in the backend config.yaml; the backend never reads it, and
// without the explicit run RPC nothing is ever deleted). Cataloged in
// specs/domains/frontend/stores.md.

import { create } from 'zustand'
import { persist } from 'zustand/middleware'
import {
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
  /** The modal's current phase. */
  phase: LegacyArchiveCleanupPhase
  /** Candidates from the last status pull — the count the consent copy
   *  names. Meaningful while the modal is visible. */
  candidates: number
  /** The completed run's report (phase 'done'). */
  result: LegacyArchiveCleanupResult | null
  /** The refused/failed run's error message (phase 'error'). */
  error: string | null
}

interface LegacyArchiveCleanupActions {
  /** Pull the pure status scan and open the consent modal when there is
   *  work and the user has not dismissed it. Fail-soft: a failed pull logs
   *  one Error diagnostic and leaves the modal closed — the
   *  `backend:ready` retry covers the startup race, and a permanently
   *  failing RPC surfaces through its own log, not a broken startup. */
  pullStatus: () => Promise<void>
  /** Run the consented cleanup (the modal's confirm). From 'open' or the
   *  retryable 'error' phase only; the buttons are disabled while the RPC
   *  is in flight. */
  confirmCleanup: () => Promise<void>
  /** Close the modal and reset the transient state. `neverAgain` (the
   *  checkbox) persists the dismissal; a plain close leaves the modal to
   *  re-offer itself on the next launch while candidates > 0. */
  close: (neverAgain: boolean) => void
}

/** Storage key mirrors the persisted-store convention (c0wrk-*). */
const STORAGE_KEY = 'c0wrk-legacy-archive-cleanup-dismissed'

export const useLegacyArchiveCleanupStore = create<LegacyArchiveCleanupState & LegacyArchiveCleanupActions>()(
  persist(
    (set, get) => ({
      dismissed: false,
      phase: 'idle',
      candidates: 0,
      result: null,
      error: null,

      pullStatus: async () => {
        try {
          const status = await getLegacyArchiveStatus()
          // Only a fresh, dismissed-free, untouched state opens the modal:
          // a replayed backend:ready must not re-open over a run in flight
          // or a result the user is still reading, and a dismissal is
          // final for this machine profile.
          if (
            status.candidates > 0 &&
            !get().dismissed &&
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
        if (phase !== 'open' && phase !== 'error') return
        set({ phase: 'running' })
        try {
          const result = await runLegacyArchiveCleanup()
          set({ phase: 'done', result, error: null })
        } catch (err) {
          // The refusal (a concurrent run's "already running", or a sweep
          // failure) is surfaced in the modal for an in-place retry — no
          // log here, the single diagnostic is the visible error itself.
          set({ phase: 'error', error: err instanceof Error ? err.message : String(err) })
        }
      },

      close: (neverAgain) => set((s) => ({
        phase: 'idle',
        candidates: 0,
        result: null,
        error: null,
        dismissed: s.dismissed || neverAgain,
      })),
    }),
    {
      name: STORAGE_KEY,
      version: 1,
      // Bump version and implement migration when adding/removing/renaming persisted fields.
      migrate: (persistedState, _version) => persistedState,
      partialize: (state) => ({ dismissed: state.dismissed }),
    },
  ),
)
