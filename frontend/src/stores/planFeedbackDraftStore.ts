import { create } from 'zustand'

/**
 * Unsent Request Changes text, keyed by the plan review's `request_id`.
 *
 * Switching chats unmounts the plan review card, so the text cannot live in
 * the component. An entry exists while the form is open, even when it is
 * empty; cancelling the form or settling the review removes it. In memory
 * only, like the plan notes sent along with the text.
 */
interface PlanFeedbackDraftState {
  drafts: ReadonlyMap<string, string>
  setDraft: (requestId: string, text: string) => void
  clearDraft: (requestId: string | undefined) => void
}

export const usePlanFeedbackDraftStore = create<PlanFeedbackDraftState>()((set) => ({
  drafts: new Map(),

  setDraft: (requestId, text) =>
    set((state) => ({ drafts: new Map(state.drafts).set(requestId, text) })),

  clearDraft: (requestId) =>
    set((state) => {
      if (!requestId || !state.drafts.has(requestId)) return state
      const drafts = new Map(state.drafts)
      drafts.delete(requestId)
      return { drafts }
    }),
}))
