// One row of the active-sessions dropdown (opened from the Radar indicator).
//
// Deliberately a NAVIGATION surface only: no rename/pin/fork/archive/delete
// overlay and no active-session Check icon — those belong to the per-project
// session lists (SessionListItem). The active session is marked with
// font-medium alone, exactly like the "current" hint in the chat header.
//
// Layout mirrors SessionListItem's shared row: [status dot][mode icon]
// [scheduled glyph][truncated name + overflow tooltip … flex-1] [relative
// time], so the two lists read as one visual system. Purely presentational —
// every value (status, mode, activity) arrives via props, keeping the row
// unit-testable without store setup.

import { Code2, MessageCircle } from 'lucide-react'
import { cn } from '@/lib/utils'
import { formatRelativeTime } from '@/lib/formatters'
import { EllipsisHint } from '@/components/chat/toolCards/shared/EllipsisHint'
import { SESSION_DOT_CLASSES, SESSION_DOT_TITLES, type SessionDisplayStatus } from '@/lib/activeSessions'
import { ScheduledSessionGlyph } from './ScheduledSessionGlyph'
import type { SessionInfo } from '@/types/models'

export interface ActiveSessionRowProps {
  session: SessionInfo
  status: SessionDisplayStatus
  /** The session currently open in the chat — rendered font-medium. */
  isActive: boolean
  /** CHAT (No Project) vs CODE, from the owning project's is_no_project. */
  isChat: boolean
  /** Owning project name, shown (with a `•` separator) before the title for
   *  CODE sessions only. Omitted for CHAT (No Project) sessions. */
  projectName?: string
}

export function ActiveSessionRow({ session, status, isActive, isChat, projectName }: ActiveSessionRowProps) {
  const dotClass = SESSION_DOT_CLASSES[status]
  const dotTitle = SESSION_DOT_TITLES[status]
  const showProject = !isChat && !!projectName
  return (
    <>
      <div className="flex min-w-0 flex-auto items-center gap-1.5">
        {dotClass && (
          <span className={cn('size-1.5 shrink-0 rounded-full', dotClass)} title={dotTitle} />
        )}
        {isChat ? (
          <MessageCircle className="size-3 shrink-0" aria-label="Chat session" />
        ) : (
          <Code2 className="size-3 shrink-0" aria-label="Code session" />
        )}
        <ScheduledSessionGlyph taskId={session.scheduled_task_id} recurring={session.scheduled_task_recurring} />
        {showProject && (
          <>
            <span className="shrink-0 text-muted-foreground">{projectName}</span>
            <span className="shrink-0 text-muted-foreground" aria-hidden="true">•</span>
          </>
        )}
        <EllipsisHint fullText={session.name} className={cn('flex-auto truncate', isActive && 'font-medium')}>
          {session.name}
        </EllipsisHint>
      </div>
      <span className="shrink-0 text-xs text-muted-foreground">{formatRelativeTime(session.last_active_at)}</span>
    </>
  )
}
