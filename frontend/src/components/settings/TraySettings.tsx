import { useCallback, useEffect, useRef, useState } from 'react'
import { Minimize2, X } from 'lucide-react'
import { getTraySettings, setMinimizeToTray } from '@/api/tray'
import { logger } from '@/lib/logger'
import { Toggle } from './ModelProfilesControls'
import { HighlightedText } from './search/HighlightedText'
import { GENERAL_TRAY_UNIT } from './search/settingsSearchUnits'

/**
 * General-tab control for the window-close behavior: keep the app running in
 * the system tray instead of quitting, right below the sound / system
 * notification blocks it groups with. The toggle persists through the
 * backend RPC (window_state.json's minimize_to_tray) and the backend applies
 * it live on the same successful call — the tray mounts/dismounts without an
 * app restart, so there is no restart hint to render.
 *
 * Component-local state, no store (the WebviewGpuPolicySettings discipline):
 * the flag has exactly one reader (this section) and one writer (the same
 * RPC), so a Zustand store would only add hydration plumbing. The flip is
 * optimistic — the control must feel immediate — and rolls back to the
 * persisted value when the RPC rejects, so the UI never claims a tray the
 * backend did not arm. While a write is in flight the control is disabled:
 * a second flip racing the first persist could interleave two RPCs.
 */
export function TraySettings() {
  const [minimizeToTray, setLocalMinimizeToTray] = useState(false)
  const [busy, setBusy] = useState(false)
  // A write issued from the control must win over the in-flight initial
  // load: the load's .then can resolve AFTER a toggle (a queued RPC on a
  // busy bridge) and would otherwise clobber the optimistic value with the
  // stale persisted one — the control would bounce back to off while the
  // backend (and the live tray) already flipped. The ref is set before the
  // write leaves and never reset: any load resolving later is dropped.
  const writeIssued = useRef(false)

  useEffect(() => {
    let cancelled = false
    getTraySettings()
      .then((settings) => {
        if (!cancelled && !writeIssued.current) {
          setLocalMinimizeToTray(settings.minimize_to_tray)
        }
      })
      .catch((err) => logger.error('Failed to load tray settings:', err))
    return () => {
      cancelled = true
    }
  }, [])

  const handleChange = useCallback(
    (next: boolean): void => {
      const previous = minimizeToTray
      writeIssued.current = true
      setLocalMinimizeToTray(next) // optimistic: the control must feel immediate
      setBusy(true)
      void setMinimizeToTray(next)
        .catch((err) => {
          // The api layer propagates the rejection without logging it; this
          // catch is the one diagnostic a failed flip produces, alongside
          // the rollback to the persisted state.
          logger.error('Failed to set minimize to tray:', err)
          setLocalMinimizeToTray(previous)
        })
        .finally(() => setBusy(false))
    },
    [minimizeToTray],
  )

  return (
    <div className="flex flex-col gap-2" data-testid="tray-settings">
      <div className="flex items-center gap-2">
        {minimizeToTray ? (
          <Minimize2 className="h-4 w-4 text-muted-foreground" />
        ) : (
          <X className="h-4 w-4 text-muted-foreground" />
        )}
        <span className="text-sm font-medium">
          <HighlightedText text={GENERAL_TRAY_UNIT.title} />
        </span>
      </div>
      <Toggle
        checked={minimizeToTray}
        onChange={handleChange}
        disabled={busy}
        label={minimizeToTray ? 'Enabled' : 'Disabled'}
        description={GENERAL_TRAY_UNIT.description}
        hint="When on, closing the window hides it to the system tray instead of quitting — sessions, running tasks, and downloads keep going, and the tray icon brings the window back. Quit from the tray icon to exit for real. When off, closing the window quits the app. Applies immediately, without a restart."
      />
    </div>
  )
}
