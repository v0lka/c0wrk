import { parsePlanMarkdown, planStepKey } from '@/lib/planParser'
import { notesOrdered, type PlanNote, type PlanNoteField } from '@/stores/planNotesStore'

/** The soft cap of a note quote: longer quotes truncate and gain an ellipsis. */
export const FEEDBACK_QUOTE_SOFT_CAP = 300

const ELLIPSIS = '…'

/** Human-readable label each note field carries in the assembled feedback. */
export const PLAN_NOTE_FIELD_LABELS: Readonly<Record<PlanNoteField, string>> = {
  whole_step: 'whole_step',
  what: 'What',
  where: 'Where',
  how: 'How',
  acceptance_criteria: 'Acceptance Criteria',
}

/**
 * Normalize a quote into the single-line form the feedback carries:
 * whitespace runs (newlines included) collapse to one space, and quotes
 * longer than the soft cap truncate to the cap plus an ellipsis.
 */
export function normalizeQuote(quote: string): string {
  const singleLine = quote.replace(/\s+/g, ' ').trim()
  if (singleLine.length > FEEDBACK_QUOTE_SOFT_CAP) {
    return singleLine.slice(0, FEEDBACK_QUOTE_SOFT_CAP) + ELLIPSIS
  }
  return singleLine
}

/**
 * The step keys the plan editor resolves (explicit `# Step N (id):` id, else
 * the positional fallback), in plan document order — the same order
 * `notesOrdered` expects. Parsing the same markdown the editor renders keeps
 * the assembler's step identity in lockstep with the notes' stepId anchors.
 */
export function stepOrderOf(plan: string): string[] {
  return parsePlanMarkdown(plan).steps.map((step, index) => planStepKey(step, index))
}

/** The `- step / field — quote|no quote` header line of one note entry. */
function noteHeader(note: PlanNote): string {
  const anchor = note.stepId ? `${note.stepId} / ${PLAN_NOTE_FIELD_LABELS[note.field]}` : 'Plan'
  // An empty quote (blank or whitespace-only) is no quote at all — a bare
  // «» would carry no information.
  if (note.quote !== undefined) {
    const normalized = normalizeQuote(note.quote)
    if (normalized !== '') {
      return `- ${anchor} — quote: «${normalized}»`
    }
  }
  return `- ${anchor} — no quote`
}

/**
 * Assemble the feedback text sent with a `request_changes` plan review
 * decision. Pure function of the plan markdown, the collected notes and the
 * general textarea text. See specs/domains/session-lifecycle.md.
 */
export function assemblePlanFeedback(plan: string, notes: readonly PlanNote[], generalText: string): string {
  // No notes → the historical free-form path: the textarea text verbatim
  // (blank stays blank).
  if (notes.length === 0) return generalText

  // Whitespace-only general text is an empty remark — the block is omitted.
  const hasGeneral = generalText.trim().length > 0
  const noteNoun = notes.length === 1 ? 'note' : 'notes'
  // The published plan is the step corpus (the card's metadata snapshot):
  // notes anchor to step ids the editor resolved from the LIVE file, so a
  // step removed or renumbered between publication and review leaves notes
  // whose stepId this corpus cannot place — they sort last and carry a
  // stale-anchor marker, so the Conductor knows the id did not match instead
  // of mistaking it for a typo.
  const stepOrder = stepOrderOf(plan)

  const lines: string[] = [
    hasGeneral
      ? `Plan review feedback: ${notes.length} ${noteNoun} + general remark`
      : `Plan review feedback: ${notes.length} ${noteNoun}`,
  ]
  if (hasGeneral) {
    lines.push('', 'General remark:', generalText)
  }
  lines.push('', 'Notes:')
  for (const note of notesOrdered(notes, stepOrder)) {
    const header =
      note.stepId && !stepOrder.includes(note.stepId)
        ? `${noteHeader(note)} [stale anchor: step not in the published plan]`
        : noteHeader(note)
    lines.push(header)
    // The note text follows verbatim, one indent level in, so multi-line
    // notes stay inside their list entry.
    for (const line of note.text.split('\n')) {
      lines.push(`  ${line}`)
    }
  }
  return lines.join('\n')
}
