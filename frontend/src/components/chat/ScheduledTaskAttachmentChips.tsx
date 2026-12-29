import { FileText, Loader2, X } from 'lucide-react'
import { formatBytes } from '@/lib/formatters'
import { useActiveScheduledTask } from '@/stores/scheduledStore'
import {
  useScheduledTaskEditStore,
  useScheduledTaskEditTaskId,
} from '@/stores/scheduledTaskEditStore'
import { cn } from '@/lib/utils'
import type { ScheduledTaskAttachment } from '@/types/models'

/** Display name of an absolute path (the segment after the last separator). */
function basename(path: string): string {
  return path.split(/[\\/]/).pop() ?? path
}

function FrozenChip({
  attachment,
  onRemove,
}: {
  attachment: ScheduledTaskAttachment
  onRemove: (id: string) => void
}): React.JSX.Element {
  const isImage = attachment.is_image && attachment.thumbnail?.startsWith('data:image/')
  return (
    <span
      className="inline-flex items-center gap-1 max-w-[220px] h-6 pl-2 pr-1 rounded-md border border-border bg-muted/40 text-xs text-foreground"
      title={attachment.original_name}
      data-testid="scheduled-edit-frozen-chip"
      data-attachment-id={attachment.id}
    >
      {isImage ? (
        <img
          src={attachment.thumbnail}
          alt={attachment.original_name}
          className="size-6 shrink-0 rounded-sm object-cover"
        />
      ) : (
        <FileText className="size-3 shrink-0 text-muted-foreground" />
      )}
      <span className="truncate">{attachment.original_name}</span>
      <span className="text-muted-foreground shrink-0">({attachment.format})</span>
      <span className="text-muted-foreground shrink-0">{formatBytes(attachment.size_bytes)}</span>
      <button
        type="button"
        onClick={(e) => {
          e.stopPropagation()
          onRemove(attachment.id)
        }}
        className="ml-0.5 inline-flex items-center justify-center size-4 rounded-sm text-muted-foreground hover:text-destructive hover:bg-destructive/10"
        title="Remove from the task (applied on save)"
        aria-label={`Remove attachment ${attachment.original_name} from the task`}
      >
        <X className="size-3" />
      </button>
    </span>
  )
}

function PendingPathChip({ path, onRemove }: { path: string; onRemove: (path: string) => void }): React.JSX.Element {
  return (
    <span
      className="inline-flex items-center gap-1 max-w-[260px] h-6 pl-2 pr-1 rounded-md border border-info/40 bg-info/5 text-xs text-foreground"
      title={`${path} — converted and frozen with the task on save`}
      data-testid="scheduled-edit-pending-chip"
    >
      <FileText className="size-3 shrink-0 text-info" />
      <Loader2 className="size-3 shrink-0 animate-spin text-muted-foreground" aria-label="Converts on save" />
      <span className="truncate font-mono">{basename(path)}</span>
      <button
        type="button"
        onClick={(e) => {
          e.stopPropagation()
          onRemove(path)
        }}
        className="ml-0.5 inline-flex items-center justify-center size-4 rounded-sm text-muted-foreground hover:text-destructive hover:bg-destructive/10"
        title="Discard the picked file"
        aria-label={`Discard picked file ${basename(path)}`}
      >
        <X className="size-3" />
      </button>
    </span>
  )
}

export function ScheduledTaskAttachmentChips(): React.JSX.Element | null {
  const task = useActiveScheduledTask()
  const editTaskId = useScheduledTaskEditTaskId()
  const removedIds = useScheduledTaskEditStore((s) => s.removedAttachmentIds)
  const newPaths = useScheduledTaskEditStore((s) => s.newAttachmentPaths)
  const setAttachmentRemoved = useScheduledTaskEditStore((s) => s.setAttachmentRemoved)
  const removeAttachmentPath = useScheduledTaskEditStore((s) => s.removeAttachmentPath)

  if (task === null || editTaskId !== task.id) return null
  const kept = task.params.attachments.filter((a) => !removedIds.includes(a.id))
  if (kept.length === 0 && newPaths.length === 0) return null

  return (
    <div
      className={cn('flex flex-wrap items-center gap-1.5 px-3 py-1 shrink-0 border-b border-border')}
      data-testid="scheduled-edit-attachment-chips"
    >
      {kept.map((a) => (
        <FrozenChip key={a.id} attachment={a} onRemove={(id) => setAttachmentRemoved(id, true)} />
      ))}
      {newPaths.map((p) => (
        <PendingPathChip key={p} path={p} onRemove={removeAttachmentPath} />
      ))}
    </div>
  )
}
