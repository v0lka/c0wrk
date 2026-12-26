import { create } from 'zustand'
import {
  getWebviewGpuPolicy,
  setWebviewGpuPolicy,
  type WebviewGpuPolicyInfo,
  type WebviewGpuPolicySetting,
} from '@/api/webview'
import { logger } from '@/lib/logger'

/**
 * The webview GPU-policy state (issue #34) — the app-wide cache of the
 * Get/SetWebviewGpuPolicy wire shape, mirroring autonomyStore's discipline:
 * it is hydrated once at startup (useWebviewGpuLoader) and updated in place
 * by the Settings component's writes, so it is the SINGLE source for both
 * the Settings section and the settings-search availability flag
 * (webviewGpuAvailable) — the two must never drift apart.
 *
 * `available` (the backend RPC's host fact: Linux or Windows carries the
 * regulator, macOS carries none) is what the section's render gate and the
 * search corpus both read; `binary_only` collapses the four-choice control
 * to two options on Windows.
 */

interface WebviewGpuState {
  /** The last authoritative wire shape; null until an RPC read has landed. */
  info: WebviewGpuPolicyInfo | null
  /** True once an authoritative read has landed (success or not — `loaded`
   *  only reaches true with an info in hand, so consumers see "unknown"
   *  rather than a stale definite answer when every attempt failed). */
  loaded: boolean
}

interface WebviewGpuActions {
  /** Publish an authoritative payload (loader or a confirmed RPC response). */
  setInfo: (info: WebviewGpuPolicyInfo) => void
  /** Re-read GetWebviewGpuPolicy into the store; failures keep the current
   *  state and are logged once (the calling surface stays quiet). */
  load: () => Promise<void>
  /** Persist a setting via SetWebviewGpuPolicy and publish the returned
   *  authoritative shape (an explicit choice clears the watchdog fallback —
   *  re-choosing auto is the retry action). */
  applySetting: (setting: WebviewGpuPolicySetting) => Promise<void>
}

export const useWebviewGpuStore = create<WebviewGpuState & WebviewGpuActions>((set) => ({
  info: null,
  loaded: false,
  setInfo: (info) => set({ info, loaded: true }),
  load: async () => {
    try {
      const info = await getWebviewGpuPolicy()
      set({ info, loaded: true })
    } catch (err) {
      logger.error('webviewGpuStore: failed to load webview GPU policy:', err)
    }
  },
  applySetting: async (setting) => {
    try {
      const info = await setWebviewGpuPolicy(setting)
      set({ info, loaded: true })
    } catch (err) {
      logger.error('webviewGpuStore: failed to set webview GPU policy:', err)
    }
  },
}))

/**
 * Effective availability of the webview GPU settings surface, read
 * imperatively by non-reactive consumers (the search-flag plumbing derives
 * it reactively from the store instead). False while unknown — a host the
 * RPC never answered for stays section-less rather than guessing.
 */
export function isWebviewGpuAvailable(): boolean {
  return useWebviewGpuStore.getState().info?.available ?? false
}
