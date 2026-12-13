import { createContext, useContext } from 'react'

/**
 * Identifies the FINAL assistant message — the session's last top-level
 * assistant item, the message the latest answer presentation belongs to
 * (the store's row is the session's newest pass, keyed to the newest
 * finished task = the final answer).
 *
 * Provided by ChatArea (the transcript's owner — the ONLY surface that
 * computes it from the top-level item tree). AssistantMessage consumes it
 * and renders the presentation surface when its own message id matches, so:
 *
 * - nested renders (PlanStepBlock / SubAgentBlock / TurnWorkBlock) never
 *   match: their items are step-scoped children, never the top-level final
 *   message;
 * - bookmark tooltip previews (ChatMessageRenderer with bookmarkable=false)
 *   are excluded through the BookmarkableContext gate the card also checks
 *   — a preview must never mount the artifact chrome or its iframe.
 *
 * Kept in its own file (not alongside components) so the component files
 * only export components and fast-refresh keeps working
 * (the BookmarkableContext precedent).
 */
export interface AnswerPresentationTarget {
  /** The session the final message belongs to (null = no session). */
  readonly sessionId: string | null
  /** The final assistant message id (null = no assistant message). */
  readonly finalAssistantId: string | null
}

export const AnswerPresentationTargetContext = createContext<AnswerPresentationTarget | null>(null)

/** The active transcript's presentation target (null outside the transcript). */
export function useAnswerPresentationTarget(): AnswerPresentationTarget | null {
  return useContext(AnswerPresentationTargetContext)
}
