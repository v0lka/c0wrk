// Tray-close API — the "minimize to tray instead of exiting" window-close
// behavior (window_state.json's minimize_to_tray flag). Mirrors backend
// FrontendAPI GetTraySettings / SetMinimizeToTray: the read is fail-soft on
// the backend (a corrupt state file resolves to flag-off, never an error),
// and the write persists AND applies live — the desktop hook
// (OnMinimizeToTrayChanged) mounts/dismounts the tray after a successful
// persist, so no app restart is needed.

import { getApp } from './runtime'

/** GetTraySettings / SetMinimizeToTray payload. Field names mirror the
 *  backend wire contract (json tag minimize_to_tray), the backend-mirror
 *  convention of types/models. */
export interface TraySettings {
  /** True keeps the app running in the system tray when the window closes
   *  instead of quitting. Default false — the zero value on disk, so a
   *  fresh or pre-flag state file reads as a plain off. */
  readonly minimize_to_tray: boolean
}

/** Boundary type guard: malformed bridge payloads are dropped, never rendered. */
function isTraySettings(value: unknown): value is TraySettings {
  if (typeof value !== 'object' || value === null) return false
  return typeof (value as Record<string, unknown>).minimize_to_tray === 'boolean'
}

async function callApp<T>(method: string, guard: (v: unknown) => v is T, ...args: unknown[]): Promise<T> {
  // getApp() is the shared bridge accessor (./runtime): it throws when the
  // Wails bindings are absent (vitest, SSR), like every other api/* module.
  const raw: unknown = await getApp()[method](...args)
  if (!guard(raw)) {
    throw new Error(`malformed ${method} payload`)
  }
  return raw
}

/** Reports the persisted minimize_to_tray flag. */
export function getTraySettings(): Promise<TraySettings> {
  return callApp('GetTraySettings', isTraySettings)
}

/** GetTrayCrashGuardNotice payload — the startup crash-loop self-heal
 *  notice. Field names mirror the backend wire contract (json tags
 *  id/message/error_code); it is the SAME payload shape the guard's
 *  mid-Startup runtime_error emit carries. */
export interface TrayCrashGuardNotice {
  /** Fresh notice id — the runtime_error payload's id field. */
  readonly id: string
  /** User-facing explanation of the auto-disable (why the tray is off for
   *  this launch and where to re-enable it). */
  readonly message: string
  /** "tray_crash_loop_guard" — the runtime_error toast code. */
  readonly error_code: string
}

/** Boundary type guard: malformed bridge payloads are dropped, never rendered. */
function isTrayCrashGuardNotice(value: unknown): value is TrayCrashGuardNotice {
  if (typeof value !== 'object' || value === null) return false
  const v = value as Record<string, unknown>
  return typeof v.id === 'string' && typeof v.message === 'string' && typeof v.error_code === 'string'
}

/** Reports the startup crash-loop self-heal notice, or null when the guard
 *  did not fire (the previous run ended cleanly, or the tray flag was off).
 *  Pulled on purpose, mirroring getLastUpdateCheck: the guard's
 *  runtime_error toast is emitted mid-Startup, where Wails drops events
 *  emitted before the webview subscribes — the pull (on mount and on
 *  backend:ready, see App.tsx) is the reliable delivery path. A malformed
 *  payload is rejected like every other bridge read. */
export async function getTrayCrashGuardNotice(): Promise<TrayCrashGuardNotice | null> {
  const raw: unknown = await getApp().GetTrayCrashGuardNotice()
  if (raw === null || raw === undefined) return null
  if (!isTrayCrashGuardNotice(raw)) {
    throw new Error('malformed GetTrayCrashGuardNotice payload')
  }
  return raw
}

/**
 * Persists the minimize-to-tray choice; the backend applies it live in the
 * same successful call (the tray mounts/dismounts through the desktop hook).
 *
 * Rejection propagation only — the calling component owns error logging
 * (and the optimistic rollback), exactly like the read path: a single
 * diagnostic per failed call.
 */
export function setMinimizeToTray(enabled: boolean): Promise<TraySettings> {
  return callApp('SetMinimizeToTray', isTraySettings, enabled)
}
