import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import { useProjectStore } from '@/stores/projectStore'
import { fetchScheduledTasks, useScheduledError, useScheduledLoading } from '@/stores/scheduledStore'

export function ScheduledTasksStatus({ dropdown = false }: { dropdown?: boolean }) {
  const error = useScheduledError()
  const loading = useScheduledLoading()
  const projectId = useProjectStore((s) => s.activeProjectId)
  if (loading) {
    return <p role="status" className="px-2 py-1 text-xs text-muted-foreground">Loading scheduled tasks…</p>
  }
  if (error === null) return null

  const retry = () => {
    if (projectId !== null) void fetchScheduledTasks(projectId)
  }
  return (
    <div className="flex items-center gap-2 px-2 py-1 text-xs" data-testid="scheduled-tasks-error">
      <span role="alert" className="min-w-0 break-words text-destructive">Scheduled tasks: {error}</span>
      {dropdown ? (
        <DropdownMenuItem
          className="shrink-0 text-xs underline"
          disabled={projectId === null}
          onSelect={(event) => {
            event.preventDefault()
            retry()
          }}
        >
          Retry
        </DropdownMenuItem>
      ) : (
        <button type="button" className="shrink-0 underline" disabled={projectId === null} onClick={retry}>
          Retry
        </button>
      )}
    </div>
  )
}
