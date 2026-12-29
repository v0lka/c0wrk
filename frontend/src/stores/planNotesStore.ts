import { create } from 'zustand'

/** The part of a plan step targeted by a review note. */
export type PlanNoteField =
  | 'what' // What to do.
  | 'where' // Where changes belong.
  | 'how' // How to implement the step.
  | 'acceptance_criteria' // How to verify the step.
  | 'whole_step' // The step as a whole.

export const PLAN_NOTE_FIELD_ORDER: Readonly<Record<PlanNoteField, number>> = {
  whole_step: 0,
  what: 1,
  where: 2,
  how: 3,
  acceptance_criteria: 4,
}

/** One reviewer note anchored to a plan step (or one of its fields). */
export interface PlanNote {
  /** Store-generated id, unique among the notes of the current plan. */
  id: string
  /** The step the note anchors to (the caller's canonical step key). */
  stepId: string
  /** The step field the note targets; `whole_step` targets the step itself. */
  field: PlanNoteField
  /**
   * The quoted plan snippet the note anchors to, stored VERBATIM — quote
   * normalization lives in the feedback builder, not here.
   */
  quote?: string
  /** The reviewer's note text. */
  text: string
  /** Insertion index — monotonic per review session; defines addition order. */
  index: number
}

export type NewPlanNote = Omit<PlanNote, 'id' | 'index'>

interface PlanNotes {
  notes: PlanNote[]
  nextIndex: number
  editor: symbol | undefined
}

interface PlanNotesState {
  reviews: ReadonlyMap<string, PlanNotes>
  addNote: (path: string, input: NewPlanNote) => void
  updateNote: (path: string, id: string, text: string) => void
  removeNote: (path: string, id: string) => void
  beginEdit: (path: string, owner: symbol) => void
  endEdit: (path: string, owner: symbol) => void
  clearForPlan: (path: string | undefined) => void
}

/**
 * Feedback-assembly order: step position in the plan → field order
 * (whole_step → What → Where → How → AC) → insertion index. Notes whose
 * stepId is absent from `stepOrder` sort after all known steps, among
 * themselves by field order then insertion index. Never mutates `notes`.
 */
export function notesOrdered(notes: readonly PlanNote[], stepOrder: readonly string[]): PlanNote[] {
  const stepRank = (stepId: string): number => {
    const at = stepOrder.indexOf(stepId)
    return at === -1 ? Number.MAX_SAFE_INTEGER : at
  }
  const fieldRank = (field: PlanNoteField): number => PLAN_NOTE_FIELD_ORDER[field] ?? 0
  return [...notes].sort((a, b) => {
    const byStep = stepRank(a.stepId) - stepRank(b.stepId)
    if (byStep !== 0) return byStep
    const byField = fieldRank(a.field) - fieldRank(b.field)
    if (byField !== 0) return byField
    return a.index - b.index
  })
}

const EMPTY_REVIEW: PlanNotes = { notes: [], nextIndex: 0, editor: undefined }

export function planNotesForPath(state: PlanNotesState, path: string | undefined): PlanNotes {
  return (path && state.reviews.get(path)) || EMPTY_REVIEW
}

export function usePlanNotes(path: string | undefined): PlanNotes {
  return usePlanNotesStore((state) => planNotesForPath(state, path))
}

export const usePlanNotesStore = create<PlanNotesState>()((set) => {
  const update = (path: string, change: (review: PlanNotes) => PlanNotes) =>
    set((state) => {
      const review = planNotesForPath(state, path)
      const next = change(review)
      if (next === review) return state
      return { reviews: new Map(state.reviews).set(path, next) }
    })

  return {
    reviews: new Map(),

    addNote: (path, input) =>
      update(path, (review) => {
        const index = review.nextIndex
        const { quote, ...rest } = input
        const note = { ...rest, ...(quote === undefined ? {} : { quote }), id: `note-${index}`, index }
        return { ...review, notes: [...review.notes, note], nextIndex: index + 1 }
      }),

    updateNote: (path, id, text) =>
      update(path, (review) => {
        const trimmed = text.trim()
        if (!trimmed || !review.notes.some((note) => note.id === id)) return review
        return { ...review, notes: review.notes.map((note) => note.id === id ? { ...note, text: trimmed } : note) }
      }),

    removeNote: (path, id) =>
      update(path, (review) => {
        if (review.editor || !review.notes.some((note) => note.id === id)) return review
        return { ...review, notes: review.notes.filter((note) => note.id !== id) }
      }),

    beginEdit: (path, owner) =>
      update(path, (review) =>
        review.editor || !review.notes.length ? review : { ...review, editor: owner }),

    endEdit: (path, owner) =>
      update(path, (review) =>
        review.editor === owner ? { ...review, editor: undefined } : review),

    clearForPlan: (path) =>
      set((state) => {
        if (!path || !state.reviews.has(path)) return state
        const reviews = new Map(state.reviews)
        reviews.delete(path)
        return { reviews }
      }),
  }
})
