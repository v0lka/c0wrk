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
