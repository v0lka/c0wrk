// Legacy archive cleanup API — the opt-in bulk cleanup of sessions archived
// under the OLD semantics (ADR-170, amending ADR-169 D7): a database flag
// and nothing else, with the whole disk footprint still live. The backend
// NEVER runs the sweep on its own — the frontend pulls the status after the
// backend is ready, renders the consent modal when there is work, and the
// sweep executes only through the explicit run RPC (the modal's "clean up
// now"). A run's per-session failures come back as rows (id, name, SessionDir,
// error) and each row carries a reveal of its directory. Mirrors backend
// FrontendAPI GetLegacyArchiveMigrationStatus / RunLegacyArchiveMigration /
// RevealLegacyArchiveSessionDir; the engine and its contracts live in
// backend/session_archive_migration.go.

import { getApp } from './runtime'

/** GetLegacyArchiveMigrationStatus payload. Field names mirror the backend
 *  wire contract (json tag candidates). */
export interface LegacyArchiveStatus {
  /** Archived sessions whose SessionDir still holds artifact entries — the
   *  rows the consent modal offers to bring to the current archive
   *  semantics. Zero means nothing to clean up. */
  readonly candidates: number
}

/** RunLegacyArchiveMigration payload — the report of one cleanup run.
 *  Field names mirror the backend wire contract (json tags). */
export interface LegacyArchiveCleanupResult {
  /** Sessions whose artifacts were purged this run. */
  readonly migrated: number
  /** Managed trees kept for manual resolution (dirty or locked; the
   *  visible runtime_error note was emitted for each). */
  readonly blocked: number
  /** Per-session failures (fail-soft; the next launch offers the cleanup
   *  again — an interrupted run leaves candidates > 0). */
  readonly failed: number
  /** One row per per-session failure — the result view lists them with a
   *  per-row Reveal action. Always present (empty when nothing failed): the
   *  backend never omits it and the boundary guard requires it, so a stale
   *  payload without it is dropped rather than read as "no failures". */
  readonly failures: readonly LegacyArchiveFailure[]
}

/** One per-session failure of a cleanup run (json tags session_id, name,
 *  path, error). The path is the session's SessionDir as the backend built
 *  it — the directory the Reveal action opens. */
export interface LegacyArchiveFailure {
  readonly session_id: string
  readonly name: string
  readonly path: string
  /** The OS error text, verbatim — the cause is resolved outside the app. */
  readonly error: string
}

/** Boundary type guard: malformed bridge payloads are dropped, never rendered. */
function isLegacyArchiveStatus(value: unknown): value is LegacyArchiveStatus {
  if (typeof value !== 'object' || value === null) return false
  return typeof (value as Record<string, unknown>).candidates === 'number'
}

function isLegacyArchiveFailure(value: unknown): value is LegacyArchiveFailure {
  if (typeof value !== 'object' || value === null) return false
  const v = value as Record<string, unknown>
  return (
    typeof v.session_id === 'string' &&
    typeof v.name === 'string' &&
    typeof v.path === 'string' &&
    typeof v.error === 'string'
  )
}

/** Boundary type guard: malformed bridge payloads are dropped, never rendered.
 *  `failures` is REQUIRED — the backend always sends an array (empty when
 *  nothing failed), so a payload without it is a stale or malformed bridge
 *  answer and must not be rendered as a clean "no failures" report. */
export function isLegacyArchiveCleanupResult(value: unknown): value is LegacyArchiveCleanupResult {
  if (typeof value !== 'object' || value === null) return false
  const v = value as Record<string, unknown>
  if (typeof v.migrated !== 'number' || typeof v.blocked !== 'number' || typeof v.failed !== 'number') {
    return false
  }
  return Array.isArray(v.failures) && v.failures.every(isLegacyArchiveFailure)
}

/**
 * Reports how many legacy archived sessions still hold disk artifacts — a
 * pure scan, nothing is touched until the explicit run. Pulled on purpose
 * (on mount and on `backend:ready`, see hooks/useLegacyArchiveCleanup): the
 * answer never depends on event ordering.
 */
export async function getLegacyArchiveStatus(): Promise<LegacyArchiveStatus> {
  const raw: unknown = await getApp().GetLegacyArchiveMigrationStatus()
  if (!isLegacyArchiveStatus(raw)) {
    throw new Error('malformed GetLegacyArchiveMigrationStatus payload')
  }
  return raw
}

/**
 * Executes the consented cleanup and reports what it did. Rejection
 * propagation only — the refusal (a concurrent run's "already running", a
 * session-enumeration failure, or a per-session sweep failure) must reach
 * the modal intact; the calling store owns the error surface (and the
 * single diagnostic per failed call, if any), exactly like the
 * archive/delete option wrappers.
 */
export async function runLegacyArchiveCleanup(): Promise<LegacyArchiveCleanupResult> {
  const raw: unknown = await getApp().RunLegacyArchiveMigration()
  if (!isLegacyArchiveCleanupResult(raw)) {
    throw new Error('malformed RunLegacyArchiveMigration payload')
  }
  return raw
}

/**
 * Opens the OS file manager at a failed legacy archive session's directory —
 * the per-row "show in Finder" affordance of the cleanup result. The backend
 * rebuilds the path from the stored ARCHIVED row (a wire path never crosses
 * the boundary) and refuses a live row or a missing directory; the rejection
 * propagates to the dialog's inline row error, so the refusal is never
 * silent.
 */
export async function revealLegacyArchiveSessionDir(sessionID: string): Promise<void> {
  await getApp().RevealLegacyArchiveSessionDir(sessionID)
}
