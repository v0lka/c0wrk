// Project archive/unarchive actions (ADR-169 D1) — the single frontend path
// for the ArchiveProject toggle RPC, shared by the project selector's row
// actions and the archived-project read-only banner.
//
// The backend flips the flag from a fresh row read, so `archiveProject` is a
// toggle: the same RPC archives and unarchives. Both directions pair with a
// `project:archived {id, archived}` event (consumed by useProjectLoader) and
// a `sessions:changed` emission; the direct store update below and the event
// handler apply the same idempotent delta.
//
// Archiving is the destructive sweep (worktree release gate, session
// eviction, ProjectDir artifact purge) — the CALLER owns the confirmation
// dialog; this hook only executes and surfaces failures. Unarchiving is the
// flag flip and never asks (mirroring the session restore gesture).

import { useCallback } from 'react'
import { archiveProject } from '@/api/projects'
import { listSessions } from '@/api/sessions'
import { emit } from '@/api/runtime'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useProjectSwitchState } from '@/hooks/useProjectSwitchState'
import {
  issueSessionListFetch,
  isSessionListFetchCurrent,
  releaseSessionListFetch,
} from '@/hooks/useSessionLoader'
import { logger } from '@/lib/logger'

export interface ProjectArchiveActions {
  /** Archive a project. The caller has ALREADY confirmed (honest destructive
   *  copy); a failure (e.g. the managed-worktree release gate refusing while
   *  tree-owning sessions are live) surfaces through the app-wide
   *  runtime_error toast carrying the backend's verbatim reason, and the
   *  gesture stays retryable. */
  archive: (id: string, name: string) => Promise<void>
  /** Unarchive a project — non-destructive, never asks. When the unarchived
   *  project is the one the user is looking at, re-establishes the backend's
   *  active-project state (cleared when it was archived) through the
   *  idempotent reconcile switch, then re-reads and applies the session
   *  list — repopulation is guaranteed by the gesture itself instead of
   *  being left to the `sessions:changed` debounce racing the switch. */
  unarchive: (id: string) => Promise<void>
}

export function useProjectArchiveActions(): ProjectArchiveActions {
  const switchProjectWithState = useProjectSwitchState()

  const archive = useCallback(async (id: string, name: string): Promise<void> => {
    try {
      await archiveProject(id)
      useProjectStore.getState().updateProject(id, { archived: true })
    } catch (error) {
      // Visible failure (the dead-click pattern of attemptDelete in
      // useSessionActions): the worktree release gate's refusal names the
      // blocking state verbatim and the click must not feel dead — a bare
      // console log leaves the project listed with no feedback.
      const message = error instanceof Error ? error.message : String(error)
      emit('runtime_error', {
        id: crypto.randomUUID(),
        message: `Failed to archive "${name}": ${message}`,
      })
      logger.error('Failed to archive project:', error)
    }
  }, [])

  const unarchive = useCallback(
    async (id: string): Promise<void> => {
      try {
        await archiveProject(id)
      } catch (error) {
        const message = error instanceof Error ? error.message : String(error)
        emit('runtime_error', {
          id: crypto.randomUUID(),
          message: `Failed to unarchive project: ${message}`,
        })
        logger.error('Failed to unarchive project:', error)
        return
      }
      useProjectStore.getState().updateProject(id, { archived: false })
      // Reconcile ONLY for the project the user is looking at: archiving the
      // active project cleared the BACKEND's active marker while the
      // frontend kept its (read-only) view, so unarchiving must put the
      // backend back on it. switchProjectWithState takes the already-active
      // light path — the idempotent SwitchProject RPC — which restores the
      // backend marker without tearing the (already correct) frontend state
      // down; no UI flash. Unarchiving a non-active project (an ARCHIVED
      // section row) needs nothing: the next switch into it loads fresh.
      if (useProjectStore.getState().activeProjectId === id) {
        try {
          await switchProjectWithState(id)
        } catch (error) {
          logger.error('Failed to re-activate the unarchived project:', error)
          emit('runtime_error', {
            id: crypto.randomUUID(),
            message: 'Project unarchived, but re-opening it failed — select it in the project list to load it.',
          })
          return
        }
        // GUARANTEED session-list repopulation (ADR-169 D1: "lists ... return
        // exactly as they were"). The reconcile switch took the light path,
        // which by design reloads nothing, and the paired `sessions:changed`
        // re-read (a 250 ms trailing debounce) serves the BACKEND's active
        // project: when it fires before the switch chain restored the
        // backend marker, it applies the empty state — and no later trigger
        // reloads, leaving the sidebar empty for a live project. So re-read
        // and apply the list HERE, after the switch resolved. The re-read
        // rides the shared fetch-generation discipline (useSessionLoader):
        // a result whose generation was superseded is dropped, an older
        // in-flight re-read can never clobber this one, and a concurrent
        // switch away owns the store instead (its own activation loads the
        // destination list).
        const fetchId = issueSessionListFetch()
        try {
          const sessions = await listSessions()
          if (isSessionListFetchCurrent(fetchId) && useProjectStore.getState().activeProjectId === id) {
            useSessionStore.getState().setSessions(sessions)
          }
        } catch (error) {
          // The unarchive itself succeeded — this is a repair read, not the
          // gesture. Release the generation so the failure cannot poison an
          // in-flight good fetch (CS #26); the next sessions:changed event
          // or project switch repopulates.
          releaseSessionListFetch(fetchId)
          logger.warn('Failed to re-read the session list after unarchive:', error)
        }
      }
    },
    [switchProjectWithState],
  )

  return { archive, unarchive }
}
