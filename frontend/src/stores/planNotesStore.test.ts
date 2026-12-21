import { beforeEach, describe, expect, it } from 'vitest'
import { notesOrdered, usePlanNotesStore, type PlanNoteField } from './planNotesStore'

const state = usePlanNotesStore.getState
const add = (stepId: string, field: PlanNoteField = 'whole_step', text = stepId, quote?: string) =>
  state().addNote({ stepId, field, text, quote })

describe('planNotesStore', () => {
  beforeEach(() => {
    state().setPlanPath(null)
    state().setPlanPath('plan-a.md')
  })

  it('edits only the matching plan and preserves note identity, quote and order', () => {
    const note = add('s1', 'what', 'first', '  quoted\ntext  ')
    const second = add('s2')
    state().updateNote('plan-b.md', note.id, 'other plan')
    state().updateNote('plan-a.md', note.id, ' ')
    expect(state().notes).toEqual([note, second])
    state().updateNote('plan-a.md', note.id, ' edited ')
    expect(state().notes).toEqual([{ ...note, text: 'edited' }, second])
  })

  it('removes a note without renumbering the remaining or future notes', () => {
    const first = add('s1')
    const second = add('s2')
    state().removeNote(first.id)
    state().removeNote('missing')
    const third = add('s3')
    expect(state().notes).toEqual([second, third])
    expect([second.index, third.index]).toEqual([1, 2])
    expect(second).not.toHaveProperty('quote')
  })

  it('retains notes on the same path and clears them only for the matching review', () => {
    const first = add('s1')
    state().setPlanPath('plan-a.md')
    state().clearForPlanIf('plan-b.md')
    expect(state().notes).toEqual([first])
    state().clearForPlanIf('plan-a.md')
    expect(state()).toMatchObject({ planPath: null, notes: [], nextIndex: 0 })
  })

  it('starts fresh when opening another plan or resetting the path', () => {
    add('s1')
    state().setPlanPath('plan-b.md')
    expect(state().notes).toEqual([])
    expect(add('s2').index).toBe(0)
    state().setPlanPath(null)
    expect(state()).toMatchObject({ planPath: null, notes: [], nextIndex: 0 })
  })

  it('orders feedback by step, field and insertion without mutating the notes', () => {
    add('s2', 'what', 'second step')
    add('s1', 'how', 'how')
    add('s1', 'what', 'first what')
    add('missing')
    add('s1', 'what', 'second what')
    const input = state().notes
    const snapshot = [...input]
    expect(notesOrdered(input, ['s1', 's2']).map((note) => note.text))
      .toEqual(['first what', 'second what', 'how', 'second step', 'missing'])
    expect(input).toEqual(snapshot)
  })
})
