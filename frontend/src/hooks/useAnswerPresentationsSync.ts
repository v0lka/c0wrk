// Answer-presentations sync (ADR-154) — owns every refetch trigger of the
// answerPresentationsStore, the usePromptSuggestionsSync pattern applied to
// the presentation slot. Mount once where the active session is known (the
// ChatArea surface — the owner of the final-assistant-message card):
//
//   1. the gate read — the `answer_presentation.enabled` OWN flag through
//      GetConfig, once (fail-closed false; a failed read leaves it unloaded
//      so a remount retries). The EFFECTIVE gate is the conjunction with the
//      experimental master switch, composed by consumers;
//   2. session switch — the store's load effect refires on the identity
//      change; a null session (switch to none, deletion of the active
//      session, chat teardown) resets the slot. Deleting a NON-active
//      session never touched the slot, so it needs no extra handling;
//   3. the session-scoped `answer_presentation` event — the backend has
//      just atomically replaced the (session, task) row after an automatic
//      or manual pass.
//
// The event handler REFETCHES (GetAnswerPresentation) instead of applying
// the payload: the event carries the FULL row, but the RPC is the single
// authority on which row is latest for the session (a manual pass and its
// announcement event can interleave with a switch) — the same discipline the
// prompt-suggestions sync keeps. The subscription is scoped to the active
// session; an event for another session is a no-op by construction.

import { useEffect, useRef } from 'react'
import { onSessionEvent, reportDroppedEvent } from '@/api/runtime'
import { isAnswerPresentationData } from '@/types/events'
import { getConfig } from '@/api/config'
import { useAnswerPresentationsStore } from '@/stores/answerPresentationsStore'
import { logger } from '@/lib/logger'

/**
 * @param sessionId the active session whose presentation slot the hook owns.
 * @param finalAssistantId the transcript's final top-level assistant message
 *  id (ChatArea computes it from the display item tree). The slot's row must
 *  belong to the FINAL answer's task: when a NEW final assistant message
 *  lands, the row in the slot belongs to the previous message's task by
 *  construction — the hook clears it, and the new task's row (when its pass
 *  runs) lands through the `answer_presentation` event refetch. The initial
 *  mount value does NOT count as a change (a remount keeps the correlated
 *  row; the load effect refetches it anyway).
 */
export function useAnswerPresentationsSync(
  sessionId: string | null,
  finalAssistantId: string | null,
): void {
  // 1. The gate read: the own flag, once per loaded flag. The store's
  // gateLoaded marker makes this idempotent across remounts (tab switches,
  // mode flips) — only a FAILED read retries, and it retries fail-closed.
  useEffect(() => {
    if (useAnswerPresentationsStore.getState().gateLoaded) return
    void getConfig()
      .then((cfg) => {
        // Absent block = OFF (the plain-bool backend default — the
        // conservative default for a new executable-content surface).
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

  // 2. Refetch on session change; reset with no active session (switch to
  // none, deletion of the active session, chat teardown).
  useEffect(() => {
    if (!sessionId) {
      useAnswerPresentationsStore.getState().reset()
      return
    }
    void useAnswerPresentationsStore.getState().load(sessionId)
  }, [sessionId])

  // 2.5. The final-message identity change: clear the slot's row (it belongs
  // to the previous message's task). Mount does not count as a change; a
  // session switch that changes the id in the same commit is harmless — the
  // load effect's skeleton already cleared the row, and this clear only
  // additionally supersedes in-flight manual passes for the outgoing
  // session. load() publishes its sessionId synchronously before awaiting,
  // so the store's remembered session this handler refetches through is
  // always the one the load effect installed for THIS session.
  const seenFinalIdRef = useRef<string | null | undefined>(undefined)
  useEffect(() => {
    if (seenFinalIdRef.current === undefined) {
      seenFinalIdRef.current = finalAssistantId
      return
    }
    if (seenFinalIdRef.current === finalAssistantId) return
    seenFinalIdRef.current = finalAssistantId
    useAnswerPresentationsStore.getState().clearRow()
  }, [finalAssistantId])

  // 3. Refetch on the fresh-row event. load() publishes its sessionId
  // synchronously before awaiting, so the store's remembered session this
  // handler refetches through is always the one the load effect installed
  // for THIS session.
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
