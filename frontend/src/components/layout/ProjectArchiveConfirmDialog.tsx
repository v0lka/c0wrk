import {
  Dialog,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { PathDialogContent, PathWithBreaks } from '@/lib/wrapPath'

/** A project archive held for user confirmation before execution. */
export interface PendingProjectArchive {
  id: string
  name: string
}

interface ProjectArchiveConfirmDialogProps {
  pending: PendingProjectArchive | null
  onConfirm: () => void
  onCancel: () => void
}

/**
 * Confirmation dialog for archiving a project (ADR-169 D1). Archiving is the
 * destructive sweep — it must state the loss inventory honestly, exactly as
 * the ADR's consequence section demands: the disk-only artifacts go (each
 * session's images, dumps, step dumps and logs, the managed worktrees, the
 * vector index), while everything the database reconstructs survives
 * verbatim (the chat history, tasks, facts), together with the internal
 * Workspace/ (D3), each session's chat workspace (D6) and — for an external
 * project — the user's own checkout (D4). The closing split must stay
 * precise about what unarchive brings back: ONLY the managed worktrees and
 * the vector index rebuild on demand — the purged disk-only artifacts are
 * lost for good, so the copy says so (and points at the ADR-143
 * export-before-archive escape hatch) instead of implying they return.
 * Unarchive is the flag flip and never asks; this dialog is armed only for
 * archiving.
 */
export function ProjectArchiveConfirmDialog({ pending, onConfirm, onCancel }: ProjectArchiveConfirmDialogProps) {
  return (
    <Dialog open={pending !== null} onOpenChange={(open) => { if (!open) onCancel() }}>
      <PathDialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Archive project?</DialogTitle>
          <DialogDescription>
            {pending ? (
              <>
                &quot;<PathWithBreaks path={pending.name} />&quot; — archiving will cancel every running task and make
                all of its sessions read-only. Disk artifacts are purged: each session&apos;s images, dumps, step
                dumps and logs are lost and not recoverable — export a session before archiving if you need them.
                The managed worktrees and the vector index are purged too, but they rebuild on demand after
                unarchive. The database history, the project&apos;s workspace (internal Workspace/ or your external
                checkout) and each session&apos;s chat workspace survive.
              </>
            ) : (
              ''
            )}
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button variant="outline" onClick={onCancel}>Cancel</Button>
          <Button variant="default" onClick={onConfirm}>Archive</Button>
        </DialogFooter>
      </PathDialogContent>
    </Dialog>
  )
}
