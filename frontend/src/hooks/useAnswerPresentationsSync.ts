// Answer-presentations sync (ADR-154, amended by ADR-156) — owns every
// refetch trigger of the answerPresentationsStore. Mount once where the
// active session is known (the ChatArea surface):
//
//   1. the gate read — the `answer_presentation.enabled` OWN flag through
//      GetConfig, once (fail-closed false; a failed read leaves it unloaded
//      so a remount retries). The EFFECTIVE gate is the conjunction with the
//      experimental master switch, composed by consumers;
//   2. session switch — the store's load effect refires on the identity
//      change; a null session resets the store. Deleting a NON-active
//      session never touched the store, so it needs no extra handling;
//   3. the session-scoped `answer_presentation` event — the backend has
//      just atomically replaced one answer's row after a manual pass.
//
// The event handler REFETCHES (GetAnswerPresentations) instead of applying
// the payload: the RPC is the single authority on the session's rows (a
// pass and its announcement event can interleave with a switch). The
// subscription is scoped to the active session; an event for another
// session is a no-op by construction.

import { useEffect } from 'react'
import { onSessionEvent, reportDroppedEvent } from '@/api/runtime'
import { isAnswerPresentationData } from '@/types/events'
import { getConfig } from '@/api/config'
import { useAnswerPresentationsStore } from '@/stores/answerPresentationsStore'
import { logger } from '@/lib/logger'

/**
 * @param sessionId the active session whose presentation rows the hook owns.
 */
export function useAnswerPresentationsSync(sessionId: string | null): void {
  // 1. The gate read: the own flag, once per loaded flag.
  useEffect(() => {
    if (useAnswerPresentationsStore.getState().gateLoaded) return
    void getConfig()
      .then((cfg) => {
        useAnswerPresentationsStore.getState().setGate(
          cfg.answer_presentation?.enabled ?? false,
          true,
        )
      })
      .catch((err) => {
        // Fail closed (the store's default false stands); gateLoaded stays
        // false so a later remount can still recover.
        logger.error('useAnswerPresentationsSync: gate read failed', err)
      })
  }, [])

  // 2. Refetch on session change; reset with no active session.
  useEffect(() => {
    if (!sessionId) {
      useAnswerPresentationsStore.getState().reset()
      return
    }
    void useAnswerPresentationsStore.getState().load(sessionId)
  }, [sessionId])

  // 3. Refetch on the fresh-row event.
  useEffect(() => {
    if (!sessionId) return
    const unsubscribe = onSessionEvent(sessionId, 'answer_presentation', (data) => {
      if (!isAnswerPresentationData(data)) {
        reportDroppedEvent('answer_presentation', data)
        return
      }
      if (data.session_id !== sessionId) return
      void useAnswerPresentationsStore.getState().refetch()
    })
    return unsubscribe
  }, [sessionId])
}
