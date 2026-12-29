import { GitBranch, FolderTree } from 'lucide-react'
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuItem,
} from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'
import { useProjectStore, selectIsNoProject } from '@/stores/projectStore'
import { useGitPanelStore } from '@/stores/gitPanelStore'
import { useActiveScheduledTask, useScheduledTaskRuns } from '@/stores/scheduledStore'
import {
  isTaskWorkspaceLocked,
  useScheduledTaskEditStore,
  useScheduledTaskEditTaskId,
  useScheduledTaskEditWorkspace,
} from '@/stores/scheduledTaskEditStore'

export function ScheduledWorkspaceSelector(): React.JSX.Element | null {
  const task = useActiveScheduledTask()
  const editTaskId = useScheduledTaskEditTaskId()
  const runs = useScheduledTaskRuns(editTaskId ?? '')
  const activeProjectId = useProjectStore((s) => s.activeProjectId)
  const isNoProject = useProjectStore(selectIsNoProject)
  // Paired per the store contract: a stale repo answer from a previously
  // active project must never show the `branch…` entry here (same guard as
  // the session selector).
  const isGitRepo = useGitPanelStore(
    (s) => s.isGitRepo && s.gitRepoProjectId === activeProjectId,
  )

  if (task === null || editTaskId !== task.id) return null
  if (activeProjectId === null || isNoProject) return null

  // The FIRST firing's instance pins the binding: once runs exist, the
  // workspace choice is immutable (the live task record decides, so a
  // firing that lands mid-edit flips the control to the pin immediately).
  const hasInstances = isTaskWorkspaceLocked(task, runs)

  if (hasInstances) {
    const frozen = task.params.workspace
    const label = frozen !== undefined ? frozen.branch : 'local'
    const reason = frozen !== undefined
      ? `Managed worktree on ${frozen.branch} — fixed when the first instance ran`
      : 'Project working tree — fixed when the first instance ran'
    return (
      <button
        type="button"
        disabled
        aria-disabled="true"
        data-testid="scheduled-workspace-readonly"
        aria-label={`Task workspace: ${label}`}
        title={reason}
        className={cn(
          'flex items-center gap-1 px-2 py-1 text-xs rounded-md border border-input bg-background',
          'text-muted-foreground max-w-[200px] truncate',
          'opacity-50 cursor-not-allowed',
        )}
      >
        {frozen !== undefined ? (
          <GitBranch className="size-3 shrink-0" />
        ) : (
          <FolderTree className="size-3 shrink-0" />
        )}
        <span className="truncate">{label}</span>
      </button>
    )
  }

  return <EditableWorkspaceSelector isGitRepo={isGitRepo} />
}

function EditableWorkspaceSelector({ isGitRepo }: { isGitRepo: boolean }): React.JSX.Element {
  // The edit buffer's pending choice (the task's frozen binding at
  // beginEdit, updated by BranchPicker draft picks).
  const workspace = useScheduledTaskEditWorkspace()
  const setWorkspace = useScheduledTaskEditStore((s) => s.setWorkspace)

  const label = workspace.kind === 'branch' ? workspace.branch : 'local'

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          aria-label="Task workspace"
          data-testid="scheduled-workspace-selector"
          className={cn(
            'flex items-center gap-1 px-2 py-1 text-xs rounded-md border border-input bg-background',
            'hover:bg-muted/50 text-muted-foreground hover:text-foreground transition-colors',
            'max-w-[200px] truncate',
          )}
          title={
            workspace.kind === 'branch'
              ? `New instances run in a managed worktree on branch ${workspace.branch}`
              : 'New instances run in the project working tree'
          }
        >
          {workspace.kind === 'branch' ? (
            <GitBranch className="size-3 shrink-0" />
          ) : (
            <FolderTree className="size-3 shrink-0" />
          )}
          <span className="truncate">{label}</span>
          <svg className="size-3 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
            <path d="M6 9l6 6 6-6" />
          </svg>
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent aria-label="Task workspace" align="start" className="min-w-56">
        <DropdownMenuItem
          data-testid="scheduled-workspace-option-local"
          onSelect={() => setWorkspace({ kind: 'local' })}
          aria-current={workspace.kind === 'local' ? 'true' : undefined}
        >
          <FolderTree className="size-3.5" />
          <span className="flex-1">local</span>
          <span className="text-xs text-muted-foreground">project working tree</span>
        </DropdownMenuItem>
        {isGitRepo && (
          <DropdownMenuItem
            data-testid="scheduled-workspace-option-branch"
            onSelect={() => useGitPanelStore.getState().openBranchPicker('draft')}
          >
            <GitBranch className="size-3.5" />
            <span className="flex-1">branch…</span>
            <span className="text-xs text-muted-foreground">managed worktree</span>
          </DropdownMenuItem>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
