// Shared scheduled-task row for both session-list surfaces:
//
// - SessionSelector (dropdown, CODE mode) — renders rows as DropdownMenuItem.
// - SessionList     (flat, CHAT mode)      — renders rows as plain buttons.
//
// Mirrors SessionListItem's shape (variant-selected outer element, identical
// inner content, hover action overlay) so the two list families stay visually
// and behaviorally in sync. Row content: the task-kind glyph (Clock for a
// one-shot, Repeat for a recurring task — the same kind rule
// ScheduledSessionGlyph paints on session rows), the pinned badge, the task
// name and the nearest firing's local time. The action overlay carries
// exactly THREE actions — Pin/Unpin, Rename, Delete — the task list's whole
// row-level surface; the click opens the task's detail view through the
// caller's onSelect (scheduledStore.selectScheduledTask).
//
// Inline rename: while the task is being renamed the row swaps itself for
// the shared InlineRenameInput (Enter/blur commit, Escape cancel) — the
// same editor the session rows use.

import type { RefObject } from 'react'
import { cn } from '@/lib/utils'
import { formatScheduledNextRun } from '@/lib/formatters'
import type { ScheduledTaskInfo } from '@/types/models'
import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import { InlineRenameInput } from '@/components/ui/InlineRenameInput'
import { ItemAction, ItemActions } from './ItemAction'
import { Check, Clock, Pencil, Pin, PinOff, Repeat, Trash2 } from 'lucide-react'

export interface ScheduledTaskRowCallbacks {
  /** Open the task's detail view (selectScheduledTask + surface bookkeeping). */
  onSelect: () => void
  /** Arm the inline rename editor for this task. */
  onRename: () => void
  /** Flip the pinned flag (pinned tasks sort first in the list). */
  onPin: () => void
  onDelete: () => void
}

/** The rename editor's state, threaded from the host's
 *  useScheduledTaskActions — the row swaps itself for the editor while
 *  `isRenaming` is true. */
export interface ScheduledTaskRenameState {
  isRenaming: boolean
  renameValue: string
  onRenameChange: (value: string) => void
  onRenameCommit: () => void
  onRenameCancel: () => void
  renameRef: RefObject<HTMLInputElement | null>
}

export interface ScheduledTaskRowProps extends ScheduledTaskRowCallbacks {
  task: ScheduledTaskInfo
  /** True while this task's detail view is open (the row's active state). */
  isActive: boolean
  /** Outer element. 'dropdown' (DropdownMenuItem) or 'flat' (button-ish div). */
  variant?: 'dropdown' | 'flat'
  /** The host's rename editor state; omitted when the surface never renames. */
  rename?: ScheduledTaskRenameState
}

/** The current task rule, unlike the creation-time snapshot on sessions. */
function TaskKindGlyph({ recurring }: { recurring: boolean }) {
  return recurring ? (
    <span className="shrink-0" title="Recurring scheduled task">
      <Repeat className="size-3 text-muted-foreground" aria-label="Recurring scheduled task" />
    </span>
  ) : (
    <span className="shrink-0" title="One-shot scheduled task">
      <Clock className="size-3 text-muted-foreground" aria-label="One-shot scheduled task" />
    </span>
  )
}

function ScheduledTaskRowContent({
  task,
  isActive,
  onPin,
  onRename,
  onDelete,
}: ScheduledTaskRowProps) {
  const nextRun = formatScheduledNextRun(task.next_run_at)
  return (
    <>
      <div className="flex min-w-0 flex-1 items-center gap-1.5">
        <TaskKindGlyph recurring={task.recurrence != null} />
        {isActive && <Check className="size-3.5 shrink-0" />}
        {task.pinned && <Pin className="size-3 shrink-0 text-primary" />}
        <span className={cn('min-w-0 flex-1 truncate', isActive && 'font-medium')}>{task.name}</span>
      </div>
      <span
        className="text-xs text-muted-foreground"
        title={nextRun === '—' ? 'Not currently scheduled' : nextRun}
      >
        {nextRun}
      </span>
      {/* Action overlay — the task row's whole action surface: Pin/Unpin,
          Rename, Delete (see the row-actions spec's plain-button shape). */}
      <ItemActions>
        <ItemAction label={task.pinned ? 'Unpin' : 'Pin'} onClick={onPin}>
          {task.pinned ? <PinOff className="size-3 text-primary" /> : <Pin className="size-3 text-primary" />}
        </ItemAction>
        <ItemAction label="Rename" onClick={onRename}>
          <Pencil className="size-3 text-info" />
        </ItemAction>
        <ItemAction label="Delete" onClick={onDelete}>
          <Trash2 className="size-3 text-destructive" />
        </ItemAction>
      </ItemActions>
    </>
  )
}

export function ScheduledTaskRow(props: ScheduledTaskRowProps) {
  const { isActive, variant = 'dropdown', rename, onSelect } = props

  // Inline rename: the row is replaced by the editor for the targeted task.
  if (rename?.isRenaming) {
    return (
      <div className="px-1 py-0.5">
        <InlineRenameInput
          inputRef={rename.renameRef}
          value={rename.renameValue}
          onChange={rename.onRenameChange}
          onCommit={rename.onRenameCommit}
          onCancel={rename.onRenameCancel}
          autoFocus
        />
      </div>
    )
  }

  if (variant === 'flat') {
    return (
      <div
        role="button"
        tabIndex={0}
        className="group/item relative flex w-full items-center gap-2 rounded-sm px-2 py-1 text-left text-sm hover:bg-muted/50 focus:bg-muted/50 focus:outline-none cursor-pointer"
        onClick={onSelect}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault()
            onSelect()
          }
        }}
        aria-current={isActive ? 'true' : undefined}
      >
        <ScheduledTaskRowContent {...props} />
      </div>
    )
  }

  return (
    <DropdownMenuItem className="group/item gap-2" onSelect={onSelect}>
      <ScheduledTaskRowContent {...props} />
    </DropdownMenuItem>
  )
}
