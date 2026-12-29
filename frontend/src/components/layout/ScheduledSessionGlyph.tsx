import { Clock, Repeat } from 'lucide-react'

export interface ScheduledSessionGlyphProps {
  /** The session's scheduled_task_id marker (absent for ordinary sessions). */
  taskId: string | null | undefined
  recurring?: boolean
}

export function ScheduledSessionGlyph({ taskId, recurring }: ScheduledSessionGlyphProps) {
  if (taskId == null || taskId === '') return null
  // The hover title rides a wrapper span — lucide icons accept aria
  // attributes but not the HTML title prop.
  return recurring ? (
    <span className="shrink-0" title="Spawned by a recurring scheduled task">
      <Repeat className="size-3 text-muted-foreground" aria-label="Recurring scheduled task session" />
    </span>
  ) : (
    <span className="shrink-0" title="Spawned by a scheduled task">
      <Clock className="size-3 text-muted-foreground" aria-label="Scheduled task session" />
    </span>
  )
}
