import { useCallback, useRef, useState } from 'react'
import { Stethoscope } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { dumpDiagnostics } from '@/api/diagnostics'
import { emit } from '@/api/runtime'
import { generateUUID } from '@/lib/ids'
import { SettingHint } from './SettingHint'
import { HighlightedText } from './search/HighlightedText'
import { GENERAL_DIAGNOSTICS_UNIT } from './search/settingsSearchUnits'
import { diagnosticsHintText } from './diagnosticsHint'

/**
 * General-tab support action: write one app-level diagnostics bundle on
 * demand. The backend (DumpDiagnostics) pairs the all-goroutine stack dump
 * with a JSON snapshot of the running app — process facts, sessions, MCP
 * servers, the skill/agent catalog, the per-root vector registry — into a
 * 0600 file under ~/.c0wrk/diagnostics/, and the block shows where it
 * landed so the user can attach it to a bug report. Nothing is collected
 * automatically; SIGUSR1 (darwin/linux) and the --dump-diagnostics CLI flag
 * (Windows) write the same bundle for a UI that cannot answer
 * (specs/domains/diagnostics.md).
 *
 * Component-local state, no store (the TraySettings discipline): one reader,
 * one writer. The busy latch lives in a ref — state updates only land after a
 * re-render, so a second click inside one render window would otherwise fire
 * a second RPC. A rejection surfaces through the app-wide runtime_error toast
 * (the useVectorDiagnosticsDump precedent) rather than dying in a log line.
 */
export function DiagnosticsSettings() {
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)
  // The bundle the last successful collection wrote, rendered beside the
  // button so the path is visible without opening anything.
  const [savedPath, setSavedPath] = useState<string | null>(null)

  const collect = useCallback(() => {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setSavedPath(null)
    dumpDiagnostics()
      .then((res) => setSavedPath(res.path))
      .catch((err: unknown) => {
        const message = err instanceof Error ? err.message : String(err)
        // generateUUID, never the raw crypto.randomUUID: the web-access
        // sidecar serves this UI over plain HTTP where randomUUID is absent.
        emit('runtime_error', {
          id: generateUUID(),
          message: `Collect diagnostics failed: ${message}`,
        })
      })
      .finally(() => {
        busyRef.current = false
        setBusy(false)
      })
  }, [])

  return (
    <div className="flex flex-col gap-2" data-testid="diagnostics-settings">
      <div className="flex items-center gap-2">
        <Stethoscope className="h-4 w-4 text-muted-foreground" />
        <span className="text-sm font-medium">
          <HighlightedText text={GENERAL_DIAGNOSTICS_UNIT.title} />
        </span>
      </div>
      <p className="text-xs text-muted-foreground">
        <HighlightedText text={GENERAL_DIAGNOSTICS_UNIT.description} />
        <SettingHint text={diagnosticsHintText()} />
      </p>
      <div className="flex items-center gap-3">
        <Button
          variant="outline"
          size="sm"
          onClick={collect}
          disabled={busy}
          data-testid="diagnostics-collect"
        >
          {busy ? 'Collecting…' : 'Collect diagnostics'}
        </Button>
        {savedPath && (
          <span className="min-w-0 truncate text-xs text-muted-foreground" data-testid="diagnostics-saved-path">
            Saved to {savedPath}
          </span>
        )}
      </div>
    </div>
  )
}
