import { useEffect } from 'react'
import { onGlobalEvent, reportDroppedEvent } from '@/api/runtime'
import { isOpenSettingsData } from '@/types/events'
import { useSettingsStore } from '@/stores/settingsStore'

/**
 * Native app menu → Settings dialog subscription.
 *
 * The app menu lives in the native menu bar, outside the webview; its
 * Settings item reaches the dialog only through the global
 * `app:open_settings` event (desktop/appmenu.go openSettingsPayload),
 * carrying the requested tab (the About entry targets the version /
 * version-check card). This hook is the event's single consumer: it
 * validates the payload at the boundary and writes `settingsStore`, so
 * the dialog stays a pure view.
 *
 * Mount it ONCE at the app root (App.tsx), like useExitGuard — the
 * Settings dialog is conditionally rendered across app phases and must
 * not own the subscription.
 *
 * Malformed payloads are reported (never silently dropped) and dropped:
 * unlike the exit guard there is no degraded action to take — an unknown
 * or missing tab has no fallback view, and opening the dialog on a
 * guessed tab would fabricate a menu selection.
 */
export function useOpenSettings(): void {
  useEffect(() => {
    return onGlobalEvent('app:open_settings', (data) => {
      if (!isOpenSettingsData(data)) {
        reportDroppedEvent('app:open_settings', data)
        return
      }
      useSettingsStore.getState().openSettings(data.tab)
    })
  }, [])
}
