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

interface PlanNotesState {
  /** The plan currently being reviewed; null when no review is open. */
  planPath: string | null
  /** Notes of the current plan, in insertion order. */
  notes: PlanNote[]
  /** Next insertion index (also the id suffix); resets with the session. */
  nextIndex: number
}

interface PlanNotesActions {
  /**
   * Point the store at a plan. A DIFFERENT path resets the notes and the
   * index counter (a new review session starts clean); the same path is a
   * no-op. Null resets to the empty state.
   */
  setPlanPath: (planPath: string | null) => void
  /** Append a note; returns the stored note (with generated id + index). */
  addNote: (input: NewPlanNote) => PlanNote
  updateNote: (path: string, id: string, text: string) => void
  /** Drop one note by id; a no-op for an unknown id. */
  removeNote: (id: string) => void
  /** Clear notes for the settled plan. See specs/domains/session-lifecycle.md. */
  clearForPlanIf: (planPath: string | null) => void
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

const EMPTY_NOTES: PlanNote[] = []

export function useNotesForPlanCard(cardPlanPath: string | undefined): PlanNote[] {
  return usePlanNotesStore((s) => (s.planPath === cardPlanPath ? s.notes : EMPTY_NOTES))
}

export const usePlanNotesStore = create<PlanNotesState & PlanNotesActions>()((set, get) => ({
  planPath: null,
  notes: [],
  nextIndex: 0,

  setPlanPath: (planPath) =>
    set((s) => {
      if (s.planPath === planPath) return s
      return { planPath, notes: [], nextIndex: 0 }
    }),

  addNote: (input) => {
    const index = get().nextIndex
    const note: PlanNote = {
      id: `note-${index}`,
      stepId: input.stepId,
      field: input.field,
      text: input.text,
      index,
      ...(input.quote !== undefined ? { quote: input.quote } : {}),
    }
    set((s) => ({ notes: [...s.notes, note], nextIndex: index + 1 }))
    return note
  },

  updateNote: (path, id, text) =>
    set((s) => {
      const trimmed = text.trim()
      if (s.planPath !== path || !trimmed || !s.notes.some((note) => note.id === id)) return s
      return { notes: s.notes.map((note) => note.id === id ? { ...note, text: trimmed } : note) }
    }),

  removeNote: (id) =>
    set((s) => {
      const at = s.notes.findIndex((note) => note.id === id)
      if (at === -1) return s
      // Slice-and-splice keeps the surviving notes' indices untouched, so
      // the insertion order (and the sort tiebreak) stays stable.
      const notes = s.notes.slice()
      notes.splice(at, 1)
      return { notes }
    }),

  clearForPlanIf: (planPath) =>
    set((s) => (s.planPath === planPath ? { planPath: null, notes: [], nextIndex: 0 } : s)),
}))
