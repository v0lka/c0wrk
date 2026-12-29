// Shared session row primitives used by both session list surfaces:
//
// - SessionSelector (dropdown, CODE mode) — renders rows as DropdownMenuItem.
// - SessionList     (flat, CHAT mode)      — renders rows as plain buttons.
//
// Both share the identical row layout (status dot, active check, pin icon,
// scheduled-task glyph, name, relative time, hover action overlay). The
// `variant` prop selects the outer element; the inner content is identical
// so visuals stay consistent.

import { cn } from '@/lib/utils'
import { formatRelativeTime } from '@/lib/formatters'
import { useSessionStatusIndicator } from '@/hooks/useSessionStatusIndicator'
import type { SessionIndicatorStatus } from '@/hooks/useSessionStatusIndicator'
import { SESSION_DOT_CLASSES, SESSION_DOT_TITLES } from '@/lib/activeSessions'
import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import { ItemAction, ItemActions } from './ItemAction'
import { ScheduledSessionGlyph } from './ScheduledSessionGlyph'
import { NO_PROJECT_ID } from '@/types/models'
import {
  Check,
  Pencil,
  Archive,
  ArchiveRestore,
  Trash2,
  GitFork,
  Pin,
  PinOff,
  FolderOpen,
  FileDown,
} from 'lucide-react'

/** Minimal session shape consumed by a list item. */
export interface SessionItemSummary {
  id: string
  /** Owning project — selection persistence is keyed under it (selectSession). */
  project_id: string
  name: string
  archived: boolean
  pinned: boolean
  last_active_at: string
  /** Persisted task status (SessionInfo.unfinished_task_status) — the DB
   *  FALLBACK for the live unfinished-task overlay (chatStore.unfinishedTaskStatus,
   *  which the indicator prefers). Drives the red failure dot: 'failed' → a
   *  resumable failed task. Optional so callers that only need the selection
   *  fields may omit it. The busy/fork guard deliberately keys off this STATUS
   *  STRING rather than SessionInfo.has_unfinished_task: the session list
   *  queries always SELECT both columns, so the boolean is redundant, and a
   *  status string carries strictly more information (which unfinished state). */
  unfinished_task_status?: string
  /** Stamps the session as spawned by a scheduled task's firing — renders
   *  the Clock/Repeat glyph (ScheduledSessionGlyph). Optional: callers that
   *  only need the selection fields may omit it. */
  scheduled_task_id?: string
  scheduled_task_recurring?: boolean
}

export interface SessionItemCallbacks {
  onSelect: () => void
  onRename: () => void
  onArchive: () => void
  onPin: () => void
  onFork: () => void
  onDelete: () => void
  /** Promote-to-project (CHAT surfaces only; optional so CODE-mode lists
   *  never render it). Only No Project rows show the action. */
  onPromote?: () => void
  /** Export-to-archive (experimental gate only; optional so ungated surfaces
   *  never render it). Export reads the DB snapshot — allowed while busy. */
  onExport?: () => void
}

// --- Row content (shared between variants) ---

interface SessionRowContentProps extends SessionItemCallbacks {
  session: SessionItemSummary
  isActive: boolean
  status: SessionIndicatorStatus
}

function SessionRowContent({ session, isActive, status, onPin, onFork, onPromote, onExport, onRename, onArchive, onDelete }: SessionRowContentProps) {
  // Fork and Promote require a settled session: fork deep-copies the
  // execution state, and promote moves the session's on-disk storage — both
  // are impossible while a task is running or unfinished. Archive and delete
  // are always allowed — the backend cancels/completes any in-flight or
  // unfinished task as needed before archiving/deleting. Busy is read from
  // the row's derived status alone (the SAME single mechanism every dot
  // uses): every non-idle status means the session is NOT settled. This
  // deliberately includes 'pending' — a task blocked on a HITL prompt is
  // still RUNNING (taskActive stays true and the DB task is in_progress), so
  // the backend rejects a fork or promotion of it; enumerating only
  // active/paused/failed would leave the actions enabled-but-doomed for a
  // pending row.
  const busy = status !== 'idle'
  const forkReason = status === 'active' || status === 'pending' ? 'Cannot fork while a task is running' : 'Cannot fork a session with an unfinished task'
  const promoteReason = status === 'active' || status === 'pending' ? 'Cannot promote while a task is running' : 'Cannot promote a session with an unfinished task'

  // The status dot comes from the ONE shared map (lib/activeSessions) — the
  // same tokens and wording the radar rows and the workspace tabs use, so the
  // surfaces can never drift. `idle` has no dot.
  const dotClass = SESSION_DOT_CLASSES[status]

  return (
    <>
      <div className="flex min-w-0 flex-1 items-center gap-1.5">
        {dotClass !== undefined && (
          <span
            className={cn('size-1.5 shrink-0 rounded-full', dotClass)}
            title={SESSION_DOT_TITLES[status]}
          />
        )}
        {isActive && <Check className="size-3.5 shrink-0" />}
        {session.pinned && <Pin className="size-3 shrink-0 text-primary" />}
        <ScheduledSessionGlyph taskId={session.scheduled_task_id} recurring={session.scheduled_task_recurring} />
        <span className={cn('min-w-0 flex-1 truncate', isActive && 'font-medium')}>{session.name}</span>
      </div>
      <span className="text-xs text-muted-foreground">{formatRelativeTime(session.last_active_at)}</span>

      {/* Action overlay — absolutely positioned over the right portion of the
          item. Appears on hover/focus, with a gradient background so the
          underlying time text stays readable underneath the buttons. */}
      <ItemActions>
        {onExport && (
          <ItemAction label="Export session" onClick={onExport}>
            <FileDown className="size-3 text-primary" />
          </ItemAction>
        )}
        {onPromote && session.project_id === NO_PROJECT_ID && (
          <ItemAction
            label="Promote to project"
            onClick={onPromote}
            disabled={busy}
            disabledReason={busy ? promoteReason : undefined}
          >
            <FolderOpen className="size-3 text-primary" />
          </ItemAction>
        )}
        <ItemAction label={session.pinned ? 'Unpin' : 'Pin'} onClick={onPin}>
          {session.pinned ? <PinOff className="size-3 text-primary" /> : <Pin className="size-3 text-primary" />}
        </ItemAction>
        <ItemAction label="Fork session" onClick={onFork} disabled={busy} disabledReason={busy ? forkReason : undefined}>
          <GitFork className="size-3 text-primary" />
        </ItemAction>
        <ItemAction label="Rename" onClick={onRename}>
          <Pencil className="size-3 text-info" />
        </ItemAction>
        <ItemAction label={session.archived ? 'Unarchive' : 'Archive'} onClick={onArchive}>
          {session.archived ? (
            <ArchiveRestore className="size-3 text-warning" />
          ) : (
            <Archive className="size-3 text-warning" />
          )}
        </ItemAction>
        <ItemAction label="Delete" onClick={onDelete}>
          <Trash2 className="size-3 text-destructive" />
        </ItemAction>
      </ItemActions>
    </>
  )
}

export interface SessionItemProps extends SessionItemCallbacks {
  session: SessionItemSummary
  isActive: boolean
  /** Outer element. 'dropdown' (DropdownMenuItem) or 'flat' (button). */
  variant?: 'dropdown' | 'flat'
  /** Dropdown-only nesting cue: extra left padding for a session row rendered
   *  INSIDE a branch group (SessionSelector grouped mode). Additive and
   *  optional; ignored by variant='flat', so the CHAT-mode list is untouched. */
  indented?: boolean
}

export function SessionItem({
  session,
  isActive,
  variant = 'dropdown',
  indented = false,
  onSelect,
  onRename,
  onArchive,
  onPin,
  onFork,
  onPromote,
  onExport,
  onDelete,
}: SessionItemProps) {
  const status = useSessionStatusIndicator(session.id, session.unfinished_task_status ?? '', session.archived)
  const callbacks: SessionItemCallbacks = { onSelect, onRename, onArchive, onPin, onFork, onPromote, onExport, onDelete }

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
        <SessionRowContent session={session} isActive={isActive} status={status} {...callbacks} />
      </div>
    )
  }

  return (
    <DropdownMenuItem className={cn('group/item gap-2', indented && 'pl-6')} onSelect={onSelect}>
      <SessionRowContent session={session} isActive={isActive} status={status} {...callbacks} />
    </DropdownMenuItem>
  )
}
