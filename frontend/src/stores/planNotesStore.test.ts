import { beforeEach, describe, expect, it } from 'vitest'
import { notesOrdered, planNotesForPath, usePlanNotesStore, type PlanNoteField } from './planNotesStore'

const state = usePlanNotesStore.getState
const path = 'plan-a.md'
const notes = () => planNotesForPath(state(), path).notes
const add = (stepId: string, field: PlanNoteField = 'whole_step', text = stepId, quote?: string) => {
  state().addNote(path, { stepId, field, text, quote })
  const saved = notes()
  return saved[saved.length - 1]!
}

describe('planNotesStore', () => {
  beforeEach(() => {
    usePlanNotesStore.setState({ reviews: new Map() })
  })

  it('edits only the matching plan and preserves note identity, quote and order', () => {
    const note = add('s1', 'what', 'first', '  quoted\ntext  ')
    const second = add('s2')
    state().updateNote('plan-b.md', note.id, 'other plan')
    state().updateNote('plan-a.md', note.id, ' ')
    expect(notes()).toEqual([note, second])
    state().updateNote('plan-a.md', note.id, ' edited ')
    expect(notes()).toEqual([{ ...note, text: 'edited' }, second])
  })

  it('removes a note without renumbering the remaining or future notes', () => {
    const first = add('s1')
    const second = add('s2')
    state().removeNote(path, first.id)
    state().removeNote(path, 'missing')
    const third = add('s3')
    expect(notes()).toEqual([second, third])
    expect([second.index, third.index]).toEqual([1, 2])
    expect(second).not.toHaveProperty('quote')
  })

  it('clears only the resolved review when two plans have notes', () => {
    const first = add('s1')
    const otherPath = 'plan-b.md'
    state().addNote(otherPath, { stepId: 's2', field: 'whole_step', text: 'other' })
    state().clearForPlan(otherPath)
    expect(notes()).toEqual([first])
    expect(state().reviews.has(otherPath)).toBe(false)
    state().clearForPlan(path)
    expect(state().reviews.size).toBe(0)
  })

  it('orders feedback by step, field and insertion without mutating the notes', () => {
    add('s2', 'what', 'second step')
    add('s1', 'how', 'how')
    add('s1', 'what', 'first what')
    add('missing')
    add('s1', 'what', 'second what')
    const input = notes()
    const snapshot = [...input]
    expect(notesOrdered(input, ['s1', 's2']).map((note) => note.text))
      .toEqual(['first what', 'second what', 'how', 'second step', 'missing'])
    expect(input).toEqual(snapshot)
  })
})
