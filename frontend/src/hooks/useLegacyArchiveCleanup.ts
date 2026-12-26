import { useEffect } from 'react'
import { onGlobalEvent } from '@/api/runtime'
import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

/**
 * The startup status pull of the legacy archive cleanup (ADR-170): fires
 * the pure scan on mount and again on `backend:ready` — the same
 * raced-start recovery as the tray crash-guard notice (App.tsx): an RPC
 * issued during the splash phase can fail or race the backend seed, and
 * the one-shot `backend:ready` emission is the guaranteed retry. Mounted
 * once at the App root; the modal's own lifecycle (consent, run, result,
 * dismissal) lives in the store this hook seeds — see
 * LegacyArchiveCleanupDialog.
 */
export function useLegacyArchiveCleanup(): void {
  useEffect(() => {
    void useLegacyArchiveCleanupStore.getState().pullStatus()
    const off = onGlobalEvent('backend:ready', () => {
      void useLegacyArchiveCleanupStore.getState().pullStatus()
    })
    return off
  }, [])
}
