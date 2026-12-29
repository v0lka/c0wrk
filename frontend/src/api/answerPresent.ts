// Answer-presentation RPC wrappers (ADR-154, amended by ADR-156,
// specs/domains/answer-presentation.md) — the ONLY module that touches the
// desktop App bindings for this subsystem (the component layer never calls
// window.go directly):
//
// - getAnswerPresentations — the restore read path, fail-open (null on any
//   failure: a null must never reject into a render path);
// - generateAnswerPresentation — the manual "Format" / "Reformat" trigger:
//   THROWS on failure (the caller must surface it — the config gate refused,
//   the answer could not be loaded, or the generation pass failed);
// - setAnswerPresentationEnabled — the Settings toggle: THROWS;
// - saveAnswerArtifactHTML — save the composed standalone HTML document to
//   a file through the native save dialog (path or null on cancel);
// - saveAnswerArtifactExport — the sandboxed frame's export handler (the
//   artifact's own export button): the native save dialog + write, path or
//   null on cancel.

import { getApp } from './runtime'
import { runNativeDialog } from './nativeDialog'
import { logger } from '@/lib/logger'
import { isObj } from '@/types/guards'

/** One secondary category assignment (the SECONDARY marker's parsed
 *  record): the category token plus the artifact fragment's section
 *  headings the category owns. The wire carries `sections: null` for an
 *  assignment that pinned no sections (Go's nil slice marshals as null) —
 *  the boundary validator normalizes that to an empty array so the
 *  declared type stays honest. */
export interface AnswerSecondaryCategory {
  /** The category token — the same namespace as the row's primary. */
  readonly category: string
  /** The fragment's section headings this category owns; [] when the
   *  assignment pinned none. */
  readonly sections: readonly string[]
}

/** The persisted presentation row — the wire row GetAnswerPresentations and
 *  the session-scoped `answer_presentation` event share (mirrors
 *  backend/session.AnswerPresentationRecord, which carries
 *  core.AnswerPresentation's fields flat (embedded struct fields are
 *  invisible to the wails bindings generator's nested-type discovery)). */
export interface AnswerPresentationRow {
  /** The row's owning session, verbatim. */
  readonly session_id: string
  /** The final answer this presentation reformats — the id the artifact
   *  route's URL and the chat card's correlation key on. A session's
   *  continuations reuse one task row but each final answer has its own
   *  answer id, so every answer owns its artifact. */
  readonly answer_id: string
  /** ALWAYS set — a decline is the category "prose". */
  readonly category: string
  /** The SECONDARY marker's category→sections assignments; null when the
   *  pass carried none. The boundary parse guarantees the shape at runtime:
   *  a malformed wire value degrades this FIELD to null, never the row. */
  readonly secondary_categories: ReadonlyArray<AnswerSecondaryCategory> | null
  /** "generated" | "declined". */
  readonly status: string
  /** The lint-verified body fragment; '' on decline. */
  readonly html: string
  /** The answer's language (the generation language). */
  readonly language: string
  /** Per-row token cost, surfaced in Settings. */
  readonly input_tokens: number
  readonly output_tokens: number
  readonly created_at: string
}

/** GetAnswerPresentations / GenerateAnswerPresentation payload: the
 *  addressed session plus its presentation rows. `presentations` is empty
 *  when the session has none — a valid state, never an error. */
export interface AnswerPresentationResponse {
  readonly session_id: string
  readonly presentations: ReadonlyArray<AnswerPresentationRow>
  /** The single row a Generate request produced (null on a list read). */
  readonly presentation: AnswerPresentationRow | null
}

/** Boundary guard for one presentation row. The render-critical base
 *  fields are type-checked: the card renders category/status as React
 *  children and the artifact frame builds the route URL from answer_id, so
 *  a present non-string must fail here, not inside a render.
 *  `secondary_categories` is deliberately EXEMPT — the field is secondary,
 *  so it never fails the row: the parse path soft-validates and normalizes
 *  it (a malformed value degrades the field to null, never the row). */
export function isAnswerPresentationRow(v: unknown): v is AnswerPresentationRow {
  if (!isObj(v)) return false
  return (
    typeof v.session_id === 'string' &&
    typeof v.answer_id === 'string' &&
    typeof v.category === 'string' &&
    typeof v.status === 'string' &&
    typeof v.html === 'string' &&
    typeof v.language === 'string' &&
    typeof v.input_tokens === 'number' &&
    typeof v.output_tokens === 'number' &&
    typeof v.created_at === 'string'
  )
}

/** The SOFT `secondary_categories` field check (the field is secondary — it
 *  never fails the row): absent, null, a non-array value, or ANY malformed
 *  element degrades the whole field to null (strict, no partial salvage —
 *  one bad record drops the field, the row's base fields stand). */
export function parseSecondaryCategories(v: unknown): ReadonlyArray<AnswerSecondaryCategory> | null {
  if (v === undefined || v === null) return null
  if (!Array.isArray(v)) return null
  let normalized: AnswerSecondaryCategory[] | null = null
  for (let i = 0; i < v.length; i++) {
    const el: unknown = v[i]
    if (!isObj(el)) return null
    if (typeof el.category !== 'string') return null
    const sections: unknown = el.sections
    if (sections === undefined || sections === null) {
      normalized ??= (v as AnswerSecondaryCategory[]).slice(0, i)
      normalized.push({ category: el.category, sections: [] })
      continue
    }
    if (!Array.isArray(sections) || !sections.every((s) => typeof s === 'string')) return null
    if (normalized !== null) normalized.push({ category: el.category, sections })
  }
  return normalized ?? (v as ReadonlyArray<AnswerSecondaryCategory>)
}

/** Attach the soft-validated secondary categories to a row that passed the
 *  base guard. */
function applySecondaryCategories(row: AnswerPresentationRow): AnswerPresentationRow {
  const secondary = parseSecondaryCategories(row.secondary_categories)
  return secondary === row.secondary_categories ? row : { ...row, secondary_categories: secondary }
}

/** Boundary validator for the GetAnswerPresentations /
 *  GenerateAnswerPresentation envelope. A malformed envelope rejects
 *  outright: a malformed `presentations` list fails the whole parse
 *  (fail-open to null at the caller), while `presentation` may be null
 *  (a list read carries `presentations` instead). */
export function parseAnswerPresentationResponse(raw: unknown): AnswerPresentationResponse | null {
  if (!isObj(raw)) return null
  if (typeof raw.session_id !== 'string') return null

  const presentations: AnswerPresentationRow[] = []
  if (raw.presentations !== undefined && raw.presentations !== null) {
    if (!Array.isArray(raw.presentations)) return null
    for (const item of raw.presentations) {
      if (!isAnswerPresentationRow(item)) return null
      presentations.push(applySecondaryCategories(item))
    }
  }

  let presentation: AnswerPresentationRow | null = null
  if (raw.presentation !== undefined && raw.presentation !== null) {
    if (!isAnswerPresentationRow(raw.presentation)) return null
    presentation = applySecondaryCategories(raw.presentation)
  }

  return { session_id: raw.session_id, presentations, presentation }
}

/**
 * Fetch the session's presentation rows (one per final answer). Returns the
 * parsed response, or null on a transport failure or an unexpected shape —
 * the fail-open read path (the chat never waits on, observes, or fails
 * because of this subsystem).
 */
export async function getAnswerPresentations(
  sessionId: string,
): Promise<AnswerPresentationResponse | null> {
  try {
    const app = getApp()
    const result = await app.GetAnswerPresentations(sessionId)
    const parsed = parseAnswerPresentationResponse(result)
    if (parsed === null) {
      logger.error('getAnswerPresentations: unexpected response shape', result)
    }
    return parsed
  } catch (err) {
    logger.error('Failed to get answer presentations:', err)
    return null
  }
}

/**
 * The MANUAL trigger (the card's "Format" / "Reformat" action): one
 * synchronous generation pass for the addressed final answer. Throws on
 * failure — a disabled gate, an answer that could not be loaded, or a failed
 * pass must surface to the caller. Never call this from a render path.
 */
export async function generateAnswerPresentation(
  sessionId: string,
  answerId: string,
): Promise<AnswerPresentationResponse> {
  try {
    const app = getApp()
    const result = await app.GenerateAnswerPresentation(sessionId, answerId)
    const parsed = parseAnswerPresentationResponse(result)
    if (parsed === null) {
      logger.error('generateAnswerPresentation: unexpected response shape', result)
      throw new Error('generateAnswerPresentation: backend returned invalid data')
    }
    return parsed
  } catch (err) {
    logger.error('Failed to generate answer presentation:', err)
    throw err
  }
}

/**
 * Toggle the answer_presentation.enabled gate (Settings surface). Throws on
 * failure — a rejected toggle means the value was neither persisted nor
 * applied.
 */
export async function setAnswerPresentationEnabled(enabled: boolean): Promise<void> {
  try {
    const app = getApp()
    await app.SetAnswerPresentationEnabled(enabled)
  } catch (err) {
    logger.error('Failed to set answer presentation enabled:', err)
    throw err
  }
}

/**
 * Save the composed standalone HTML document of one answer's artifact
 * (desktop.SaveAnswerArtifactHTML): the native save dialog + write, .html.
 * Returns the written absolute path, or null when the user cancelled the
 * dialog; rejects on dialog/write failures.
 */
export async function saveAnswerArtifactHTML(
  answerId: string,
  themeId: string,
): Promise<string | null> {
  try {
    const app = getApp()
    const result = await runNativeDialog<string>(() => app.SaveAnswerArtifactHTML(answerId, themeId), '')
    if (typeof result !== 'string') {
      throw new Error('saveAnswerArtifactHTML: backend returned a non-string path')
    }
    return result === '' ? null : result
  } catch (err) {
    logger.error('Failed to save the artifact HTML:', err)
    throw err
  }
}

/**
 * The artifact frame's export handler: open the native save-file dialog
 * and write the payload (desktop.SaveAnswerArtifactExport). `format` is the
 * export message's payload kind — 'text' saves as .txt, 'json' as .json.
 */
export async function saveAnswerArtifactExport(
  format: 'text' | 'json',
  payload: string,
): Promise<string | null> {
  try {
    const app = getApp()
    const result = await runNativeDialog<string>(() => app.SaveAnswerArtifactExport(format, payload), '')
    if (typeof result !== 'string') {
      throw new Error('saveAnswerArtifactExport: backend returned a non-string path')
    }
    return result === '' ? null : result
  } catch (err) {
    logger.error('Failed to save the artifact export:', err)
    throw err
  }
}
