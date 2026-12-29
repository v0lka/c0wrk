// assemblePlanFeedback — the agreed plan-review feedback template.
// These tests pin the exact output shape: the counter first line, the
// verbatim General remark block (omitted when blank), the Notes list with
// per-entry `step / field — quote|no quote` headers, single-line soft-capped
// quotes, notesOrdered order and whole_step labeling.
import { describe, expect, it } from 'vitest'

import { assemblePlanFeedback, FEEDBACK_QUOTE_SOFT_CAP, normalizeQuote } from './planFeedback'
import type { PlanNote, PlanNoteField } from '@/stores/planNotesStore'

// Two explicit-id steps, the shape declare_plan publishes.
const PLAN = [
  '# Step 1 (s1): First',
  '',
  '**What**: a',
  '',
  '**Where**: b',
  '',
  '**How**: c',
  '',
  '**Acceptance Criteria**: d',
  '',
  '# Step 2 (s2): Second',
  '',
  '**What**: x',
  '',
  '**Where**: y',
  '',
  '**How**: z',
  '',
  '**Acceptance Criteria**: w',
  '',
].join('\n')

let seq = 0
function note(stepId: string, field: PlanNoteField, text: string, quote?: string): PlanNote {
  return {
    id: `n-${seq++}`,
    stepId,
    field,
    text,
    index: seq - 1,
    ...(quote !== undefined ? { quote } : {}),
  }
}

describe('assemblePlanFeedback — no notes (verbatim passthrough)', () => {
  it('returns the textarea text byte-for-byte when no notes exist', () => {
    const text = 'Ship it with one change:\n\n- also run the linter\n'
    expect(assemblePlanFeedback(PLAN, [], text)).toBe(text)
  })

  it('passes an empty textarea through as an empty string', () => {
    expect(assemblePlanFeedback(PLAN, [], '')).toBe('')
  })
})

describe('assemblePlanFeedback — notes only (no General remark block)', () => {
  it('omits the General remark block and states the plain count', () => {
    const notes = [note('s1', 'how', 'Add tests', 'the button')]
    expect(assemblePlanFeedback(PLAN, notes, '   ')).toBe(
      [
        'Plan review feedback: 1 note',
        '',
        'Notes:',
        '- s1 / How — quote: «the button»',
        '  Add tests',
      ].join('\n'),
    )
  })

  it('counts notes in the counter line (plural form)', () => {
    const notes = [note('s1', 'what', 'a'), note('s2', 'what', 'b')]
    const out = assemblePlanFeedback(PLAN, notes, '')
    expect(out).toContain('Plan review feedback: 2 notes')
    expect(out).not.toContain('General remark')
  })
})

describe('assemblePlanFeedback — full template', () => {
  it('matches the agreed template exactly: counter, remark, ordered notes', () => {
    // Insertion order is deliberately scrambled; the output order must follow
    // notesOrdered (step position → whole_step → fields → insertion index;
    // unknown steps last, among themselves by field order then insertion).
    const notes = [
      note('s2', 'what', 'Tighten the fragment', 'inline fragment'),
      note('s1', 'how', 'Add tests'),
      note('s1', 'whole_step', 'Step-level remark', 'Step 1: First'),
      note('s9', 'what', 'Unknown step note'),
      note('s10', 'whole_step', 'Unknown step-level'),
    ]
    expect(assemblePlanFeedback(PLAN, notes, 'Please reconsider the order')).toBe(
      [
        'Plan review feedback: 5 notes + general remark',
        '',
        'General remark:',
        'Please reconsider the order',
        '',
        'Notes:',
        '- s1 / whole_step — quote: «Step 1: First»',
        '  Step-level remark',
        '- s1 / How — no quote',
        '  Add tests',
        '- s2 / What — quote: «inline fragment»',
        '  Tighten the fragment',
        '- s10 / whole_step — no quote [stale anchor: step not in the published plan]',
        '  Unknown step-level',
        '- s9 / What — no quote [stale anchor: step not in the published plan]',
        '  Unknown step note',
      ].join('\n'),
    )
  })

  it('keeps the general remark text verbatim (no trimming)', () => {
    const notes = [note('s1', 'what', 'a')]
    const out = assemblePlanFeedback(PLAN, notes, '  padded remark  ')
    expect(out).toContain('General remark:\n  padded remark  ')
  })

  it('indents multi-line note text inside its list entry', () => {
    const notes = [note('s1', 'what', 'first line\nsecond line\n\nfourth line')]
    expect(assemblePlanFeedback(PLAN, notes, '')).toBe(
      [
        'Plan review feedback: 1 note',
        '',
        'Notes:',
        '- s1 / What — no quote',
        '  first line',
        '  second line',
        '  ',
        '  fourth line',
      ].join('\n'),
    )
  })
})

describe('assemblePlanFeedback — field labels', () => {
  it('labels every note field, with whole_step for step-level notes', () => {
    const notes = [
      note('s1', 'whole_step', 'w'),
      note('s1', 'what', 'a'),
      note('s1', 'where', 'b'),
      note('s1', 'how', 'c'),
      note('s1', 'acceptance_criteria', 'd'),
    ]
    const out = assemblePlanFeedback(PLAN, notes, '')
    expect(out).toContain('- s1 / whole_step — no quote')
    expect(out).toContain('- s1 / What — no quote')
    expect(out).toContain('- s1 / Where — no quote')
    expect(out).toContain('- s1 / How — no quote')
    expect(out).toContain('- s1 / Acceptance Criteria — no quote')
  })
})

describe('assemblePlanFeedback — quote normalization', () => {
  it('collapses multi-line quotes to a single line', () => {
    expect(normalizeQuote('line one\nline two  three\r\nfour')).toBe('line one line two three four')
  })

  it('truncates quotes beyond the soft cap and appends an ellipsis', () => {
    const long = 'x'.repeat(FEEDBACK_QUOTE_SOFT_CAP + 50)
    const out = assemblePlanFeedback(PLAN, [note('s1', 'what', 'a', long)], '')
    expect(out).toContain(`- s1 / What — quote: «${'x'.repeat(FEEDBACK_QUOTE_SOFT_CAP)}…»`)
    expect(out).not.toContain('x'.repeat(FEEDBACK_QUOTE_SOFT_CAP + 1))
  })

  it('keeps a quote at exactly the soft cap unchanged', () => {
    const exact = 'y'.repeat(FEEDBACK_QUOTE_SOFT_CAP)
    expect(normalizeQuote(exact)).toBe(exact)
  })

  it('treats a whitespace-only quote as no quote', () => {
    const out = assemblePlanFeedback(PLAN, [note('s1', 'what', 'a', '  \n\t ')], '')
    expect(out).toContain('- s1 / What — no quote')
    expect(out).not.toContain('quote: «')
  })

  it('omits the quote key path entirely for quote-less notes', () => {
    const out = assemblePlanFeedback(PLAN, [note('s2', 'whole_step', 'step note')], '')
    expect(out).toContain('- s2 / whole_step — no quote')
    expect(out).not.toContain('quote:')
  })
})

describe('assemblePlanFeedback — ordering', () => {
  it('falls back to positional step keys for id-less plans', () => {
    const plan = [
      '# Step 1: One',
      '',
      '**What**: a',
      '',
      '**Where**: b',
      '',
      '**How**: c',
      '',
      '**Acceptance Criteria**: d',
    ].join('\n')
    const notes = [note('step-2', 'what', 'second step'), note('step-1', 'what', 'first step')]
    const out = assemblePlanFeedback(plan, notes, '')
    expect(out.indexOf('first step')).toBeGreaterThan(-1)
    expect(out.indexOf('first step')).toBeLessThan(out.indexOf('second step'))
    expect(out).toContain('- step-1 / What — no quote')
    expect(out).toContain('- step-2 / What — no quote')
  })

  it('marks a note whose step is absent from the published plan as a stale anchor (it sorts last and says so)', () => {
    // The card's metadata snapshot is the step corpus; notes anchor to step
    // ids the LIVE editor resolved — a plan rewritten between publication
    // and review leaves orphaned ids the corpus cannot place.
    const plan = [
      '# Step 1 (s1): One',
      '',
      '**What**: a',
    ].join('\n')
    const notes = [note('s1', 'what', 'kept step'), note('s9', 'how', 'removed step')]
    const out = assemblePlanFeedback(plan, notes, '')
    // The known step keeps its plain header; the orphan gets the marker and
    // sorts after every placed note.
    expect(out).toContain('- s1 / What — no quote')
    expect(out).toContain('- s9 / How — no quote [stale anchor: step not in the published plan]')
    expect(out.indexOf('removed step')).toBeGreaterThan(out.indexOf('kept step'))
  })
})
