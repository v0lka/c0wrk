import { useChatStore } from '@/stores/chatStore'
import { useGoalStore } from '@/stores/goalStore'

/**
 * Neutral stale settlement for a goal card whose pending prompt is already
 * dead: the goal decision RPC returned ok=false (backend GoalDecisionResult —
 * no live pending proposal/suggestion for the request_id; its abandonment was
 * broadcast while the card sat unclicked) or an equivalent stale
 * reconciliation ran elsewhere. Records {resolved, stale} with NO decision so
 * the generic resolved branch renders "Dismissed" — the click never reached a
 * live prompt, so no approve/decline is claimed on the user's behalf. One
 * funnel shared by GoalProposalPanel and GoalSuggestionPanel.
 */
export function settleStaleGoalCard(sessionId: string, messageId: string, kind: 'proposal' | 'suggestion'): void {
  // updateMessage merges metadata per key, so request_id etc. survive.
  useChatStore.getState().updateMessage(sessionId, messageId, {
    metadata: { resolved: true, stale: true },
  })
  if (kind === 'proposal') {
    useGoalStore.getState().clearPendingProposal(sessionId)
  } else {
    useGoalStore.getState().clearPendingSuggestion(sessionId)
  }
}
