import { useState } from 'react'
import { FolderOpen } from 'lucide-react'
import { Button } from '@/components/ui/button'
import {
  revealLegacyArchiveSessionDir,
  type LegacyArchiveFailure,
} from '@/api/legacyArchive'

/**
 * The per-row failure list of the legacy archive cleanup result (ADR-170):
 * one row per session the sweep could not bring to the new semantics — the
 * session's name, its SessionDir path and the OS error verbatim — each with
 * a Reveal button that opens the directory in the OS file manager. The
 * cause (permissions, a squatter file, a locked dir) is resolved outside
 * the app, so the row points the user at the exact place; a refused reveal
 * (the row was unarchived, the directory removed by hand) surfaces inline
 * on that row only. Extracted from LegacyArchiveCleanupDialog so the dialog
 * stays focused on its consent / running / result / error phases.
 */
export function LegacyArchiveFailureList({ failures }: { failures: readonly LegacyArchiveFailure[] }) {
  // Per-session UI state keyed by session id: the in-flight reveal and the
  // inline refusal text — a refusal on one row never touches another.
  const [pending, setPending] = useState<Readonly<Record<string, boolean>>>({})
  const [refusals, setRefusals] = useState<Readonly<Record<string, string>>>({})

  const reveal = async (sessionID: string) => {
    setPending((p) => ({ ...p, [sessionID]: true }))
    try {
      await revealLegacyArchiveSessionDir(sessionID)
      setRefusals((r) => {
        if (!(sessionID in r)) return r
        const next = { ...r }
        delete next[sessionID]
        return next
      })
    } catch (err) {
      setRefusals((r) => ({ ...r, [sessionID]: err instanceof Error ? err.message : String(err) }))
    } finally {
      setPending((p) => ({ ...p, [sessionID]: false }))
    }
  }

  return (
    <ul
      className="custom-scrollbar flex max-h-[calc(var(--ui-vh)*0.4)] flex-col gap-1.5 overflow-y-auto text-xs"
      data-testid="legacy-archive-cleanup-failures"
    >
      {failures.map((failure) => (
        <li
          key={failure.session_id}
          className="flex items-start justify-between gap-3 rounded-md border border-warning/30 bg-warning/10 px-3 py-2"
          data-testid="legacy-archive-cleanup-failure-row"
        >
          <div className="min-w-0">
            <div className="font-medium text-foreground">{failure.name}</div>
            <div className="break-all text-muted-foreground" title={failure.path}>{failure.path}</div>
            <div className="break-words text-warning">{failure.error}</div>
            {refusals[failure.session_id] !== undefined && (
              <div
                className="mt-1 break-words text-destructive"
                data-testid="legacy-archive-cleanup-reveal-error"
              >
                {refusals[failure.session_id]}
              </div>
            )}
          </div>
          <Button
            variant="outline"
            size="sm"
            className="shrink-0"
            onClick={() => { void reveal(failure.session_id) }}
            disabled={pending[failure.session_id] === true}
            title="Show the session folder in the file manager"
            data-testid="legacy-archive-cleanup-reveal"
          >
            <FolderOpen className="size-3.5" />
            Reveal
          </Button>
        </li>
      ))}
    </ul>
  )
}
