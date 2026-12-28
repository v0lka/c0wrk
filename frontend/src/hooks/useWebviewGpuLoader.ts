import { useEffect } from 'react'
import { onGlobalEvent } from '@/api/runtime'
import { useWebviewGpuStore } from '@/stores/webviewGpuStore'

/**
 * Hydrates the webview GPU-policy store (webviewGpuStore) from
 * GetWebviewGpuPolicy, mirroring useAutonomyLoader.
 *
 * Mounted once at the App root so the settings-search availability flag
 * (webviewGpuAvailable) and the Settings section render gate always have a
 * current host answer, whether or not Settings was ever opened. The read is
 * attempted on mount and re-run on `backend:ready` (a mount-time read can
 * race the backend's RPC surface coming up), so an early failure recovers
 * without an app restart. Settings writes flow through the same store's
 * applySetting, keeping it the single source for the section and the search.
 */
export function useWebviewGpuLoader(): void {
  useEffect(() => {
    let cancelled = false

    const load = () => {
      if (cancelled) return
      void useWebviewGpuStore.getState().load()
    }

    load()
    const unsubscribe = onGlobalEvent('backend:ready', load)

    return () => {
      cancelled = true
      unsubscribe?.()
    }
  }, [])
}
