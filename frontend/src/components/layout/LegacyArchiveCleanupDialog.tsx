import { useEffect, useState } from 'react'
import { AlertCircle } from 'lucide-react'
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

/**
 * The startup consent modal for the legacy archive cleanup (ADR-170,
 * amending ADR-169 D7): sessions archived under the OLD semantics kept
 * their whole disk footprint, and the new archive dialog's warning came
 * too late for them — so the bulk cleanup is opt-in. Rendered at the App
 * root (main phase) whenever the status pull found candidates; the copy is
 * the honest loss inventory of the single-session archive confirmation:
 * disk-only artifacts go, database rows and the surviving workspaces stay.
 * "Clean up now" runs the sweep through the explicit RPC (the only
 * trigger — nothing runs at startup), shows the run's report, and surfaces
 * a refusal or failure inline for an in-place retry. The checkbox persists
 * the "don't show again" dismissal (frontend localStorage — the backend
 * never consults it); a plain "Not now" leaves the modal to re-offer
 * itself on the next launch while there is still something to clean.
 */
export function LegacyArchiveCleanupDialog() {
  const phase = useLegacyArchiveCleanupStore((s) => s.phase)
  const candidates = useLegacyArchiveCleanupStore((s) => s.candidates)
  const result = useLegacyArchiveCleanupStore((s) => s.result)
  const error = useLegacyArchiveCleanupStore((s) => s.error)
  const confirmCleanup = useLegacyArchiveCleanupStore((s) => s.confirmCleanup)
  const close = useLegacyArchiveCleanupStore((s) => s.close)
  const [neverAgain, setNeverAgain] = useState(false)

  // A fresh consent view resets the checkbox — the dismissal is a
  // per-presentation decision, never a sticky default.
  useEffect(() => {
    if (phase === 'open') setNeverAgain(false)
  }, [phase])

  const noun = candidates === 1 ? 'session' : 'sessions'
  const running = phase === 'running'
  // Escape/outside-close consults the checkbox wherever it renders: the
  // consent view AND the error view keep it, so a user who gives up on a
  // refused or failed run can still opt out permanently — a ticked box must
  // never be silently dropped. The result view renders no checkbox, so it
  // closes plain (a pre-run tick cannot dismiss invisibly), and a running
  // sweep cannot be dismissed at all.
  const requestClose = () => {
    if (running) return
    close(phase === 'done' ? false : neverAgain)
  }

  return (
    <Dialog open={phase !== 'idle'} onOpenChange={(open) => { if (!open) requestClose() }}>
      <DialogContent className="sm:max-w-md" data-testid="legacy-archive-cleanup-dialog">
        {phase === 'done' ? (
          <>
            <DialogHeader>
              <DialogTitle>Cleanup complete</DialogTitle>
              <DialogDescription data-testid="legacy-archive-cleanup-result">
                {result ? (
                  <>
                    Brought {result.migrated} {result.migrated === 1 ? 'session' : 'sessions'} to the
                    current archive semantics — their disk artifacts are gone, the database rows stay.
                    {result.blocked > 0 && (
                      <>
                        {' '}
                        {result.blocked} {result.blocked === 1 ? 'worktree was' : 'worktrees were'} kept
                        (uncommitted changes or locked — each raised a notification with the details);
                        resolve {result.blocked === 1 ? 'it' : 'them'} from the Git panel.
                      </>
                    )}
                    {result.failed > 0 && (
                      <>
                        {' '}
                        {result.failed} {result.failed === 1 ? 'session' : 'sessions'} failed — the
                        cleanup will be offered again on the next launch.
                      </>
                    )}
                  </>
                ) : (
                  ''
                )}
              </DialogDescription>
            </DialogHeader>
            <DialogFooter>
              <Button variant="outline" onClick={() => close(false)}>Close</Button>
            </DialogFooter>
          </>
        ) : (
          <>
            <DialogHeader>
              <DialogTitle>Clean up old archived sessions?</DialogTitle>
              <DialogDescription>
                {candidates} archived {noun} from an earlier version still keep their full disk
                footprint — the old archive was a flag and nothing else. Cleaning up brings{' '}
                {candidates === 1 ? 'it' : 'them'} to the current archive semantics: images, dumps,
                step dumps, plans and logs are permanently deleted, and managed worktrees with no
                live sessions are released (branches are kept). The chat histories stay in the
                database and the sessions&apos; workspaces survive — restoring recreates a released
                tree from its branch. A worktree with uncommitted changes is never touched; it stays
                in place with a notice. Nothing is deleted until you confirm, and a cancelled cleanup
                leaves everything exactly as it is.
              </DialogDescription>
            </DialogHeader>
            <label className="flex items-start gap-2 text-xs text-muted-foreground" data-testid="legacy-archive-cleanup-dismiss-row">
              <input
                type="checkbox"
                checked={neverAgain}
                onChange={(e) => setNeverAgain(e.target.checked)}
                disabled={running}
                data-testid="legacy-archive-cleanup-dismiss-checkbox"
                className="mt-0.5 size-3.5 accent-primary"
              />
              <span>Don&apos;t show again — keep the old files as they are and never offer this cleanup.</span>
            </label>
            {phase === 'error' && error && (
              <div
                className="flex flex-col gap-0.5 rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive"
                data-testid="legacy-archive-cleanup-error"
              >
                <span className="flex items-center gap-1.5">
                  <AlertCircle className="size-3.5 shrink-0" />
                  <span className="min-w-0 break-words">{error}</span>
                </span>
              </div>
            )}
            <DialogFooter>
              <Button variant="outline" onClick={requestClose} disabled={running}>
                Not now
              </Button>
              <Button
                variant="default"
                onClick={() => { void confirmCleanup() }}
                disabled={running}
                title="Run the legacy archive cleanup — disk-only artifacts are permanently deleted"
                data-testid="legacy-archive-cleanup-confirm"
              >
                {running ? 'Cleaning up…' : phase === 'error' ? 'Try again' : 'Clean up now'}
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}
