// Session export/import RPC wrappers (experimental, ADR-140). Every call
// goes through getApp(); responses are validated at the boundary before use.

import { getApp } from './runtime'
import { logger } from '@/lib/logger'
import { isArrayOf, isObj } from '@/types/guards'

/** Which optional parts of the snapshot the archive carries (backend
 *  sessionexport.Options). */
export interface SessionExportOptions {
  include_images: boolean
  include_terminal: boolean
  include_bookmarks: boolean
  include_suggestions: boolean
  include_dumps: boolean
}

export const defaultExportOptions: SessionExportOptions = {
  include_images: true,
  include_terminal: false,
  include_bookmarks: false,
  include_suggestions: false,
  include_dumps: false,
}

/** The import dialog's summary card (backend SessionArchiveInspect). */
export interface SessionArchiveInspect {
  schema_version: number
  source_project_name: string
  session_name: string
  session_created_at: string
  session_last_active_at: string
  model: string
  family: string
  counts: Record<string, number>
  options: SessionExportOptions
  warnings?: string[]
}

export interface SessionImportResult {
  session_id: string
  warnings?: string[]
}

function isSessionExportOptions(v: unknown): v is SessionExportOptions {
  if (!isObj(v)) return false
  const o = v as Record<string, unknown>
  return (
    typeof o.include_images === 'boolean' &&
    typeof o.include_terminal === 'boolean' &&
    typeof o.include_bookmarks === 'boolean' &&
    typeof o.include_suggestions === 'boolean' &&
    typeof o.include_dumps === 'boolean'
  )
}

function isSessionArchiveInspect(v: unknown): v is SessionArchiveInspect {
  if (!isObj(v)) return false
  const o = v as Record<string, unknown>
  if (typeof o.schema_version !== 'number') return false
  for (const key of ['source_project_name', 'session_name', 'session_created_at', 'session_last_active_at', 'model', 'family']) {
    if (typeof o[key] !== 'string') return false
  }
  if (!isObj(o.counts)) return false
  for (const value of Object.values(o.counts)) {
    if (typeof value !== 'number') return false
  }
  return isSessionExportOptions(o.options)
}

function isSessionImportResult(v: unknown): v is SessionImportResult {
  if (!isObj(v)) return false
  const o = v as Record<string, unknown>
  if (typeof o.session_id !== 'string' || o.session_id === '') return false
  if (o.warnings !== undefined && !isArrayOf(o.warnings, (x): x is string => typeof x === 'string')) return false
  return true
}

/** Native save dialog + archive write. Resolves the chosen path, or null on
 *  dialog cancel (the desktop contract for the save-dialog wrapper). */
export async function exportSession(sessionId: string, options: SessionExportOptions): Promise<string | null> {
  const app = getApp()
  const result = await app.ExportSession(sessionId, options)
  if (typeof result !== 'string') {
    throw new Error('exportSession: backend returned a non-string path')
  }
  return result === '' ? null : result
}

/** Native open dialog for the archive; null on cancel. */
export async function pickSessionArchive(): Promise<string | null> {
  const app = getApp()
  const result = await app.PickSessionArchive()
  if (typeof result !== 'string') {
    throw new Error('pickSessionArchive: backend returned a non-string path')
  }
  return result === '' ? null : result
}

/** The archive's default file name base (session name, sanitized). */
export async function sessionExportFileName(sessionId: string): Promise<string> {
  const app = getApp()
  const result = await app.SessionExportFileName(sessionId)
  if (typeof result !== 'string' || result === '') {
    throw new Error('sessionExportFileName: backend returned an invalid name')
  }
  return result
}

export async function inspectSessionArchive(archivePath: string): Promise<SessionArchiveInspect> {
  const app = getApp()
  const result = await app.InspectSessionArchive(archivePath)
  if (!isSessionArchiveInspect(result)) {
    logger.error('inspectSessionArchive: unexpected response shape', result)
    throw new Error('inspectSessionArchive: backend returned invalid data')
  }
  return result
}

export async function importSessionArchive(archivePath: string, projectId: string): Promise<SessionImportResult> {
  const app = getApp()
  const result = await app.ImportSessionArchive(archivePath, projectId)
  if (!isSessionImportResult(result)) {
    logger.error('importSessionArchive: unexpected response shape', result)
    throw new Error('importSessionArchive: backend returned invalid data')
  }
  return result
}
