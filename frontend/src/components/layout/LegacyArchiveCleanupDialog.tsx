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
import { LegacyArchiveFailureList } from './LegacyArchiveFailureList'
import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

/**
 * The "Don't show again" row — rendered in every view that can close (the
 * consent view, a refused run, the result view); only an in-flight sweep
 * disables it, so a user who gives up anywhere can still opt out.
 */
function DismissRow({
  checked,
  onChange,
  disabled,
}: {
  checked: boolean
  onChange: (next: boolean) => void
  disabled: boolean
}) {
  return (
    <label className="flex items-start gap-2 text-xs text-muted-foreground" data-testid="legacy-archive-cleanup-dismiss-row">
      <input
        type="checkbox"
        checked={checked}
        onChange={(e) => onChange(e.target.checked)}
        disabled={disabled}
        data-testid="legacy-archive-cleanup-dismiss-checkbox"
        className="mt-0.5 size-3.5 accent-primary"
      />
      <span>Don&apos;t show again — keep the old files as they are and never offer this cleanup.</span>
    </label>
  )
}

/** A refused or failed run, inline — shared by the consent view's refusal
 *  and the result view's refused retry. */
function RunError({ message }: { message: string }) {
  return (
    <div
      className="flex flex-col gap-0.5 rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive"
      data-testid="legacy-archive-cleanup-error"
    >
      <span className="flex items-center gap-1.5">
        <AlertCircle className="size-3.5 shrink-0" />
        <span className="min-w-0 break-words">{message}</span>
      </span>
    </div>
  )
}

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
 * a refusal or failure inline for an in-place retry. A run with per-session
 * failures lists them (`LegacyArchiveFailureList`): each row names the
 * session, its SessionDir and the OS error, with a Reveal button that opens
 * the directory in the file manager — the cause is resolved outside the
 * app — and the report raises the store's persisted `attention`: from then
 * on the startup pull no longer opens this modal, and the status-bar badge
 * (`LegacyArchiveCleanupBadge`) re-opens it in the result view instead,
 * where "Try again" re-runs the cleanup (a clean run settles the attention)
 * and the checkbox dismisses it for good. The checkbox persists the "don't
 * show again" dismissal (frontend localStorage — the backend never
 * consults it) in every closable view; a plain "Not now" / "Close" leaves
 * the modal (or, with attention, the badge) to re-offer itself.
 */
export function LegacyArchiveCleanupDialog() {
  const phase = useLegacyArchiveCleanupStore((s) => s.phase)
  const candidates = useLegacyArchiveCleanupStore((s) => s.candidates)
  const result = useLegacyArchiveCleanupStore((s) => s.result)
  const error = useLegacyArchiveCleanupStore((s) => s.error)
  const confirmCleanup = useLegacyArchiveCleanupStore((s) => s.confirmCleanup)
  const close = useLegacyArchiveCleanupStore((s) => s.close)
  const [neverAgain, setNeverAgain] = useState(false)

  // Every freshly presented view starts unticked — the dismissal is a
  // per-presentation decision, never a sticky default: a new consent view,
  // and every result view (the badge's re-open, or a run that just
  // finished — a pre-run tick cannot silently dismiss behind the report).
  useEffect(() => {
    if (phase === 'open' || phase === 'done') setNeverAgain(false)
  }, [phase])

  const noun = candidates === 1 ? 'session' : 'sessions'
  const running = phase === 'running'
  // Once a report exists, the result view stays up through the retry's
  // running and error phases: the report being retried from is the context,
  // and switching to the consent copy — whose candidate count may be stale
  // after a restart — would lose it. The consent view covers the first run
  // (open, its running phase and its refusal).
  const showResult = result !== null && phase !== 'open'
  const resultTitle = running
    ? 'Cleaning up…'
    : phase === 'error'
      ? 'Cleanup could not run'
      : 'Cleanup complete'
  // Escape/outside-close consults the checkbox wherever it renders — every
  // closable view keeps it — so a ticked box is never silently dropped; a
  // running sweep cannot be dismissed at all.
  const requestClose = () => {
    if (running) return
    close(neverAgain)
  }

  return (
    <Dialog open={phase !== 'idle'} onOpenChange={(open) => { if (!open) requestClose() }}>
      <DialogContent className="sm:max-w-md" data-testid="legacy-archive-cleanup-dialog">
        {showResult && result ? (
          <>
            <DialogHeader>
              <DialogTitle>{resultTitle}</DialogTitle>
              <DialogDescription data-testid="legacy-archive-cleanup-result">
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
                    {result.failed} {result.failed === 1 ? 'session' : 'sessions'} failed — this
                    report stays available from the status bar&apos;s warning badge: resolve the causes
                    below and run the cleanup again, or tick &quot;Don&apos;t show again&quot;.
                  </>
                )}
              </DialogDescription>
            </DialogHeader>
            {result.failures.length > 0 && <LegacyArchiveFailureList failures={result.failures} />}
            {phase === 'error' && error && <RunError message={error} />}
            <DismissRow checked={neverAgain} onChange={setNeverAgain} disabled={running} />
            <DialogFooter>
              <Button variant="outline" onClick={requestClose} disabled={running}>
                Close
              </Button>
              {result.failed > 0 && (
                <Button
                  variant="default"
                  onClick={() => { void confirmCleanup() }}
                  disabled={running}
                  title="Run the legacy archive cleanup again — disk-only artifacts are permanently deleted"
                  data-testid="legacy-archive-cleanup-retry"
                >
                  {running ? 'Cleaning up…' : 'Try again'}
                </Button>
              )}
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
            <DismissRow checked={neverAgain} onChange={setNeverAgain} disabled={running} />
            {phase === 'error' && error && <RunError message={error} />}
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
